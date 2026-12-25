package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/config"
)

const (
	elevenLabsDefaultMaleVoiceID   = "onwK4e9ZLuTAKqWW03F9"
	elevenLabsDefaultFemaleVoiceID = "XrExE9yKIg1WjnnlVkGX"
)

var (
	elevenAudioQueryOptions         = []string{"output_format", "enable_logging", "optimize_streaming_latency"}
	elevenTranscriptionQueryOptions = []string{"enable_logging"}
)

type elevenLabsProvider struct {
	name   string
	cfg    config.AIElevenLabs
	client *http.Client
}

func newElevenLabsProvider(name string, cfg config.AIElevenLabs, client *http.Client) *elevenLabsProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.elevenlabs.io/v1"
	}
	if cfg.AudioModel == "" {
		cfg.AudioModel = "eleven_multilingual_v2"
	}
	if cfg.TranscriptionModel == "" {
		cfg.TranscriptionModel = "scribe_v2"
	}
	return &elevenLabsProvider{name: name, cfg: cfg, client: client}
}

func (p *elevenLabsProvider) Name() string                      { return p.name }
func (p *elevenLabsProvider) DefaultAudioModel() string         { return p.cfg.AudioModel }
func (p *elevenLabsProvider) DefaultTranscriptionModel() string { return p.cfg.TranscriptionModel }

func (p *elevenLabsProvider) apiKey() (string, error) {
	if p.cfg.APIKey == "" {
		return "", fmt.Errorf("ai: provider %q has no ELEVENLABS_API_KEY configured", p.name)
	}
	return p.cfg.APIKey, nil
}

func (p *elevenLabsProvider) GenerateAudio(ctx context.Context, req AudioRequest) (*AudioProviderResponse, error) {
	key, err := p.apiKey()
	if err != nil {
		return nil, err
	}
	voiceID := elevenLabsDefaultFemaleVoiceID
	switch {
	case req.Voice.IsMale():
		voiceID = elevenLabsDefaultMaleVoiceID
	case req.Voice.kind == voiceCustom && req.Voice.custom != "":
		voiceID = req.Voice.custom
	}

	query, body := splitElevenQueryOptions(req.ProviderOptions, elevenAudioQueryOptions)
	body["model_id"] = req.Model
	body["text"] = req.Text

	rawBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/text-to-speech/" + url.PathEscape(voiceID)
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	headers := mergeHeaders(p.cfg.Headers, req.Headers, map[string]string{"xi-api-key": key})
	respBytes, respHeader, err := doRawRequest(ctx, p.client, p.name, endpoint, "application/json", headers, rawBody, req.Timeout)
	if err != nil {
		return nil, err
	}

	mimeType := respHeader.Get("Content-Type")
	if mimeType == "" {
		mimeType = "audio/mpeg"
	}
	return &AudioProviderResponse{
		Bytes:    respBytes,
		MimeType: mimeType,
		Model:    req.Model,
	}, nil
}

func (p *elevenLabsProvider) Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionProviderResponse, error) {
	key, err := p.apiKey()
	if err != nil {
		return nil, err
	}

	query, extra := splitElevenQueryOptions(req.ProviderOptions, elevenTranscriptionQueryOptions)

	fields := []formField{
		{key: "model_id", value: req.Model},
	}
	if req.Language != "" {
		fields = append(fields, formField{key: "language_code", value: req.Language})
	}
	if req.Diarize {
		fields = append(fields, formField{key: "diarize", value: "true"})
	} else {
		fields = append(fields, formField{key: "diarize", value: "false"})
	}
	for k, v := range extra {
		appendFormOption(&fields, k, v)
	}

	var files []multipartFile
	if req.Audio.URL != "" && len(req.Audio.Data) == 0 {
		fields = append(fields, formField{key: "source_url", value: req.Audio.URL})
	} else {
		data, filename, err := resolvedAttachmentBytes(req.Audio)
		if err != nil {
			return nil, err
		}
		files = append(files, multipartFile{
			field:    "file",
			filename: filename,
			mimeType: req.Audio.MediaType,
			data:     data,
		})
	}

	rawBody, contentType, err := buildMultipartBody(fields, files)
	if err != nil {
		return nil, err
	}

	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/speech-to-text"
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	headers := mergeHeaders(p.cfg.Headers, req.Headers, map[string]string{"xi-api-key": key})
	respBytes, _, err := doRawRequest(ctx, p.client, p.name, endpoint, contentType, headers, rawBody, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(respBytes, &payload); err != nil {
		return nil, &ProviderError{Provider: p.name, Message: fmt.Sprintf("invalid ElevenLabs transcription JSON: %v", err)}
	}

	text := stringField(payload, "text")
	var segments []TranscriptionSegment
	if req.Diarize {
		segments = mergeElevenLabsWords(sliceField(payload, "words"))
	}

	var audioSecs *float64
	if v, ok := payload["audio_duration_secs"].(float64); ok {
		audioSecs = &v
	}

	return &TranscriptionProviderResponse{
		Text:     text,
		Segments: segments,
		Usage: TranscriptionUsage{
			AudioSeconds: audioSecs,
		},
		Model: req.Model,
	}, nil
}

func splitElevenQueryOptions(opts map[string]any, queryKeys []string) (url.Values, map[string]any) {
	query := url.Values{}
	body := map[string]any{}
	for k, v := range opts {
		if slices.Contains(queryKeys, k) {
			switch val := v.(type) {
			case bool:
				if val {
					query.Set(k, "true")
				} else {
					query.Set(k, "false")
				}
			case string:
				query.Set(k, val)
			case float64:
				query.Set(k, strconv.FormatFloat(val, 'f', -1, 64))
			case int:
				query.Set(k, strconv.Itoa(val))
			}
		} else {
			body[k] = v
		}
	}
	return query, body
}

// mergeElevenLabsWords groups consecutive word tokens belonging to the same
// speaker into phrase-level segments rather than returning one segment per word.
func mergeElevenLabsWords(words []any) []TranscriptionSegment {
	var segments []TranscriptionSegment
	var cur *TranscriptionSegment
	var buf strings.Builder

	flush := func() {
		if cur == nil {
			return
		}
		cur.Text = strings.TrimSpace(buf.String())
		if cur.Text != "" {
			segments = append(segments, *cur)
		}
		cur = nil
		buf.Reset()
	}

	for _, wRaw := range words {
		w, ok := wRaw.(map[string]any)
		if !ok {
			continue
		}
		kind := stringField(w, "type")
		tok := stringField(w, "text")
		if kind == "spacing" {
			if cur != nil && tok != "" {
				buf.WriteString(tok)
			}
			continue
		}
		if kind != "word" {
			continue
		}
		speaker := stringField(w, "speaker_id")
		start := roundSeconds(floatField(w, "start"))
		end := roundSeconds(floatField(w, "end"))

		if cur != nil && cur.Speaker == speaker {
			if buf.Len() > 0 && !strings.HasSuffix(buf.String(), " ") {
				buf.WriteByte(' ')
			}
			buf.WriteString(strings.TrimSpace(tok))
			if end > cur.EndSeconds {
				cur.EndSeconds = end
			}
			continue
		}

		flush()
		cur = &TranscriptionSegment{
			Speaker:      speaker,
			StartSeconds: start,
			EndSeconds:   end,
		}
		buf.WriteString(strings.TrimSpace(tok))
	}
	flush()
	return segments
}

func floatField(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	if v, ok := m[key].(float64); ok {
		return v
	}
	return 0
}
