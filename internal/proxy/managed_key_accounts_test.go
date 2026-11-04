package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

const moveSecondToken = "key-move-second-official-token-012345"

type keyMoveProxy struct {
	h         *ManagedHandler
	config    ManagedConfig
	secondID  string
	started   chan struct{}
	unblock   func()
	mu        sync.Mutex
	generated []string
}

func newKeyMoveProxy(t *testing.T, tier int) *keyMoveProxy {
	t.Helper()
	f := &keyMoveProxy{started: make(chan struct{})}
	release := make(chan struct{})
	var once sync.Once
	f.unblock = func() { once.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		if r.URL.Path == "/user/subscription" {
			fixed, purchased, percent := 120, 100, 55
			if token == "Bearer "+moveSecondToken {
				fixed, purchased, percent = 20, 20, 75
			}
			fmt.Fprintf(w, `{"active":true,"tier":%d,"trainingStepsLeft":{"fixedTrainingStepsLeft":%d,"purchasedTrainingSteps":%d},"usage":{"percent":%d}}`, tier, fixed, purchased, percent)
			return
		}
		f.mu.Lock()
		f.generated = append(f.generated, token)
		f.mu.Unlock()
		switch r.Header.Get("X-Correlation-Id") {
		case "block":
			close(f.started)
			<-release
		case "uncertain":
			http.Error(w, "upstream interrupted", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.RGBA{B: 255, A: 255}))
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(f.unblock)
	f.config = ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json"), ImageUpstream: upstream.URL}
	var err error
	f.h, err = NewManaged(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.h.BeginDrain)
	f.secondID = f.json(t, "POST", "/admin/accounts", testAdminKey, map[string]any{"name": "second", "token": moveSecondToken}, 201)["id"].(string)
	return f
}

func (f *keyMoveProxy) call(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	f.h.ServeHTTP(response, managedRequest(t, method, path, key, body))
	return response
}

func (f *keyMoveProxy) json(t *testing.T, method, path, key string, body any, status int) map[string]any {
	t.Helper()
	response := f.call(t, method, path, key, body)
	if response.Code != status {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, response.Code, status, response.Body)
	}
	var result map[string]any
	if status < 300 && json.Unmarshal(response.Body.Bytes(), &result) != nil {
		t.Fatalf("invalid JSON: %s", response.Body)
	}
	return result
}

func (f *keyMoveProxy) key(t *testing.T, policy map[string]any) (string, string) {
	t.Helper()
	policy["name"], policy["account_id"] = "device", defaultAccountID
	created := f.json(t, "POST", "/admin/keys", testAdminKey, policy, 201)
	return created["key"].(string), created["client"].(map[string]any)["id"].(string)
}

func (f *keyMoveProxy) move(t *testing.T, id, accountID string, status int) {
	t.Helper()
	f.json(t, "PUT", "/admin/keys/"+id, testAdminKey, map[string]any{"account_id": accountID}, status)
}

func TestUsedKeyMovesPreserveIdentityUsageAndPersist(t *testing.T) {
	f := newKeyMoveProxy(t, 2)
	key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 5, "allow_purchased_anlas": true, "purchased_anlas_limit": 20})
	if response := f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14)); response.Code != 200 {
		t.Fatalf("generation: %d %s", response.Code, response.Body)
	}
	before, _ := f.h.store.find(key)
	if before.FixedSpent != 5 || before.PurchasedSpent != 6 || before.SuccessfulGenerations != 1 {
		t.Fatalf("fixture did not incur settled usage: %+v", before)
	}
	f.move(t, id, f.secondID, 200)
	after, _ := f.h.store.find(key)
	expected := before
	expected.AccountID = f.secondID
	if !reflect.DeepEqual(after, expected) {
		t.Fatalf("moving altered key identity, permissions, budgets or history: before=%+v after=%+v", before, after)
	}
	if response := f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14)); response.Code != 200 {
		t.Fatalf("generation after move: %d %s", response.Code, response.Body)
	}
	f.mu.Lock()
	got := append([]string(nil), f.generated...)
	f.mu.Unlock()
	if !reflect.DeepEqual(got, []string{"Bearer " + testNAIToken, "Bearer " + moveSecondToken}) {
		t.Fatal("subsequent generation did not use the new account")
	}
	f.move(t, id, poolAccountID, 200)
	f.move(t, id, f.secondID, 200)
	f.h.BeginDrain()
	restarted, err := NewManaged(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.BeginDrain)
	f.h = restarted
	loaded, ok := f.h.store.find(key)
	if !ok || loaded.AccountID != f.secondID || loaded.Hash != before.Hash || loaded.KeyCiphertext != before.KeyCiphertext || loaded.FixedSpent != 5 || loaded.PurchasedSpent != 17 || loaded.SuccessfulGenerations != 2 || loaded.FormulaAnlas != 10 {
		t.Fatalf("move or cumulative accounting did not persist: %+v", loaded)
	}
	f.json(t, "GET", "/quota", key, nil, 200)
}

