package proxy

import (
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPlanaPointsHistoryTracksIncreasesDecreasesAndIdleChanges(t *testing.T) {
	var mu sync.Mutex
	subPoints := 100.0
	subWalletFen := int64(1000)
	headerPoints := "-2"
	headerBalance := "¥9.97"
	headerPrice := "¥0.03"

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		pts := subPoints
		fen := subWalletFen
		hp := headerPoints
		hb := headerBalance
		hprice := headerPrice
		mu.Unlock()

		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active":             true,
				"tier":               3,
				"points":             pts,
				"wallet_balance_fen": fen,
				"trainingStepsLeft":  map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
			})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Plana-Points", hp)
		w.Header().Set("X-Plana-Balance", hb)
		w.Header().Set("X-Plana-Price", hprice)
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	statePath := filepath.Join(t.TempDir(), "keys.json")
	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: statePath,
		QuotaTTL:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.planaRefreshDebounce = 25 * time.Millisecond
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":           "Plana-Track",
		"provider":       providerPlana,
		"origin":         planaUpstream.URL,
		"token":          "pk-plana-history-token-1234",
		"enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "plana-hist-key",
		"account_id":        planaID,
		"allow_opus":        true,
		"opus_limit_images": 20,
	}), http.StatusCreated)["key"].(string)

	// Record initial baseline at 100 points.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)

	waitTotalRecords := func(want int) planaPointsHistoryResponse {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodGet, server.URL+"/admin/plana/points", testAdminKey, nil))
			if err != nil {
				t.Fatal(err)
			}
			var got planaPointsHistoryResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				_ = resp.Body.Close()
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if got.Summary.TotalRecords >= want {
				return got
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d plana points records", want)
		return planaPointsHistoryResponse{}
	}

	genBody := map[string]any{
		"model":      "nai-diffusion-5-full",
		"action":     "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1},
	}

	// Generation 1: upstream points jump 100 -> 112 (+12 increase).
	mu.Lock()
	subPoints = 112
	subWalletFen = 997
	mu.Unlock()
	doGen := func() {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unexpected generation status %d", resp.StatusCode)
		}
	}
	doGen()
	waitTotalRecords(2)

	// Generation 2: upstream points drop 112 -> 108 (-4 decrease).
	mu.Lock()
	subPoints = 108
	subWalletFen = 995
	headerPoints = "108"
	headerBalance = "9.95"
	headerPrice = "0.02"
	mu.Unlock()
	doGen()
	waitTotalRecords(3)

	// Idle change (no generation): wait past 1s floor and trigger manual refresh 108 -> 115 (+7 idle increase).
	time.Sleep(1100 * time.Millisecond)
	mu.Lock()
	subPoints = 115
	mu.Unlock()
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)

	full := waitTotalRecords(4)
	s := full.Summary
	if s.TotalRecords != 4 || s.BaselineCount != 1 || s.IncreaseCount != 2 || s.DecreaseCount != 1 {
		t.Fatalf("unexpected summary counts: %+v", s)
	}
	if s.TotalIncreasePoints != 19 || s.TotalDecreasePoints != 4 || s.NetDeltaPoints != 15 {
		t.Fatalf("unexpected point totals: %+v", s)
	}
	if s.AvgIncreasePoints != 9.5 || s.MinIncreasePoints == nil || *s.MinIncreasePoints != 7 || s.MaxIncreasePoints == nil || *s.MaxIncreasePoints != 12 {
		t.Fatalf("unexpected increase stats: %+v", s)
	}
	if s.IdleIncreaseCount != 1 || s.IdleIncreasePoints != 7 {
		t.Fatalf("unexpected idle increase stats: %+v", s)
	}
	if s.TotalGenerationsObserved != 2 || s.TotalImagesObserved != 2 || s.TotalOpusObserved != 2 {
		t.Fatalf("unexpected generation attribution: %+v", s)
	}

	// Verify direction filter.
	incResp, err := http.DefaultClient.Do(managedRequest(t, http.MethodGet, server.URL+"/admin/plana/points?direction=increase", testAdminKey, nil))
	if err != nil {
		t.Fatal(err)
	}
	var incOnly planaPointsHistoryResponse
	if err := json.NewDecoder(incResp.Body).Decode(&incOnly); err != nil {
		_ = incResp.Body.Close()
		t.Fatal(err)
	}
	_ = incResp.Body.Close()
	if len(incOnly.Items) != 2 || incOnly.Items[0].PointsDelta != 7 || incOnly.Items[1].PointsDelta != 12 {
		t.Fatalf("unexpected increase filter items: %+v", incOnly.Items)
	}

	// Verify DELETE clears records.
	delResp, err := http.DefaultClient.Do(managedRequest(t, http.MethodDelete, server.URL+"/admin/plana/points", testAdminKey, nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("unexpected DELETE status %d", delResp.StatusCode)
	}
	afterClear := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/plana/points", testAdminKey, nil), http.StatusOK)
	if afterClear["summary"].(map[string]any)["total_records"] != float64(0) {
		t.Fatalf("expected 0 records after clear, got %v", afterClear)
	}
}

