package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"strings"
)

// Keep the existing maximum area while allowing portrait and landscape dimensions.
const maxGenerationPixels = 2048 * 2048

// NAI 5 Full Medium uses a fixed schedule and a distinct step coefficient.
const nai5MediumSteps = 14
const nai5MediumStepFactor = 1 / 1.06521739

type jobCost struct {
	Full             int64
	FormulaAnlas     int64
	Model            string
	Extras           int64
	OpusEligible     bool
	V5               bool
	MultiImage       bool
	Samples          int
	Steps            int
	ImageOperation   bool
	RequiresOfficial bool
}

func estimateJob(path string, body []byte, contentType string) (jobCost, error) {
	request, err := jobRequestJSON(body, contentType)
	if err != nil || !json.Valid(request) {
		return jobCost{}, errors.New("invalid JSON")
	}
	switch path {
	case "/ai/encode-vibe", "/image/ai/encode-vibe":
		return jobCost{Full: 2}, nil
	case "/ai/upscale", "/image/ai/upscale":
		return jobCost{Full: 200}, nil
	case "/ai/augment-image", "/image/ai/augment-image":
		var payload struct {
			Image  string `json:"image"`
			Type   string `json:"req_type"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		}
		if json.Unmarshal(request, &payload) != nil || payload.Image == "" || payload.Width < 64 || payload.Height < 64 || payload.Width > 2048 || payload.Height > 2048 {
			return jobCost{}, errors.New("unsupported augmentation dimensions")
		}
		switch payload.Type {
		case "emotion", "bg-removal", "colorize", "declutter", "lineart", "sketch":
		default:
			return jobCost{}, errors.New("unsupported augmentation type")
		}
		pixels := float64(max(65536, payload.Width*payload.Height))
		base := math.Max(math.Ceil(2.951823174884865e-6*pixels+5.753298233447344e-7*pixels*28), 2)
		if payload.Type == "bg-removal" {
			base = base*3 + 5
		}
		return jobCost{Full: int64(math.Ceil(base*1.2)) + 5}, nil
	case "/ai/generate-image", "/ai/generate-image-stream", "/image/ai/generate-image", "/image/ai/generate-image-stream":
	default:
		return jobCost{}, errors.New("unsupported route")
	}
	var payload struct {
		Model      string          `json:"model"`
		Action     string          `json:"action"`
		Image      json.RawMessage `json:"image"`
		Mask       json.RawMessage `json:"mask"`
		Parameters struct {
			Width            int               `json:"width"`
			Height           int               `json:"height"`
			Steps            int               `json:"steps"`
			Samples          int               `json:"n_samples"`
			Image            json.RawMessage   `json:"image"`
			Mask             json.RawMessage   `json:"mask"`
			Strength         *float64          `json:"strength"`
			UpscaledEnhance  bool              `json:"upscaled_enhance"`
			Vibes            []json.RawMessage `json:"reference_image_multiple"`
			VibesCached      []json.RawMessage `json:"reference_image_multiple_cached"`
			References       []json.RawMessage `json:"director_reference_images"`
			ReferencesCached []json.RawMessage `json:"director_reference_images_cached"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(request, &payload); err != nil {
		return jobCost{}, err
	}
	p := payload.Parameters
	imageOperation := payload.Action != "" && payload.Action != "generate" ||
		hasImageInput(payload.Image) || hasImageInput(payload.Mask) ||
		hasImageInput(p.Image) || hasImageInput(p.Mask) || p.UpscaledEnhance ||
		strings.HasSuffix(payload.Model, "-inpainting")
	// The relay capability covers img2img/infill on the generation endpoints.
	// Enhance and unknown actions still require the official fallback.
	requiresOfficial := p.UpscaledEnhance || (payload.Action != "" && payload.Action != "generate" && payload.Action != "img2img" && payload.Action != "infill")
	if p.Strength != nil && (*p.Strength < 0 || *p.Strength > 1) {
		return jobCost{}, errors.New("unsupported image strength")
	}
	vibeCount := len(p.Vibes) + len(p.VibesCached)
	referenceCount := len(p.References) + len(p.ReferencesCached)
	if !allowedGenerationModel(payload.Model) {
		return jobCost{}, errors.New("unsupported generation model")
	}
	// Divide before multiplying so invalid large integers cannot overflow the estimate.
	if p.Width < 64 || p.Height < 64 || p.Width > maxGenerationPixels/p.Height {
		return jobCost{}, fmt.Errorf("generation dimensions must each be at least 64 and total pixels must not exceed %d (received %dx%d)", maxGenerationPixels, p.Width, p.Height)
	}
	if p.Steps < 1 || p.Steps > 50 {
		return jobCost{}, errors.New("generation steps must be between 1 and 50")
	}
	medium := payload.Model == "nai-diffusion-5-full-medium" || payload.Model == "nai-diffusion-5-full-medium-inpainting"
	if medium && p.Steps != nai5MediumSteps {
		return jobCost{}, errors.New("generation steps for NAI 5 Full Medium must be 14")
	}
	if p.Samples < 1 || p.Samples > 4 {
		return jobCost{}, errors.New("generation n_samples must be between 1 and 4")
	}
	if vibeCount > 16 || referenceCount > 10 {
		return jobCost{}, errors.New("generation supports at most 16 Vibe and 10 Director references")
	}
	pixels := float64(p.Width * p.Height)
	stepFactor := 1.0
	if medium {
		stepFactor = nai5MediumStepFactor
	}
	base := math.Ceil(2.951823174884865e-6*pixels + 5.753298233447344e-7*pixels*float64(p.Steps)*stepFactor)
	v5 := strings.HasPrefix(payload.Model, "nai-diffusion-5")
	if v5 {
		base = math.Ceil(base * 1.5)
	}
	base = math.Max(2, base)
	if imageOperation && p.Strength != nil {
		base = math.Max(2, math.Ceil(base**p.Strength))
	}
	extra := max(0, vibeCount-4)*2 + referenceCount*5
	extraHold := int64(0)
	if extra > 0 {
		extraHold = int64(math.Ceil(float64(extra)*1.2)) + 2
	}
	singleImageHold := int64(math.Ceil((base+float64(extra))*1.2)) + 5
	return jobCost{
		Full:             singleImageHold * int64(p.Samples),
		FormulaAnlas:     int64(base+float64(extra)) * int64(p.Samples),
		Model:            payload.Model,
		Extras:           extraHold,
		OpusEligible:     p.Samples == 1 && p.Steps <= 28 && p.Width*p.Height <= 1048576,
		V5:               v5,
		MultiImage:       p.Samples > 1,
		Samples:          p.Samples,
		Steps:            p.Steps,
		ImageOperation:   imageOperation,
		RequiresOfficial: requiresOfficial,
	}, nil
}

func hasImageInput(value json.RawMessage) bool {
	value = bytes.TrimSpace(value)
	return len(value) > 0 && !bytes.Equal(value, []byte("null")) && !bytes.Equal(value, []byte(`""`))
}

func jobRequestJSON(body []byte, contentType string) ([]byte, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "multipart/") {
		return body, nil
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, errors.New("invalid multipart content type")
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var request []byte
	found := false
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if part.FormName() != "request" {
			continue
		}
		if found {
			return nil, errors.New("duplicate request part")
		}
		found = true
		request, err = io.ReadAll(part)
		if err != nil {
			return nil, err
		}
	}
	if !found {
		return nil, errors.New("request part missing")
	}
	return request, nil
}

func allowedGenerationModel(model string) bool {
	switch model {
	case "nai-diffusion-3", "nai-diffusion-3-inpainting",
		"nai-diffusion-4-full", "nai-diffusion-4-full-inpainting",
		"nai-diffusion-4-curated-preview", "nai-diffusion-4-curated-preview-inpainting",
		"nai-diffusion-4-5-full", "nai-diffusion-4-5-full-inpainting",
		"nai-diffusion-4-5-curated", "nai-diffusion-4-5-curated-inpainting",
		"nai-diffusion-5-full", "nai-diffusion-5-full-inpainting",
		"nai-diffusion-5-full-medium", "nai-diffusion-5-full-medium-inpainting",
		"nai-diffusion-5-curated":
		return true
	default:
		return false
	}
}
