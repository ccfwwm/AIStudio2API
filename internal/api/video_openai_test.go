package api

import (
	"encoding/json"
	"testing"
)

func TestOpenAIVideoRequestAcceptsUnifiedMediaParameters(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		seconds    int
		resolution string
		ratio      string
	}{
		{
			name:       "duration and normalized dimensions",
			body:       `{"model":"gemini-omni-1.2-flash","prompt":"test","duration":10,"resolution":"720p","aspect_ratio":"16:9"}`,
			seconds:    10,
			resolution: "720p",
			ratio:      "16:9",
		},
		{
			name:       "seconds string and explicit size",
			body:       `{"model":"gemini-omni-1.2-flash","prompt":"test","seconds":"8","size":"1080x1920"}`,
			seconds:    8,
			resolution: "1080p",
			ratio:      "9:16",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var request openAIVideoRequest
			if err := json.Unmarshal([]byte(tt.body), &request); err != nil {
				t.Fatal(err)
			}

			videoRequest, err := request.toVideoRequest(nil)
			if err != nil {
				t.Fatal(err)
			}
			if videoRequest.DurationSeconds != tt.seconds || videoRequest.Resolution != tt.resolution || videoRequest.AspectRatio != tt.ratio {
				t.Fatalf("got duration=%d resolution=%q aspect_ratio=%q", videoRequest.DurationSeconds, videoRequest.Resolution, videoRequest.AspectRatio)
			}
		})
	}
}
