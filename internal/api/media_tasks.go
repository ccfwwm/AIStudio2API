package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/mediatask"
)

type imageTaskRequest struct {
	Model          string            `json:"model"`
	Prompt         string            `json:"prompt"`
	Images         []json.RawMessage `json:"images"`
	Audios         []json.RawMessage `json:"audios"`
	Videos         []json.RawMessage `json:"videos"`
	Resolution     string            `json:"resolution"`
	AspectRatio    string            `json:"aspect_ratio"`
	ResponseFormat string            `json:"response_format"`
	N              int               `json:"n"`
}
type mediaTaskPayload struct {
	Generate    aistudio.GenerateRequest `json:"generate"`
	Format      string                   `json:"format"`
	Native      bool                     `json:"native"`
	AudioFormat string                   `json:"audio_format,omitempty"`
}
type mediaTaskResult struct {
	Format      string `json:"format"`
	Native      bool   `json:"native"`
	Text        string `json:"text,omitempty"`
	Usage       any    `json:"usage,omitempty"`
	GeminiUsage any    `json:"usageMetadata,omitempty"`
}

func mediaOwner(key string) string { h := sha256.Sum256([]byte(key)); return hex.EncodeToString(h[:]) }

func (s *server) configuredAPIKeys() string {
	if s.config.APIKeys != nil {
		return s.config.APIKeys()
	}
	if s.config.APIKeyState != nil {
		keys, _ := s.config.APIKeyState()
		return keys
	}
	return ""
}

func (s *server) mediaOwner(r *http.Request) string {
	for _, candidate := range apiKeyCandidates(r) {
		if slices.Contains(apiKeys(s.configuredAPIKeys()), candidate) {
			return mediaOwner(candidate)
		}
	}
	return mediaOwner("")
}

// StartMediaTasks binds the durable queue to the same tracked generator as the normal APIs.
func StartMediaTasks(ctx context.Context, service aistudio.Service, key func() string, dir string, objects mediatask.ObjectStore, workers, days int, timeout time.Duration) (*mediatask.Engine, error) {
	store, err := mediatask.Open(dir)
	if err != nil {
		return nil, err
	}
	s := &server{service: service, config: Config{APIKeys: key}}
	engine, err := mediatask.New(ctx, store, objects, s.executeMediaTask, workers, time.Duration(days)*24*time.Hour, timeout)
	if err != nil {
		store.Close()
	}
	return engine, err
}

