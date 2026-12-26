package ai

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/event"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
)

// Prompting is dispatched before an agent run starts.
type Prompting struct {
	InvocationID string
	Agent        string
	Provider     string
	Model        string
	Prompt       string
}

// Prompted is dispatched after an agent run completes (including when paused
// for tool approval).
type Prompted struct {
	InvocationID     string
	Agent            string
	Provider         string
	Model            string
	Usage            Usage
	Steps            int
	StoppedBy        StoppedBy
	AwaitingApproval bool
	Duration         time.Duration
}

// PromptFailed is dispatched when an agent run ends with an error or
// cancellation, pairing with [Prompting].
type PromptFailed struct {
	InvocationID string
	Agent        string
	Provider     string
	Model        string
	Usage        Usage
	Steps        int
	Err          error
	Duration     time.Duration
}

// StepStarting is dispatched right before a model step executes.
type StepStarting struct {
	InvocationID string
	Agent        string
	StepNumber   int
	Provider     string
	Model        string
}

// StepFinished is dispatched after a model step finishes.
type StepFinished struct {
	InvocationID string
	Agent        string
	StepNumber   int
	Provider     string
	Model        string
	Usage        Usage
	FinishReason FinishReason
	Duration     time.Duration
}

// ToolCalling is dispatched before a local tool executes.
type ToolCalling struct {
	InvocationID string
	Agent        string
	StepNumber   int
	CallID       string
	Tool         string
}

// ToolCalled is dispatched after a local tool finishes cleanly.
type ToolCalled struct {
	InvocationID string
	Agent        string
	StepNumber   int
	CallID       string
	Tool         string
	Duration     time.Duration
}

// ToolFailed is dispatched when a local tool returns an error or panics.
type ToolFailed struct {
	InvocationID string
	Agent        string
	StepNumber   int
	CallID       string
	Tool         string
	Err          error
	Duration     time.Duration
}

// ProviderFailed is dispatched whenever a provider attempt fails (including
// before falling over to the next provider in a failover list).
type ProviderFailed struct {
	InvocationID string
	Agent        string
	Provider     string
	Model        string
	Err          error
}

// ApprovalRequested is dispatched when a turn pauses for human tool approval.
type ApprovalRequested struct {
	InvocationID   string
	Agent          string
	ConversationID ConversationID
	Approvals      []PendingApproval
}

// GeneratingEmbeddings is dispatched before an embedding request executes.
type GeneratingEmbeddings struct {
	Provider   string
	Model      string
	InputCount int
	Dimensions int
}

// EmbeddingsGenerated is dispatched after an embedding request finishes.
type EmbeddingsGenerated struct {
	Provider    string
	Model       string
	InputCount  int
	Dimensions  int
	Usage       Usage
	CacheHits   int
	CacheMisses int
	Duration    time.Duration
}

// EmbeddingsFailed is dispatched when an embedding request fails.
type EmbeddingsFailed struct {
	Provider   string
	Model      string
	InputCount int
	Err        error
	Duration   time.Duration
}

// Classifying is dispatched before a classification request executes.
type Classifying struct {
	Provider      string
	Model         string
	QuestionCount int
}

// Classified is dispatched after a classification request succeeds.
type Classified struct {
	Provider      string
	Model         string
	QuestionCount int
	Usage         Usage
	Duration      time.Duration
}

// ClassificationFailed is dispatched when a classification request fails.
type ClassificationFailed struct {
	Provider      string
	Model         string
	QuestionCount int
	Usage         *Usage
	Err           error
	Duration      time.Duration
}

// GeneratingImage is dispatched before an image generation request executes.
type GeneratingImage struct {
	Provider string
	Model    string
	Prompt   string
}

// ImageGenerated is dispatched after an image generation request succeeds.
type ImageGenerated struct {
	Provider   string
	Model      string
	ImageCount int
	Usage      ImageUsage
	Duration   time.Duration
}

// ImageFailed is dispatched when an image generation request fails.
type ImageFailed struct {
	Provider string
	Model    string
	Err      error
	Duration time.Duration
}

// GeneratingAudio is dispatched before an audio synthesis request executes.
type GeneratingAudio struct {
	Provider string
	Model    string
	Voice    string
}

// AudioGenerated is dispatched after an audio synthesis request succeeds.
type AudioGenerated struct {
	Provider string
	Model    string
	MimeType string
	ByteLen  int
	Usage    Usage
	Duration time.Duration
}

// AudioFailed is dispatched when an audio synthesis request fails.
type AudioFailed struct {
	Provider string
	Model    string
	Err      error
	Duration time.Duration
}

// GeneratingTranscription is dispatched before an audio transcription request executes.
type GeneratingTranscription struct {
	Provider string
	Model    string
	Diarize  bool
}

// TranscriptionGenerated is dispatched after a transcription request succeeds.
type TranscriptionGenerated struct {
	Provider     string
	Model        string
	SegmentCount int
	Usage        TranscriptionUsage
	Duration     time.Duration
}

// TranscriptionFailed is dispatched when a transcription request fails.
type TranscriptionFailed struct {
	Provider string
	Model    string
	Err      error
	Duration time.Duration
}

// Reranking is dispatched before a reranking request executes.
type Reranking struct {
	Provider      string
	Model         string
	DocumentCount int
}

// Reranked is dispatched after a reranking request succeeds.
type Reranked struct {
	Provider    string
	Model       string
	ResultCount int
	Usage       Usage
	Duration    time.Duration
}

// RerankingFailed is dispatched when a reranking request fails.
type RerankingFailed struct {
	Provider string
	Model    string
	Err      error
	Duration time.Duration
}

func dispatchEvent(ctx context.Context, ev any) {
	if _, ok := scope.Find[interface{ Events() *event.Dispatcher }](ctx); !ok {
		return
	}
	_ = event.Dispatch(ctx, ev)
}

func startSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, trace.SpanFromContext(ctx)
	}

	return tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

func endSpan(span trace.Span, err error, attrs ...attribute.KeyValue) {
	if !span.IsRecording() {
		return
	}
	if len(attrs) > 0 {
		span.SetAttributes(attrs...)
	}
	telemetry.End(span, err)
}
