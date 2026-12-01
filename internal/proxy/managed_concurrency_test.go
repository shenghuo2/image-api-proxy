package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlanaMultiConcurrencyParallelExecution(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	reachedThree := make(chan struct{})
	var reachedOnce sync.Once
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur == 3 {
			reachedOnce.Do(func() { close(reachedThree) })
		}
		<-release
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
		QueueSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":            "Plana-3",
		"provider":        providerPlana,
		"origin":          planaUpstream.URL,
		"token":           "pk-plana-concurrency-token-1234",
		"enabled_models":  []string{"nai-diffusion-5-full"},
		"max_concurrency": 3,
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "parallel-key",
		"account_id":        planaID,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	genBody := map[string]any{
		"model":      "nai-diffusion-5-full",
		"action":     "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1},
	}

	results := make(chan int, 4)
	for range 3 {
		go func() {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
			if err != nil {
				results <- -1
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			results <- resp.StatusCode
		}()
	}

	select {
	case <-reachedThree:
	case <-time.After(4 * time.Second):
		t.Fatalf("expected 3 concurrent Plana requests in-flight, max observed=%d", maxInFlight.Load())
	}

	// Fourth request must wait in queue while all 3 Plana slots are busy.
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
		if err != nil {
			results <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		results <- resp.StatusCode
	}()

	waitForQueueLength(t, h, 1)
	state := h.queueState()
	if len(state.ActiveList) != 3 || state.Active == nil || len(state.Waiting) != 1 || state.MaxConcurrency != 3 {
		t.Fatalf("unexpected queue snapshot during 3-way parallel run: active=%d waiting=%d max=%d", len(state.ActiveList), len(state.Waiting), state.MaxConcurrency)
	}
	if state.ActiveList[0].AccountID != planaID || state.ActiveList[0].AccountName != "Plana-3" {
		t.Fatalf("expected account metadata in active queue entry, got %+v", state.ActiveList[0])
	}

	close(release)
	for range 4 {
		select {
		case status := <-results:
			if status != http.StatusOK {
				t.Fatalf("unexpected generation status: %d", status)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for parallel generations to finish")
		}
	}
	if got := maxInFlight.Load(); got != 3 {
		t.Fatalf("expected max 3 in-flight at Plana upstream, got %d", got)
	}
}

func TestOfficialFallbackStaysSingleConcurrencyDuringPlanaParallel(t *testing.T) {
	var planaInFlight atomic.Int32
	var officialInFlight atomic.Int32
	var officialMax atomic.Int32
	planaTwoReady := make(chan struct{})
	var planaOnce sync.Once
	officialStarted := make(chan struct{}, 2)
	planaRelease := make(chan struct{})
	defer func() {
		select {
		case <-planaRelease:
		default:
			close(planaRelease)
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		if cur := planaInFlight.Add(1); cur == 2 {
			planaOnce.Do(func() { close(planaTwoReady) })
		}
		<-planaRelease
		planaInFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	officialUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
				"usage":             map[string]any{"percent": 80, "isNegative": false},
			})
			return
		}
		cur := officialInFlight.Add(1)
		for {
			prev := officialMax.Load()
			if cur <= prev || officialMax.CompareAndSwap(prev, cur) {
				break
			}
		}
		officialStarted <- struct{}{}
		time.Sleep(80 * time.Millisecond)
		officialInFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer officialUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: officialUpstream.URL,
		QueueSize:     16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":                "Plana-Main",
		"provider":            providerPlana,
		"origin":              planaUpstream.URL,
		"token":               "pk-plana-fallback-token-1234",
		"enabled_models":      []string{"nai-diffusion-5-full"},
		"fallback_account_id": defaultAccountID,
		"max_concurrency":     4,
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "mixed-key",
		"account_id":        planaID,
		"allow_fixed_anlas": true,
		"fixed_anlas_limit": 500,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	genBody := map[string]any{
		"model":      "nai-diffusion-5-full",
		"action":     "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1},
	}
	augmentBody := map[string]any{
		"image":    "data",
		"req_type": "colorize",
		"width":    512,
		"height":   512,
	}

	planaResults := make(chan int, 2)
	for range 2 {
		go func() {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
			if err != nil {
				planaResults <- -1
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			planaResults <- resp.StatusCode
		}()
	}

	select {
	case <-planaTwoReady:
	case <-time.After(4 * time.Second):
		t.Fatal("2 Plana requests did not enter upstream concurrently")
	}

	// Send 2 fallback requests while Plana is blocked; they must enter official lane immediately and serialize to max=1.
	officialResults := make(chan int, 2)
	for range 2 {
		go func() {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/augment-image", key, augmentBody))
			if err != nil {
				officialResults <- -1
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			officialResults <- resp.StatusCode
		}()
	}

	for range 2 {
		select {
		case status := <-officialResults:
			if status != http.StatusOK {
				t.Fatalf("unexpected official fallback status: %d", status)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("official fallback requests blocked on busy Plana slots")
		}
	}
	if got := officialMax.Load(); got != 1 {
		t.Fatalf("official fallback exceeded single concurrency: max=%d", got)
	}

	close(planaRelease)
	for range 2 {
		if status := <-planaResults; status != http.StatusOK {
			t.Fatalf("unexpected Plana status: %d", status)
		}
	}
}

func TestPerKeyConcurrencyLimit(t *testing.T) {
	var inFlight atomic.Int32
	keyAStarted := make(chan struct{}, 4)
	keyBStarted := make(chan struct{}, 4)
	releaseA := make(chan struct{})
	defer func() {
		select {
		case <-releaseA:
		default:
			close(releaseA)
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		inFlight.Add(1)
		// Distinguish keys by steps parameter in test payload (10 for Key A, 12 for Key B).
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 && string(raw) != "" && stringsContainsSteps10(string(raw)) {
			keyAStarted <- struct{}{}
			<-releaseA
		} else {
			keyBStarted <- struct{}{}
		}
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
		QueueSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":            "Plana-4",
		"provider":        providerPlana,
		"origin":          planaUpstream.URL,
		"token":           "pk-plana-per-key-token-12345",
		"enabled_models":  []string{"nai-diffusion-5-full"},
		"max_concurrency": 4,
	}), http.StatusCreated)["id"].(string)

	keyA := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "key-a", "account_id": planaID, "concurrency_limit": 1,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	keyB := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "key-b", "account_id": planaID, "concurrency_limit": -1,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	bodyA := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 10, "n_samples": 1}}
	bodyB := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1}}

	resA := make(chan int, 2)
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", keyA, bodyA))
		if err != nil {
			resA <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resA <- resp.StatusCode
	}()
	select {
	case <-keyAStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first Key A request did not start")
	}

	// Second Key A request must wait because Key A concurrency_limit is 1.
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", keyA, bodyA))
		if err != nil {
			resA <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resA <- resp.StatusCode
	}()
	waitForQueueLength(t, h, 1)

	// Key B must still execute concurrently using remaining account slots even while Key A's 2nd request waits.
	resB := make(chan int, 2)
	for range 2 {
		go func() {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", keyB, bodyB))
			if err != nil {
				resB <- -1
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			resB <- resp.StatusCode
		}()
	}
	for range 2 {
		select {
		case status := <-resB:
			if status != http.StatusOK {
				t.Fatalf("Key B request failed: %d", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Key B was blocked by Key A's concurrency limit")
		}
	}

	close(releaseA)
	for range 2 {
		select {
		case status := <-resA:
			if status != http.StatusOK {
				t.Fatalf("Key A request failed: %d", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Key A second request did not complete after first finished")
		}
	}
}

func stringsContainsSteps10(s string) bool {
	return len(s) > 0 && (containsSub(s, `"steps":10`) || containsSub(s, `"steps": 10`))
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestConcurrencyValidationAndPersistence(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "keys.json")
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	// Official account defaults to max_concurrency=1 and rejects != 1.
	resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodGet, server.URL+"/admin/accounts", testAdminKey, nil))
	if err != nil {
		t.Fatal(err)
	}
	var accounts []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&accounts); err != nil {
		_ = resp.Body.Close()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(accounts) != 1 || accounts[0]["max_concurrency"] != float64(1) {
		t.Fatalf("expected official account max_concurrency=1, got %v", accounts)
	}
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+defaultAccountID, testAdminKey, map[string]any{
		"max_concurrency": 2,
	}), http.StatusBadRequest)

	// Plana defaults to 4, New API defaults to 1, and out-of-range values are rejected.
	planaCreated := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana Default", "provider": providerPlana, "origin": "https://plana.example.com",
		"token": "pk-plana-validate-token-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)
	if planaCreated["max_concurrency"] != float64(4) {
		t.Fatalf("expected plana default max_concurrency=4, got %v", planaCreated["max_concurrency"])
	}
	newAPICreated := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "NewAPI Default", "provider": providerNewAPI, "origin": "https://relay.example.com",
		"token": "pk-newapi-validate-token-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)
	if newAPICreated["max_concurrency"] != float64(1) {
		t.Fatalf("expected new_api default max_concurrency=1, got %v", newAPICreated["max_concurrency"])
	}

	planaID := planaCreated["id"].(string)
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+planaID, testAdminKey, map[string]any{"max_concurrency": 0}), http.StatusBadRequest)
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+planaID, testAdminKey, map[string]any{"max_concurrency": 65}), http.StatusBadRequest)
	planaUpdated := doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+planaID, testAdminKey, map[string]any{"max_concurrency": 6}), http.StatusOK)
	if planaUpdated["max_concurrency"] != float64(6) {
		t.Fatalf("expected updated max_concurrency=6, got %v", planaUpdated["max_concurrency"])
	}

	// Key concurrency_limit validation and persistence.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "bad-zero", "account_id": planaID, "concurrency_limit": 0,
	}), http.StatusBadRequest)
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "bad-high", "account_id": planaID, "concurrency_limit": 65,
	}), http.StatusBadRequest)

	createdKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "good-key", "account_id": planaID, "concurrency_limit": 3,
	}), http.StatusCreated)
	if createdKey["client"].(map[string]any)["concurrency_limit"] != float64(3) {
		t.Fatalf("expected concurrency_limit=3, got %v", createdKey["client"])
	}

	// Verify persistence across SQLite restart.
	h.BeginDrain()
	restarted, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.BeginDrain)
	persistedAcct, ok := restarted.accounts.find(planaID)
	if !ok || persistedAcct.maxConcurrency() != 6 {
		t.Fatalf("persisted account max_concurrency mismatch: ok=%t acct=%+v", ok, persistedAcct)
	}
	persistedKeys := restarted.store.snapshot()
	if len(persistedKeys) != 1 || keyConcurrencyLimit(persistedKeys[0]) != 3 {
		t.Fatalf("persisted key concurrency_limit mismatch: %+v", persistedKeys)
	}
}

