package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func relayImageTestBody(inpaint bool) map[string]any {
	body := fallbackTestGeneration("img2img", 14)
	body["model"] = relayMediumModel
	p := body["parameters"].(map[string]any)
	p["image"], p["strength"] = "test-image", 0.5
	if inpaint {
		body["model"], body["action"] = relayFullModel+"-inpainting", "infill"
		p["mask"], p["strength"] = "test-mask", 1.0
	}
	return body
}

func TestRelayImageConfigurationPersistence(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	legacy, _ := f.h.accounts.find(f.relayID)
	if legacy.RelayImageOperations || f.h.viewAccount(legacy, nil).RelayImageOperations {
		t.Fatal("existing accounts must retain official image routing")
	}
	doManaged(t, managedRequest(t, "POST", f.url+"/admin/accounts", testAdminKey, map[string]any{
		"name": "official", "token": "another-official-token-123456789", "relay_image_operations": true,
	}), http.StatusBadRequest)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/default", testAdminKey, map[string]any{"relay_image_operations": true}), http.StatusBadRequest)
	created := doManaged(t, managedRequest(t, "POST", f.url+"/admin/accounts", testAdminKey, map[string]any{
		"name": "native relay", "provider": providerNewAPI, "origin": legacy.Origin, "token": "native-relay-token-123456789",
		"enabled_models": []string{relayFullModel}, "relay_image_operations": true,
	}), http.StatusCreated)
	if created["relay_image_operations"] != true || created["fallback_account_id"] != nil {
		t.Fatalf("native image routing should not require a fallback: %v", created)
	}
	id := created["id"].(string)
	renamed := doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+id, testAdminKey, map[string]any{"name": "renamed"}), http.StatusOK)
	if renamed["relay_image_operations"] != true {
		t.Fatal("partial update cleared native routing")
	}
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"relay_image_operations": true}), http.StatusOK)
	disabled := doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"relay_image_operations": false}), http.StatusOK)
	if disabled["relay_image_operations"] != false {
		t.Fatal("native routing could not be disabled")
	}
	f.h.BeginDrain()
	restarted, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: f.state})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.BeginDrain)
	account, ok := restarted.accounts.find(id)
	legacy, _ = restarted.accounts.find(f.relayID)
	if !ok || !account.RelayImageOperations || legacy.RelayImageOperations {
		t.Fatal("restart lost explicit image routing choices")
	}
}

func TestRelayNativeImageRoutesAndAccounting(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{
		"relay_image_operations": true, "fallback_account_id": "",
	}), http.StatusOK)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/default", testAdminKey, map[string]any{"enabled": false}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 500})
	var spent, generations int64
	for _, inpaint := range []bool{false, true} {
		for _, route := range []string{"/ai/generate-image", "/ai/generate-image-stream", "/image/ai/generate-image", "/image/ai/generate-image-stream"} {
			for _, multipart := range []bool{false, true} {
				body, _ := json.Marshal(relayImageTestBody(inpaint))
				contentType := "application/json"
				if multipart {
					body, contentType = managedMultipartBody(t, multipartPart{name: "request", contentType: contentType, data: body}, multipartPart{name: "test-image", contentType: "image/png", data: []byte{0, 255, 128}})
				}
				req, _ := http.NewRequest(http.MethodPost, f.url+route, bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+key)
				req.Header.Set("Content-Type", contentType)
				f.send(t, req, http.StatusOK)
				calls := f.snapshot()
				call := calls[len(calls)-1]
				if int64(len(calls)) != generations+1 || call.provider != providerNewAPI || call.path != strings.TrimPrefix(route, "/image") || call.contentType != contentType || !bytes.Equal(call.body, body) {
					t.Fatalf("native image request changed or misrouted: %+v", call)
				}
				charge := int64(3)
				if inpaint {
					charge = 5
				}
				spent, generations = spent+charge, generations+1
				stored, _ := f.h.store.find(key)
				if stored.FixedSpent != spent || stored.FixedPending != 0 || stored.OpusUsed != 0 || stored.FormulaAnlas != spent || stored.SuccessfulGenerations != generations {
					t.Fatalf("native images should use only relay point budgets: %+v", stored)
				}
			}
		}
	}
}

