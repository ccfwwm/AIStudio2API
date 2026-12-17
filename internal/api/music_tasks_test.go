package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

type musicCatalog struct {
	taskCatalog
	calls atomic.Int32
}

func (s *musicCatalog) Models(ctx context.Context) ([]aistudio.Model, error) {
	models, _ := s.taskCatalog.Models(ctx)
	for _, id := range []string{"lyria-3.5", "lyria-3-pro-preview", "lyria-3-clip-preview"} {
		models = append(models, aistudio.Model{ID: id, Methods: []string{"generateContent"}, Capabilities: map[string]bool{"music_route": true}})
	}
	return models, nil
}
func (s *musicCatalog) Generate(_ context.Context, g aistudio.GenerateRequest) (<-chan aistudio.Event, error) {
	s.calls.Add(1)
	events := make(chan aistudio.Event, 3)
	// Two PCM chunks must become one valid WAV, rather than two tasks/files.
	for range 2 {
		events <- aistudio.Event{Kind: aistudio.EventMedia, Part: aistudio.Part{InlineData: &aistudio.Blob{MIME: "audio/l16;rate=8000;channels=1", Data: []byte{1, 0, 2, 0}}}}
	}
	events <- aistudio.Event{Kind: aistudio.EventFinish, FinishReason: "STOP"}
	close(events)
	return events, nil
}

type musicObjects struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (s *musicObjects) Put(_ context.Context, k, _ string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[k] = bytes.Clone(b)
	return nil
}
func (s *musicObjects) Verify(_ context.Context, k, _ string, n int64) error { return nil }
func (s *musicObjects) Get(_ context.Context, k, _ string) (io.ReadCloser, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := bytes.Clone(s.files[k])
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}
func (s *musicObjects) Delete(_ context.Context, k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, k)
	return nil
}
func (s *musicObjects) URL(k string) string { return "https://cdn.example/" + k }

