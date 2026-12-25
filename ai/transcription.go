package ai

import (
	"context"
	"maps"
	"math"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/web"
)

// TranscriptionSegment is one timestamped speaker utterance returned when
// speaker diarization is enabled.
type TranscriptionSegment struct {
	Text         string  `json:"text"`
	Speaker      string  `json:"speaker,omitzero"`
	StartSeconds float64 `json:"start_seconds"`
	EndSeconds   float64 `json:"end_seconds"`
}

// TranscriptionUsage reports token usage and optional billed audio duration.
type TranscriptionUsage struct {
	Usage
	AudioSeconds *float64 `json:"audio_seconds,omitzero"`
}

// TranscriptionResponse holds transcribed text, optional diarized segments,
// and provider metadata.
type TranscriptionResponse struct {
	Text     string                 `json:"text"`
	Segments []TranscriptionSegment `json:"segments,omitzero"`
	Usage    TranscriptionUsage     `json:"usage"`
	Provider string                 `json:"provider"`
	Model    string                 `json:"model"`
}

// TranscriptionRequest is the normalized request passed to a
// [TranscriptionProvider].
type TranscriptionRequest struct {
	Model           string
	Audio           Attachment
	Language        string
	Diarize         bool
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// TranscriptionProviderResponse is the raw response returned by a
// [TranscriptionProvider].
type TranscriptionProviderResponse struct {
	Text     string
	Segments []TranscriptionSegment
	Usage    TranscriptionUsage
	Model    string
}

// TranscriptionProvider is implemented by speech-to-text providers (OpenAI,
// Gemini, ElevenLabs, OpenAI-compatible).
type TranscriptionProvider interface {
	Name() string
	DefaultTranscriptionModel() string
	Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionProviderResponse, error)
}

// TranscriptionFakeHook is implemented by aitest to intercept transcription
// calls.
type TranscriptionFakeHook interface {
	Transcribe(ctx context.Context, providerName string, req TranscriptionRequest) (*TranscriptionProviderResponse, bool, error)
}

// PendingTranscription configures and runs an audio transcription request.
type PendingTranscription struct {
	audio           Attachment
	language        string
	diarize         bool
	provider        ProviderTarget
	model           string
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
}

// Transcribe starts a speech-to-text request for an audio [Attachment].
func Transcribe(audio Attachment) *PendingTranscription {
	return &PendingTranscription{
		audio:   audio,
		timeout: 120 * time.Second,
	}
}

// TranscribeUpload starts a speech-to-text request directly from a [*web.Upload].
func TranscribeUpload(upload *web.Upload) *PendingTranscription {
	return Transcribe(FromUpload(upload))
}

func (p *PendingTranscription) clone() *PendingTranscription {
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

// Language hints the spoken language using an ISO-639-1 code (such as "en").
func (p *PendingTranscription) Language(code string) *PendingTranscription {
	cp := p.clone()
	cp.language = code
	return cp
}

// Diarize enables speaker diarization and timestamped [TranscriptionSegment]
// output.
func (p *PendingTranscription) Diarize() *PendingTranscription {
	cp := p.clone()
	cp.diarize = true
	return cp
}

// Provider selects the transcription provider or [Failover] chain.
func (p *PendingTranscription) Provider(target ProviderTarget) *PendingTranscription {
	cp := p.clone()
	cp.provider = target
	return cp
}

// Failover configures an ordered list of transcription providers to try on retryable errors.
func (p *PendingTranscription) Failover(targets ...ProviderTarget) *PendingTranscription {
	return p.Provider(Failover(targets...))
}

// Model overrides the transcription model ID.
func (p *PendingTranscription) Model(model string) *PendingTranscription {
	cp := p.clone()
	cp.model = model
	return cp
}

// Timeout sets the HTTP request timeout (defaults to 120 seconds).
func (p *PendingTranscription) Timeout(d time.Duration) *PendingTranscription {
	cp := p.clone()
	cp.timeout = d
	return cp
}

// Header attaches a custom HTTP header.
func (p *PendingTranscription) Header(key, value string) *PendingTranscription {
	cp := p.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return cp
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingTranscription) ProviderOption(provider, key string, value any) *PendingTranscription {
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

// Run executes the audio transcription request.
func (p *PendingTranscription) Run(ctx context.Context) (*TranscriptionResponse, error) {
	reg := From(ctx)
	candidates, err := reg.resolveTranscriptionProviders(p.provider)
	if err != nil {
		return nil, err
	}

	audio := p.audio
	if err := audio.resolve(ctx, reg.basePath); err != nil {
		return nil, err
	}

	var lastErr error
	for idx, cand := range candidates {
		model := p.model
		explicitModel := model != ""
		if cand.model.tier == modelTierNamed && cand.model.id != "" {
			model = cand.model.id
			explicitModel = true
		}
		if model == "" {
			model = cand.provider.DefaultTranscriptionModel()
		}
		if p.diarize && !explicitModel && cand.provider.Name() == "openai" && strings.HasPrefix(model, "gpt-transcribe") {
			model = "gpt-4o-transcribe-diarize"
		}

		mergedHeaders := maps.Clone(cand.headers)
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{}
		}
		maps.Copy(mergedHeaders, p.headers)

		req := TranscriptionRequest{
			Model:           model,
			Audio:           audio,
			Language:        p.language,
			Diarize:         p.diarize,
			ProviderOptions: mergeProviderOptions(p.providerOptions, cand.provider.Name()),
			Headers:         mergedHeaders,
			Timeout:         p.timeout,
		}

		started := time.Now()
		spanCtx, span := startSpan(ctx, "laravel.ai.transcribe",
			attribute.String("gen_ai.system", cand.provider.Name()),
			attribute.String("gen_ai.request.model", model),
		)
		dispatchEvent(spanCtx, GeneratingTranscription{
			Provider: cand.provider.Name(),
			Model:    model,
			Diarize:  p.diarize,
		})

		var resp *TranscriptionProviderResponse
		var callErr error
		if fake := reg.TranscriptionFakeHook(); fake != nil {
			if r, handled, err := fake.Transcribe(spanCtx, cand.provider.Name(), req); handled {
				resp, callErr = r, err
			}
		}
		if resp == nil && callErr == nil {
			resp, callErr = cand.provider.Transcribe(spanCtx, req)
		}

		if callErr != nil {
			endSpan(span, callErr)
			dispatchEvent(spanCtx, TranscriptionFailed{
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
		endSpan(span, nil)
		dispatchEvent(spanCtx, TranscriptionGenerated{
			Provider:     cand.provider.Name(),
			Model:        resolvedModel,
			SegmentCount: len(resp.Segments),
			Usage:        resp.Usage,
			Duration:     time.Since(started),
		})

		return &TranscriptionResponse{
			Text:     resp.Text,
			Segments: resp.Segments,
			Usage:    resp.Usage,
			Provider: cand.provider.Name(),
			Model:    resolvedModel,
		}, nil
	}
	return nil, lastErr
}

func roundSeconds(v float64) float64 {
	return math.Round(v*1000) / 1000
}
