package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testEncodedPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.NRGBA{R: 255, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPlanaAccountCRUDAndRelayUpgrade(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "keys.json")
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	// Create a Plana account; relay_image_operations defaults to true and no official fallback is required.
	planaAccount := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":           "Plana Main",
		"provider":       providerPlana,
		"origin":         "https://plana.example.com",
		"token":          "pk-plana-test-token-123456789",
		"enabled_models": []string{"nai-diffusion-5-full", "nai-diffusion-5-curated"},
	}), http.StatusCreated)
	if planaAccount["provider"] != providerPlana || planaAccount["relay_image_operations"] != true {
		t.Fatalf("unexpected plana account metadata: %v", planaAccount)
	}
	planaID := planaAccount["id"].(string)

	// Create a New API account, then upgrade it to Plana.
	newAPIAccount := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":           "Legacy Relay",
		"provider":       providerNewAPI,
		"origin":         "https://relay.example.com",
		"token":          "pk-relay-test-token-123456789",
		"enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)
	newAPIID := newAPIAccount["id"].(string)

	upgraded := doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+newAPIID, testAdminKey, map[string]any{
		"provider":               providerPlana,
		"relay_image_operations": true,
	}), http.StatusOK)
	if upgraded["provider"] != providerPlana || upgraded["relay_image_operations"] != true {
		t.Fatalf("failed to upgrade new_api account to plana: %v", upgraded)
	}

	// Switching between official and relay must still be rejected.
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+defaultAccountID, testAdminKey, map[string]any{
		"provider": providerPlana,
	}), http.StatusBadRequest)
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+planaID, testAdminKey, map[string]any{
		"provider": providerNovelAI,
	}), http.StatusBadRequest)

	h.BeginDrain()
	restarted, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.BeginDrain)
	persisted, ok := restarted.accounts.find(newAPIID)
	if !ok || persisted.provider() != providerPlana || !persisted.RelayImageOperations {
		t.Fatalf("upgraded plana provider did not persist: ok=%t account=%+v", ok, persisted)
	}
}

func TestPlanaQuotaPointsAndWalletDisplay(t *testing.T) {
	var subCalls atomic.Int32
	planaA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/subscription" {
			http.NotFound(w, r)
			return
		}
		subCalls.Add(1)
		w.Header().Set("X-Plana-Points", "123.5")
		w.Header().Set("X-Plana-Balance", "-3.27")
		w.Header().Set("X-Plana-Price", "0.05")
		jsonReply(w, http.StatusOK, map[string]any{
			"active": true,
			"tier":   3,
			"trainingStepsLeft": map[string]any{
				"fixedTrainingStepsLeft": 100,
				"purchasedTrainingSteps": 23,
			},
		})
	}))
	defer planaA.Close()

	planaB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/subscription" {
			http.NotFound(w, r)
			return
		}
		jsonReply(w, http.StatusOK, map[string]any{
			"active":      true,
			"tier":        3,
			"points":      map[string]any{"balance_tenths": 265},
			"balance_fen": 1500,
		})
	}))
	defer planaB.Close()

	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 50},
				"usage":             map[string]any{"percent": 80, "isNegative": false, "purchasedPercent": 100},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer official.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: official.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	accA := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana Header", "provider": providerPlana, "origin": planaA.URL,
		"token": "pk-plana-header-token-12345678", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)
	accB := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana Body", "provider": providerPlana, "origin": planaB.URL,
		"token": "pk-plana-body-token-1234567890", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	// Option A: negative Plana wallet does NOT block large local key budget allocation.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "client-plana-a", "account_id": accA,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 20000,
	}), http.StatusCreated)
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "client-plana-b", "account_id": accB,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 300,
	}), http.StatusCreated)
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "client-official", "account_id": defaultAccountID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 100,
	}), http.StatusCreated)

	adminQuota := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if subCalls.Load() == 0 {
		t.Fatal("Plana /user/subscription was not queried")
	}
	if adminQuota["known_account_count"] != float64(1) || adminQuota["unknown_balance_account_count"] != float64(0) {
		t.Fatalf("unexpected official/unknown counts: %v", adminQuota)
	}
	if adminQuota["upstream_anlas"] != float64(550) || adminQuota["upstream_opus_purchased_percent"] != float64(100) {
		t.Fatalf("official quota summary contaminated or missing extra usage: %v", adminQuota)
	}
	if adminQuota["plana_account_count"] != float64(2) || adminQuota["plana_known_account_count"] != float64(2) {
		t.Fatalf("unexpected plana account counts: %v", adminQuota)
	}
	if adminQuota["plana_points_total"] != float64(150) || adminQuota["plana_wallet_fen_total"] != float64(1173) {
		t.Fatalf("unexpected plana totals (points=123.5+26.5=150, fen=-327+1500=1173): %v", adminQuota)
	}
	if adminQuota["plana_allocated_anlas"] != float64(20300) || adminQuota["total_allocated_anlas"] != float64(20400) {
		t.Fatalf("unexpected allocation totals: %v", adminQuota)
	}

	singleQuota := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts/"+accA+"/quota/refresh", testAdminKey, nil), http.StatusOK)
	if singleQuota["upstream_balance_known"] != true || singleQuota["plana_points"] != float64(123.5) || singleQuota["plana_wallet_fen"] != float64(-327) || singleQuota["allocated_anlas"] != float64(20000) {
		t.Fatalf("unexpected single plana account quota view: %v", singleQuota)
	}
}