func TestKeyMoveRejectsPendingAndAllowsReconciledUsage(t *testing.T) {
	for _, kind := range []string{"fixed", "purchased", "opus", "account bucket"} {
		t.Run(kind, func(t *testing.T) {
			f := newKeyMoveProxy(t, 2)
			key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 20})
			if err := f.h.store.update(func(keys []clientKey) ([]clientKey, error) {
				for i := range keys {
					if keys[i].ID != id {
						continue
					}
					switch kind {
					case "fixed":
						keys[i].FixedSpent, keys[i].FixedPending = 1, 1
					case "purchased":
						keys[i].PurchasedSpent, keys[i].PurchasedPending = 1, 1
					case "opus":
						keys[i].OpusUsed, keys[i].OpusPending = 1, 1
					case "account bucket":
						keys[i].OpusBuckets = map[string]opusBucket{defaultAccountID: {Pending: 1}}
					}
				}
				return keys, nil
			}); err != nil {
				t.Fatal(err)
			}
			before, _ := f.h.store.find(key)
			if f.h.viewKey(before).AccountChangeBlockedReason != "pending_reservations" {
				t.Fatal("pending reservation did not explain the disabled account choice")
			}
			f.move(t, id, f.secondID, 409)
			after, _ := f.h.store.find(key)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("rejected move altered key state")
			}
			f.json(t, "PUT", "/admin/keys/"+id, testAdminKey, map[string]any{"account_id": defaultAccountID, "name": "renamed"}, 200)
		})
	}
	f := newKeyMoveProxy(t, 2)
	key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 20})
	r := managedRequest(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14))
	r.Header.Set("X-Correlation-Id", "uncertain")
	response := httptest.NewRecorder()
	f.h.ServeHTTP(response, r)
	if response.Code != 502 {
		t.Fatal("fixture should leave an uncertain reservation")
	}
	f.move(t, id, f.secondID, 409)
	f.json(t, "POST", "/admin/keys/"+id+"/reconcile", testAdminKey, map[string]any{"charged_anlas": 11}, 200)
	f.move(t, id, f.secondID, 200)
	after, _ := f.h.store.find(key)
	if after.FixedSpent != 11 || after.FixedPending != 0 {
		t.Fatal("reconciled historical charges were reset")
	}
}

func TestKeyMoveRejectsActiveAndQueuedRequests(t *testing.T) {
	f := newKeyMoveProxy(t, 2)
	key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 20})
	r := managedRequest(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14))
	r.Header.Set("X-Correlation-Id", "block")
	done := make(chan struct{})
	go func() { defer close(done); f.h.ServeHTTP(httptest.NewRecorder(), r) }()
	select {
	case <-f.started:
	case <-time.After(3 * time.Second):
		t.Fatal("generation did not start")
	}
	current, _ := f.h.store.find(key)
	if f.h.viewKey(current).AccountChangeBlockedReason != "unfinished_requests" {
		t.Fatal("active generation did not block the account choice")
	}
	f.move(t, id, f.secondID, 409)
	f.unblock()
	<-done
	f.move(t, id, f.secondID, 200)

	for _, durable := range []bool{false, true} {
		t.Run(fmt.Sprintf("durable=%t", durable), func(t *testing.T) {
			f := newKeyMoveProxy(t, 2)
			key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 20})
			release, err := f.h.enter(context.Background(), "another-key", "blocker", -1)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			var cancel func()
			if durable {
				job := f.json(t, "POST", "/jobs/ai/generate-image", key, fallbackTestGeneration("generate", 14), 202)
				cancel = func() {
					if response := f.call(t, "DELETE", "/jobs/"+job["id"].(string), key, nil); response.Code != 204 {
						t.Fatal("queued durable job was not canceled")
					}
				}
			} else {
				ctx, stop := context.WithCancel(context.Background())
				r := managedRequest(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14)).WithContext(ctx)
				done := make(chan struct{})
				go func() { defer close(done); f.h.ServeHTTP(httptest.NewRecorder(), r) }()
				cancel = func() { stop(); <-done }
			}
			waitForQueueLength(t, f.h, 1)
			f.move(t, id, f.secondID, 409)
			cancel()
			waitForQueueLength(t, f.h, 0)
			release()
			f.move(t, id, f.secondID, 200)
		})
	}
}