func (s *server) executeMediaTask(ctx context.Context, t mediatask.Task, payload []byte) (mediatask.Generated, error) {
	if admin, ok := s.service.(interface {
		Status(context.Context) (AdminStatus, error)
	}); ok {
		for {
			status, err := admin.Status(ctx)
			if err != nil {
				return mediatask.Generated{}, err
			}
			if status.Running {
				break
			}
			select {
			case <-ctx.Done():
				return mediatask.Generated{}, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	var p mediaTaskPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return mediatask.Generated{}, err
	}
	if keys := apiKeys(s.configuredAPIKeys()); len(keys) > 0 {
		found := false
		for _, key := range keys {
			if mediaOwner(key) == t.Owner {
				ctx = aistudio.ContextWithAPIKey(ctx, key)
				found = true
				break
			}
		}
		if !found {
			return mediatask.Generated{}, errors.New("task owner key is no longer configured")
		}
	}
	p.Generate.ID = t.ID
	p.Generate.Background = true
	p.Generate.Unary = true
	events, err := s.service.Generate(ctx, p.Generate)
	if err != nil {
		return mediatask.Generated{}, err
	}
	result, err := consumeEvents(ctx, events)
	if err != nil {
		if errors.Is(err, errIncompleteStream) || errors.Is(err, io.ErrUnexpectedEOF) {
			return mediatask.Generated{}, fmt.Errorf("%w: %w", mediatask.ErrUncertain, err)
		}
		return mediatask.Generated{}, err
	}
	var media []aistudio.Blob
	for _, blob := range result.media {
		if strings.HasPrefix(blob.MIME, t.Kind+"/") {
			media = append(media, blob)
		}
	}
	if len(media) != 1 {
		if t.Kind == "audio" && len(media) > 0 {
			joined, joinErr := joinedAudio(media)
			if joinErr != nil {
				return mediatask.Generated{}, joinErr
			}
			media = []aistudio.Blob{joined}
		} else {
			return mediatask.Generated{}, fmt.Errorf("expected one %s output, received %d (finish=%s)", t.Kind, len(media), result.finishReason)
		}
	}
	if t.Kind == "audio" {
		format := p.AudioFormat
		if format == "" {
			format = "wav"
		}
		data, mime, err := encodeSpeechResponse(media[0], format)
		if err != nil {
			return mediatask.Generated{}, err
		}
		media[0] = aistudio.Blob{Data: data, MIME: mime}
	}
	meta := mediaTaskResult{Format: p.Format, Native: p.Native, Text: result.text.String(), Usage: openAIImageUsage(result.usage)}
	if result.usage != nil {
		meta.GeminiUsage = geminiUsage(result.usage)
	}
	b, err := json.Marshal(meta)
	return mediatask.Generated{Data: media[0].Data, MIME: media[0].MIME, Result: b}, err
}

func (s *server) mediaReady(w http.ResponseWriter) bool {
	if s.config.MediaTasks == nil {
		writeOpenAIError(w, 503, "media_storage_unavailable", "Asynchronous media requires configured R2 storage")
		return false
	}
	return true
}
func (s *server) submitMedia(w http.ResponseWriter, r *http.Request, kind string, p mediaTaskPayload) {
	if !s.mediaReady(w) {
		return
	}
	p.Generate.ID = ""
	b, err := json.Marshal(p)
	if err != nil {
		writeOpenAIError(w, 500, "task_encoding_failed", "Unable to encode task")
		return
	}
	t, err := s.config.MediaTasks.Submit(r.Context(), s.mediaOwner(r), r.Header.Get("Idempotency-Key"), kind, p.Generate.Model, b)
	if err != nil {
		s.mediaTaskError(w, err)
		return
	}
	base := "/v1/images/tasks/"
	if kind == "video" {
		base = "/v1/videos/"
	} else if kind == "audio" {
		base = "/v1/audio/generations/"
	}
	w.Header().Set("Location", base+t.ID)
	w.Header().Set("Retry-After", "5")
	writeJSON(w, http.StatusAccepted, s.config.MediaTasks.Decorate(t))
}
func (s *server) mediaTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mediatask.ErrNotFound):
		writeOpenAIError(w, 404, "task_not_found", "Media task not found")
	case errors.Is(err, mediatask.ErrConflict):
		writeOpenAIError(w, 409, "idempotency_conflict", err.Error())
	default:
		writeOpenAIError(w, 500, "media_task_error", "Unable to access media task")
	}
}
func (s *server) lookupMedia(w http.ResponseWriter, r *http.Request) (mediatask.Task, bool) {
	if !s.mediaReady(w) {
		return mediatask.Task{}, false
	}
	id := r.PathValue("task")
	if id == "" {
		id = r.PathValue("video")
	}
	if id == "" {
		id = r.PathValue("audio")
	}
	t, err := s.config.MediaTasks.Get(r.Context(), s.mediaOwner(r), id)
	if err != nil {
		s.mediaTaskError(w, err)
		return t, false
	}
	if r.PathValue("video") != "" && t.Kind != "video" || r.PathValue("task") != "" && t.Kind != "image" || r.PathValue("audio") != "" && t.Kind != "audio" {
		s.mediaTaskError(w, mediatask.ErrNotFound)
		return t, false
	}
	return s.config.MediaTasks.Decorate(t), true
}
func (s *server) handleMediaTaskGet(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupMedia(w, r)
	if ok {
		writeJSON(w, 200, t)
	}
}
func (s *server) handleMediaTaskRecover(w http.ResponseWriter, r *http.Request) {
	if !s.mediaReady(w) {
		return
	}
	t, err := s.config.MediaTasks.ByIdempotency(r.Context(), s.mediaOwner(r), r.PathValue("key"))
	if err != nil {
		s.mediaTaskError(w, err)
		return
	}
	writeJSON(w, 200, s.config.MediaTasks.Decorate(t))
}
func mediaResultReady(w http.ResponseWriter, t mediatask.Task) bool {
	if t.Status == "expired" {
		writeOpenAIError(w, 410, "media_expired", "Media result has expired")
		return false
	}
	if t.Status != "completed" {
		writeOpenAIError(w, 409, "media_not_ready", "Media result is not ready: "+t.Stage)
		return false
	}
	return true
}
func (s *server) handleMediaTaskResult(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupMedia(w, r)
	if !ok || !mediaResultReady(w, t) {
		return
	}
	var meta mediaTaskResult
	if err := json.Unmarshal(t.Result, &meta); err != nil {
		s.mediaTaskError(w, err)
		return
	}
	var data string
	if meta.Format != "url" {
		body, _, err := s.config.MediaTasks.Content(r.Context(), t, "")
		if err != nil {
			writeOpenAIError(w, 502, "media_download_failed", "Unable to retrieve stored media")
			return
		}
		defer body.Close()
		b, err := io.ReadAll(io.LimitReader(body, t.Size+1))
		if err != nil || int64(len(b)) != t.Size {
			writeOpenAIError(w, 502, "media_download_failed", "Stored media length mismatch")
			return
		}
		data = base64.StdEncoding.EncodeToString(b)
	}
	if meta.Native {
		parts := []any{}
		if meta.Format != "b64_json" {
			parts = append(parts, map[string]any{"text": t.URL})
		}
		if data != "" {
			parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": t.MIME, "data": data}})
		}
		body := map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "finishReason": "STOP", "index": 0}}, "modelVersion": t.Model, "responseId": t.ID}
		if meta.GeminiUsage != nil {
			body["usageMetadata"] = meta.GeminiUsage
		}
		writeJSON(w, 200, body)
		return
	}
	item := map[string]any{"mime_type": t.MIME}
	if meta.Format != "b64_json" {
		item["url"] = t.URL
	}
	if data != "" {
		item["b64_json"] = data
	}
	if meta.Text != "" {
		if t.Kind == "audio" {
			item["text"] = meta.Text
		} else {
			item["revised_prompt"] = meta.Text
		}
	}
	writeJSON(w, 200, map[string]any{"id": t.ID, "created": t.CompletedAt, "data": []any{item}, "usage": meta.Usage, "expires_at": t.ExpiresAt})
}
func (s *server) handleMediaTaskContent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupMedia(w, r)
	if !ok || !mediaResultReady(w, t) {
		return
	}
	// Let net/http validate and implement single/multiple byte ranges consistently.
	// A bounded temporary spool avoids holding the entire video in browser memory.
	body, _, err := s.config.MediaTasks.Content(r.Context(), t, "")
	if err != nil {
		writeOpenAIError(w, 502, "media_download_failed", "Unable to retrieve stored media")
		return
	}
	defer body.Close()
	// The store supplies an authenticated reader; ServeContent needs random access.
	f, err := newMediaDownloadTemp(body, t.Size)
	if err != nil {
		writeOpenAIError(w, 502, "media_download_failed", "Unable to read stored media")
		return
	}
	defer f.CloseAndRemove()
	w.Header().Set("Content-Type", t.MIME)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s%s"`, t.ID, mediaExtension(t.MIME)))
	http.ServeContent(w, r, t.ID, time.Unix(t.CompletedAt, 0), f.File)
}

