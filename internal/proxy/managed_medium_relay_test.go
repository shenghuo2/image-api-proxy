package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const relayMediumModel = "nai-diffusion-5-full-medium"

func TestRelayMediumAccountPermissionsSurviveRestart(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	legacyModels := []string{"nai-diffusion-4-5-full", "nai-diffusion-4-5-curated", "nai-diffusion-5-full", "nai-diffusion-5-curated"}
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"enabled_models": legacyModels}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 500})
	for _, model := range []string{relayMediumModel, relayMediumModel + "-inpainting"} {
		f.send(t, managedRequest(t, http.MethodPost, f.url+"/ai/generate-image", key, json.RawMessage(mediumTestBody(model, 1024, 1536, 14))), http.StatusServiceUnavailable)
	}
	storedKey, _ := f.h.store.find(key)
	if len(f.snapshot()) != 0 || storedKey.FixedSpent != 0 || storedKey.FixedPending != 0 || storedKey.SuccessfulGenerations != 0 {
		t.Fatal("a disabled Medium model reached an upstream or consumed budget")
	}
	legacy, _ := f.h.accounts.find(f.relayID)
	created := doManaged(t, managedRequest(t, http.MethodPost, f.url+"/admin/accounts", testAdminKey, map[string]any{
		"name": "Medium only", "provider": providerNewAPI, "origin": legacy.Origin, "token": "medium-relay-test-token-123456789",
		"enabled_models": []string{relayMediumModel}, "fallback_account_id": defaultAccountID,
	}), http.StatusCreated)
	mediumID := created["id"].(string)
	// Unrelated edits must preserve both old model selections and the new permission.
	for _, id := range []string{f.relayID, mediumID} {
		doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+id, testAdminKey, map[string]any{"name": "Renamed " + id}), http.StatusOK)
	}
	f.h.BeginDrain()
	restarted, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: f.state, ImageUpstream: f.h.imageURL.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.BeginDrain)
	for _, tc := range []struct {
		id     string
		models []string
	}{{f.relayID, legacyModels}, {mediumID, []string{relayMediumModel}}} {
		account, ok := restarted.accounts.find(tc.id)
		if !ok || !reflect.DeepEqual(account.EnabledModels, tc.models) {
			t.Fatalf("restart changed explicit model permissions: %+v", account)
		}
	}
	server := httptest.NewServer(restarted)
	t.Cleanup(server.Close)
	updated := doManaged(t, managedRequest(t, http.MethodPut, server.URL+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{
		"enabled_models": append(append([]string(nil), legacyModels...), relayMediumModel),
	}), http.StatusOK)
	if len(updated["enabled_models"].([]any)) != 5 {
		t.Fatal("the account API rejected all five supported models")
	}
}

