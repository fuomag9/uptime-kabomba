package monitor

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("failed to encode png: %v", err)
	}
	return buf.Bytes()
}

func TestCompareImagesIdenticalAndDifferent(t *testing.T) {
	imgA := image.NewRGBA(image.Rect(0, 0, 2, 2))
	imgB := image.NewRGBA(image.Rect(0, 0, 2, 2))
	imgA.Set(0, 0, color.RGBA{R: 255, A: 255})
	imgB.Set(0, 0, color.RGBA{R: 255, A: 255})

	score, diff, err := compareImages(encodePNG(t, imgA), encodePNG(t, imgB))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if math.IsNaN(score) || score != 0 {
		t.Fatalf("expected score 0 for identical images, got %v", score)
	}
	if diff != nil {
		t.Fatalf("expected nil diff for identical images")
	}

	imgB.Set(1, 1, color.RGBA{G: 255, A: 255})
	score, diff, err = compareImages(encodePNG(t, imgA), encodePNG(t, imgB))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if math.IsNaN(score) || score <= 0 {
		t.Fatalf("expected positive non-NaN score, got %v", score)
	}
	if len(diff) == 0 {
		t.Fatalf("expected non-empty diff image")
	}
}

func TestCompareRuntimeDetectsCustomJSResultChanges(t *testing.T) {
	base := map[string]interface{}{
		"dom_count":        float64(10),
		"text_hash":        "abc",
		"network_requests": float64(2),
		"custom_js_result": map[string]interface{}{"price": 100},
	}
	same := map[string]interface{}{
		"dom_count":        float64(10),
		"text_hash":        "abc",
		"network_requests": float64(2),
		"custom_js_result": map[string]interface{}{"price": 100},
	}
	changed := map[string]interface{}{
		"dom_count":        float64(10),
		"text_hash":        "abc",
		"network_requests": float64(2),
		"custom_js_result": map[string]interface{}{"price": 200},
	}

	if score := compareRuntime(base, same); score != 0 {
		t.Fatalf("expected 0 when custom_js_result is unchanged, got %v", score)
	}
	if score := compareRuntime(base, changed); score <= 0 {
		t.Fatalf("expected positive score when custom_js_result changed, got %v", score)
	}
}