func TestPlanaDurableJobsParallelExecution(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	reachedTwo := make(chan struct{})
	var once sync.Once
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur == 2 {
			once.Do(func() { close(reachedTwo) })
		}
		<-release
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
		QueueSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":            "Plana-Jobs",
		"provider":        providerPlana,
		"origin":          planaUpstream.URL,
		"token":           "pk-plana-durable-jobs-123456",
		"enabled_models":  []string{"nai-diffusion-5-full"},
		"max_concurrency": 2,
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "durable-parallel-key",
		"account_id":        planaID,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	jobBody := map[string]any{
		"model":      "nai-diffusion-5-full",
		"action":     "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1},
	}

	jobIDs := make([]string, 2)
	for i := range 2 {
		req := managedRequest(t, http.MethodPost, server.URL+"/jobs/ai/generate-image", key, jobBody)
		req.Header.Set("Idempotency-Key", fmt.Sprintf("parallel-job-%d", i))
		created := doManaged(t, req, http.StatusAccepted)
		jobIDs[i] = created["id"].(string)
	}

	select {
	case <-reachedTwo:
	case <-time.After(4 * time.Second):
		t.Fatalf("expected 2 concurrent durable jobs in-flight, max observed=%d", maxInFlight.Load())
	}
	close(release)

	deadline := time.Now().Add(4 * time.Second)
	for _, id := range jobIDs {
		for {
			status := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/jobs/"+id, key, nil), http.StatusOK)
			if status["state"] == "done" {
				if status["upstream_status"] != float64(http.StatusOK) {
					t.Fatalf("durable job %s failed: %v", id, status)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for durable job %s: %v", id, status)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	if got := maxInFlight.Load(); got != 2 {
		t.Fatalf("expected max 2 concurrent durable jobs, got %d", got)
	}
}

func TestKeyConcurrencyIncreaseAppliesToQueuedTickets(t *testing.T) {
	firstStarted := make(chan struct{})
	var firstOnce sync.Once
	releaseFirst := make(chan struct{})
	var parallelInFlight atomic.Int32
	var parallelMax atomic.Int32
	reachedTwo := make(chan struct{})
	var twoOnce sync.Once
	releaseParallel := make(chan struct{})
	defer func() {
		for _, ch := range []chan struct{}{releaseFirst, releaseParallel} {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if containsSub(string(raw), `"steps":10`) {
			firstOnce.Do(func() { close(firstStarted) })
			<-releaseFirst
		} else {
			cur := parallelInFlight.Add(1)
			for {
				prev := parallelMax.Load()
				if cur <= prev || parallelMax.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur == 2 {
				twoOnce.Do(func() { close(reachedTwo) })
			}
			<-releaseParallel
			parallelInFlight.Add(-1)
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
		QueueSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":            "Plana-DynamicKey",
		"provider":        providerPlana,
		"origin":          planaUpstream.URL,
		"token":           "pk-plana-dynamic-key-123456",
		"enabled_models":  []string{"nai-diffusion-5-full"},
		"max_concurrency": 4,
	}), http.StatusCreated)["id"].(string)

	createdKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "dynamic-key",
		"account_id":        planaID,
		"concurrency_limit": 1,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)
	key := createdKey["key"].(string)
	keyID := createdKey["client"].(map[string]any)["id"].(string)

	firstBody := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 10, "n_samples": 1}}
	laterBody := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1}}

	firstDone := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, firstBody))
		if err != nil {
			firstDone <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		firstDone <- resp.StatusCode
	}()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not start")
	}

	// Queue global barrier (setPolicy) first, then queue 2 waiting key requests behind it.
	policyDone := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPut, server.URL+"/admin/keys/"+keyID, testAdminKey, map[string]any{
			"concurrency_limit": 3,
		}))
		if err != nil {
			policyDone <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		policyDone <- resp.StatusCode
	}()
	waitForQueueLength(t, h, 1)

	laterDone := make(chan int, 2)
	for range 2 {
		go func() {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, laterBody))
			if err != nil {
				laterDone <- -1
				return
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			laterDone <- resp.StatusCode
		}()
	}
	waitForQueueLength(t, h, 3)

	// Unblock first request so setPolicy runs and raises concurrency_limit to 3 for already-queued tickets.
	close(releaseFirst)
	if status := <-firstDone; status != http.StatusOK {
		t.Fatalf("first request status=%d", status)
	}
	select {
	case status := <-policyDone:
		if status != http.StatusOK {
			t.Fatalf("setPolicy status=%d", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("setPolicy timed out")
	}

	select {
	case <-reachedTwo:
	case <-time.After(4 * time.Second):
		t.Fatalf("queued requests did not see raised concurrency_limit: maxParallel=%d", parallelMax.Load())
	}
	close(releaseParallel)
	for range 2 {
		if status := <-laterDone; status != http.StatusOK {
			t.Fatalf("queued request failed: %d", status)
		}
	}
	if got := parallelMax.Load(); got != 2 {
		t.Fatalf("expected 2 parallel executions for queued tickets, got %d", got)
	}
}

func TestCanceledGlobalBarrierWakesQueuedJob(t *testing.T) {
	firstStarted := make(chan struct{})
	var firstOnce sync.Once
	secondStarted := make(chan struct{})
	var secondOnce sync.Once
	releaseAll := make(chan struct{})
	defer func() {
		select {
		case <-releaseAll:
		default:
			close(releaseAll)
		}
	}()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if containsSub(string(raw), `"steps":10`) {
			firstOnce.Do(func() { close(firstStarted) })
		} else {
			secondOnce.Do(func() { close(secondStarted) })
		}
		<-releaseAll
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
		QueueSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":            "Plana-BarrierCancel",
		"provider":        providerPlana,
		"origin":          planaUpstream.URL,
		"token":           "pk-plana-barrier-cancel-1234",
		"enabled_models":  []string{"nai-diffusion-5-full"},
		"max_concurrency": 2,
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "barrier-cancel-key",
		"account_id":        planaID,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	firstBody := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 10, "n_samples": 1}}
	secondBody := map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1}}

	results := make(chan int, 2)
	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, firstBody))
		if err != nil {
			results <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		results <- resp.StatusCode
	}()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first request did not start")
	}

	barrierCtx, cancelBarrier := context.WithCancel(context.Background())
	barrierErr := make(chan error, 1)
	go func() {
		release, err := h.enter(barrierCtx, "", "PUT /admin/test-barrier", -1)
		if err == nil {
			release()
		}
		barrierErr <- err
	}()
	waitForQueueLength(t, h, 1)

	go func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, secondBody))
		if err != nil {
			results <- -1
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		results <- resp.StatusCode
	}()
	waitForQueueLength(t, h, 2)

	// Canceling the waiting barrier must immediately dispatch the queued job into the idle second slot.
	cancelBarrier()
	select {
	case err := <-barrierErr:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled from barrier, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled barrier did not return")
	}

	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("second job remained stuck after waiting barrier was canceled")
	}

	close(releaseAll)
	for range 2 {
		if status := <-results; status != http.StatusOK {
			t.Fatalf("generation failed: %d", status)
		}
	}
}