func TestRelayMediumRoutesAndAccounting(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{
		"enabled_models": []string{relayMediumModel}, "fallback_high_steps": true,
	}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 2000, "allow_fallback_high_steps": true})
	image := archiveTestPNG(color.RGBA{R: 255, A: 255})
	var spent, formula, generations int64
	for _, model := range []string{relayMediumModel, relayMediumModel + "-inpainting"} {
		for _, route := range []string{"/ai/generate-image", "/ai/generate-image-stream", "/image/ai/generate-image", "/image/ai/generate-image-stream"} {
			for _, multipart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/multipart=%t", model, route, multipart), func(t *testing.T) {
					body, contentType := mediumTestBody(model, 1024, 1536, 14), "application/json"
					if multipart {
						body, contentType = managedMultipartBody(t, multipartPart{name: "request", contentType: contentType, data: body}, multipartPart{name: "image", contentType: "image/png", data: image})
					}
					r, err := http.NewRequest(http.MethodPost, f.url+route, bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					r.Header.Set("Authorization", "Bearer "+key)
					r.Header.Set("Content-Type", contentType)
					response, err := http.DefaultClient.Do(r)
					if err != nil {
						t.Fatal(err)
					}
					got, readErr := io.ReadAll(response.Body)
					_ = response.Body.Close()
					want := image
					if strings.HasSuffix(route, "generate-image-stream") {
						want = archiveTestFrame(map[string]any{"image": image})
					}
					if readErr != nil || response.StatusCode != http.StatusOK || !bytes.Equal(got, want) {
						t.Fatalf("Medium response changed: status=%d body=%q error=%v", response.StatusCode, got, readErr)
					}
					release, err := f.h.enter(context.Background(), "", "wait for Medium settlement", -1)
					if err != nil {
						t.Fatal(err)
					}
					release()
					provider, charge := providerNewAPI, int64(26)
					if strings.HasSuffix(model, "-inpainting") {
						provider, charge = providerNovelAI, 37
					}
					calls := f.snapshot()
					if int64(len(calls)) != generations+1 {
						t.Fatal("Medium request ran more than once")
					}
					call := calls[len(calls)-1]
					if call.provider != provider || call.path != strings.TrimPrefix(route, "/image") || call.contentType != contentType || !bytes.Equal(call.body, body) {
						t.Fatalf("Medium request changed or used the wrong provider: %+v", call)
					}
					spent, formula, generations = spent+charge, formula+26, generations+1
					stored, _ := f.h.store.find(key)
					if stored.FixedSpent != spent || stored.FormulaAnlas != formula || stored.FixedPending != 0 || stored.OpusUsed != 0 || stored.SuccessfulGenerations != generations {
						t.Fatalf("Medium relay/fallback accounting: %+v", stored)
					}
				})
			}
		}
	}
}

func TestRelayMediumFallbackOpusAndRevocation(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"enabled_models": []string{relayMediumModel}}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_opus": true, "opus_limit_images": 10})
	// Official Opus permission cannot pay for a relay text request.
	f.send(t, managedRequest(t, http.MethodPost, f.url+"/ai/generate-image", key, json.RawMessage(mediumTestBody(relayMediumModel, 832, 1216, 14))), http.StatusPaymentRequired)
	f.send(t, managedRequest(t, http.MethodPost, f.url+"/image/ai/generate-image-stream", key, json.RawMessage(mediumTestBody(relayMediumModel+"-inpainting", 832, 1216, 14))), http.StatusOK)
	stored, _ := f.h.store.find(key)
	if calls := f.snapshot(); len(calls) != 1 || calls[0].provider != providerNovelAI || stored.OpusUsed != 1 || stored.OpusPending != 0 || stored.FixedSpent != 0 || stored.FormulaAnlas != 17 {
		t.Fatalf("Medium did not charge only the fallback's Opus budget: %+v", stored)
	}
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"enabled_models": []string{"nai-diffusion-5-full"}}), http.StatusOK)
	for _, model := range []string{relayMediumModel, relayMediumModel + "-inpainting"} {
		f.send(t, managedRequest(t, http.MethodPost, f.url+"/ai/generate-image", key, json.RawMessage(mediumTestBody(model, 832, 1216, 14))), http.StatusServiceUnavailable)
	}
	after, _ := f.h.store.find(key)
	if len(f.snapshot()) != 1 || !reflect.DeepEqual(after, stored) {
		t.Fatal("revoking Medium permission allowed fallback or changed accounting")
	}
}