func TestRelayNativeImagePermissionsAndFailures(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"relay_image_operations": true}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 200, "allow_opus": true, "opus_limit_images": 10})
	opusOnly, _ := f.key(t, map[string]any{"allow_opus": true, "opus_limit_images": 10})
	limited, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 2})
	for _, denied := range []string{opusOnly, limited} {
		f.send(t, managedRequest(t, "POST", f.url+"/ai/generate-image", denied, relayImageTestBody(false)), http.StatusPaymentRequired)
	}
	blocked := relayImageTestBody(true)
	blocked["model"] = "nai-diffusion-4-5-curated-inpainting"
	f.send(t, managedRequest(t, "POST", f.url+"/ai/generate-image", key, blocked), http.StatusServiceUnavailable)
	if len(f.snapshot()) != 0 {
		t.Fatal("denied native image request reached upstream")
	}
	for _, tc := range []struct {
		id     string
		status int
		charge int64
	}{{"bad-request", 400, 0}, {"reject", 402, 0}, {"uncertain", 502, 3}} {
		before, _ := f.h.store.find(key)
		count := len(f.snapshot())
		r := managedRequest(t, "POST", f.url+"/ai/generate-image-stream", key, relayImageTestBody(false))
		r.Header.Set("X-Correlation-Id", tc.id)
		f.send(t, r, tc.status)
		after, _ := f.h.store.find(key)
		calls := f.snapshot()
		if len(calls) != count+1 || calls[count].provider != providerNewAPI || after.FixedSpent != before.FixedSpent+tc.charge || after.FixedPending != before.FixedPending+tc.charge || after.OpusUsed != 0 || after.SuccessfulGenerations != before.SuccessfulGenerations {
			t.Fatalf("native image failure retried or settled incorrectly: %s", tc.id)
		}
	}
}

func TestRelayNativeImageFallbackBoundaries(t *testing.T) {
	f := newFallbackTestProxy(t, 2)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"relay_image_operations": true}), http.StatusOK)
	key, keyID := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 1000})
	for _, accountAllowed := range []bool{false, true} {
		doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"fallback_high_steps": accountAllowed}), http.StatusOK)
		for _, keyAllowed := range []bool{false, true} {
			doManaged(t, managedRequest(t, "PUT", f.url+"/admin/keys/"+keyID, testAdminKey, map[string]any{"allow_fallback_high_steps": keyAllowed}), http.StatusOK)
			body := relayImageTestBody(true)
			body["parameters"].(map[string]any)["steps"] = 29
			f.send(t, managedRequest(t, "POST", f.url+"/ai/generate-image", key, body), http.StatusOK)
			calls := f.snapshot()
			want := providerNewAPI
			if accountAllowed && keyAllowed {
				want = providerNovelAI
			}
			if calls[len(calls)-1].provider != want {
				t.Fatal("official high-step fallback did not require both permissions")
			}
		}
	}
	for _, body := range []map[string]any{fallbackTestGeneration("enhance", 14), fallbackTestGeneration("unknown", 14)} {
		f.send(t, managedRequest(t, "POST", f.url+"/ai/generate-image", key, body), http.StatusOK)
		calls := f.snapshot()
		if calls[len(calls)-1].provider != providerNovelAI {
			t.Fatal("native image capability broadened to unsupported actions")
		}
	}
	maxEnhance := fallbackTestGeneration("generate", 14)
	maxEnhance["parameters"].(map[string]any)["upscaled_enhance"] = true
	f.send(t, managedRequest(t, "POST", f.url+"/ai/generate-image", key, maxEnhance), http.StatusOK)
	f.send(t, managedRequest(t, "POST", f.url+"/ai/upscale", key, map[string]any{"image": "test-image"}), http.StatusOK)
	calls := f.snapshot()
	if calls[len(calls)-1].provider != providerNovelAI || calls[len(calls)-2].provider != providerNovelAI {
		t.Fatal("Enhance Max and image tools must retain official fallback")
	}
}

func TestRelayNativeInpaintingDurableJob(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, "PUT", f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"relay_image_operations": true, "fallback_account_id": ""}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 100})
	body := relayImageTestBody(true)
	body["model"] = relayMediumModel + "-inpainting"
	response := doManaged(t, managedRequest(t, "POST", f.url+"/jobs/image/ai/generate-image-stream", key, body), http.StatusAccepted)
	id := response["id"].(string)
	var status jobStatus
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		check := httptest.NewRecorder()
		f.h.ServeHTTP(check, managedRequest(t, "GET", "/jobs/"+id, key, nil))
		if check.Code != http.StatusOK || json.Unmarshal(check.Body.Bytes(), &status) != nil {
			t.Fatalf("job status: %d %s", check.Code, check.Body)
		}
		if status.State == "done" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	calls := f.snapshot()
	stored, _ := f.h.store.find(key)
	if status.State != "done" || status.Status != http.StatusOK || len(calls) != 1 || calls[0].provider != providerNewAPI || stored.FixedSpent != 5 || stored.FixedPending != 0 || stored.SuccessfulGenerations != 1 {
		t.Fatalf("native inpainting job failed: %+v", status)
	}
}