func TestPlanaNativeRoutesAndHeaderCaptureAndStrip(t *testing.T) {
	var failSub atomic.Bool
	var mu sync.Mutex
	var calls []string
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, "plana:"+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/user/subscription" {
			if failSub.Load() {
				http.Error(w, "temporary error", http.StatusBadGateway)
				return
			}
			w.Header().Set("X-Plana-Points", "50.0")
			w.Header().Set("X-Plana-Balance", "10.00")
			jsonReply(w, http.StatusOK, map[string]any{"active": true, "tier": 3})
			return
		}
		w.Header().Set("X-Plana-Points", "48.5")
		w.Header().Set("X-Plana-Balance", "9.95")
		w.Header().Set("X-Plana-Price", "0.05")
		switch r.URL.Path {
		case "/ai/generate-image":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.RGBA{B: 255, A: 255}))
		case "/ai/generate-image-stream":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archiveTestFrame(map[string]any{"image": archiveTestPNG(color.RGBA{G: 255, A: 255})}))
		case "/ai/upscale":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.RGBA{R: 255, A: 255}))
		case "/ai/encode-vibe":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("vibe-vector"))
		default:
			t.Errorf("unexpected route sent to Plana: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer planaUpstream.Close()

	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, "official:"+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 500, "purchasedTrainingSteps": 0},
				"usage":             map[string]any{"percent": 80, "isNegative": false},
			})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.RGBA{R: 128, A: 255}))
	}))
	defer official.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: official.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana", "provider": providerPlana, "origin": planaUpstream.URL,
		"token": "pk-plana-native-token-123456", "enabled_models": []string{"nai-diffusion-5-full", "nai-diffusion-5-curated"},
		"fallback_account_id": defaultAccountID,
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "plana-client", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 1000,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	// Native Plana routes: txt2img, stream img2img, V5 upscale (1 Anlas for 832x1216), encode-vibe (2 Anlas), plus /image/* aliases.
	png832 := base64.StdEncoding.EncodeToString(testEncodedPNG(t, 832, 1216))
	requests := []struct {
		path string
		body map[string]any
	}{
		{"/ai/generate-image", map[string]any{"model": "nai-diffusion-5-full", "action": "generate", "parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1}}},
		{"/image/ai/generate-image-stream", map[string]any{"model": "nai-diffusion-5-full", "action": "img2img", "parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1, "image": "img", "strength": 0.5}}},
		{"/ai/upscale", map[string]any{"model": "nai-diffusion-5-curated", "image": png832, "declared_blur_sigma": 0}},
		{"/image/ai/encode-vibe", map[string]any{"model": "nai-diffusion-5-full", "image": png832, "information_extracted": 1}},
	}
	for _, tc := range requests {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+tc.path, key, tc.body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d", tc.path, resp.StatusCode)
		}
		for _, hName := range []string{"X-Plana-Points", "X-Plana-Balance", "X-Plana-Price"} {
			if resp.Header.Get(hName) != "" {
				t.Fatalf("%s leaked upstream header %s=%q", tc.path, hName, resp.Header.Get(hName))
			}
		}
	}

	// Admin quota reflects updated response headers from Plana.
	qView := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/accounts/"+planaID+"/quota", testAdminKey, nil), http.StatusOK)
	if qView["plana_points"] != float64(48.5) || qView["plana_wallet_fen"] != float64(995) || qView["plana_last_price_yuan"] != float64(0.05) {
		t.Fatalf("admin quota did not update from Plana response headers: %v", qView)
	}

	// Augment-image and upscaled_enhance still route to the official fallback account.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/ai/augment-image", key, map[string]any{
		"image": "data", "req_type": "colorize", "width": 512, "height": 512,
	}), http.StatusOK)
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 512, "height": 512, "steps": 12, "n_samples": 1, "upscaled_enhance": true, "image": "img", "strength": 0.5},
	}), http.StatusOK)

	mu.Lock()
	snapshotCalls := append([]string(nil), calls...)
	mu.Unlock()
	if !strings.Contains(strings.Join(snapshotCalls, ","), "official:/ai/augment-image") {
		t.Fatalf("augment-image did not route to official fallback: %v", snapshotCalls)
	}

	// Transient /user/subscription failure on Plana must NOT block generation.
	failSub.Store(true)
	delete(h.quotas, planaID)
	delete(h.lastQuotaAttempt, planaID)
	resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, requests[0].body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("transient Plana subscription failure blocked generation: %d", resp.StatusCode)
	}
}