func (s *server) handleImageTaskCreate(w http.ResponseWriter, r *http.Request) {
	if !s.mediaReady(w) {
		return
	}
	var input imageTaskRequest
	if err := decodeJSON(r, &input); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	if strings.TrimSpace(input.Prompt) == "" {
		writeOpenAIError(w, 400, "invalid_request", "prompt is required")
		return
	}
	if input.N != 0 && input.N != 1 {
		writeOpenAIError(w, 400, "invalid_request", "n must be 1")
		return
	}
	if len(input.Audios) > 0 || len(input.Videos) > 0 {
		writeOpenAIError(w, 400, "unsupported_media", "Image tasks currently accept images only")
		return
	}
	format := input.ResponseFormat
	if format == "" {
		format = "url"
	}
	if !slices.Contains([]string{"url", "b64_json", "both"}, format) {
		writeOpenAIError(w, 400, "invalid_request", "response_format must be url, b64_json or both")
		return
	}
	parts, err := mediaImageParts(r.Context(), input.Images, false)
	if err != nil {
		writeOpenAIError(w, 400, "invalid_media", err.Error())
		return
	}
	generate := aistudio.GenerateRequest{Model: input.Model, Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: append(parts, aistudio.Part{Text: input.Prompt})}}, Config: aistudio.GenerationConfig{ImageConfig: &aistudio.ImageConfig{AspectRatio: input.AspectRatio, ImageSize: input.Resolution}, ResponseModalities: []aistudio.ResponseModality{aistudio.ResponseModalityImage, aistudio.ResponseModalityText}}}
	if err = s.validateMediaModel(r.Context(), &generate, "image"); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	s.submitMedia(w, r, "image", mediaTaskPayload{Generate: generate, Format: format})
}

