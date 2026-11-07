package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

// Music controls without a native Lyria field are explicit prompt instructions.
// Requested duration is advisory: the generated audio is never cropped or padded.
type musicTaskRequest struct {
	Model          string            `json:"model"`
	Prompt         string            `json:"prompt"`
	Messages       []musicMessage    `json:"messages"`
	Title          string            `json:"title"`
	Lyrics         string            `json:"lyrics"`
	Style          string            `json:"style"`
	Instrumental   *bool             `json:"instrumental"`
	BPM            *int              `json:"bpm"`
	Seed           *int64            `json:"seed"`
	Duration       json.RawMessage   `json:"duration"`
	Seconds        json.RawMessage   `json:"seconds"`
	Images         []json.RawMessage `json:"images"`
	Audios         []json.RawMessage `json:"audios"`
	Videos         []json.RawMessage `json:"videos"`
	AudioFormat    string            `json:"audio_format"`
	ResponseFormat string            `json:"response_format"`
	N              int               `json:"n"`
	Async          *bool             `json:"async"`
	Stream         bool              `json:"stream"`
}

type musicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// sub2api's chat_music template preserves ordered messages on the wire.
// Flatten their text into music instructions and retain every image input.
func (p *musicTaskRequest) normalizeMessages() error {
	if len(p.Messages) == 0 {
		return nil
	}
	if len(p.Messages) > 64 || strings.TrimSpace(p.Prompt) != "" {
		return errors.New("use prompt or up to 64 music messages, not both")
	}
	var text []string
	for _, message := range p.Messages {
		if message.Role != "user" && message.Role != "system" {
			return errors.New("music messages support user and system roles only")
		}
		var value string
		if json.Unmarshal(message.Content, &value) == nil && !bytes.Equal(bytes.TrimSpace(message.Content), []byte("null")) {
			if strings.TrimSpace(value) != "" {
				text = append(text, message.Role+":\n"+value)
			}
			continue
		}
		var parts []struct {
			Type  string          `json:"type"`
			Text  *string         `json:"text"`
			Image json.RawMessage `json:"image_url"`
		}
		d := json.NewDecoder(bytes.NewReader(message.Content))
		d.DisallowUnknownFields()
		if err := d.Decode(&parts); err != nil || len(parts) == 0 {
			return errors.New("music message content must be text or ordered text/image_url blocks")
		}
		for _, part := range parts {
			switch part.Type {
			case "text":
				if part.Text == nil || len(part.Image) != 0 {
					return errors.New("music text blocks require text only")
				}
				if strings.TrimSpace(*part.Text) != "" {
					text = append(text, message.Role+":\n"+*part.Text)
				}
			case "image_url":
				if part.Text != nil || len(part.Image) == 0 || bytes.Equal(bytes.TrimSpace(part.Image), []byte("null")) {
					return errors.New("music image blocks require image_url only")
				}
				p.Images = append(p.Images, part.Image)
			default:
				return errors.New("music messages accept text and image_url blocks only")
			}
		}
	}
	if len(text) == 0 {
		return errors.New("music messages require non-empty text instructions")
	}
	p.Prompt = strings.Join(text, "\n\n")
	return nil
}

func musicDuration(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		value = string(raw)
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 5 || n > 300 {
		return 0, errors.New("duration must be an integer from 5 to 300 seconds (advisory prompt instruction)")
	}
	return n, nil
}

func (p musicTaskRequest) generation() (aistudio.GenerateRequest, error) {
	if n := utf8.RuneCountInString(strings.TrimSpace(p.Prompt)); n == 0 || n > 10000 {
		return aistudio.GenerateRequest{}, errors.New("prompt must contain 1 to 10000 characters")
	}
	if utf8.RuneCountInString(p.Title) > 160 || utf8.RuneCountInString(p.Lyrics) > 20000 || utf8.RuneCountInString(p.Style) > 2000 {
		return aistudio.GenerateRequest{}, errors.New("title, lyrics or style is too long")
	}
	if p.N != 0 && p.N != 1 {
		return aistudio.GenerateRequest{}, errors.New("n must be 1")
	}
	if p.Stream || p.Async != nil && !*p.Async {
		return aistudio.GenerateRequest{}, errors.New("music tasks require asynchronous, non-streaming delivery")
	}
	if len(p.Audios) > 0 || len(p.Videos) > 0 {
		return aistudio.GenerateRequest{}, errors.New("audio/video references are not verified for music generation")
	}
	if p.BPM != nil && (*p.BPM < 30 || *p.BPM > 300) {
		return aistudio.GenerateRequest{}, errors.New("bpm must be from 30 to 300")
	}
	if p.Seed != nil && (*p.Seed < 0 || *p.Seed > 2147483647) {
		return aistudio.GenerateRequest{}, errors.New("seed must be from 0 to 2147483647")
	}
	if p.Instrumental != nil && *p.Instrumental && strings.TrimSpace(p.Lyrics) != "" {
		return aistudio.GenerateRequest{}, errors.New("instrumental music cannot include lyrics")
	}
	raw := p.Duration
	if len(raw) == 0 {
		raw = p.Seconds
	}
	duration, err := musicDuration(raw)
	if err != nil {
		return aistudio.GenerateRequest{}, err
	}
	text := p.Prompt
	for _, field := range [][2]string{{"Title", p.Title}, {"Style", p.Style}, {"Lyrics", p.Lyrics}} {
		if strings.TrimSpace(field[1]) != "" {
			text += "\n\n" + field[0] + ":\n" + field[1]
		}
	}
	if p.Instrumental != nil && *p.Instrumental {
		text += "\n\nInstrumental only; no vocals or lyrics."
	}
	if p.BPM != nil {
		text += fmt.Sprintf("\n\nTempo request: %d BPM.", *p.BPM)
	}
	if duration > 0 {
		text += fmt.Sprintf("\n\nAim for a duration of %d seconds; use a complete musical ending.", duration)
	}
	return aistudio.GenerateRequest{Model: p.Model, Contents: []aistudio.Content{{Role: aistudio.RoleUser, Parts: []aistudio.Part{{Text: text}}}}, Config: aistudio.GenerationConfig{ResponseModalities: []aistudio.ResponseModality{aistudio.ResponseModalityAudio}, Seed: p.Seed}}, nil
}