func TestDownstreamAllocationVisibility(t *testing.T) {
	plana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			w.Header().Set("X-Plana-Points", "88.0")
			w.Header().Set("X-Plana-Balance", "12.34")
			jsonReply(w, http.StatusOK, map[string]any{"active": true, "tier": 3})
			return
		}
		http.NotFound(w, r)
	}))
	defer plana.Close()

	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana Node", "provider": providerPlana, "origin": plana.URL,
		"token": "pk-plana-downstream-test-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	clientKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "downstream-user", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 25000,
		"allow_purchased_anlas": true, "purchased_anlas_limit": 500,
	}), http.StatusCreated)["key"].(string)

	for _, path := range []string{"/quota", "/user/subscription"} {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodGet, server.URL+path, clientKey, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, resp.StatusCode, body)
		}
		if resp.Header.Get("X-Proxy-Allocated-Anlas") != "25500" || resp.Header.Get("X-Proxy-Remaining-Anlas") != "25500" {
			t.Fatalf("%s missing allocation headers: allocated=%q remaining=%q", path, resp.Header.Get("X-Proxy-Allocated-Anlas"), resp.Header.Get("X-Proxy-Remaining-Anlas"))
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "12.34") || strings.Contains(string(body), "wallet") {
			t.Fatalf("%s leaked upstream wallet info to client: %s", path, body)
		}
		if path == "/quota" {
			if payload["allocated_anlas"] != float64(25500) || payload["account_provider"] != providerPlana || payload["account_name"] != "Plana Node" {
				t.Fatalf("/quota missing allocation/provider info: %v", payload)
			}
		} else {
			steps := payload["trainingStepsLeft"].(map[string]any)
			if steps["fixedTrainingStepsLeft"] != float64(25000) || steps["purchasedTrainingSteps"] != float64(500) {
				t.Fatalf("/user/subscription truncated finite budget >10000: %v", steps)
			}
			alloc := payload["proxy_allocation"].(map[string]any)
			if payload["balance_source"] != "local_budget_upstream_plana" || payload["allocated_anlas"] != float64(25500) || alloc["account_provider"] != providerPlana || alloc["remaining_anlas"] != float64(25500) {
				t.Fatalf("/user/subscription missing proxy_allocation details: %v", payload)
			}
		}
	}
}

func TestNAIv125ProtocolUpgrades(t *testing.T) {
	// 1. V5 Director references up to 16; V4.5 stays at 10.
	mkRefs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "ref"
		}
		return out
	}
	v5Body, _ := json.Marshal(map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1, "director_reference_images": mkRefs(16)},
	})
	cost16, err := estimateJob("/ai/generate-image", v5Body, "application/json")
	if err != nil || cost16.FormulaAnlas != 110 { // 30 base + 16*5 = 110
		t.Fatalf("expected V5 16 Director refs cost=110, got cost=%+v err=%v", cost16, err)
	}
	v5Body17, _ := json.Marshal(map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1, "director_reference_images": mkRefs(17)},
	})
	if _, err := estimateJob("/ai/generate-image", v5Body17, "application/json"); err == nil {
		t.Fatal("accepted 17 Director refs on V5")
	}
	v45Body11, _ := json.Marshal(map[string]any{
		"model": "nai-diffusion-4-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1, "director_reference_images": mkRefs(11)},
	})
	if _, err := estimateJob("/ai/generate-image", v45Body11, "application/json"); err == nil {
		t.Fatal("accepted 11 Director refs on V4.5")
	}

	// 2. V5 Upscale tiered pricing (1-4 Anlas) + pixel limit + multipart.
	for _, tc := range []struct {
		w, h    int
		formula int64
		hold    int64
		wantErr bool
	}{
		{832, 1216, 1, 7, false},
		{1280, 1280, 2, 8, false},
		{1536, 1536, 3, 9, false},
		{1536, 2048, 4, 10, false},
		{2048, 2048, 0, 0, true},
	} {
		pngBytes := testEncodedPNG(t, tc.w, tc.h)
		reqJSON, _ := json.Marshal(map[string]any{
			"image":               base64.StdEncoding.EncodeToString(pngBytes),
			"model":               "nai-diffusion-5-curated",
			"declared_blur_sigma": 0,
		})
		cost, err := estimateJob("/ai/upscale", reqJSON, "application/json")
		if (err != nil) != tc.wantErr {
			t.Fatalf("upscale %dx%d err=%v wantErr=%t", tc.w, tc.h, err, tc.wantErr)
		}
		if !tc.wantErr && (cost.FormulaAnlas != tc.formula || cost.Full != tc.hold) {
			t.Fatalf("upscale %dx%d cost=%+v want formula=%d hold=%d", tc.w, tc.h, cost, tc.formula, tc.hold)
		}
		if !tc.wantErr {
			partReq, _ := json.Marshal(map[string]any{"image": "src", "model": "nai-diffusion-5-curated"})
			mpBody, mpCT := managedMultipartBody(t,
				multipartPart{name: "src", contentType: "image/png", data: pngBytes},
				multipartPart{name: "request", contentType: "application/json", data: partReq},
			)
			mpCost, mpErr := estimateJob("/image/ai/upscale", mpBody, mpCT)
			if mpErr != nil || mpCost.FormulaAnlas != tc.formula || mpCost.Full != tc.hold {
				t.Fatalf("multipart upscale %dx%d cost=%+v err=%v", tc.w, tc.h, mpCost, mpErr)
			}
		}
	}

	// 3. Inpaint strength fallback via inpaintImg2ImgStrength / img2img.strength.
	inpaintFallbackBody, _ := json.Marshal(map[string]any{
		"model": "nai-diffusion-5-full-inpainting", "action": "infill",
		"parameters": map[string]any{
			"width": 1024, "height": 1536, "steps": 28, "n_samples": 1,
			"image": "src", "mask": "mask", "inpaintImg2ImgStrength": 0.5,
		},
	})
	inpaintCost, err := estimateJob("/ai/generate-image", inpaintFallbackBody, "application/json")
	if err != nil || inpaintCost.FormulaAnlas != 23 { // ceil(45 * 0.5) = 23
		t.Fatalf("inpaintImg2ImgStrength fallback cost=%+v err=%v", inpaintCost, err)
	}

	// 4. V5 Opus Extra Usage (purchasedPercent) & pk- log redaction.
	var opusPercent, purchasedPercent float64
	var opusNeg bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active": true, "tier": 3,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 100, "purchasedTrainingSteps": 0},
				"usage": map[string]any{
					"percent":          opusPercent,
					"isNegative":       opusNeg,
					"purchasedPercent": purchasedPercent,
				},
			})
			return
		}
		if r.Header.Get("X-Correlation-Id") == "leak-pk" {
			http.Error(w, "invalid pk-secretkey1234567890", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer upstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: upstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	opusOnlyKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "opus-extra", "account_id": defaultAccountID,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	// Base 0% (negative) + purchasedPercent 100% -> allowed as Opus free.
	opusPercent, opusNeg, purchasedPercent = 0, true, 100
	delete(h.quotas, defaultAccountID)
	delete(h.lastQuotaAttempt, defaultAccountID)
	genBody := map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1},
	}
	resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", opusOnlyKey, genBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("extra usage (purchasedPercent=100) should allow V5 Opus generation, got %d", resp.StatusCode)
	}

	// Base 2% + purchasedPercent 3% (non-negative) -> still blocked as low allowance.
	delete(h.quotas, defaultAccountID)
	delete(h.lastQuotaAttempt, defaultAccountID)
	opusPercent, opusNeg, purchasedPercent = 2, false, 3
	resp2, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", opusOnlyKey, genBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("low base + low purchasedPercent should fail with 402, got %d", resp2.StatusCode)
	}

	// Log redacts pk- keys and records infill action.
	opusPercent, opusNeg, purchasedPercent = 80, false, 0
	delete(h.quotas, defaultAccountID)
	delete(h.lastQuotaAttempt, defaultAccountID)
	leakReq := managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", opusOnlyKey, map[string]any{
		"model": "nai-diffusion-5-full-inpainting", "action": "infill",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1, "image": "a", "mask": "b"},
	})
	leakReq.Header.Set("X-Correlation-Id", "leak-pk")
	leakResp, err := http.DefaultClient.Do(leakReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = leakResp.Body.Close()
	if release, waitErr := h.enter(context.Background(), "", "wait log", -1); waitErr == nil {
		release()
	}
	logsView := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/logs?limit=5", testAdminKey, nil), http.StatusOK)
	items := logsView["items"].([]any)
	latestLog := items[0].(map[string]any)
	if latestLog["action"] != "infill" || strings.Contains(latestLog["error"].(string), "pk-secretkey1234567890") || !strings.Contains(latestLog["error"].(string), "[redacted]") {
		t.Fatalf("unexpected log sanitization or action: %v", latestLog)
	}
}

