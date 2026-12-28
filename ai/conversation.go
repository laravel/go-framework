package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/schema"
	"go.laravel.com/str"
)

const (
	conversationsTable        = "agent_conversations"
	conversationMessagesTable = "agent_conversation_messages"
	// pruneChunk is how many conversations one prune statement deletes, within
	// every database's limit on placeholders.
	pruneChunk = 1000
)

// ConversationID uniquely identifies a persisted agent conversation.
type ConversationID string

// NewConversationID generates a new time-ordered UUIDv7 [ConversationID].
func NewConversationID() ConversationID {
	return ConversationID(str.UUID7())
}

// String returns the raw conversation ID string.
func (id ConversationID) String() string { return string(id) }

// Owner identifies who owns a stored conversation for access control.
type Owner struct {
	UserID string
}

// OwnerFor creates an [Owner] from a string or integer user ID.
func OwnerFor[ID ~string | ~int | ~int64 | ~uint | ~uint64](id ID) Owner {
	return Owner{UserID: fmt.Sprint(id)}
}

// OwnerForUser creates an [Owner] from an authenticated [auth.Authenticatable].
func OwnerForUser(user auth.Authenticatable) Owner {
	if user == nil {
		return Owner{}
	}
	return Owner{UserID: user.AuthIdentifier()}
}

// OwnerFromContext returns an [Owner] for the signed-in user in ctx, or an
// empty [Owner] if no user is authenticated.
func OwnerFromContext(ctx context.Context) Owner {
	return Owner{UserID: auth.ID(ctx)}
}

