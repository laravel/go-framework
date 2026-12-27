package ai

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/storage"
	"go.laravel.com/web"
)

// Model selects a model tier or explicit provider model ID.
type Model struct {
	tier modelTier
	id   string
}

type modelTier uint8

const (
	modelTierDefault modelTier = iota
	modelTierCheapest
	modelTierBalanced
	modelTierSmartest
	modelTierNamed
)

var (
	// Cheapest selects the provider's configured cheapest text model.
	Cheapest = Model{tier: modelTierCheapest}
	// Balanced selects the provider's configured balanced (default) text model.
	Balanced = Model{tier: modelTierBalanced}
	// Smartest selects the provider's configured smartest text model.
	Smartest = Model{tier: modelTierSmartest}
)

// ModelID selects a concrete provider model identifier, such as
// "claude-sonnet-5-5" or "gpt-6.2-sol".
func ModelID(id string) Model {
	return Model{tier: modelTierNamed, id: id}
}

// IsZero reports whether m leaves model selection to the provider's default.
func (m Model) IsZero() bool { return m.tier == modelTierDefault }

// String returns the tier name or explicit model ID.
func (m Model) String() string {
	switch m.tier {
	case modelTierCheapest:
		return "cheapest"
	case modelTierBalanced:
		return "balanced"
	case modelTierSmartest:
		return "smartest"
	case modelTierNamed:
		return m.id
	default:
		return ""
	}
}

// ReasoningEffort controls how much extended thinking or reasoning effort a
// model spends on a step.
type ReasoningEffort string

const (
	ReasoningNone    ReasoningEffort = "none"
	ReasoningMinimal ReasoningEffort = "minimal"
	ReasoningLow     ReasoningEffort = "low"
	ReasoningMedium  ReasoningEffort = "medium"
	ReasoningHigh    ReasoningEffort = "high"
	ReasoningMax     ReasoningEffort = "max"
)

// Role identifies the speaker of a [Message] in conversation history.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// FinishReason describes why a provider ended a single model step.
type FinishReason string

const (
	FinishStop          FinishReason = "stop"
	FinishToolCalls     FinishReason = "tool_calls"
	FinishLength        FinishReason = "length"
	FinishContentFilter FinishReason = "content_filter"
	FinishContinue      FinishReason = "continue" // the provider paused a long turn, and the next step resumes it
	FinishError         FinishReason = "error"
	FinishOther         FinishReason = "other"
)

// StoppedBy records why the agent step loop ended.
type StoppedBy string

const (
	StoppedNatural            StoppedBy = "natural"
	StoppedCondition          StoppedBy = "stop_condition"
	StoppedMiddleware         StoppedBy = "middleware"
	StoppedAwaitingApproval   StoppedBy = "awaiting_approval"
	StoppedToolWithoutExecute StoppedBy = "tool_without_execute"
	StoppedMaxSteps           StoppedBy = "max_steps"
)

// Usage tracks token consumption across a step or full agent run.
type Usage struct {
	InputTokens      uint64 `json:"input_tokens"`
	OutputTokens     uint64 `json:"output_tokens"`
	CacheReadTokens  uint64 `json:"cache_read_tokens,omitzero"`
	CacheWriteTokens uint64 `json:"cache_write_tokens,omitzero"`
	ReasoningTokens  uint64 `json:"reasoning_tokens,omitzero"`
}

// TotalTokens returns InputTokens + OutputTokens using saturating addition.
func (u Usage) TotalTokens() uint64 {
	return saturatingAdd(u.InputTokens, u.OutputTokens)
}

// UncachedInputTokens returns InputTokens minus CacheReadTokens (clamped at 0).
func (u Usage) UncachedInputTokens() uint64 {
	if u.CacheReadTokens >= u.InputTokens {
		return 0
	}

	return u.InputTokens - u.CacheReadTokens
}

// Add combines other into u using saturating arithmetic.
func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:      saturatingAdd(u.InputTokens, other.InputTokens),
		OutputTokens:     saturatingAdd(u.OutputTokens, other.OutputTokens),
		CacheReadTokens:  saturatingAdd(u.CacheReadTokens, other.CacheReadTokens),
		CacheWriteTokens: saturatingAdd(u.CacheWriteTokens, other.CacheWriteTokens),
		ReasoningTokens:  saturatingAdd(u.ReasoningTokens, other.ReasoningTokens),
	}
}

func saturatingAdd(a, b uint64) uint64 {
	sum := a + b
	if sum < a {
		return ^uint64(0)
	}

	return sum
}