func TestPlanaRefreshPreservesCapturedWalletAndParsesDecoratedHeaders(t *testing.T) {
	hdr := make(http.Header)
	hdr.Set("X-Plana-Balance", "-¥3.27")
	hdr.Set("X-Plana-Price", "0.05元")
	hdr.Set("X-Plana-Points", "791.0")
	bal := parsePlanaHeaders(hdr)
	if bal == nil || !bal.Known || bal.WalletFen == nil || *bal.WalletFen != -327 || bal.LastPriceYuan == nil || *bal.LastPriceYuan != 0.05 || bal.Points == nil || *bal.Points != 791 {
		t.Fatalf("unexpected parsed decorated headers: %+v", bal)
	}
	hdr2 := make(http.Header)
	hdr2.Set("X-Plana-Balance", "¥12.34")
	bal2 := parsePlanaHeaders(hdr2)
	if bal2 == nil || bal2.WalletFen == nil || *bal2.WalletFen != 1234 || bal2.WalletYuan == nil || *bal2.WalletYuan != 12.34 {
		t.Fatalf("unexpected parsed ¥12.34 header: %+v", bal2)
	}

	var fixedPoints atomic.Int64
	fixedPoints.Store(791)
	var emitWalletHeader atomic.Bool
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/subscription":
			jsonReply(w, http.StatusOK, map[string]any{
				"tier":   3,
				"active": true,
				"trainingStepsLeft": map[string]any{
					"fixedTrainingStepsLeft": fixedPoints.Load(),
					"purchasedTrainingSteps": 0,
				},
				"isGracePeriod": false,
			})
		case "/ai/generate-image":
			if emitWalletHeader.Load() {
				w.Header().Set("X-Plana-Points", "789")
				w.Header().Set("X-Plana-Balance", "-¥3.27")
				w.Header().Set("X-Plana-Price", "0.05元")
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.White))
		default:
			http.NotFound(w, r)
		}
	}))
	defer planaUpstream.Close()

	officialUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "official disabled", http.StatusServiceUnavailable)
	}))
	defer officialUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: officialUpstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	// Disable official default account so only Plana account is active.
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+defaultAccountID, testAdminKey, map[string]any{
		"enabled": false,
	}), http.StatusOK)

	createdAcct := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":                   "plana-live-like",
		"provider":               "plana",
		"origin":                 planaUpstream.URL,
		"token":                  "pk-test-plana-live-like-token-1234",
		"enabled":                true,
		"enabled_models":         []string{"nai-diffusion-5-full"},
		"relay_image_operations": true,
	}), http.StatusCreated)
	planaID := createdAcct["id"].(string)

	// Before any X-Plana-Balance header: points known, wallet unknown.
	adminQuota1 := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/quota/refresh", testAdminKey, nil), http.StatusOK)
	if adminQuota1["plana_known_account_count"].(float64) != 1 || adminQuota1["plana_wallet_known_account_count"].(float64) != 0 {
		t.Fatalf("expected plana_known=1 and plana_wallet_known=0 before header capture, got %v", adminQuota1)
	}
	if adminQuota1["plana_points_total"].(float64) != 791 {
		t.Fatalf("expected plana_points_total=791, got %v", adminQuota1["plana_points_total"])
	}

	clientKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "k", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 500,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	emitWalletHeader.Store(true)
	genResp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", clientKey, map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = genResp.Body.Close()
	if genResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 generation, got %d", genResp.StatusCode)
	}

	// Simulate subsequent /user/subscription refresh returning only fixed points 787 (no wallet fields).
	fixedPoints.Store(787)
	quota, err := h.fetchPlanaQuota(context.Background(), planaUpstream.URL, "pk-test-plana-live-like-token-1234")
	if err != nil {
		t.Fatalf("fetchPlanaQuota failed: %v", err)
	}
	snap := h.publishPlanaQuota(planaID, quota, h.quotas[planaID].Refreshed)
	if snap.Official.Plana == nil || snap.Official.Plana.Points == nil || *snap.Official.Plana.Points != 787 {
		t.Fatalf("expected updated points=787, got %+v", snap.Official.Plana)
	}
	if snap.Official.Plana.WalletFen == nil || *snap.Official.Plana.WalletFen != -327 ||
		snap.Official.Plana.WalletYuan == nil || *snap.Official.Plana.WalletYuan != -3.27 ||
		snap.Official.Plana.LastPriceYuan == nil || *snap.Official.Plana.LastPriceYuan != 0.05 {
		t.Fatalf("expected captured wallet/price preserved across subscription refresh, got %+v", snap.Official.Plana)
	}

	adminQuota2 := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if adminQuota2["plana_known_account_count"].(float64) != 1 || adminQuota2["plana_wallet_known_account_count"].(float64) != 1 || adminQuota2["plana_wallet_fen_total"].(float64) != -327 {
		t.Fatalf("expected wallet known in admin quota after header capture, got %v", adminQuota2)
	}
}