func mediaImageParts(ctx context.Context, refs []json.RawMessage, video bool) ([]aistudio.Part, error) {
	if len(refs) > 16 {
		return nil, errors.New("at most 16 input images are allowed")
	}
	parts := []aistudio.Part{}
	first := false
	for i, raw := range refs {
		var locator string
		declared, role := "", ""
		if json.Unmarshal(raw, &locator) != nil {
			var obj struct {
				URL      string `json:"url"`
				Base64   string `json:"b64_json"`
				MIME     string `json:"mime_type"`
				MimeType string `json:"mimeType"`
				Role     string `json:"role"`
			}
			d := json.NewDecoder(bytes.NewReader(raw))
			d.DisallowUnknownFields()
			if err := d.Decode(&obj); err != nil {
				return nil, fmt.Errorf("images[%d]: %w", i, err)
			}
			if (obj.URL == "") == (obj.Base64 == "") {
				return nil, fmt.Errorf("images[%d]: supply exactly one url or b64_json", i)
			}
			declared = obj.MIME
			if declared == "" {
				declared = obj.MimeType
			}
			role = obj.Role
			locator = obj.URL
			if obj.Base64 != "" {
				raw, err := decodeBase64Bytes([]byte(obj.Base64))
				if err != nil {
					return nil, fmt.Errorf("images[%d]: invalid Base64 image", i)
				}
				if declared != "" {
					if err := validateTaskImage(&aistudio.Blob{MIME: canonicalImageMIME(declared), Data: raw}); err != nil {
						return nil, fmt.Errorf("images[%d]: %w", i, err)
					}
				}
				locator = "data:" + declared + ";base64," + obj.Base64
			}
		}
		if role == "last_frame" {
			return nil, errors.New("last_frame is not verified for this model")
		}
		if role != "" && role != "reference" && role != "first_frame" {
			return nil, fmt.Errorf("unsupported image role %q", role)
		}
		if role == "first_frame" {
			if !video || first || len(refs) != 1 {
				return nil, errors.New("first_frame requires exactly one video input image")
			}
			first = true
		}
		var blob *aistudio.Blob
		if remoteMediaURL(locator) {
			var err error
			blob, err = downloadRemoteMedia(ctx, locator, declared)
			if err != nil {
				return nil, fmt.Errorf("images[%d]: unable to fetch public image", i)
			}
		} else {
			if !strings.HasPrefix(locator, "data:") {
				return nil, errors.New("images must contain public URLs or Base64 Data URLs")
			}
			p, err := fileOrInlinePart(locator, declared)
			if err != nil {
				return nil, fmt.Errorf("images[%d]: invalid Base64 image", i)
			}
			blob = p.InlineData
		}
		if err := validateTaskImage(blob); err != nil {
			return nil, fmt.Errorf("images[%d]: %w", i, err)
		}
		parts = append(parts, aistudio.Part{InlineData: blob})
	}
	return parts, nil
}
func validateTaskImage(blob *aistudio.Blob) error {
	if blob == nil || len(blob.Data) == 0 || len(blob.Data) > 50<<20 {
		return errors.New("image must contain 1 byte to 50 MiB")
	}
	_, format, err := image.DecodeConfig(bytes.NewReader(blob.Data))
	if err != nil {
		return errors.New("image is not decodable")
	}
	expected := "image/" + format
	if format == "jpg" {
		expected = "image/jpeg"
	}
	if blob.MIME != "" && blob.MIME != expected {
		return errors.New("declared image MIME differs from content")
	}
	blob.MIME = expected
	return nil
}