func TestPlanaPointsHistoryPersistsAcrossRestart(t *testing.T) {
	var mu sync.Mutex
	subPoints := 100.0
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		pts := subPoints
		mu.Unlock()
		jsonReply(w, http.StatusOK, map[string]any{
			"active": true, "tier": 3, "points": pts,
			"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 100, "purchasedTrainingSteps": 0},
		})
	}))
	defer planaUpstream.Close()

	statePath := filepath.Join(t.TempDir(), "keys.json")
	h1, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: statePath, QuotaTTL: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	s1 := httptest.NewServer(h1)
	defer s1.Close()

	doManaged(t, managedRequest(t, http.MethodPost, s1.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana-Persist", "provider": providerPlana, "origin": planaUpstream.URL,
		"token": "pk-plana-persist-token-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)

	doManaged(t, managedRequest(t, http.MethodPost, s1.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)
	time.Sleep(1050 * time.Millisecond)
	mu.Lock()
	subPoints = 110
	mu.Unlock()
	doManaged(t, managedRequest(t, http.MethodPost, s1.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)
	h1.BeginDrain()
	s1.Close()

	h2, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: statePath, QuotaTTL: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.BeginDrain)
	s2 := httptest.NewServer(h2)
	defer s2.Close()

	mu.Lock()
	subPoints = 116
	mu.Unlock()
	doManaged(t, managedRequest(t, http.MethodPost, s2.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)

	got := doManaged(t, managedRequest(t, http.MethodGet, s2.URL+"/admin/plana/points", testAdminKey, nil), http.StatusOK)
	summary := got["summary"].(map[string]any)
	if summary["total_records"] != float64(3) || summary["total_increase_points"] != float64(16) || summary["latest_points"] != float64(116) {
		t.Fatalf("unexpected persisted plana points summary: %v", summary)
	}
}

func TestPlanaRequestLogCapturesHeaders(t *testing.T) {
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3, "points": 684,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 684, "purchasedTrainingSteps": 0},
			})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Plana-Points", "-5")
		w.Header().Set("X-Plana-Balance", "7.51")
		w.Header().Set("X-Plana-Price", "0.03")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	h.planaRefreshDebounce = 5 * time.Second
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana-Logs", "provider": providerPlana, "origin": planaUpstream.URL,
		"token": "pk-plana-logs-token-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "logs-key", "account_id": planaID, "allow_opus": true, "opus_limit_images": 5,
	}), http.StatusCreated)["key"].(string)

	// Prime cached subscription points before generating.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)

	genBody := map[string]any{
		"model":      "nai-diffusion-5-full",
		"action":     "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1},
	}
	resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}
	for _, hName := range []string{"X-Plana-Points", "X-Plana-Balance", "X-Plana-Price"} {
		if resp.Header.Get(hName) != "" {
			t.Fatalf("leaked upstream header %s", hName)
		}
	}

	logs := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/logs?limit=1", testAdminKey, nil), http.StatusOK)
	items := logs["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(items))
	}
	entry := items[0].(map[string]any)
	if entry["plana_points_before"] != float64(684) || entry["plana_header_points"] != float64(-5) || entry["plana_wallet_yuan"] != float64(7.51) || entry["plana_price_yuan"] != float64(0.03) {
		t.Fatalf("missing or wrong plana log fields: %v", entry)
	}
}