func TestRelayMediumBudgetAndMissingFallback(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"enabled_models": []string{relayMediumModel}}), http.StatusOK)
	for _, tc := range []struct {
		model string
		limit int
	}{{relayMediumModel, 25}, {relayMediumModel + "-inpainting", 36}} {
		key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": tc.limit})
		f.send(t, managedRequest(t, http.MethodPost, f.url+"/ai/generate-image", key, json.RawMessage(mediumTestBody(tc.model, 1024, 1536, 14))), http.StatusPaymentRequired)
		stored, _ := f.h.store.find(key)
		if stored.FixedSpent != 0 || stored.FixedPending != 0 || stored.SuccessfulGenerations != 0 {
			t.Fatal("insufficient Medium budget changed accounting")
		}
	}
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"fallback_account_id": ""}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 500})
	f.send(t, managedRequest(t, http.MethodPost, f.url+"/ai/generate-image", key, json.RawMessage(mediumTestBody(relayMediumModel+"-inpainting", 1024, 1536, 14))), http.StatusServiceUnavailable)
	if len(f.snapshot()) != 0 {
		t.Fatal("a denied Medium request reached upstream")
	}
}

func TestRelayMediumDurableJobs(t *testing.T) {
	f := newFallbackTestProxy(t, 3)
	t.Cleanup(f.h.BeginDrain)
	doManaged(t, managedRequest(t, http.MethodPut, f.url+"/admin/accounts/"+f.relayID, testAdminKey, map[string]any{"enabled_models": []string{relayMediumModel}}), http.StatusOK)
	key, _ := f.key(t, map[string]any{"allow_fixed_anlas": true, "fixed_anlas_limit": 500})
	var spent, generations int64
	for _, model := range []string{relayMediumModel, relayMediumModel + "-inpainting"} {
		for _, route := range []string{"/ai/generate-image", "/image/ai/generate-image-stream"} {
			body, contentType := mediumTestBody(model, 1024, 1536, 14), "application/json"
			if strings.HasSuffix(route, "generate-image-stream") {
				body, contentType = managedMultipartBody(t, multipartPart{name: "request", contentType: contentType, data: body})
			}
			r := httptest.NewRequest(http.MethodPost, "/jobs"+route, bytes.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+key)
			r.Header.Set("Content-Type", contentType)
			response := httptest.NewRecorder()
			f.h.ServeHTTP(response, r)
			var status jobStatus
			if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &status) != nil {
				t.Fatalf("submit Medium relay job: %d %s", response.Code, response.Body)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				check := httptest.NewRecorder()
				f.h.ServeHTTP(check, managedRequest(t, http.MethodGet, "/jobs/"+status.ID, key, nil))
				if check.Code != http.StatusOK || json.Unmarshal(check.Body.Bytes(), &status) != nil {
					t.Fatalf("Medium relay job status: %d %s", check.Code, check.Body)
				}
				if status.State == "done" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if status.State != "done" || status.Status != http.StatusOK {
				t.Fatalf("Medium relay job did not finish: %+v", status)
			}
			provider, charge := providerNewAPI, int64(26)
			if strings.HasSuffix(model, "-inpainting") {
				provider, charge = providerNovelAI, 37
			}
			calls := f.snapshot()
			if int64(len(calls)) != generations+1 {
				t.Fatal("durable Medium request ran more than once")
			}
			call := calls[len(calls)-1]
			if call.provider != provider || call.path != strings.TrimPrefix(route, "/image") || call.contentType != contentType || !bytes.Equal(call.body, body) {
				t.Fatal("durable Medium request changed or used the wrong provider")
			}
			result := httptest.NewRecorder()
			f.h.ServeHTTP(result, managedRequest(t, http.MethodGet, status.ResultURL, key, nil))
			image := archiveTestPNG(color.RGBA{R: 255, A: 255})
			want := image
			if strings.HasSuffix(route, "generate-image-stream") {
				want = archiveTestFrame(map[string]any{"image": image})
			}
			if result.Code != http.StatusOK || !bytes.Equal(result.Body.Bytes(), want) {
				t.Fatal("durable Medium result changed")
			}
			spent, generations = spent+charge, generations+1
			stored, _ := f.h.store.find(key)
			if stored.FixedSpent != spent || stored.FixedPending != 0 || stored.FormulaAnlas != 26*generations || stored.SuccessfulGenerations != generations {
				t.Fatalf("durable Medium accounting: %+v", stored)
			}
		}
	}
}