func (s *server) validateMediaModel(ctx context.Context, g *aistudio.GenerateRequest, kind string) error {
	models, err := s.service.Models(ctx)
	if err != nil {
		return errors.New("model catalog is unavailable")
	}
	model, ok := LookupPublicModel(models, g.Model)
	if !ok {
		return fmt.Errorf("unknown model %q", g.Model)
	}
	if kind == "image" && !model.Capabilities["image_route"] {
		return errors.New("model is not an image generator")
	}
	if kind == "video" && !aistudio.IsVideoModel(model) {
		return errors.New("model is not a video generator")
	}
	if kind == "audio" {
		if !model.Capabilities["music_route"] || !slices.Contains(model.Methods, "generateContent") {
			return errors.New("model is not a non-realtime music generator")
		}
		g.Model = model.ID
		return nil
	}
	g.Model = model.ID
	check := func(value, key string) error {
		if value != "" && !slices.Contains(model.CapabilityOptions[key], value) {
			return fmt.Errorf("unsupported %s %q", key, value)
		}
		return nil
	}
	if kind == "image" {
		if g.Config.ImageConfig == nil {
			g.Config.ImageConfig = &aistudio.ImageConfig{}
		}
		c := g.Config.ImageConfig
		if c.ImageSize == "" {
			c.ImageSize = "1K"
		}
		if c.AspectRatio == "" {
			c.AspectRatio = "1:1"
		}
		if err = check(c.ImageSize, "image_output_resolutions"); err != nil {
			return err
		}
		return check(c.AspectRatio, "image_aspect_ratios")
	}
	c := g.Config.VideoConfig
	if c == nil {
		return errors.New("video settings required")
	}
	if c.DurationSeconds == 0 {
		c.DurationSeconds = 4
	}
	if c.Resolution == "" {
		c.Resolution = "720p"
	}
	if c.AspectRatio == "" {
		c.AspectRatio = "16:9"
	}
	c.Resolution = strings.ToLower(c.Resolution)
	if err = check(c.Resolution, "video_output_resolutions"); err != nil {
		return err
	}
	if err = check(c.AspectRatio, "video_aspect_ratios"); err != nil {
		return err
	}
	if err = validateVideoDuration(c.DurationSeconds, model.CapabilityOptions); err != nil {
		return err
	}
	if c.Task != "" {
		if err = check(c.Task, "video_tasks"); err != nil {
			return err
		}
	}
	return nil
}

