package ai

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/web"
)

// Voice selects a default female/male voice or a provider-specific voice name
// or ID.
type Voice struct {
	kind   voiceKind
	custom string
}

type voiceKind uint8

const (
	voiceFemale voiceKind = iota
	voiceMale
	voiceCustom
)

var (
	// VoiceFemale selects the provider's default female voice.
	VoiceFemale = Voice{kind: voiceFemale}
	// VoiceMale selects the provider's default male voice.
	VoiceMale = Voice{kind: voiceMale}
)

// CustomVoice selects a provider-specific voice name or ID (such as "nova" on
// OpenAI, "Kore" on Gemini, or an ElevenLabs voice ID).
func CustomVoice(nameOrID string) Voice {
	return Voice{kind: voiceCustom, custom: nameOrID}
}

// IsFemale reports whether v is [VoiceFemale].
func (v Voice) IsFemale() bool { return v.kind == voiceFemale }

// IsMale reports whether v is [VoiceMale].
func (v Voice) IsMale() bool { return v.kind == voiceMale }

// String returns a human-readable voice identifier.
func (v Voice) String() string {
	switch v.kind {
	case voiceMale:
		return "male"
	case voiceCustom:
		return v.custom
	default:
		return "female"
	}
}

// AudioResponse holds generated speech bytes and provider metadata.
type AudioResponse struct {
	Bytes    []byte `json:"-"`
	MimeType string `json:"mime_type"`
	Usage    Usage  `json:"usage"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// Base64 encodes the audio bytes as standard base64.
func (r *AudioResponse) Base64() string {
	return base64.StdEncoding.EncodeToString(r.Bytes)
}

// DataURL encodes the audio as a `data:<mime>;base64,...` URI.
func (r *AudioResponse) DataURL() string {
	return mediaDataURL(r.Bytes, r.MimeType)
}

// Extension returns the file extension (without a leading dot, such as "mp3" or
// "wav") for the audio's MIME type.
func (r *AudioResponse) Extension() string {
	return extensionForMime(r.MimeType)
}

// Store writes the audio to directory on the default (or [Disk]-selected)
// storage disk with a generated filename.
func (r *AudioResponse) Store(ctx context.Context, directory string, opts ...StoreOption) (string, error) {
	return storeMedia(ctx, r.Bytes, r.MimeType, directory, "", opts...)
}

// StoreAs writes the audio to directory/name on the default (or
// [Disk]-selected) storage disk.
func (r *AudioResponse) StoreAs(ctx context.Context, directory, name string, opts ...StoreOption) (string, error) {
	return storeMedia(ctx, r.Bytes, r.MimeType, directory, name, opts...)
}

// Response returns a [*web.Response] serving the audio bytes with its Content-Type.
func (r *AudioResponse) Response() *web.Response {
	return &web.Response{
		Status: http.StatusOK,
		Header: http.Header{"Content-Type": {r.MimeType}},
		Body:   r.Bytes,
	}
}

// AudioRequest is the normalized request passed to an [AudioProvider].
type AudioRequest struct {
	Model           string
	Text            string
	Voice           Voice
	Instructions    string
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// AudioProviderResponse is the raw response returned by an [AudioProvider].
type AudioProviderResponse struct {
	Bytes    []byte
	MimeType string
	Usage    Usage
	Model    string
}

// AudioProvider is implemented by text-to-speech providers (OpenAI, Gemini,
// ElevenLabs, OpenAI-compatible).
type AudioProvider interface {
	Name() string
	DefaultAudioModel() string
	GenerateAudio(ctx context.Context, req AudioRequest) (*AudioProviderResponse, error)
}

// AudioFakeHook is implemented by aitest to intercept audio synthesis calls.
type AudioFakeHook interface {
	GenerateAudio(ctx context.Context, providerName string, req AudioRequest) (*AudioProviderResponse, bool, error)
}

// PendingAudio configures and runs a text-to-speech request.
type PendingAudio struct {
	text            string
	voice           Voice
	instructions    string
	provider        ProviderTarget
	model           string
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
}

// Audio starts a text-to-speech request for text.
func Audio(text string) *PendingAudio {
	return &PendingAudio{
		text:    text,
		voice:   VoiceFemale,
		timeout: 120 * time.Second,
	}
}

func (p *PendingAudio) clone() *PendingAudio {
	cp := *p
	cp.headers = maps.Clone(p.headers)
	if p.providerOptions != nil {
		cp.providerOptions = make(map[string]map[string]any, len(p.providerOptions))
		for k, v := range p.providerOptions {
			cp.providerOptions[k] = maps.Clone(v)
		}
	}
	return &cp
}

// Female selects the provider's default female voice.
func (p *PendingAudio) Female() *PendingAudio {
	cp := p.clone()
	cp.voice = VoiceFemale
	return cp
}

// Male selects the provider's default male voice.
func (p *PendingAudio) Male() *PendingAudio {
	cp := p.clone()
	cp.voice = VoiceMale
	return cp
}

// Voice selects a provider-specific voice name or ElevenLabs voice ID.
func (p *PendingAudio) Voice(nameOrID string) *PendingAudio {
	cp := p.clone()
	cp.voice = CustomVoice(nameOrID)
	return cp
}

// Instructions guides pacing, tone, or accent on supporting providers.
func (p *PendingAudio) Instructions(instructions string) *PendingAudio {
	cp := p.clone()
	cp.instructions = instructions
	return cp
}

// Provider selects the audio provider or [Failover] chain.
func (p *PendingAudio) Provider(target ProviderTarget) *PendingAudio {
	cp := p.clone()
	cp.provider = target
	return cp
}

// Failover configures an ordered list of audio providers to try on retryable errors.
func (p *PendingAudio) Failover(targets ...ProviderTarget) *PendingAudio {
	return p.Provider(Failover(targets...))
}

// Model overrides the TTS model ID.
func (p *PendingAudio) Model(model string) *PendingAudio {
	cp := p.clone()
	cp.model = model
	return cp
}

// Timeout sets the HTTP request timeout (defaults to 120 seconds).
func (p *PendingAudio) Timeout(d time.Duration) *PendingAudio {
	cp := p.clone()
	cp.timeout = d
	return cp
}

// Header attaches a custom HTTP header.
func (p *PendingAudio) Header(key, value string) *PendingAudio {
	cp := p.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return cp
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingAudio) ProviderOption(provider, key string, value any) *PendingAudio {
	cp := p.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return cp
}

// Run executes the speech synthesis request.
func (p *PendingAudio) Run(ctx context.Context) (*AudioResponse, error) {
	reg := From(ctx)
	candidates, err := reg.resolveAudioProviders(p.provider)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for idx, cand := range candidates {
		model := p.model
		if cand.model.tier == modelTierNamed && cand.model.id != "" {
			model = cand.model.id
		}
		if model == "" {
			model = cand.provider.DefaultAudioModel()
		}

		mergedHeaders := maps.Clone(cand.headers)
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{}
		}
		maps.Copy(mergedHeaders, p.headers)

		req := AudioRequest{
			Model:           model,
			Text:            p.text,
			Voice:           p.voice,
			Instructions:    p.instructions,
			ProviderOptions: mergeProviderOptions(p.providerOptions, cand.provider.Name()),
			Headers:         mergedHeaders,
			Timeout:         p.timeout,
		}

		started := time.Now()
		spanCtx, span := startSpan(ctx, "laravel.ai.audio",
			attribute.String("gen_ai.system", cand.provider.Name()),
			attribute.String("gen_ai.request.model", model),
		)
		dispatchEvent(spanCtx, GeneratingAudio{
			Provider: cand.provider.Name(),
			Model:    model,
			Voice:    p.voice.String(),
		})

		var resp *AudioProviderResponse
		var callErr error
		if fake := reg.AudioFakeHook(); fake != nil {
			if r, handled, err := fake.GenerateAudio(spanCtx, cand.provider.Name(), req); handled {
				resp, callErr = r, err
			}
		}
		if resp == nil && callErr == nil {
			resp, callErr = cand.provider.GenerateAudio(spanCtx, req)
		}

		if callErr != nil {
			endSpan(span, callErr)
			dispatchEvent(spanCtx, AudioFailed{
				Provider: cand.provider.Name(),
				Model:    model,
				Err:      callErr,
				Duration: time.Since(started),
			})
			lastErr = callErr
			if idx < len(candidates)-1 && isFailoverEligible(callErr) {
				continue
			}
			return nil, callErr
		}

		resolvedModel := resp.Model
		if resolvedModel == "" {
			resolvedModel = model
		}
		mimeType := resp.MimeType
		if mimeType == "" {
			mimeType = "audio/mpeg"
		}
		endSpan(span, nil)
		dispatchEvent(spanCtx, AudioGenerated{
			Provider: cand.provider.Name(),
			Model:    resolvedModel,
			MimeType: mimeType,
			ByteLen:  len(resp.Bytes),
			Usage:    resp.Usage,
			Duration: time.Since(started),
		})

		return &AudioResponse{
			Bytes:    resp.Bytes,
			MimeType: mimeType,
			Usage:    resp.Usage,
			Provider: cand.provider.Name(),
			Model:    resolvedModel,
		}, nil
	}
	return nil, lastErr
}