func TestPlanaOpusAndOfficialPointsSplit(t *testing.T) {
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/subscription":
			jsonReply(w, http.StatusOK, map[string]any{
				"tier":   3,
				"active": true,
				"trainingStepsLeft": map[string]any{
					"fixedTrainingStepsLeft": 500,
					"purchasedTrainingSteps": 0,
				},
			})
		case "/ai/generate-image", "/ai/upscale", "/ai/encode-vibe":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.White))
		default:
			http.NotFound(w, r)
		}
	}))
	defer planaUpstream.Close()

	newAPIUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ai/generate-image" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.White))
			return
		}
		http.NotFound(w, r)
	}))
	defer newAPIUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Plana Split", "provider": providerPlana, "origin": planaUpstream.URL,
		"token": "pk-plana-split-test-token-1234", "enabled_models": []string{"nai-diffusion-5-full", "nai-diffusion-5-curated"},
		"relay_image_operations": true,
	}), http.StatusCreated)["id"].(string)

	newAPIID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "NewAPI Unchanged", "provider": providerNewAPI, "origin": newAPIUpstream.URL,
		"token": "sk-newapi-split-test-token-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	// 1. Percent-mode Opus must be rejected on Plana accounts.
	doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "bad-percent", "account_id": planaID,
		"allow_opus": true, "opus_limit_mode": "percent", "opus_limit_percent": 10,
	}), http.StatusBadRequest)

	// 2. Plana key without allow_opus must reject free-size generation even with plenty of Anlas.
	noOpusResp := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "no-opus", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 200,
	}), http.StatusCreated)
	noOpusKey := noOpusResp["key"].(string)
	noOpusID := noOpusResp["client"].(map[string]any)["id"].(string)

	freeGenBody := map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1},
	}
	rNoOpus, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", noOpusKey, freeGenBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = rNoOpus.Body.Close()
	if rNoOpus.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 when allow_opus is off for free-size Plana job, got %d", rNoOpus.StatusCode)
	}

	// Updating that key to percent mode must also fail with 409.
	doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/keys/"+noOpusID, testAdminKey, map[string]any{
		"allow_opus": true, "opus_limit_mode": "percent", "opus_limit_percent": 20,
	}), http.StatusConflict)

	// 3. Plana key with allow_opus=true (2 images) and allow_fixed_anlas=false:
	// two free-size generations succeed at 0 Anlas, the third fails with 402.
	opusOnlyResp := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "opus-only", "account_id": planaID,
		"allow_opus": true, "opus_limit_images": 2,
	}), http.StatusCreated)
	opusOnlyKey := opusOnlyResp["key"].(string)

	// Check synthesized usage & Opus headers before generation.
	subResp := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", opusOnlyKey, nil), http.StatusOK)
	if subResp["usage"] == nil {
		t.Fatalf("expected non-null synthesized usage for Plana Opus key, got %v", subResp)
	}
	for i := 0; i < 2; i++ {
		resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", opusOnlyKey, freeGenBody))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("free generation %d returned %d", i+1, resp.StatusCode)
		}
	}
	r3, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", opusOnlyKey, freeGenBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 after Opus limit exhausted, got %d", r3.StatusCode)
	}
	subExhausted := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", opusOnlyKey, nil), http.StatusOK)
	if subExhausted["usage"] != nil {
		t.Fatalf("expected nil usage after Opus limit exhausted, got %v", subExhausted["usage"])
	}
	qAfterExhausted := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/quota", opusOnlyKey, nil), http.StatusOK)
	if qAfterExhausted["opus_used_images"] != float64(2) || qAfterExhausted["spent_anlas"] != float64(0) {
		t.Fatalf("expected opus_used_images=2 and spent_anlas=0, got %v", qAfterExhausted)
	}

	// 4. Split key: allow_opus=true (5 images) + allow_fixed_anlas=true (limit 100).
	splitResp := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "split-user", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 100,
		"allow_opus": true, "opus_limit_images": 5,
	}), http.StatusCreated)
	splitKey := splitResp["key"].(string)

	// Also verify unlimited Opus key stats on Plana.
	_ = doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "unlimited-opus", "account_id": planaID,
		"allow_opus": true, "opus_limit_images": -1,
	}), http.StatusCreated)

	adminQuota := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if adminQuota["plana_allocated_opus_images"] != float64(5) || adminQuota["plana_unlimited_opus_keys"] != float64(1) {
		t.Fatalf("unexpected admin plana Opus totals: %v", adminQuota)
	}
	acctQuota := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/accounts/"+planaID+"/quota", testAdminKey, nil), http.StatusOK)
	if acctQuota["allocated_opus_images"] != float64(5) || acctQuota["unlimited_opus_keys"] != float64(1) {
		t.Fatalf("unexpected account plana Opus stats: %v", acctQuota)
	}

	// Verify X-Proxy-Opus-* headers on /quota and /user/subscription.
	for _, ep := range []string{"/quota", "/user/subscription"} {
		hResp, err := http.DefaultClient.Do(managedRequest(t, http.MethodGet, server.URL+ep, splitKey, nil))
		if err != nil {
			t.Fatal(err)
		}
		_ = hResp.Body.Close()
		if hResp.Header.Get("X-Proxy-Opus-Allocated-Images") != "5" || hResp.Header.Get("X-Proxy-Opus-Remaining-Images") != "5" {
			t.Fatalf("%s missing Opus headers: alloc=%q rem=%q", ep, hResp.Header.Get("X-Proxy-Opus-Allocated-Images"), hResp.Header.Get("X-Proxy-Opus-Remaining-Images"))
		}
	}

	// 4a. Free size 832x1216 + 1 Director ref (5 Anlas) + 6 Vibes ((6-4)*2 = 4 Anlas) => 1 Opus + 9 Anlas (NOT 39!).
	mkSlice := func(n int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = "item"
		}
		return s
	}
	rExtras, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", splitKey, map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{
			"width": 832, "height": 1216, "steps": 28, "n_samples": 1,
			"director_reference_images": mkSlice(1),
			"reference_image_multiple":  mkSlice(6),
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = rExtras.Body.Close()
	if rExtras.StatusCode != http.StatusOK {
		t.Fatalf("free size with paid extras failed: %d", rExtras.StatusCode)
	}

	// 4b. Paid large size 1024x1536 (formula = 45 Anlas, 0 Opus).
	rLarge, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", splitKey, map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 1024, "height": 1536, "steps": 28, "n_samples": 1},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = rLarge.Body.Close()
	if rLarge.StatusCode != http.StatusOK {
		t.Fatalf("large size failed: %d", rLarge.StatusCode)
	}

	// 4c. V5 upscale (832x1216 => 1 Anlas) + encode-vibe (2 Anlas), 0 Opus.
	png832 := base64.StdEncoding.EncodeToString(testEncodedPNG(t, 832, 1216))
	rUpscale, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/upscale", splitKey, map[string]any{
		"model": "nai-diffusion-5-curated", "image": png832,
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = rUpscale.Body.Close()
	if rUpscale.StatusCode != http.StatusOK {
		t.Fatalf("upscale failed: %d", rUpscale.StatusCode)
	}
	rVibe, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/encode-vibe", splitKey, map[string]any{
		"model": "nai-diffusion-5-full", "image": png832, "information_extracted": 1,
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = rVibe.Body.Close()
	if rVibe.StatusCode != http.StatusOK {
		t.Fatalf("encode-vibe failed: %d", rVibe.StatusCode)
	}

	splitQuota := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/quota", splitKey, nil), http.StatusOK)
	if splitQuota["opus_used_images"] != float64(1) || splitQuota["spent_anlas"] != float64(57) {
		t.Fatalf("expected opus_used_images=1 and spent_anlas=57 (9+45+1+2), got %v", splitQuota)
	}

	// 5. New API relay key must retain pure formula-Anlas billing without allow_opus.
	newAPIKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "newapi-user", "account_id": newAPIID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 200,
	}), http.StatusCreated)["key"].(string)
	rNewAPI, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", newAPIKey, freeGenBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = rNewAPI.Body.Close()
	if rNewAPI.StatusCode != http.StatusOK {
		t.Fatalf("new_api free size without allow_opus failed: %d", rNewAPI.StatusCode)
	}
	newAPIQuota := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/quota", newAPIKey, nil), http.StatusOK)
	if newAPIQuota["opus_used_images"] != float64(0) || newAPIQuota["spent_anlas"] != float64(30) {
		t.Fatalf("expected new_api key to bill 30 formula Anlas and 0 Opus, got %v", newAPIQuota)
	}
}