func validateVideoDuration(seconds int64, options map[string][]string) error {
	if seconds <= 0 {
		return errors.New("video duration must be a positive integer")
	}
	if values := options["video_durations_seconds"]; len(values) > 0 && !slices.Contains(values, strconv.FormatInt(seconds, 10)) {
		return errors.New("video duration is not supported by this model")
	}
	bounds := map[string]int64{}
	for _, value := range options["video_duration_range"] {
		name, raw, ok := strings.Cut(value, "=")
		n, err := strconv.ParseInt(raw, 10, 64)
		if ok && err == nil {
			bounds[name] = n
		}
	}
	if min, ok := bounds["min"]; ok && seconds < min {
		return errors.New("video duration is below this model's minimum")
	}
	if max, ok := bounds["max"]; ok && seconds > max {
		return errors.New("video duration exceeds this model's maximum")
	}
	if step := bounds["step"]; step > 0 && (seconds-bounds["min"])%step != 0 {
		return errors.New("video duration does not match this model's duration step")
	}
	if len(options["video_durations_seconds"]) == 0 && len(bounds) == 0 {
		return errors.New("model duration capabilities are unavailable")
	}
	return nil
}

func videoInputTask(requested string, refs []json.RawMessage, count int) (string, error) {
	role := ""
	for _, raw := range refs {
		var obj struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(raw, &obj) == nil && obj.Role != "" {
			role = obj.Role
		}
	}
	inferred := "text_to_video"
	if count > 0 {
		inferred = "reference_to_video"
		if count == 1 && role != "reference" {
			inferred = "image_to_video"
		}
	}
	if requested == "" {
		return inferred, nil
	}
	if requested == "text_to_video" && count > 0 || requested == "image_to_video" && count != 1 || requested == "reference_to_video" && count == 0 || role == "reference" && requested != "reference_to_video" || role == "first_frame" && requested != "image_to_video" {
		return "", errors.New("video task conflicts with input images or their roles")
	}
	return requested, nil
}

func (s *server) handleDurableVideoCreate(w http.ResponseWriter, r *http.Request) {
	input, start, err := parseOpenAIVideoRequest(r)
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	if len(input.Audios) > 0 || len(input.Videos) > 0 {
		writeOpenAIError(w, 400, "unsupported_media", "Audio reference and video edit/extend inputs require upstream verification")
		return
	}
	if input.Task != "" && !slices.Contains([]string{"text_to_video", "image_to_video", "reference_to_video"}, input.Task) {
		writeOpenAIError(w, 400, "unsupported_video_task", "Video edit and extend are not verified")
		return
	}
	seconds := input.Seconds
	if seconds == "" && len(input.Duration) > 0 {
		var n int
		if n, err = videoDuration(input.Duration); err != nil {
			writeOpenAIError(w, 400, "invalid_request", "duration must be an integer")
			return
		}
		seconds = strconv.Itoa(n)
	}
	duration := int64(4)
	if seconds != "" {
		duration, err = strconv.ParseInt(seconds, 10, 64)
		if err != nil || duration <= 0 {
			writeOpenAIError(w, 400, "invalid_request", "duration/seconds must be a positive integer")
			return
		}
	}
	parts, err := mediaImageParts(r.Context(), input.Images, true)
	if err != nil {
		writeOpenAIError(w, 400, "invalid_media", err.Error())
		return
	}
	if start != nil {
		if len(parts) > 0 {
			writeOpenAIError(w, 400, "invalid_request", "Use images or input_reference, not both")
			return
		}
		if start.File != nil {
			blob, e := downloadRemoteMedia(r.Context(), start.File.ID, start.File.MIME)
			if e != nil {
				writeOpenAIError(w, 400, "invalid_media", "Unable to fetch input_reference")
				return
			}
			start.InlineData = blob
		}
		if err = validateTaskImage(start.InlineData); err != nil {
			writeOpenAIError(w, 400, "invalid_media", err.Error())
			return
		}
		parts = append(parts, aistudio.Part{InlineData: start.InlineData})
	}
	if strings.TrimSpace(input.Prompt) == "" {
		writeOpenAIError(w, 400, "invalid_request", "prompt is required")
		return
	}
	ratio, resolution := input.AspectRatio, input.Resolution
	if input.Size != "" {
		a, b, e := openAIVideoSize(input.Size)
		if e != nil {
			writeOpenAIError(w, 400, "invalid_request", e.Error())
			return
		}
		if ratio != "" && ratio != a || resolution != "" && !strings.EqualFold(resolution, b) {
			writeOpenAIError(w, 400, "invalid_request", "size conflicts with resolution/aspect_ratio")
			return
		}
		ratio, resolution = a, b
	}
	task, err := videoInputTask(input.Task, input.Images, len(parts))
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	g := aistudio.GenerateRequest{Model: input.Model, Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: append(parts, aistudio.Part{Text: input.Prompt})}}, Config: aistudio.GenerationConfig{HideThinking: true, VideoConfig: &aistudio.VideoConfig{DurationSeconds: duration, AspectRatio: ratio, Resolution: resolution, Task: task}}}
	if err = s.validateMediaModel(r.Context(), &g, "video"); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	s.submitMedia(w, r, "video", mediaTaskPayload{Generate: g, Format: "url"})
}