func TestMusicTaskDurableHTTPAndNativeDelivery(t *testing.T) {
	service := &musicCatalog{}
	engine, err := StartMediaTasks(context.Background(), service, func() string { return "test-key" }, t.TempDir(), &musicObjects{files: map[string][]byte{}}, 1, 15, time.Minute)
	if err != nil {
		if strings.Contains(err.Error(), "requires cgo") {
			t.Skip("SQLite CGO tests run in Linux CI")
		}
		t.Fatal(err)
	}
	defer engine.Close()
	handler := NewHandler(service, Config{APIKeys: func() string { return "test-key" }, MediaTasks: engine})
	call := func(method, path, body, idem, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Idempotency-Key", idem)
		r.Header.Set("Content-Type", "application/json")
		if strings.HasSuffix(path, "/content") {
			r.Header.Set("Range", "bytes=0-3")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for i, model := range []string{"lyria-3.5", "lyria-3-pro-preview", "lyria-3-clip-preview"} {
		path := "/v1/audio/generations"
		body := `{"model":"` + model + `","prompt":"piano","response_format":"both"}`
		if i == 1 {
			body = `{"model":"` + model + `","messages":[{"role":"system","content":"instrumental"},{"role":"user","content":[{"type":"text","text":"piano"}]}],"response_format":"both"}`
		}
		if i == 2 {
			path = "/v1beta/models/" + model + ":generateContent?async=true&delivery_compat=true"
			body = `{"contents":[{"role":"user","parts":[{"text":"piano"}]}],"generationConfig":{"responseModalities":["TEXT","AUDIO"]}}`
		}
		w := call("POST", path, body, model, "test-key")
		if w.Code != 202 {
			t.Fatalf("submit: %d %s", w.Code, w.Body)
		}
		var task struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			URL    string `json:"url"`
		}
		json.Unmarshal(w.Body.Bytes(), &task)
		if !strings.HasPrefix(task.ID, "aud_") || w.Header().Get("Location") != "/v1/audio/generations/"+task.ID {
			t.Fatalf("wrong audio identity: %s", w.Body)
		}
		repeat := call("POST", path, body, model, "test-key")
		var same struct {
			ID string `json:"id"`
		}
		json.Unmarshal(repeat.Body.Bytes(), &same)
		if repeat.Code != 202 || same.ID != task.ID {
			t.Fatal("idempotent submit changed the task")
		}
		base := "/v1/audio/generations/" + task.ID
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			w = call("GET", base, "", "", "test-key")
			json.Unmarshal(w.Body.Bytes(), &task)
			if task.Status == "completed" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if task.Status != "completed" || !strings.Contains(task.URL, "/audios/") || !strings.HasSuffix(task.URL, ".wav") {
			t.Fatalf("not completed: %s", w.Body)
		}
		if w = call("GET", base+"/content", "", "", "test-key"); w.Code != 206 || w.Body.String() != "RIFF" {
			t.Fatalf("range: %d %s", w.Code, w.Body)
		}
		if w = call("GET", base+"/content", "", "", ""); w.Code != 401 {
			t.Fatal("content accepted missing key")
		}
		if w = call("GET", "/v1/images/tasks/"+task.ID, "", "", "test-key"); w.Code != 404 {
			t.Fatal("audio visible via image route")
		}
		w = call("GET", base+"/result", "", "", "test-key")
		if w.Code != 200 {
			t.Fatalf("result: %d %s", w.Code, w.Body)
		}
		var b64 string
		if i == 2 {
			var result struct {
				Candidates []struct {
					Content struct {
						Parts []struct {
							Inline *struct {
								Data string `json:"data"`
							} `json:"inlineData"`
						} `json:"parts"`
					} `json:"content"`
				} `json:"candidates"`
			}
			json.Unmarshal(w.Body.Bytes(), &result)
			b64 = result.Candidates[0].Content.Parts[1].Inline.Data
		} else {
			var result struct {
				Data []struct {
					Base64 string `json:"b64_json"`
				} `json:"data"`
			}
			json.Unmarshal(w.Body.Bytes(), &result)
			b64 = result.Data[0].Base64
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(decoded) != 52 || string(decoded[:4]) != "RIFF" {
			t.Fatal("PCM chunks were not joined into a playable WAV")
		}
	}
	if service.calls.Load() != 3 {
		t.Fatalf("duplicate upstream generations: %d", service.calls.Load())
	}
	list := call("GET", "/v1/audio/generations", "", "", "test-key")
	if list.Code != 200 || strings.Count(list.Body.String(), `"object":"audio"`) != 3 {
		t.Fatalf("history: %s", list.Body)
	}
}

func TestMusicMessagesPreserveOrderedInstructionsAndImages(t *testing.T) {
	var p musicTaskRequest
	err := json.Unmarshal([]byte(`{"messages":[{"role":"system","content":"No vocals"},{"role":"user","content":[{"type":"text","text":"Gentle piano"},{"type":"image_url","image_url":{"url":"https://example.com/cover.png","role":"reference"}},{"type":"text","text":"Warm ending"}]}]}`), &p)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.normalizeMessages(); err != nil {
		t.Fatal(err)
	}
	if p.Prompt != "system:\nNo vocals\n\nuser:\nGentle piano\n\nuser:\nWarm ending" || len(p.Images) != 1 || !bytes.Contains(p.Images[0], []byte(`"role":"reference"`)) {
		t.Fatalf("dropped or reordered music input: %+v", p)
	}
	if _, err = p.generation(); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"prompt":"x","messages":[{"role":"user","content":"y"}]}`,
		`{"messages":[{"role":"assistant","content":"x"}]}`,
		`{"messages":[{"role":"user","content":null}]}`,
		`{"messages":[{"role":"user","content":" "}]}`,
		`{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{}}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":null}]}]}`,
	} {
		var bad musicTaskRequest
		json.Unmarshal([]byte(raw), &bad)
		if bad.normalizeMessages() == nil {
			t.Fatalf("accepted invalid music messages: %s", raw)
		}
	}
}

func TestMusicControlsReachPromptAndRejectUnsupportedInput(t *testing.T) {
	var p musicTaskRequest
	json.Unmarshal([]byte(`{"model":"lyria-3.5","prompt":"piano","duration":20,"seconds":"9","title":"song","lyrics":"hello","style":"jazz","bpm":120,"seed":7}`), &p)
	g, err := p.generation()
	if err != nil {
		t.Fatal(err)
	}
	text := g.Contents[0].Parts[0].Text
	for _, want := range []string{"20 seconds", "song", "hello", "jazz", "120 BPM"} {
		if !strings.Contains(text, want) {
			t.Fatalf("dropped control %q: %s", want, text)
		}
	}
	if g.Config.Seed == nil || *g.Config.Seed != 7 {
		t.Fatal("seed was dropped")
	}
	for _, body := range []string{`{"prompt":""}`, `{"prompt":"x","duration":3.2}`, `{"prompt":"x","n":2}`, `{"prompt":"x","instrumental":true,"lyrics":"words"}`, `{"prompt":"x","audios":["https://example.com/x.wav"]}`, `{"prompt":"x","stream":true}`, `{"prompt":"x","bpm":0}`} {
		var bad musicTaskRequest
		if json.Unmarshal([]byte(body), &bad) == nil {
			if _, err = bad.generation(); err == nil {
				t.Fatalf("accepted %s", body)
			}
		}
	}
	s := &server{service: &musicCatalog{}}
	g.Model = "gemini-3-pro-image"
	if s.validateMediaModel(context.Background(), &g, "audio") == nil {
		t.Fatal("non-music model accepted")
	}
}