func TestPlanaNegativePointsHeaderIgnoredAndAutoRefreshes(t *testing.T) {
	var subPoints atomic.Int64
	subPoints.Store(704)
	var headerPoints atomic.Value
	headerPoints.Store("-1.5")
	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/subscription":
			jsonReply(w, http.StatusOK, map[string]any{
				"tier":   3,
				"active": true,
				"trainingStepsLeft": map[string]any{
					"fixedTrainingStepsLeft": subPoints.Load(),
					"purchasedTrainingSteps": 0,
				},
				"isGracePeriod": false,
			})
		case "/ai/generate-image":
			w.Header().Set("X-Plana-Points", headerPoints.Load().(string))
			w.Header().Set("X-Plana-Balance", "14.77")
			w.Header().Set("X-Plana-Price", "0.03")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(archiveTestPNG(color.White))
		default:
			http.NotFound(w, r)
		}
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:  testAdminKey,
		StatePath: filepath.Join(t.TempDir(), "keys.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name": "plana-stale", "provider": providerPlana, "origin": planaUpstream.URL,
		"token": "pk-test-plana-stale-refresh-1234", "enabled_models": []string{"nai-diffusion-5-full"},
	}), http.StatusCreated)["id"].(string)

	key := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name": "k", "account_id": planaID,
		"allow_fixed_anlas": true, "fixed_anlas_limit": 500,
		"allow_opus": true, "opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)

	// Seed authoritative points (704) from /user/subscription.
	q1 := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if q1["plana_points_total"] != float64(704) {
		t.Fatalf("expected initial plana_points_total=704, got %v", q1)
	}

	genBody := map[string]any{
		"model": "nai-diffusion-5-full", "action": "generate",
		"parameters": map[string]any{"width": 832, "height": 1216, "steps": 28, "n_samples": 1},
	}
	resp, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 generation, got %d", resp.StatusCode)
	}

	// Negative X-Plana-Points header must be ignored; wallet/price update and PlanaStale becomes true.
	snap := h.quotas[planaID]
	if snap == nil || !snap.PlanaStale {
		t.Fatalf("expected PlanaStale=true after generation, got %+v", snap)
	}
	if snap.Official.Plana == nil || snap.Official.Plana.Points == nil || *snap.Official.Plana.Points != 704 || !snap.Official.Plana.PointsFromSubscription {
		t.Fatalf("expected subscription points=704 preserved, got %+v", snap.Official.Plana)
	}
	q2 := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if errs, _ := q2["account_errors"].([]any); len(errs) != 0 {
		t.Fatalf("expected no account_errors during stale backoff, got %v", q2["account_errors"])
	}
	if q2["plana_points_total"] != float64(704) || q2["plana_wallet_fen_total"] != float64(1477) {
		t.Fatalf("expected points=704 and wallet=1477 after negative header, got %v", q2)
	}

	// Non-negative X-Plana-Points header (0) must also not overwrite subscription-sourced points.
	headerPoints.Store("0")
	resp2, err := http.DefaultClient.Do(managedRequest(t, http.MethodPost, server.URL+"/ai/generate-image", key, genBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 second generation, got %d", resp2.StatusCode)
	}
	if h.quotas[planaID].Official.Plana.Points == nil || *h.quotas[planaID].Official.Plana.Points != 704 {
		t.Fatalf("expected subscription points=704 preserved after zero header, got %+v", h.quotas[planaID].Official.Plana)
	}

	// Advance Refreshed and lastQuotaAttempt past the 10s stale floor (still well under 5m quotaTTL).
	subPoints.Store(702)
	h.quotas[planaID].Refreshed = time.Now().Add(-15 * time.Second)
	h.lastQuotaAttempt[planaID] = time.Now().Add(-15 * time.Second)

	q3 := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/admin/quota", testAdminKey, nil), http.StatusOK)
	if q3["plana_points_total"] != float64(702) || q3["plana_wallet_fen_total"] != float64(1477) {
		t.Fatalf("expected auto-refresh to update points=702 and preserve wallet=1477, got %v", q3)
	}
	if accs, ok := q3["account_quotas"].([]any); !ok || len(accs) != 1 {
		t.Fatalf("unexpected account_quotas: %v", q3["account_quotas"])
	} else if accMap := accs[0].(map[string]any); accMap["plana_last_price_yuan"] != float64(0.03) {
		t.Fatalf("expected plana_last_price_yuan=0.03 preserved, got %v", accMap["plana_last_price_yuan"])
	}
	if h.quotas[planaID].PlanaStale {
		t.Fatal("expected PlanaStale=false after automatic /user/subscription refresh")
	}
}