// Conversation is a stored row in the `agent_conversations` table.
type Conversation struct {
	ID           ConversationID `db:"id" json:"id"`
	UserID       *string        `db:"user_id" json:"user_id,omitzero"`
	Agent        string         `db:"agent" json:"agent"`
	Title        string         `db:"title" json:"title"`
	PendingState *string        `db:"pending_state" json:"-"`
	CreatedAt    time.Time      `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time      `db:"updated_at" json:"updated_at"`
}

// DefaultMaxConversationMessages is the default number of recent messages
// loaded when resuming a stored conversation.
const DefaultMaxConversationMessages = 100

// MessageStatus records the outcome status of a stored conversation message.
type MessageStatus string

const (
	MessageStatusCompleted        MessageStatus = "completed"
	MessageStatusAwaitingApproval MessageStatus = "awaiting_approval"
	MessageStatusFailed           MessageStatus = "failed"
)

// ConversationMessage is a stored row in `agent_conversation_messages`.
type ConversationMessage struct {
	ID             string         `db:"id" json:"id"`
	ConversationID ConversationID `db:"conversation_id" json:"conversation_id"`
	UserID         *string        `db:"user_id" json:"user_id,omitzero"`
	Agent          string         `db:"agent" json:"agent"`
	Role           Role           `db:"role" json:"role"`
	Status         MessageStatus  `db:"status" json:"status,omitzero"`
	Content        string         `db:"content" json:"content"`
	Parts          string         `db:"parts" json:"parts"`
	Attachments    *string        `db:"attachments" json:"attachments,omitzero"`
	ToolCalls      *string        `db:"tool_calls" json:"tool_calls,omitzero"`
	ToolResults    *string        `db:"tool_results" json:"tool_results,omitzero"`
	Usage          *string        `db:"usage" json:"usage,omitzero"`
	Meta           *string        `db:"meta" json:"meta,omitzero"`
	CreatedAt      time.Time      `db:"created_at" json:"created_at"`
	UpdatedAt      time.Time      `db:"updated_at" json:"updated_at"`
}

// CreateTables creates the `agent_conversations` and
// `agent_conversation_messages` tables used for persistent conversations and
// human-in-the-loop approval pauses. Register it in your migrations:
//
//	{Name: "2026_01_01_000000_create_ai_tables", Run: ai.CreateTables}
func CreateTables(ctx context.Context) error {
	err := schema.Create(ctx, conversationsTable, func(table *schema.Blueprint) {
		table.String("id").Length(36).Primary()
		table.String("user_id").Nullable()
		table.String("agent")
		table.String("title")
		table.LongText("pending_state").Nullable()
		table.Timestamp("created_at")
		table.Timestamp("updated_at")

		table.Index("user_id", "updated_at")
		table.Index("updated_at")
	})
	if err != nil {
		return err
	}

	return schema.Create(ctx, conversationMessagesTable, func(table *schema.Blueprint) {
		table.String("id").Length(36).Primary()
		table.String("conversation_id").Length(36)
		table.String("user_id").Nullable()
		table.String("agent")
		table.String("role").Length(24)
		table.String("status").Length(24).Default(string(MessageStatusCompleted))
		table.LongText("content")
		table.LongText("parts")
		table.LongText("attachments").Nullable()
		table.LongText("tool_calls").Nullable()
		table.LongText("tool_results").Nullable()
		table.LongText("usage").Nullable()
		table.LongText("meta").Nullable()
		table.Timestamp("created_at")
		table.Timestamp("updated_at")

		table.Index("conversation_id", "created_at")
		table.Index("user_id")
	})
}

// pausedApprovalState is persisted on a paused turn (either in
// agent_conversations.pending_state or in an ApprovalToken).
type pausedApprovalState struct {
	Agent          string            `json:"agent"`
	ConversationID ConversationID    `json:"conversation_id,omitzero"`
	AssistantID    string            `json:"assistant_id,omitzero"`
	Messages       []Message         `json:"messages"`
	Pending        []PendingApproval `json:"pending"`
	Children       []pausedAgent     `json:"children,omitzero"`
	HasRunTools    bool              `json:"has_run_tools,omitzero"`
	FailoverIndex  int               `json:"failover_index,omitzero"`
	StepNumber     int               `json:"step_number"`
	Steps          []Step            `json:"steps,omitzero"`
	Usage          Usage             `json:"usage"`
	AutoApproved   []string          `json:"auto_approved,omitzero"`
	Provider       string            `json:"provider,omitzero"`
	Model          string            `json:"model,omitzero"`
}

// ApprovalToken is a sealed, authenticated snapshot of a paused turn awaiting
// human tool approval. Persist it in a workflow, database row, or client state
// and resume with Pending.ContinueWith(token, decisions). Tokens are encrypted
// and authenticated with the application key (APP_KEY), so any tampering is
// rejected with [*ApprovalMismatchError].
type ApprovalToken struct {
	Data string `json:"data"`
}

// ParseApprovalToken wraps a previously serialized token string as an
// [ApprovalToken]. Cryptographic verification runs when ContinueWith resumes
// the turn.
func ParseApprovalToken(raw string) ApprovalToken {
	return ApprovalToken{Data: strings.TrimSpace(raw)}
}

// MarshalText encodes the sealed token string.
func (t ApprovalToken) MarshalText() ([]byte, error) { return []byte(t.Data), nil }

// UnmarshalText decodes the sealed token string from text or JSON.
func (t *ApprovalToken) UnmarshalText(text []byte) error {
	t.Data = strings.TrimSpace(string(text))
	return nil
}

// IsZero reports whether the token is empty.
func (t ApprovalToken) IsZero() bool { return t.Data == "" }

func encodeApprovalToken(ctx context.Context, state pausedApprovalState) (ApprovalToken, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return ApprovalToken{}, fmt.Errorf("ai: encoding approval token: %w", err)
	}
	sealed, err := crypt.EncryptString(ctx, string(raw))
	if err != nil {
		return ApprovalToken{}, fmt.Errorf("ai: sealing approval token (ensure APP_KEY is set): %w", err)
	}
	return ApprovalToken{Data: sealed}, nil
}

func decodeApprovalToken(ctx context.Context, token ApprovalToken) (pausedApprovalState, error) {
	if token.IsZero() {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "empty approval token"}
	}
	plain, err := crypt.DecryptString(ctx, token.Data)
	if err != nil {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "invalid or tampered approval token"}
	}
	var state pausedApprovalState
	if err := json.Unmarshal([]byte(plain), &state); err != nil {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "invalid approval token payload"}
	}
	if len(state.Pending) == 0 {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "approval token has no pending tool calls"}
	}
	return state, nil
}

// ConversationStore reads and manages persisted conversations in the database.
type ConversationStore struct{}

// Conversations returns the database-backed [ConversationStore].
func Conversations() ConversationStore { return ConversationStore{} }

// Find loads a conversation by ID. When owner is non-empty, ownership is
// enforced and mismatches return [*ConversationNotFoundError] (HTTP 404).
func (ConversationStore) Find(ctx context.Context, id ConversationID, owner ...Owner) (Conversation, error) {
	row, err := db.Table(conversationsTable).WhereEq("id", string(id)).First[Conversation](ctx)
	if err != nil {
		if db.IsNotFound(err) {
			return Conversation{}, &ConversationNotFoundError{ID: id}
		}
		return Conversation{}, err
	}
	if len(owner) > 0 && owner[0].UserID != "" {
		if row.UserID == nil || *row.UserID != owner[0].UserID {
			return Conversation{}, &ConversationNotFoundError{ID: id}
		}
	}

	return row, nil
}

// ListFor returns conversations owned by owner ordered most-recently-updated first.
func (ConversationStore) ListFor(ctx context.Context, owner Owner, limit int) ([]Conversation, error) {
	q := db.Table(conversationsTable).
		WhereEq("user_id", owner.UserID).
		OrderByDesc("updated_at")
	if limit > 0 {
		q = q.Limit(limit)
	}
	return q.Get[Conversation](ctx)
}

// Messages loads all stored messages of a conversation in chronological order.
func (ConversationStore) Messages(ctx context.Context, id ConversationID, owner ...Owner) ([]Message, error) {
	if _, err := (ConversationStore{}).Find(ctx, id, owner...); err != nil {
		return nil, err
	}
	rows, err := db.Table(conversationMessagesTable).
		WhereEq("conversation_id", string(id)).
		OrderBy("created_at").
		OrderBy("id").
		Get[ConversationMessage](ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rows))
	for _, row := range rows {
		msg, err := decodeStoredMessage(row)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}

	return out, nil
}

// RecentMessages loads the most recent limit messages of a conversation in
// chronological order (defaulting to [DefaultMaxConversationMessages] when
// limit <= 0) and drops any leading orphaned tool-result messages if the window
// boundary splits a tool-call pair.
func (ConversationStore) RecentMessages(ctx context.Context, id ConversationID, limit int, owner ...Owner) ([]Message, error) {
	if _, err := (ConversationStore{}).Find(ctx, id, owner...); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultMaxConversationMessages
	}
	rows, err := db.Table(conversationMessagesTable).
		WhereEq("conversation_id", string(id)).
		OrderByDesc("created_at").
		OrderByDesc("id").
		Limit(limit).
		Get[ConversationMessage](ctx)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)

	out := make([]Message, 0, len(rows))
	for _, row := range rows {
		msg, err := decodeStoredMessage(row)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return trimLeadingOrphanToolMessages(out), nil
}

func trimLeadingOrphanToolMessages(messages []Message) []Message {
	first := 0
	for first < len(messages) && messages[first].Role == RoleTool {
		first++
	}
	if first == 0 {
		return messages
	}
	return messages[first:]
}

// Delete deletes a conversation and all of its messages.
func (ConversationStore) Delete(ctx context.Context, id ConversationID, owner ...Owner) error {
	if _, err := (ConversationStore{}).Find(ctx, id, owner...); err != nil {
		return err
	}
	if _, err := db.Table(conversationMessagesTable).WhereEq("conversation_id", string(id)).Delete(ctx); err != nil {
		return err
	}
	_, err := db.Table(conversationsTable).WhereEq("id", string(id)).Delete(ctx)
	return err
}

// PruneConversations deletes conversations (and their messages) whose
// `updated_at` is older than olderThan. Returns the number of deleted
// conversations.
func PruneConversations(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := scope.Now(ctx).Add(-olderThan)
	writer := db.Writer(ctx)
	var deleted int64
	for {
		ids, err := db.Table(conversationsTable).
			Where("updated_at", "<", cutoff).
			OrderBy("updated_at").
			Limit(pruneChunk).
			Pluck[string](writer, "id")
		if err != nil || len(ids) == 0 {
			return deleted, err
		}
		var pageDeleted int64
		err = db.Transaction(writer, func(ctx context.Context) error {
			if _, err := db.Table(conversationMessagesTable).WhereIn("conversation_id", ids).Delete(ctx); err != nil {
				return err
			}
			n, err := db.Table(conversationsTable).WhereIn("id", ids).Delete(ctx)
			pageDeleted = n

			return err
		})
		if err != nil {
			return deleted, err
		}
		deleted += pageDeleted
	}
}

func decodeStoredMessage(row ConversationMessage) (Message, error) {
	if row.Parts != "" {
		var parts []ContentPart
		if err := json.Unmarshal([]byte(row.Parts), &parts); err == nil {
			return Message{Role: row.Role, Parts: parts}, nil
		}
	}
	return Message{Role: row.Role, Parts: []ContentPart{TextPart(row.Content)}}, nil
}

func createConversationRow(ctx context.Context, id ConversationID, owner *Owner, agentName, title string) error {
	now := scope.Now(ctx)
	if title == "" {
		title = "New conversation"
	}

	var userID any
	if owner != nil && owner.UserID != "" {
		userID = owner.UserID
	}
	return db.Table(conversationsTable).Insert(ctx, db.Values{
		"id":         string(id),
		"user_id":    userID,
		"agent":      agentName,
		"title":      str.Take(title, 120),
		"created_at": now,
		"updated_at": now,
	})
}

func appendConversationMessages(
	ctx context.Context,
	id ConversationID,
	owner *Owner,
	agentName string,
	messages []Message,
	usage Usage,
	meta map[string]any,
	status MessageStatus,
) (string, error) {
	if status == "" {
		status = MessageStatusCompleted
	}
	now := scope.Now(ctx)
	var userID any
	if owner != nil && owner.UserID != "" {
		userID = owner.UserID
	}
	usageRaw := mustMarshalRaw(usage)
	var metaRaw any
	if len(meta) > 0 {
		metaRaw = string(mustMarshalRaw(meta))
	}

	// Record turn usage only on the final assistant row so summing usage across
	// agent_conversation_messages does not multiply token counts by message count.
	lastAssistantIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == RoleAssistant {
			lastAssistantIdx = i
			break
		}
	}

	var assistantID string
	for i, msg := range messages {
		parts := persistedParts(ctx, msg.Parts)
		partsRaw := mustMarshalRaw(parts)
		var callsRaw, resultsRaw, attRaw, rowUsage any
		if i == lastAssistantIdx && usage.TotalTokens() > 0 {
			rowUsage = string(usageRaw)
		}
		if calls := msg.ToolCalls(); len(calls) > 0 {
			callsRaw = string(mustMarshalRaw(calls))
		}
		if results := msg.ToolResults(); len(results) > 0 {
			resultsRaw = string(mustMarshalRaw(results))
		}
		var atts []Attachment
		for _, p := range parts {
			if p.Kind == PartAttachment && p.Attachment != nil {
				a := *p.Attachment
				// Avoid duplicating huge inline base64 blobs into the attachments summary column.
				a.Data = ""
				atts = append(atts, a)
			}
		}
		if len(atts) > 0 {
			attRaw = string(mustMarshalRaw(atts))
		}

		// Preserve monotonic ordering across messages written in the same turn.
		ts := now.Add(time.Duration(i) * time.Microsecond)
		rowStatus := MessageStatusCompleted
		if i == lastAssistantIdx {
			rowStatus = status
		}
		messageID := str.UUID7()
		err := db.Table(conversationMessagesTable).Insert(ctx, db.Values{
			"id":              messageID,
			"conversation_id": string(id),
			"user_id":         userID,
			"agent":           agentName,
			"role":            string(msg.Role),
			"status":          string(rowStatus),
			"content":         msg.Text(),
			"parts":           string(partsRaw),
			"attachments":     attRaw,
			"tool_calls":      callsRaw,
			"tool_results":    resultsRaw,
			"usage":           rowUsage,
			"meta":            metaRaw,
			"created_at":      ts,
			"updated_at":      ts,
		})
		if err != nil {
			return assistantID, err
		}
		if msg.Role == RoleAssistant {
			assistantID = messageID
		}
	}

	_, err := db.Table(conversationsTable).
		WhereEq("id", string(id)).
		Update(ctx, db.Values{"updated_at": now})
	return assistantID, err
}

// persistedParts returns parts with each file read from a path or a storage
// disk replaced by a reference to it, so stored messages don't hold its bytes.
func persistedParts(ctx context.Context, parts []ContentPart) []ContentPart {
	var out []ContentPart
	for i, p := range parts {
		if p.Kind == PartAttachment && p.Attachment != nil &&
			(p.Attachment.sourceKind == AttachmentPath || p.Attachment.sourceKind == AttachmentStorage) {
			if out == nil {
				out = append([]ContentPart(nil), parts...)
			}
			a := p.Attachment.forPersistence(ctx)
			out[i].Attachment = &a
		}
	}
	if out != nil {
		return out
	}
	return parts
}

func markAssistantStatus(ctx context.Context, id ConversationID, assistantID string, status MessageStatus) error {
	if assistantID == "" {
		return nil
	}

	_, err := db.Table(conversationMessagesTable).
		WhereEq("conversation_id", string(id)).
		WhereEq("id", assistantID).
		Update(ctx, db.Values{
			"status":     string(status),
			"updated_at": scope.Now(ctx),
		})
	return err
}

func saveConversationPendingState(ctx context.Context, id ConversationID, previous *string, state pausedApprovalState) error {
	state.Messages = cloneMessages(state.Messages)
	for i := range state.Messages {
		state.Messages[i].Parts = persistedParts(ctx, state.Messages[i].Parts)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return replaceConversationPendingState(ctx, id, previous, new(string(raw)))
}

func replaceConversationPendingState(ctx context.Context, id ConversationID, previous, next *string) error {
	q := db.Table(conversationsTable).WhereEq("id", string(id))
	if previous == nil {
		q = q.WhereNull("pending_state")
	} else {
		q = q.WhereEq("pending_state", *previous)
	}
	n, err := q.Update(ctx, db.Values{"pending_state": next, "updated_at": scope.Now(ctx)})
	if err != nil {
		return err
	}
	if n == 0 {
		return &ApprovalMismatchError{Message: "the pending tool approvals have changed"}
	}
	return nil
}

func (conv Conversation) pendingApproval(ctx context.Context) (pausedApprovalState, error) {
	if conv.PendingState == nil || strings.TrimSpace(*conv.PendingState) == "" {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "conversation has no pending tool approvals"}
	}
	var state pausedApprovalState
	if err := json.Unmarshal([]byte(*conv.PendingState), &state); err != nil {
		return pausedApprovalState{}, fmt.Errorf("ai: decoding pending conversation state: %w", err)
	}
	if len(state.Pending) == 0 {
		return pausedApprovalState{}, &ApprovalMismatchError{Message: "conversation has no pending tool approvals"}
	}

	// Older pauses didn't store the assistant ID. Only use an unambiguous match.
	if state.AssistantID == "" {
		ids, err := db.Table(conversationMessagesTable).
			WhereEq("conversation_id", string(conv.ID)).
			WhereEq("role", string(RoleAssistant)).
			WhereEq("status", string(MessageStatusAwaitingApproval)).
			Limit(2).Pluck[string](ctx, "id")
		if err != nil {
			return pausedApprovalState{}, err
		}
		if len(ids) == 1 {
			state.AssistantID = ids[0]
		}
	}
	return state, nil
}

func defaultConversationTitle(prompt string) string {
	s := strings.TrimSpace(prompt)
	if s == "" {
		return "New conversation"
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}

	return str.Take(s, 80)
}

func hasDatabaseScope(ctx context.Context) bool {
	app, ok := scope.Find[interface{ DB() *db.DB }](ctx)
	return ok && app.DB() != nil
}