// Citation references a web source or document cited by a model.
type Citation struct {
	Title      string `json:"title,omitzero"`
	URL        string `json:"url,omitzero"`
	StartIndex *int   `json:"start_index,omitzero"`
	EndIndex   *int   `json:"end_index,omitzero"`
}

// ReplayBlock preserves an opaque provider-specific block (such as an
// Anthropic web search result or Gemini thought signature) across multi-turn replays.
type ReplayBlock struct {
	Provider string         `json:"provider"`
	Kind     string         `json:"kind"`
	Data     jsontext.Value `json:"data"`
}

// AttachmentKind identifies where an [Attachment] reads its bytes from.
type AttachmentKind string

const (
	AttachmentBase64  AttachmentKind = "base64"
	AttachmentURL     AttachmentKind = "url"
	AttachmentPath    AttachmentKind = "path"
	AttachmentStorage AttachmentKind = "storage"
	AttachmentUpload  AttachmentKind = "upload"
)

// Attachment carries an image, PDF, audio clip, or document alongside a prompt.
// File, storage, and upload attachments are resolved lazily when the request runs.
type Attachment struct {
	Kind      AttachmentKind `json:"kind"`
	MediaType string         `json:"media_type"`
	Filename  string         `json:"filename,omitzero"`
	Data      string         `json:"data,omitzero"`
	URL       string         `json:"url,omitzero"`
	Path      string         `json:"path,omitzero"`
	Disk      string         `json:"disk,omitzero"`

	upload     *web.Upload
	sourceKind AttachmentKind
}

// FromBytes creates an in-memory [Attachment] from raw bytes and a MIME type.
func FromBytes(data []byte, mediaType string) Attachment {
	return Attachment{
		Kind:      AttachmentBase64,
		MediaType: mediaType,
		Data:      base64.StdEncoding.EncodeToString(data),
	}
}

// FromURL creates a remote URL [Attachment].
func FromURL(url, mediaType string) Attachment {
	return Attachment{
		Kind:      AttachmentURL,
		MediaType: mediaType,
		URL:       url,
	}
}

// FromPath creates an [Attachment] that reads from path on disk (relative paths
// resolve against the application's base path).
func FromPath(path string) Attachment {
	return Attachment{
		Kind:      AttachmentPath,
		MediaType: guessMediaType(path),
		Filename:  filepath.Base(path),
		Path:      path,
	}
}

// FromStorage creates an [Attachment] that reads from the default storage disk.
func FromStorage(path string) Attachment {
	return Attachment{
		Kind:      AttachmentStorage,
		MediaType: guessMediaType(path),
		Filename:  filepath.Base(path),
		Path:      path,
	}
}

// FromDisk creates an [Attachment] that reads from a named storage disk.
func FromDisk(disk, path string) Attachment {
	return Attachment{
		Kind:      AttachmentStorage,
		MediaType: guessMediaType(path),
		Filename:  filepath.Base(path),
		Disk:      disk,
		Path:      path,
	}
}

// FromUpload wraps a multipart [*web.Upload] lazily without reading its bytes
// until the AI request runs.
func FromUpload(upload *web.Upload) Attachment {
	if upload == nil {
		return Attachment{Kind: AttachmentUpload}
	}

	return Attachment{
		Kind:      AttachmentUpload,
		MediaType: upload.ContentType(),
		Filename:  upload.Name,
		Path:      upload.Path(),
		upload:    upload,
	}
}

// Name sets the attachment's filename sent to providers.
func (a Attachment) Name(filename string) Attachment {
	a.Filename = filename
	if a.MediaType == "" || a.MediaType == "application/octet-stream" {
		if guessed := guessMediaType(filename); guessed != "application/octet-stream" {
			a.MediaType = guessed
		}
	}

	return a
}

// ContentType overrides the attachment's MIME media type.
func (a Attachment) ContentType(mediaType string) Attachment {
	a.MediaType = mediaType

	return a
}

