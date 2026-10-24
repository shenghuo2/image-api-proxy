package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mediumTestBody(model string, width, height, steps int) []byte {
	parameters := map[string]any{
		"params_version": 4, "width": width, "height": height, "steps": steps,
		"n_samples": 1, "sampler": "k_euler_ancestral", "negative_prompt": "lowres",
		"v4_prompt": map[string]any{"caption": map[string]any{"base_caption": "test prompt", "char_captions": []any{}}},
	}
	action := "generate"
	if strings.HasSuffix(model, "-inpainting") {
		action = "infill"
		parameters["image"], parameters["mask"], parameters["strength"] = "input-image", "input-mask", 1
	}
	body, _ := json.Marshal(map[string]any{"input": "test prompt", "model": model, "action": action, "parameters": parameters})
	return body
}

func TestMediumCostMatchesPlanaContract(t *testing.T) {
	// Plana-App defd400 / nai5_contract_test.dart: 14 steps, Medium coefficient,
	// then the V5 multiplier. The hold includes this proxy's existing margin.
	for _, model := range []string{"nai-diffusion-5-full-medium", "nai-diffusion-5-full-medium-inpainting"} {
		for _, tc := range []struct {
			width, height int
			formula, hold int64
			opus          bool
		}{
			{64, 64, 2, 8, true},
			{832, 1216, 17, 26, true},
			{1024, 1024, 18, 27, true},
			{1024, 1536, 26, 37, false},
			{1536, 2048, 51, 67, false},
		} {
			t.Run(fmt.Sprintf("%s/%dx%d", model, tc.width, tc.height), func(t *testing.T) {
				cost, err := estimateJob("/ai/generate-image", mediumTestBody(model, tc.width, tc.height, 14), "application/json")
				if err != nil || !cost.V5 || cost.FormulaAnlas != tc.formula || cost.Full != tc.hold || cost.OpusEligible != tc.opus {
					t.Fatalf("cost=%+v err=%v", cost, err)
				}
			})
		}
		for _, steps := range []int{0, 1, 13, 15, 28, 40, 51} {
			if _, err := estimateJob("/ai/generate-image", mediumTestBody(model, 832, 1216, steps), "application/json"); err == nil {
				t.Errorf("accepted Medium with %d steps", steps)
			}
		}
		body := bytes.Replace(mediumTestBody(model, 832, 1216, 14), []byte(`"n_samples":1`), []byte(`"n_samples":2`), 1)
		cost, err := estimateJob("/ai/generate-image", body, "application/json")
		if err != nil || cost.FormulaAnlas != 34 || cost.Full != 52 || cost.OpusEligible || !cost.MultiImage {
			t.Fatalf("Medium batch cost=%+v err=%v", cost, err)
		}
	}
}

type mediumUpstreamCall struct {
	path, contentType string
	body              []byte
}

type mediumFixture struct {
	h            *ManagedHandler
	calls        chan mediumUpstreamCall
	image, frame []byte
}

