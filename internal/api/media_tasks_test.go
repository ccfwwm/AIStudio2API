package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

type taskCatalog struct{}

func (taskCatalog) Models(context.Context) ([]aistudio.Model, error) {
	return []aistudio.Model{
		{ID: "gemini-3-pro-image", Capabilities: map[string]bool{"image_route": true}, CapabilityOptions: map[string][]string{"image_output_resolutions": {"1K", "2K", "4K"}, "image_aspect_ratios": {"1:1", "16:9"}}},
		{ID: "gemini-omni-1.1-flash", Methods: []string{"generateContent"}, CapabilityOptions: map[string][]string{"video_output_resolutions": {"360p", "720p", "1080p", "4k"}, "video_aspect_ratios": {"16:9", "9:16"}, "video_duration_range": {"min=3", "max=10", "step=1", "default=4"}, "video_tasks": {"text_to_video", "image_to_video", "reference_to_video"}}},
	}, nil
}

func TestVideoImageRolesSelectTheActualUpstreamTask(t *testing.T) {
	for _, tc := range []struct {
		requested, role, want string
		count                 int
		valid                 bool
	}{
		{"", "", "text_to_video", 0, true},
		{"", "", "image_to_video", 1, true},
		{"", "first_frame", "image_to_video", 1, true},
		{"", "reference", "reference_to_video", 1, true},
		{"", "reference", "reference_to_video", 2, true},
		{"image_to_video", "reference", "", 1, false},
		{"reference_to_video", "first_frame", "", 1, false},
		{"text_to_video", "", "", 1, false},
	} {
		refs := []json.RawMessage{}
		if tc.role != "" {
			refs = append(refs, json.RawMessage(`{"role":"`+tc.role+`"}`))
		}
		got, err := videoInputTask(tc.requested, refs, tc.count)
		if (err == nil) != tc.valid || got != tc.want {
			t.Fatalf("%+v: %s %v", tc, got, err)
		}
	}
}

func TestVideoDurationUsesModelCatalog(t *testing.T) {
	options := map[string][]string{"video_durations_seconds": {"4", "6", "8"}}
	if validateVideoDuration(6, options) != nil || validateVideoDuration(3, options) == nil {
		t.Fatal("discrete duration capabilities ignored")
	}
	options = map[string][]string{"video_duration_range": {"min=5", "max=15", "step=2"}}
	if validateVideoDuration(15, options) != nil || validateVideoDuration(6, options) == nil {
		t.Fatal("duration range or step ignored")
	}
}
func (taskCatalog) CountTokens(context.Context, aistudio.TokenCountRequest) (aistudio.TokenCount, error) {
	return aistudio.TokenCount{}, nil
}
func (taskCatalog) Generate(context.Context, aistudio.GenerateRequest) (<-chan aistudio.Event, error) {
	panic("validation must not call upstream")
}

func TestMediaModelValidationDoesNotSnapParameters(t *testing.T) {
	s := &server{service: taskCatalog{}}
	for _, tc := range []struct {
		ratio, res string
		duration   int64
		valid      bool
	}{{"16:9", "720p", 3, true}, {"9:16", "4K", 10, true}, {"1:1", "720p", 3, false}, {"16:9", "1440p", 3, false}, {"16:9", "720p", 11, false}, {"16:9", "720p", 2, false}} {
		g := aistudio.GenerateRequest{Model: "gemini-omni-1.1-flash", Config: aistudio.GenerationConfig{VideoConfig: &aistudio.VideoConfig{AspectRatio: tc.ratio, Resolution: tc.res, DurationSeconds: tc.duration}}}
		err := s.validateMediaModel(context.Background(), &g, "video")
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}
		if g.Config.VideoConfig.DurationSeconds != tc.duration || g.Config.VideoConfig.AspectRatio != tc.ratio {
			t.Fatal("explicit parameter changed")
		}
	}
}
func TestVideoNumericSecondsAndDurationPrecedenceParsing(t *testing.T) {
	for _, value := range []string{`{"seconds":3}`, `{"seconds":"3"}`} {
		var p openAIVideoRequest
		if err := json.Unmarshal([]byte(value), &p); err != nil || p.Seconds != "3" {
			t.Fatalf("%s: %+v %v", value, p, err)
		}
	}
	for _, value := range []string{`{"seconds":3.5}`, `{"seconds":true}`} {
		var p openAIVideoRequest
		if json.Unmarshal([]byte(value), &p) == nil {
			t.Fatal("accepted invalid seconds")
		}
	}
	var p openAIVideoRequest
	if err := json.Unmarshal([]byte(`{"seconds":9,"duration":3,"resolution":"720p","aspect_ratio":"9:16","images":[]}`), &p); err != nil || p.Seconds != "9" || string(p.Duration) != "3" || p.AspectRatio != "9:16" {
		t.Fatalf("lost video fields: %+v %v", p, err)
	}
}
func TestImageInputsValidateBytesMIMEAndRoles(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(b.Bytes())
	for _, tc := range []struct {
		ref          string
		video, valid bool
	}{
		{`{"b64_json":"` + data + `","mime_type":"image/png"}`, false, true},
		{`{"b64_json":"` + data + `","mime_type":"image/jpeg"}`, false, false},
		{`{"b64_json":"aW52YWxpZA==","mime_type":"image/png"}`, false, false},
		{`{"b64_json":"` + data + `","mime_type":"image/png","role":"last_frame"}`, true, false},
		{`{"b64_json":"` + data + `","mime_type":"image/png","role":"first_frame"}`, true, true},
		{`{"b64_json":"` + data + `","mime_type":"image/png","weight":3}`, true, false},
	} {
		_, err := mediaImageParts(context.Background(), []json.RawMessage{json.RawMessage(tc.ref)}, tc.video)
		if (err == nil) != tc.valid {
			t.Fatalf("valid=%v error=%v", tc.valid, err)
		}
	}
}
func TestMediaContentSupportsRanges(t *testing.T) {
	f, err := newMediaDownloadTemp(strings.NewReader("0123456789"), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseAndRemove()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/content", nil)
	r.Header.Set("Range", "bytes=2-5")
	// Same ServeContent implementation used by the authenticated route.
	http.ServeContent(w, r, "video.mp4", time.Time{}, f.File)
	b, _ := io.ReadAll(w.Result().Body)
	if w.Code != 206 || string(b) != "2345" || w.Header().Get("Content-Range") != "bytes 2-5/10" {
		t.Fatalf("range=%d %s %q", w.Code, w.Header().Get("Content-Range"), b)
	}
}