func (s *server) handleGeminiImageTask(w http.ResponseWriter, r *http.Request, g aistudio.GenerateRequest, input geminiGenerationConfig) {
	if !s.mediaReady(w) {
		return
	}
	if input.candidates() != 1 {
		writeOpenAIError(w, 400, "invalid_request", "candidateCount must be 1 for asynchronous images")
		return
	}
	format := "b64_json"
	if r.URL.Query().Get("delivery_compat") == "true" {
		imageOut, textOut := false, false
		for _, v := range g.Config.ResponseModalities {
			switch v {
			case aistudio.ResponseModalityImage:
				imageOut = true
			case aistudio.ResponseModalityText:
				textOut = true
			default:
				writeOpenAIError(w, 400, "invalid_request", "delivery compatibility accepts IMAGE and TEXT only")
				return
			}
		}
		if textOut && !imageOut {
			format = "url"
		} else if textOut && imageOut {
			format = "both"
		}
		g.Config.ResponseModalities = []aistudio.ResponseModality{aistudio.ResponseModalityImage, aistudio.ResponseModalityText}
	}
	for _, content := range g.Contents {
		for _, part := range content.Parts {
			if part.InlineData != nil {
				if err := validateTaskImage(part.InlineData); err != nil {
					writeOpenAIError(w, 400, "invalid_media", err.Error())
					return
				}
			} else if part.File != nil {
				writeOpenAIError(w, 400, "unsupported_media", "Async image tasks require inlineData or public HTTP(S) fileData")
				return
			}
		}
	}
	if err := s.validateMediaModel(r.Context(), &g, "image"); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	s.submitMedia(w, r, "image", mediaTaskPayload{Generate: g, Format: format, Native: true})
}

// flexible video seconds decoding preserves legacy string callers while accepting JSON numbers.
func (p *openAIVideoRequest) UnmarshalJSON(b []byte) error {
	type alias openAIVideoRequest
	var raw struct {
		*alias
		Seconds json.RawMessage `json:"seconds"`
	}
	raw.alias = (*alias)(p)
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if len(raw.Seconds) == 0 {
		return nil
	}
	if json.Unmarshal(raw.Seconds, &p.Seconds) == nil {
		return nil
	}
	var n int
	if err := json.Unmarshal(raw.Seconds, &n); err != nil {
		return errors.New("seconds must be an integer or integer string")
	}
	p.Seconds = strconv.Itoa(n)
	return nil
}