func newMediumFixture(t *testing.T) *mediumFixture {
	t.Helper()
	f := &mediumFixture{calls: make(chan mediumUpstreamCall, 32), image: archiveTestPNG(color.White)}
	f.frame = archiveTestFrame(map[string]any{"code": 200, "step_ix": nil, "image": f.image})
	transport := settlementTransport(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: -1}
		if r.URL.Path == "/user/subscription" {
			response.Body = io.NopCloser(strings.NewReader(`{"active":true,"tier":3,"trainingStepsLeft":{"fixedTrainingStepsLeft":10000,"purchasedTrainingSteps":0},"usage":{"percent":100,"isNegative":false}}`))
			return response, nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if r.Header.Get("Authorization") != "Bearer "+testNAIToken {
			t.Error("Medium generation did not use the upstream credential")
		}
		f.calls <- mediumUpstreamCall{r.URL.Path, r.Header.Get("Content-Type"), body}
		if r.Header.Get("X-Correlation-Id") == "medium-refused" {
			response.StatusCode = http.StatusBadRequest
			response.Body = io.NopCloser(strings.NewReader("upstream rejected Medium request"))
		} else if strings.HasSuffix(r.URL.Path, "generate-image-stream") {
			response.Header.Set("Content-Type", "application/octet-stream")
			response.Body = io.NopCloser(bytes.NewReader(f.frame))
		} else {
			response.Header.Set("Content-Type", "image/png")
			response.Body = io.NopCloser(bytes.NewReader(f.image))
		}
		return response, nil
	})
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken,
		StatePath: filepath.Join(t.TempDir(), "keys.json"), ImageUpstream: "http://upstream.invalid", Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	f.h = h
	t.Cleanup(h.BeginDrain)
	ciphertext, err := h.vault.seal("medium-paid-client-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.update(func(keys []clientKey) ([]clientKey, error) {
		return append(keys,
			clientKey{ID: "medium-paid", Hash: hexHash("medium-paid-client-key"), KeyCiphertext: ciphertext, PolicyVersion: 2, AllowFixed: true, FixedLimit: 10000},
			clientKey{ID: "medium-opus", Hash: hexHash("medium-opus-client-key"), PolicyVersion: 2, AllowOpus: true, OpusLimit: 100},
			clientKey{ID: "medium-limited", Hash: hexHash("medium-limited-client-key"), PolicyVersion: 2, AllowFixed: true, FixedLimit: 36},
		), nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestManagedMediumRoutesAndAccounting(t *testing.T) {
	f := newMediumFixture(t)
	var count int64
	for _, model := range []string{"nai-diffusion-5-full-medium", "nai-diffusion-5-full-medium-inpainting"} {
		for _, route := range []string{"/ai/generate-image", "/ai/generate-image-stream", "/image/ai/generate-image", "/image/ai/generate-image-stream"} {
			for _, multipart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/multipart=%t", model, route, multipart), func(t *testing.T) {
					body, contentType := mediumTestBody(model, 1024, 1536, 14), "application/json"
					if multipart {
						body, contentType = managedMultipartBody(t, multipartPart{name: "request", contentType: "application/json", data: body}, multipartPart{name: "image", contentType: "image/png", data: f.image})
					}
					r := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(body))
					r.Header.Set("Authorization", "Bearer medium-paid-client-key")
					r.Header.Set("Content-Type", contentType)
					response := httptest.NewRecorder()
					f.h.ServeHTTP(response, r)
					want := f.image
					if strings.HasSuffix(route, "generate-image-stream") {
						want = f.frame
					}
					if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), want) {
						t.Fatalf("Medium response: %d %q", response.Code, response.Body.Bytes())
					}
					call := <-f.calls
					if call.path != strings.TrimPrefix(route, "/image") || call.contentType != contentType || !bytes.Equal(call.body, body) {
						t.Fatal("Medium request changed before reaching upstream")
					}
					count++
					key, _ := f.h.store.find("medium-paid-client-key")
					if key.FixedSpent != 37*count || key.FormulaAnlas != 26*count || key.FixedPending != 0 || key.OpusUsed != 0 || key.SuccessfulGenerations != count || key.SuccessfulImages != count {
						t.Fatalf("Medium accounting: %+v", key)
					}
				})
			}
		}
	}
	for _, model := range []string{"nai-diffusion-5-full-medium", "nai-diffusion-5-full-medium-inpainting"} {
		r := managedRequest(t, http.MethodPost, "/ai/generate-image", "medium-opus-client-key", json.RawMessage(mediumTestBody(model, 832, 1216, 14)))
		response := httptest.NewRecorder()
		f.h.ServeHTTP(response, r)
		if response.Code != http.StatusOK {
			t.Fatalf("Medium Opus generation: %d %s", response.Code, response.Body)
		}
		<-f.calls
	}
	opus, _ := f.h.store.find("medium-opus-client-key")
	if opus.OpusUsed != 2 || opus.OpusPending != 0 || opus.FixedSpent != 0 || opus.FormulaAnlas != 34 || opus.SuccessfulGenerations != 2 {
		t.Fatalf("Medium Opus accounting: %+v", opus)
	}
	for _, tc := range []struct {
		name, key, correlation string
		steps, status          int
		forwarded              bool
	}{
		{"invalid schedule", "medium-paid-client-key", "", 1, http.StatusBadRequest, false},
		{"insufficient budget", "medium-limited-client-key", "", 14, http.StatusPaymentRequired, false},
		{"upstream refusal", "medium-paid-client-key", "medium-refused", 14, http.StatusBadRequest, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := f.h.store.find(tc.key)
			r := managedRequest(t, http.MethodPost, "/ai/generate-image-stream", tc.key, json.RawMessage(mediumTestBody("nai-diffusion-5-full-medium", 1024, 1536, tc.steps)))
			r.Header.Set("X-Correlation-Id", tc.correlation)
			response := httptest.NewRecorder()
			f.h.ServeHTTP(response, r)
			if response.Code != tc.status {
				t.Fatalf("Medium refusal: %d %s", response.Code, response.Body)
			}
			if tc.forwarded {
				<-f.calls
				if response.Body.String() != "upstream rejected Medium request" {
					t.Fatal("upstream refusal was changed")
				}
			}
			if len(f.calls) != 0 {
				t.Fatal("rejected Medium request was forwarded or retried")
			}
			after, _ := f.h.store.find(tc.key)
			if after.FixedSpent != before.FixedSpent || after.FixedPending != before.FixedPending || after.FormulaAnlas != before.FormulaAnlas || after.SuccessfulGenerations != before.SuccessfulGenerations {
				t.Fatal("rejected Medium request was charged")
			}
		})
	}
}