// resolve materializes Path, Storage, and Upload attachments into Base64.
func (a *Attachment) resolve(ctx context.Context, basePath string) error {
	switch a.Kind {
	case AttachmentBase64, AttachmentURL:
		if a.MediaType == "" {
			a.MediaType = "application/octet-stream"
		}
		return nil
	case AttachmentPath:
		p := a.Path
		if !filepath.IsAbs(p) && basePath != "" {
			p = filepath.Join(basePath, p)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("ai: reading attachment %q: %w", a.Path, err)
		}
		if a.MediaType == "" {
			a.MediaType = guessMediaType(p)
		}
		a.sourceKind = AttachmentPath
		a.Kind = AttachmentBase64
		a.Data = base64.StdEncoding.EncodeToString(raw)
		return nil
	case AttachmentStorage:
		disk := storage.From(ctx)
		if a.Disk != "" {
			disk = disk.Disk(a.Disk)
		}
		raw, err := disk.Get(ctx, a.Path)
		if err != nil {
			return fmt.Errorf("ai: reading storage attachment %q: %w", a.Path, err)
		}
		if a.MediaType == "" {
			a.MediaType = guessMediaType(a.Path)
		}
		a.sourceKind = AttachmentStorage
		a.Kind = AttachmentBase64
		a.Data = base64.StdEncoding.EncodeToString(raw)
		return nil
	case AttachmentUpload:
		if a.upload == nil && a.Path == "" {
			return fmt.Errorf("ai: upload attachment is nil")
		}
		path := a.Path
		if a.upload != nil {
			path = a.upload.Path()
			if a.MediaType == "" {
				a.MediaType = a.upload.ContentType()
			}
			if a.Filename == "" {
				a.Filename = a.upload.Name
			}
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("ai: reading uploaded file %q: %w", a.Filename, err)
		}
		a.Kind = AttachmentBase64
		a.Data = base64.StdEncoding.EncodeToString(raw)
		a.upload = nil
		return nil
	default:
		return fmt.Errorf("ai: unsupported attachment kind %q", a.Kind)
	}
}

// forPersistence returns the reference that a resolved file was read from. A
// file on the default disk records that disk's name, so changing the default
// later doesn't change which file a stored message refers to.
func (a Attachment) forPersistence(ctx context.Context) Attachment {
	if a.sourceKind == AttachmentStorage && a.Disk == "" {
		a.Disk = config.From(ctx).Filesystems.Default
	}
	if a.sourceKind == AttachmentPath || a.sourceKind == AttachmentStorage {
		a.Kind = a.sourceKind
		a.Data = ""
		a.sourceKind = ""
	}
	return a
}

// IsImage reports whether the attachment has an image/* media type.
func (a Attachment) IsImage() bool {
	return strings.HasPrefix(mimeTypeEssence(a.MediaType), "image/")
}

func guessMediaType(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".pdf":
		return "application/pdf"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".m4a":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	case ".txt":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".md":
		return "text/markdown"
	}
	if guessed := mime.TypeByExtension(ext); guessed != "" {
		mediaType, _, _ := strings.Cut(guessed, ";")
		return mediaType
	}

	return "application/octet-stream"
}

// PartKind identifies the variant carried by a [ContentPart].
type PartKind string

const (
	PartText       PartKind = "text"
	PartReasoning  PartKind = "reasoning"
	PartAttachment PartKind = "attachment"
	PartToolCall   PartKind = "tool_call"
	PartToolResult PartKind = "tool_result"
	PartReplay     PartKind = "replay"
)

// ContentPart is one typed block inside a [Message].
type ContentPart struct {
	Kind       PartKind     `json:"kind"`
	Text       string       `json:"text,omitzero"`
	Attachment *Attachment  `json:"attachment,omitzero"`
	ToolCall   *ToolCall    `json:"tool_call,omitzero"`
	ToolResult *ToolResult  `json:"tool_result,omitzero"`
	Replay     *ReplayBlock `json:"replay,omitzero"`
}

// TextPart returns a plain text [ContentPart].
func TextPart(text string) ContentPart { return ContentPart{Kind: PartText, Text: text} }

// ReasoningPart returns a reasoning/thinking [ContentPart].
func ReasoningPart(text string) ContentPart { return ContentPart{Kind: PartReasoning, Text: text} }

// AttachmentPart wraps an [Attachment] as a [ContentPart].
func AttachmentPart(att Attachment) ContentPart {
	return ContentPart{Kind: PartAttachment, Attachment: &att}
}

// ToolCallPart wraps a [ToolCall] as a [ContentPart].
func ToolCallPart(call ToolCall) ContentPart {
	return ContentPart{Kind: PartToolCall, ToolCall: &call}
}

// ToolResultPart wraps a [ToolResult] as a [ContentPart].
func ToolResultPart(result ToolResult) ContentPart {
	return ContentPart{Kind: PartToolResult, ToolResult: &result}
}