func (s *server) handleMusicTaskCreate(w http.ResponseWriter, r *http.Request) {
	if !s.mediaReady(w) {
		return
	}
	var input musicTaskRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&input); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeOpenAIError(w, 400, "invalid_request", "request body must contain one JSON value")
		return
	}
	if err := input.normalizeMessages(); err != nil {
		writeOpenAIError(w, 400, "invalid_messages", err.Error())
		return
	}
	g, err := input.generation()
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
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
	audioFormat := input.AudioFormat
	if audioFormat == "" {
		audioFormat = "wav"
	}
	if !slices.Contains([]string{"wav", "mp3"}, audioFormat) {
		writeOpenAIError(w, 400, "invalid_request", "audio_format must be wav or mp3")
		return
	}
	if err = s.validateMediaModel(r.Context(), &g, "audio"); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	if len(input.Images) > 10 {
		writeOpenAIError(w, 400, "invalid_media", "at most 10 music reference images are allowed")
		return
	}
	parts, err := mediaImageParts(r.Context(), input.Images, false)
	if err != nil {
		writeOpenAIError(w, 400, "invalid_media", err.Error())
		return
	}
	g.Contents[0].Parts = append(parts, g.Contents[0].Parts...)
	s.submitMedia(w, r, "audio", mediaTaskPayload{Generate: g, Format: format, AudioFormat: audioFormat})
}

func (s *server) handleMusicTaskList(w http.ResponseWriter, r *http.Request) {
	if !s.mediaReady(w) {
		return
	}
	tasks, err := s.config.MediaTasks.List(r.Context(), s.mediaOwner(r), "audio")
	if err != nil {
		s.mediaTaskError(w, err)
		return
	}
	for i := range tasks {
		tasks[i] = s.config.MediaTasks.Decorate(tasks[i])
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": tasks})
}

func (s *server) handleGeminiMediaTask(w http.ResponseWriter, r *http.Request, g aistudio.GenerateRequest, input geminiGenerationConfig) {
	models, err := s.service.Models(r.Context())
	if err != nil {
		writeOpenAIError(w, 503, "catalog_unavailable", "Model catalog is unavailable")
		return
	}
	model, ok := LookupPublicModel(models, g.Model)
	if !ok || !model.Capabilities["music_route"] {
		s.handleGeminiImageTask(w, r, g, input)
		return
	}
	if input.candidates() != 1 {
		writeOpenAIError(w, 400, "invalid_request", "candidateCount must be 1 for asynchronous music")
		return
	}
	if err = s.validateMediaModel(r.Context(), &g, "audio"); err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	format := "b64_json"
	if r.URL.Query().Get("delivery_compat") == "true" {
		audio, text := false, false
		for _, v := range g.Config.ResponseModalities {
			switch v {
			case aistudio.ResponseModalityAudio:
				audio = true
			case aistudio.ResponseModalityText:
				text = true
			default:
				writeOpenAIError(w, 400, "invalid_request", "music delivery compatibility accepts AUDIO and TEXT only")
				return
			}
		}
		if text && !audio {
			format = "url"
		} else if text && audio {
			format = "both"
		}
	}
	for _, v := range g.Config.ResponseModalities {
		if v != aistudio.ResponseModalityAudio && (r.URL.Query().Get("delivery_compat") != "true" || v != aistudio.ResponseModalityText) {
			writeOpenAIError(w, 400, "invalid_request", "async music requires AUDIO output")
			return
		}
	}
	g.Config.ResponseModalities = []aistudio.ResponseModality{aistudio.ResponseModalityAudio}
	count := 0
	for _, content := range g.Contents {
		for _, part := range content.Parts {
			if part.InlineData != nil {
				count++
				if err = validateTaskImage(part.InlineData); err != nil {
					writeOpenAIError(w, 400, "invalid_media", err.Error())
					return
				}
			} else if part.File != nil {
				writeOpenAIError(w, 400, "unsupported_media", "Async music requires inlineData or public HTTP(S) image fileData")
				return
			}
		}
	}
	if count > 10 {
		writeOpenAIError(w, 400, "invalid_media", "at most 10 music reference images are allowed")
		return
	}
	audioFormat := "wav"
	output, err := input.audioFormat()
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request", err.Error())
		return
	}
	if output != nil {
		if output.SampleRate != 0 || output.BitRate != 0 {
			writeOpenAIError(w, 400, "invalid_request", "async music does not support sampleRate or bitRate overrides")
			return
		}
		switch output.MIME {
		case "audio/mp3":
			audioFormat = "mp3"
		case "audio/wav":
		default:
			writeOpenAIError(w, 400, "invalid_request", "async music supports WAV or MP3 output")
			return
		}
	}
	s.submitMedia(w, r, "audio", mediaTaskPayload{Generate: g, Format: format, AudioFormat: audioFormat, Native: true})
}