func TestKeyMoveRechecksRequestsAdmittedWhileAdminWaits(t *testing.T) {
	f := newKeyMoveProxy(t, 2)
	key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 20})
	release, err := f.h.enter(context.Background(), "other-key", "blocker", -1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	policyDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		policyDone <- f.call(t, "PUT", "/admin/keys/"+id, testAdminKey, map[string]any{"account_id": f.secondID})
	}()
	waitForQueueLength(t, f.h, 1)
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14))
	}()
	waitForQueueLength(t, f.h, 2)
	release()
	if response := <-policyDone; response.Code != 409 {
		t.Fatalf("account switched across an already accepted request: %d %s", response.Code, response.Body)
	}
	<-requestDone
	stored, _ := f.h.store.find(key)
	if stored.AccountID != defaultAccountID {
		t.Fatal("rejected move changed the upstream account")
	}
}

func TestKeyMoveRevalidatesBudgetAndOpusPermission(t *testing.T) {
	f := newKeyMoveProxy(t, 2)
	key, id := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 80})
	f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14))
	before, _ := f.h.store.find(key)
	f.move(t, id, f.secondID, 409)
	f.move(t, id, "missing-account", 409)
	f.json(t, "PUT", "/admin/accounts/"+f.secondID, testAdminKey, map[string]any{"enabled": false}, 200)
	f.move(t, id, f.secondID, 409)
	after, _ := f.h.store.find(key)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("invalid target or insufficient target balance altered key")
	}
}

func TestKeyMoveRebalancesOpusWithoutDoubleSeeding(t *testing.T) {
	f := newKeyMoveProxy(t, 3)
	key, id := f.key(t, map[string]any{"allow_opus": true, "opus_limit_mode": "percent", "opus_limit_percent": 50})
	if response := f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14)); response.Code != 200 {
		t.Fatalf("Opus generation: %d %s", response.Code, response.Body)
	}
	f.move(t, id, f.secondID, 200)
	moved, _ := f.h.store.find(key)
	if _, exists := moved.OpusBuckets[defaultAccountID]; exists {
		t.Fatal("source account still reserved an ineligible Opus balance")
	}
	if moved.OpusUsed != 1 || moved.OpusBuckets[f.secondID].Balance != opusUnits(75)/2 {
		t.Fatalf("target account was double seeded or inherited source charges: %+v", moved)
	}
	f.move(t, id, f.secondID, 200)
	saved, _ := f.h.store.find(key)
	if !reflect.DeepEqual(moved, saved) {
		t.Fatal("saving the same account topped up its remaining Opus")
	}
	if response := f.call(t, "POST", "/ai/generate-image", key, fallbackTestGeneration("generate", 14)); response.Code != 200 {
		t.Fatalf("target Opus generation: %d %s", response.Code, response.Body)
	}
	spent, _ := f.h.store.find(key)
	relay := f.json(t, "POST", "/admin/accounts", testAdminKey, map[string]any{
		"name": "relay", "provider": providerNewAPI, "origin": f.config.ImageUpstream, "token": "move-relay-dummy-token-0123456789",
		"enabled_models": []string{relayFullModel}, "fallback_account_id": f.secondID,
	}, 201)["id"].(string)
	f.move(t, id, relay, 200)
	shared, _ := f.h.store.find(key)
	if shared.OpusUsed != 2 || !reflect.DeepEqual(shared.OpusBuckets, spent.OpusBuckets) {
		t.Fatal("moving to a relay with the same official fallback reset its Opus bucket")
	}
	f.move(t, id, poolAccountID, 200)
	pooled, _ := f.h.store.find(key)
	if pooled.OpusBuckets[f.secondID] != spent.OpusBuckets[f.secondID] || pooled.OpusBuckets[defaultAccountID].Balance != (opusUnits(55)-opusUnit)/2 {
		t.Fatalf("fixed-to-pool move reset or double seeded account balances: %+v", pooled.OpusBuckets)
	}
	f.move(t, id, f.secondID, 200)
	f.json(t, "POST", "/admin/keys", testAdminKey, map[string]any{"name": "reserved", "account_id": defaultAccountID, "allow_opus": true, "opus_limit_mode": "percent", "opus_limit_percent": 80}, 201)
	before, _ := f.h.store.find(key)
	f.move(t, id, defaultAccountID, 409)
	after, _ := f.h.store.find(key)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("overcommitted Opus move was not rolled back")
	}
	f.json(t, "PUT", "/admin/accounts/"+relay, testAdminKey, map[string]any{"fallback_account_id": ""}, 200)
	f.move(t, id, relay, 409)
	f.json(t, "PUT", "/admin/keys/"+id, testAdminKey, map[string]any{"account_id": relay, "allow_opus": false}, 200)
	final, _ := f.h.store.find(key)
	if final.OpusUsed != 2 || len(final.OpusBuckets) != 0 {
		t.Fatal("disabling Opus on a relay move reset usage or retained an unavailable allowance")
	}
}