// ReplayPart wraps a provider-opaque [ReplayBlock] as a [ContentPart].
func ReplayPart(block ReplayBlock) ContentPart {
	return ContentPart{Kind: PartReplay, Replay: &block}
}

// Message is one turn in a conversation history.
type Message struct {
	Role  Role          `json:"role"`
	Parts []ContentPart `json:"parts"`
}

// SystemMessage constructs a system-role message.
func SystemMessage(text string) Message {
	return Message{Role: RoleSystem, Parts: []ContentPart{TextPart(text)}}
}

// UserMessage constructs a user-role message with optional attachments.
func UserMessage(text string, attachments ...Attachment) Message {
	parts := make([]ContentPart, 0, 1+len(attachments))
	if text != "" || len(attachments) == 0 {
		parts = append(parts, TextPart(text))
	}
	for _, att := range attachments {
		parts = append(parts, AttachmentPart(att))
	}

	return Message{Role: RoleUser, Parts: parts}
}

// AssistantMessage constructs an assistant-role message with plain text.
func AssistantMessage(text string) Message {
	return Message{Role: RoleAssistant, Parts: []ContentPart{TextPart(text)}}
}

// ToolMessage constructs a tool-role message carrying one or more tool results.
func ToolMessage(results ...ToolResult) Message {
	parts := make([]ContentPart, 0, len(results))
	for _, res := range results {
		parts = append(parts, ToolResultPart(res))
	}

	return Message{Role: RoleTool, Parts: parts}
}

// Text concatenates all text parts in m.
func (m Message) Text() string {
	var b strings.Builder
	for _, part := range m.Parts {
		if part.Kind == PartText {
			b.WriteString(part.Text)
		}
	}

	return b.String()
}

// Reasoning concatenates all reasoning parts in m.
func (m Message) Reasoning() string {
	var b strings.Builder
	for _, part := range m.Parts {
		if part.Kind == PartReasoning {
			b.WriteString(part.Text)
		}
	}

	return b.String()
}

// ToolCalls returns every tool call inside an assistant message.
func (m Message) ToolCalls() []ToolCall {
	var calls []ToolCall
	for _, part := range m.Parts {
		if part.Kind == PartToolCall && part.ToolCall != nil {
			calls = append(calls, *part.ToolCall)
		}
	}

	return calls
}

// ToolResults returns every tool result inside a tool message.
func (m Message) ToolResults() []ToolResult {
	var results []ToolResult
	for _, part := range m.Parts {
		if part.Kind == PartToolResult && part.ToolResult != nil {
			results = append(results, *part.ToolResult)
		}
	}

	return results
}

func cloneMessages(messages []Message) []Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]Message, len(messages))
	for i, msg := range messages {
		out[i] = Message{
			Role:  msg.Role,
			Parts: append([]ContentPart(nil), msg.Parts...),
		}
	}

	return out
}

func resolveMessageAttachments(ctx context.Context, messages []Message, basePath string) error {
	for i := range messages {
		for j := range messages[i].Parts {
			if messages[i].Parts[j].Kind == PartAttachment && messages[i].Parts[j].Attachment != nil {
				att := *messages[i].Parts[j].Attachment
				if err := att.resolve(ctx, basePath); err != nil {
					return err
				}
				messages[i].Parts[j].Attachment = &att
			}
		}
	}

	return nil
}

// resolveStoredAttachments resolves the attachments of messages loaded from a
// stored conversation. It replaces each file that no longer exists with a note,
// so one deleted file doesn't fail every later turn.
func resolveStoredAttachments(ctx context.Context, messages []Message, basePath string) error {
	for i := range messages {
		for j, part := range messages[i].Parts {
			if part.Kind != PartAttachment || part.Attachment == nil {
				continue
			}

			att := *part.Attachment
			err := att.resolve(ctx, basePath)
			if errors.Is(err, fs.ErrNotExist) {
				name := cmp.Or(att.Filename, "file")
				scope.Logger(ctx).WarnContext(telemetry.LoggingError(ctx, err), "a stored conversation's attachment no longer exists", "attachment", name, "error", err)
				messages[i].Parts[j] = ContentPart{
					Kind: PartText,
					Text: fmt.Sprintf("[The attachment `%s` is no longer available.]", name),
				}
				continue
			}
			if err != nil {
				return err
			}
			messages[i].Parts[j].Attachment = &att
		}
	}

	return nil
}

func mustMarshalRaw(v any) jsontext.Value {
	b, err := json.Marshal(v)
	if err != nil {
		return jsontext.Value("null")
	}

	return jsontext.Value(b)
}