func (s *server) handleDurableGeminiVideo(w http.ResponseWriter, r *http.Request, model string) {
	var input geminiVideoRequest
	if err := decodeJSON(r, &input); err != nil {
		writeGeminiError(w, 400, "INVALID_ARGUMENT", err.Error())
		return
	}
	requests, count, err := input.toVideoRequests(model)
	if err != nil || count != 1 || len(requests) != 1 {
		writeGeminiError(w, 400, "INVALID_ARGUMENT", "Durable video requests require one instance and one result")
		return
	}
	v := normalizeVideoDefaults(requests[0])
	if v.LastImage != nil {
		writeGeminiError(w, 400, "INVALID_ARGUMENT", "last_frame is not verified for this model")
		return
	}
	images := v.ReferenceImages
	task := "reference_to_video"
	if v.StartImage != nil {
		if len(images) > 0 {
			writeGeminiError(w, 400, "INVALID_ARGUMENT", "Cannot combine start frame and reference images")
			return
		}
		images = []*aistudio.VideoImage{v.StartImage}
		task = "image_to_video"
	}
	if len(images) == 0 {
		task = ""
	}
	parts := []aistudio.Part{}
	for _, im := range images {
		parts = append(parts, aistudio.Part{InlineData: im.InlineData, File: im.File})
	}
	contents := []aistudio.Content{{Role: aistudio.RoleUser, Parts: parts}}
	if err = inlineRemoteMedia(r.Context(), contents); err != nil {
		writeGeminiError(w, 400, "INVALID_ARGUMENT", "Unable to fetch input image")
		return
	}
	for _, part := range contents[0].Parts {
		if err = validateTaskImage(part.InlineData); err != nil {
			writeGeminiError(w, 400, "INVALID_ARGUMENT", err.Error())
			return
		}
	}
	contents[0].Parts = append(contents[0].Parts, aistudio.Part{Text: v.Prompt})
	g := aistudio.GenerateRequest{Model: model, Contents: contents, Config: aistudio.GenerationConfig{HideThinking: true, VideoConfig: &aistudio.VideoConfig{DurationSeconds: int64(v.DurationSeconds), AspectRatio: v.AspectRatio, Resolution: v.Resolution, Task: task}}}
	if err = s.validateMediaModel(r.Context(), &g, "video"); err != nil {
		writeGeminiError(w, 400, "INVALID_ARGUMENT", err.Error())
		return
	}
	b, _ := json.Marshal(mediaTaskPayload{Generate: g, Format: "url"})
	t, err := s.config.MediaTasks.Submit(r.Context(), s.mediaOwner(r), r.Header.Get("Idempotency-Key"), "video", g.Model, b)
	if err != nil {
		s.mediaTaskError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"name": "operations/" + t.ID})
}

func (s *server) handleDurableVideoOperation(w http.ResponseWriter, r *http.Request) {
	if !s.mediaReady(w) {
		return
	}
	id := cleanOperationID(r.PathValue("operation"))
	t, err := s.config.MediaTasks.Get(r.Context(), s.mediaOwner(r), id)
	if err != nil {
		s.mediaTaskError(w, err)
		return
	}
	t = s.config.MediaTasks.Decorate(t)
	body := map[string]any{"name": "operations/" + t.ID, "done": false, "metadata": map[string]any{"status": t.Status, "stage": t.Stage, "expires_at": t.ExpiresAt}}
	if t.Status == "completed" {
		body["done"] = true
		body["response"] = map[string]any{"generateVideoResponse": map[string]any{"generatedSamples": []any{map[string]any{"video": map[string]any{"uri": t.URL, "mimeType": t.MIME}}}}}
	} else if slices.Contains([]string{"failed", "unknown", "expired"}, t.Status) {
		body["done"] = true
		body["error"] = map[string]any{"code": 9, "message": "Video task is " + t.Status}
	}
	writeJSON(w, 200, body)
}