func TestPlanaSubscriptionReportsOpusTierDespiteExpiredFallback(t *testing.T) {
	officialUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active":            false,
				"isGracePeriod":     false,
				"tier":              0,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 0, "purchasedTrainingSteps": 5000},
				"usage":             map[string]any{"percent": 0, "isNegative": true, "purchasedPercent": 0},
			})
			return
		}
		http.Error(w, "unexpected official call", http.StatusInternalServerError)
	}))
	defer officialUpstream.Close()

	planaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/subscription" {
			jsonReply(w, http.StatusOK, map[string]any{
				"active":            false,
				"tier":              0,
				"points":            684,
				"trainingStepsLeft": map[string]any{"fixedTrainingStepsLeft": 684, "purchasedTrainingSteps": 0},
				"usage":             map[string]any{"percent": 0, "isNegative": true, "purchasedPercent": 0},
			})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(archiveTestPNG(color.White))
	}))
	defer planaUpstream.Close()

	h, err := NewManaged(ManagedConfig{
		AdminKey:      testAdminKey,
		NovelAIToken:  testNAIToken,
		StatePath:     filepath.Join(t.TempDir(), "keys.json"),
		ImageUpstream: officialUpstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.BeginDrain)
	server := httptest.NewServer(h)
	defer server.Close()

	planaID := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/accounts", testAdminKey, map[string]any{
		"name":                "Plana-With-Expired-Fallback",
		"provider":            providerPlana,
		"origin":              planaUpstream.URL,
		"token":               "pk-plana-sub-opus-token-1234",
		"enabled_models":      []string{"nai-diffusion-5-full"},
		"fallback_account_id": defaultAccountID,
	}), http.StatusCreated)["id"].(string)

	// 1. Small Plana Opus quota (10 images < 87): must still report active=true, tier=3, and percent >= 5.
	smallKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "plana-small-opus",
		"account_id":        planaID,
		"allow_fixed_anlas": true,
		"fixed_anlas_limit": 500,
		"allow_opus":        true,
		"opus_limit_images": 10,
	}), http.StatusCreated)["key"].(string)
	subSmall := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", smallKey, nil), http.StatusOK)
	if subSmall["active"] != true || subSmall["tier"] != float64(3) || subSmall["isGracePeriod"] != false {
		t.Fatalf("expected active Opus tier=3 for Plana key, got %v", subSmall)
	}
	usageSmall, ok := subSmall["usage"].(map[string]any)
	if !ok || usageSmall["isNegative"] != false || usageSmall["percent"].(float64) < 5 {
		t.Fatalf("expected usage percent >= 5 and isNegative=false for Plana small Opus key, got %v", subSmall["usage"])
	}

	// 2. Larger Plana Opus quota (300 images): scales proportionally above 5%.
	largeKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "plana-large-opus",
		"account_id":        planaID,
		"allow_fixed_anlas": true,
		"fixed_anlas_limit": 500,
		"allow_opus":        true,
		"opus_limit_images": 300,
	}), http.StatusCreated)["key"].(string)
	subLarge := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", largeKey, nil), http.StatusOK)
	usageLarge, ok := subLarge["usage"].(map[string]any)
	if !ok || subLarge["tier"] != float64(3) || usageLarge["isNegative"] != false || usageLarge["percent"].(float64) < 17 || usageLarge["percent"].(float64) > 18 {
		t.Fatalf("expected scaled ~17.34%% usage and tier=3 for 300 Plana Opus images, got %v", subLarge)
	}

	// 3. Disabled or exhausted Opus on Plana: must report tier=0 and usage=null.
	noOpusKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "plana-no-opus",
		"account_id":        planaID,
		"allow_fixed_anlas": true,
		"fixed_anlas_limit": 500,
		"allow_opus":        false,
	}), http.StatusCreated)["key"].(string)
	subNoOpus := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", noOpusKey, nil), http.StatusOK)
	if subNoOpus["tier"] != float64(0) || subNoOpus["usage"] != nil {
		t.Fatalf("expected tier=0 and nil usage when Plana key Opus is disabled, got %v", subNoOpus)
	}

	// 4. Pool key containing Plana + expired official account must still report active=true, tier=3, percent >= 5.
	poolKey := doManaged(t, managedRequest(t, http.MethodPost, server.URL+"/admin/keys", testAdminKey, map[string]any{
		"name":              "plana-pool-opus",
		"account_id":        poolAccountID,
		"allow_fixed_anlas": true,
		"fixed_anlas_limit": 500,
		"allow_opus":        true,
		"opus_limit_images": 50,
	}), http.StatusCreated)["key"].(string)
	subPool := doManaged(t, managedRequest(t, http.MethodGet, server.URL+"/user/subscription", poolKey, nil), http.StatusOK)
	usagePool, ok := subPool["usage"].(map[string]any)
	if subPool["active"] != true || subPool["tier"] != float64(3) || !ok || usagePool["isNegative"] != false || usagePool["percent"].(float64) < 5 {
		t.Fatalf("expected active Opus tier=3 and percent >= 5 for pool key with Plana, got %v", subPool)
	}
}
