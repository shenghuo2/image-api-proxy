package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdminQuotaRefreshDoesNotBlockGenerationOrUndoDebit(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(finish) }) }
	defer unblock()
	var quotaCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			if quotaCalls.Add(1) == 2 {
				close(started)
				select {
				case <-finish:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = w.Write([]byte(`{"active":true,"tier":0,"trainingStepsLeft":{"fixedTrainingStepsLeft":500,"purchasedTrainingSteps":0}}`))
			return
		}
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nimage"))
	}))
	defer upstream.Close()
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json"), ImageUpstream: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	created := doManaged(t, managedRequest(t, "POST", server.URL+"/admin/keys", testAdminKey, map[string]any{"name": "paid", "allow_fixed_anlas": true, "fixed_anlas_limit": 300}), 201)
	h.quotas[defaultAccountID].Refreshed = time.Now().Add(-time.Minute)
	h.lastQuotaAttempt[defaultAccountID] = time.Time{}
	refreshed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/admin/quota/refresh", nil)
		r.Header.Set("Authorization", "Bearer "+testAdminKey)
		h.ServeHTTP(result, r)
		refreshed <- result
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("admin refresh never reached upstream")
	}
	job := bytes.NewBufferString(`{"model":"nai-diffusion-4-5-full","parameters":{"width":512,"height":512,"steps":12,"n_samples":1}}`)
	r, _ := http.NewRequest("POST", server.URL+"/ai/generate-image", job)
	r.Header.Set("Authorization", "Bearer "+created["key"].(string))
	response, err := (&http.Client{Timeout: 2 * time.Second}).Do(r)
	if err != nil {
		t.Fatalf("slow admin quota refresh blocked generation: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("generation status = %d", response.StatusCode)
	}
	unblock()
	result := <-refreshed
	if result.Code != http.StatusOK {
		t.Fatalf("admin refresh: %d %s", result.Code, result.Body)
	}
	var view struct {
		Fixed int64 `json:"projected_fixed_anlas"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	key, _ := h.store.find(created["key"].(string))
	if key.FixedSpent == 0 || view.Fixed != 500-key.FixedSpent {
		t.Fatalf("stale quota undid local debit: projected=%d spent=%d", view.Fixed, key.FixedSpent)
	}
}

func TestAdminQuotaColdAccountRefreshOverlap(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(finish) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+testNAIToken {
			close(started)
			select {
			case <-finish:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write([]byte(`{"active":true,"tier":0,"trainingStepsLeft":{"fixedTrainingStepsLeft":500,"purchasedTrainingSteps":0}}`))
	}))
	defer upstream.Close()
	defer unblock()
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json"), ImageUpstream: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer h.BeginDrain()
	ciphertext, err := h.vault.seal("second-official-token-for-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.accounts.update(func(accounts []upstreamAccount) ([]upstreamAccount, error) {
		return append(accounts,
			upstreamAccount{ID: "second", Name: "Second", TokenCiphertext: ciphertext},
			upstreamAccount{ID: "relay", Name: "Relay", Provider: providerNewAPI},
		), nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/admin/accounts/default/quota/refresh", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+testAdminKey)
		response := httptest.NewRecorder()
		h.ServeHTTP(response, r)
		first <- response
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("single-account refresh did not start")
	}
	r := httptest.NewRequest(http.MethodGet, "/admin/quota", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testAdminKey)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, r)
	if response.Code != http.StatusOK {
		t.Fatalf("overlapping aggregate refresh: %d %s", response.Code, response.Body)
	}
	var view struct {
		Accounts []struct {
			ID    string `json:"account_id"`
			Known bool   `json:"upstream_balance_known"`
		} `json:"account_quotas"`
		Errors []struct {
			ID string `json:"account_id"`
		} `json:"account_errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Accounts) != 2 || len(view.Errors) != 1 || view.Errors[0].ID != defaultAccountID {
		t.Fatalf("unavailable cold account was not isolated: %s", response.Body)
	}
	known := make(map[string]bool)
	for _, account := range view.Accounts {
		known[account.ID] = account.Known
	}
	if relayKnown, exists := known["relay"]; !known["second"] || !exists || relayKnown {
		t.Fatalf("mixed refresh lost the relay's unknown-balance placeholder: %s", response.Body)
	}
	unblock()
	select {
	case response := <-first:
		if response.Code != http.StatusOK {
			t.Fatalf("single-account refresh: %d %s", response.Code, response.Body)
		}
	case <-ctx.Done():
		t.Fatal("overlapping refresh left the FIFO blocked")
	}
	release, err := h.enter(ctx, "", "verify queue remains available", -1)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestAdminQuotaCancellationClearsRefreshAndReleasesFIFO(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer upstream.Close()
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json"), ImageUpstream: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer h.BeginDrain()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, release, err := h.adminQuotas(httptest.NewRequest(http.MethodGet, "/admin/quota", nil).WithContext(ctx), "", false)
		if release != nil {
			release()
		}
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("quota refresh did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("refresh returned %v after cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled quota refresh did not finish")
	}
	if _, fetching := h.adminQuotaFetching.Load(defaultAccountID); fetching {
		t.Fatal("canceled refresh left the account marked as fetching")
	}
	checkCtx, checkCancel := context.WithTimeout(context.Background(), time.Second)
	defer checkCancel()
	release, err := h.enter(checkCtx, "", "verify queue after cancellation", -1)
	if err != nil {
		t.Fatalf("canceled refresh blocked the FIFO: %v", err)
	}
	release()
}