func TestMediumDurableGeneration(t *testing.T) {
	for _, model := range []string{"nai-diffusion-5-full-medium", "nai-diffusion-5-full-medium-inpainting"} {
		for _, route := range []string{"/ai/generate-image", "/ai/generate-image-stream"} {
			t.Run(model+route, func(t *testing.T) {
				f := newMediumFixture(t)
				body, contentType := mediumTestBody(model, 1024, 1536, 14), "application/json"
				if strings.HasSuffix(route, "generate-image-stream") {
					body, contentType = managedMultipartBody(t, multipartPart{name: "request", contentType: "application/json", data: body}, multipartPart{name: "image", contentType: "image/png", data: f.image})
				}
				r := httptest.NewRequest(http.MethodPost, "/jobs"+route, bytes.NewReader(body))
				r.Header.Set("Authorization", "Bearer medium-paid-client-key")
				r.Header.Set("Content-Type", contentType)
				response := httptest.NewRecorder()
				f.h.ServeHTTP(response, r)
				var status jobStatus
				if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &status) != nil {
					t.Fatalf("submit Medium job: %d %s", response.Code, response.Body)
				}
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					check := httptest.NewRecorder()
					f.h.ServeHTTP(check, managedRequest(t, http.MethodGet, "/jobs/"+status.ID, "medium-paid-client-key", nil))
					if check.Code != http.StatusOK || json.Unmarshal(check.Body.Bytes(), &status) != nil {
						t.Fatalf("Medium job status: %d %s", check.Code, check.Body)
					}
					if status.State == "done" {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if status.State != "done" || status.Status != http.StatusOK {
					t.Fatalf("Medium job did not finish: %+v", status)
				}
				result := httptest.NewRecorder()
				f.h.ServeHTTP(result, managedRequest(t, http.MethodGet, status.ResultURL, "medium-paid-client-key", nil))
				want := f.image
				if strings.HasSuffix(route, "generate-image-stream") {
					want = f.frame
				}
				if result.Code != http.StatusOK || !bytes.Equal(result.Body.Bytes(), want) {
					t.Fatalf("saved Medium result: %d %q", result.Code, result.Body.Bytes())
				}
				call := <-f.calls
				if call.path != route || call.contentType != contentType || !bytes.Equal(call.body, body) || len(f.calls) != 0 {
					t.Fatal("durable Medium request changed or ran more than once")
				}
				key, _ := f.h.store.find("medium-paid-client-key")
				if key.FixedSpent != 37 || key.FixedPending != 0 || key.FormulaAnlas != 26 || key.SuccessfulGenerations != 1 {
					t.Fatalf("durable Medium accounting: %+v", key)
				}
			})
		}
	}
}
