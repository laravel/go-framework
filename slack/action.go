package slack

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/queue"

	"github.com/laravel/go-framework/internal/scope"
)

// An Action is what a [Button] or menu does when someone uses it: a type
// whose fields are the action's data, with a Handle method that does the
// work:
//
//	type Refund struct {
//		InvoiceID int64 `json:"invoice_id"`
//	}
//
//	func (a Refund) Handle(ctx context.Context, interaction *slack.Interaction) error {
//		// Check that interaction.UserID may refund, then refund the invoice...
//
//		return interaction.Update(ctx, slack.Message{Text: slack.Markdownf("Invoice #%d refunded", a.InvoiceID)})
//	}
//
// The application lists a value of each action type in
// laravel.Options.SlackActions, such as actions.Refund{}. The action's
// fields travel inside the message as JSON, so Slack sends them back with
// each click. Keep them to IDs: a button holds 2,000 characters and a menu
// option 150. Anyone who can see the message can use it, so check in
// Handle that the person who clicked may do what the action does.
//
// Slack sends the action's name back with each click. It's the type's
// package path and name, such as app/actions.Refund, or what an
// ActionName() string method returns. Renaming it breaks the buttons in
// messages already sent.
type Action interface {
	// Handle runs the action for the interaction, in a queued job. An
	// error fails the job, and a queue.Release retries it.
	Handle(ctx context.Context, interaction *Interaction) error
}

// An Interaction is the person who used a button or menu, where, and the
// reply that goes back to them. An action receives it in Handle. Its
// replies go through a URL that Slack sends with each click, which works
// for 30 minutes and five replies.
type Interaction struct {
	// UserID is the Slack ID of the user who clicked, as in U0123ABC.
	UserID string `json:"user_id"`
	// TeamID is the Slack ID of the user's workspace, as in T0123ABC.
	TeamID string `json:"team_id,omitzero"`
	// ChannelID is the channel the message is in, and MessageTS is the
	// message's timestamp, its ts. Together they name the message that
	// holds the button or menu.
	ChannelID string `json:"channel_id"`
	MessageTS string `json:"message_ts"`
	// SelectedUser is the user picked from a [UsersSelect].
	SelectedUser string `json:"selected_user,omitzero"`
	// SelectedConversation is the conversation picked from a
	// [ConversationsSelect].
	SelectedConversation string `json:"selected_conversation,omitzero"`

	responseURL string
}

// Reply posts a message that only the user who clicked can see. It fails
// when the message breaks Slack's limits, or Slack refuses the reply, such
// as after 30 minutes.
func (i *Interaction) Reply(ctx context.Context, message Message) error {
	return i.respond(ctx, Replied, message, `{"response_type":"ephemeral","replace_original":false,`)
}

// Update replaces the message that holds the button or menu.
func (i *Interaction) Update(ctx context.Context, message Message) error {
	return i.respond(ctx, Updated, message, `{"replace_original":true,`)
}

// Delete deletes the message that holds the button or menu.
func (i *Interaction) Delete(ctx context.Context) error {
	if i.record(ctx, Deleted, Message{}) {
		return nil
	}

	return i.post(ctx, []byte(`{"delete_original":true}`))
}

func (i *Interaction) respond(ctx context.Context, kind Response, message Message, options string) error {
	if err := message.Validate(); err != nil {
		return err
	}
	if i.record(ctx, kind, message) {
		return nil
	}
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}

	return i.post(ctx, append([]byte(options), body[1:]...))
}

// record gives the response to the application's recorder, such as a
// test's fake, and reports whether there was one. A test may then call an
// action's Handle with an Interaction of its own, which has no response
// URL.
func (i *Interaction) record(ctx context.Context, kind Response, message Message) bool {
	recorder, ok := from(ctx, "slack.Interaction").recorder.Get()
	if !ok {
		return false
	}
	recorder.Record(Post{Route: Route{Channel: i.ChannelID}, Message: message, Response: kind})

	return true
}

// post posts to the response URL, which is a secret, so no error holds the
// HTTP client's error, which names it.
func (i *Interaction) post(ctx context.Context, body []byte) error {
	if i.responseURL == "" {
		return errors.New("slack: the interaction has no response URL to reply to")
	}
	res, err := client(config.From(ctx).Slack).Body(body, "application/json; charset=utf-8").Post(ctx, i.responseURL)
	if err != nil {
		return errors.New("slack: couldn't send the reply to Slack: no response arrived")
	}
	if !res.Successful() {
		return fmt.Errorf("slack: Slack refused the reply with HTTP %d: %s", res.Status, res.Text())
	}

	return nil
}

// A QueuedAction is an action on its way to the queue: its name in the
// clear, the action and interaction as JSON, which [Bot.Run] takes back,
// and the job options the action gives with a JobOptions method, such as
// its queue and tries.
type QueuedAction struct {
	Action  string
	Data    []byte
	Options queue.Options
}

// QueueFunc pushes a queued action to the queue, as [Options.Queue].
type QueueFunc func(ctx context.Context, action QueuedAction) error

// stored is a queued action's data.
type stored struct {
	Action      jsontext.Value `json:"action"`
	Interaction Interaction    `json:"interaction"`
	ResponseURL string         `json:"response_url,omitzero"`
}

// Run runs an action that the interactions handler queued. The queue's
// worker calls it. An action that's no longer registered, or whose fields
// no longer decode, fails the job for good.
func (b *Bot) Run(ctx context.Context, name string, data []byte) error {
	var s stored
	if err := json.Unmarshal(data, &s); err != nil {
		return queue.Fail(fmt.Errorf("slack: the queued action %s doesn't decode: %w", name, err))
	}
	action, err := b.decode(name, s.Action)
	if err != nil {
		return queue.Fail(err)
	}
	interaction := s.Interaction
	interaction.responseURL = s.ResponseURL

	return action.Handle(ctx, &interaction)
}

// decode returns the registered action named name, from its JSON.
func (b *Bot) decode(name string, data []byte) (Action, error) {
	typ, ok := b.actions[name]
	if !ok {
		return nil, fmt.Errorf("slack: there's no action named %s: add a value of its type to laravel.Options.SlackActions", name)
	}
	elem := typ
	if typ.Kind() == reflect.Pointer {
		elem = typ.Elem()
	}
	ptr := reflect.New(elem)
	if err := json.Unmarshal(data, ptr.Interface()); err != nil {
		return nil, fmt.Errorf("slack: the action %s doesn't decode; did its fields change after the message was sent? %w", name, err)
	}
	if typ.Kind() == reflect.Pointer {
		return ptr.Interface().(Action), nil
	}

	return ptr.Elem().Interface().(Action), nil
}

// Interactions receives Slack's interaction requests. Point your Slack
// app's Request URL at a route to it, in your API routes:
//
//	route.Handle("POST /slack/interactions", slack.Interactions{})
//
// It checks each request's signature with SLACK_SIGNING_SECRET, and
// refuses requests more than five minutes old with a 401. It queues the
// [Action] behind the button or menu that was used, then answers straight
// away, because Slack waits only three seconds. A click without an
// action, such as on a link button, gets an answer and nothing else. So
// does an action that's no longer registered or whose fields no longer
// decode, which it logs as a warning. A malformed payload gets a 400, and a
// missing signing secret or a job that can't be queued a 500.
type Interactions struct{}

// ServeHTTP answers one interaction request.
func (Interactions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	bot := from(ctx, "slack.Interactions")
	secret := config.From(ctx).Slack.SigningSecret
	if secret == "" {
		bot.logger.ErrorContext(ctx, "Slack interactions need a signing secret: set SLACK_SIGNING_SECRET")
		http.Error(w, "Server Error", http.StatusInternalServerError)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		return
	}
	if !verify(ctx, secret, r.Header, body) {
		http.Error(w, "The request isn't signed by Slack.", http.StatusUnauthorized)
		return
	}

	queued, err := bot.interaction(ctx, body)
	if err != nil {
		http.Error(w, "The Slack interaction payload is malformed.", http.StatusBadRequest)
		return
	}
	if queued != nil {
		if err := bot.dispatch(ctx, *queued); err != nil {
			bot.logger.ErrorContext(ctx, "the Slack action can't be queued", "action", queued.Action, "error", err)
			http.Error(w, "Server Error", http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

// verify checks Slack's v0 signature over the timestamp and the body.
func verify(ctx context.Context, secret string, header http.Header, body []byte) bool {
	timestamp := header.Get("X-Slack-Request-Timestamp")
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || now(ctx).Sub(time.Unix(seconds, 0)).Abs() > 5*time.Minute {
		return false
	}
	signature, ok := strings.CutPrefix(header.Get("X-Slack-Signature"), "v0=")
	sent, err := hex.DecodeString(signature)
	if !ok || err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)

	return hmac.Equal(sent, mac.Sum(nil))
}

// payload is the part of a block_actions payload that actions use.
type payload struct {
	Type string `json:"type"`
	User struct {
		ID     string `json:"id"`
		TeamID string `json:"team_id"`
	} `json:"user"`
	Team *struct {
		ID string `json:"id"`
	} `json:"team"`
	Container *struct {
		ChannelID string `json:"channel_id"`
		MessageTS string `json:"message_ts"`
	} `json:"container"`
	ResponseURL string `json:"response_url"`
	Actions     []struct {
		Type           string `json:"type"`
		ActionID       string `json:"action_id"`
		Value          string `json:"value"`
		SelectedOption *struct {
			Value string `json:"value"`
		} `json:"selected_option"`
		SelectedUser         string `json:"selected_user"`
		SelectedConversation string `json:"selected_conversation"`
	} `json:"actions"`
}

// interaction returns the action that the request's payload names, ready
// to queue, or nil when it names none. It fails for a malformed payload.
func (b *Bot) interaction(ctx context.Context, body []byte) (*QueuedAction, error) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}
	var p payload
	if err := json.Unmarshal([]byte(form.Get("payload")), &p); err != nil {
		return nil, err
	}
	if p.Type != "block_actions" || len(p.Actions) == 0 {
		return nil, nil
	}
	used := p.Actions[0]
	name, rest, ok := strings.Cut(used.ActionID, "#")
	if !ok {
		return nil, nil
	}
	if _, ok := b.actions[name]; !ok {
		b.logger.WarnContext(ctx, "a Slack interaction names an action that isn't registered", "action", name)
		return nil, nil
	}
	value := used.Value
	switch used.Type {
	case "users_select", "conversations_select":
		value = rest
	case "static_select", "overflow":
		value = ""
		if used.SelectedOption != nil {
			value = used.SelectedOption.Value
		}
	}
	if value == "" {
		return nil, nil
	}
	if p.Container == nil || p.Container.ChannelID == "" || p.Container.MessageTS == "" {
		return nil, errors.New("slack: the interaction doesn't name the message that holds the element")
	}
	action, err := b.decode(name, []byte(value))
	if err != nil {
		b.logger.WarnContext(ctx, "a Slack interaction's action couldn't be decoded", "action", name, "error", err)
		return nil, nil
	}
	var options queue.Options
	if with, ok := action.(interface{ JobOptions() queue.Options }); ok {
		options = with.JobOptions()
	}
	team := p.User.TeamID
	if p.Team != nil {
		team = cmp.Or(p.Team.ID, team)
	}
	data, err := json.Marshal(stored{
		Action: jsontext.Value(value),
		Interaction: Interaction{
			UserID:               p.User.ID,
			TeamID:               team,
			ChannelID:            p.Container.ChannelID,
			MessageTS:            p.Container.MessageTS,
			SelectedUser:         used.SelectedUser,
			SelectedConversation: used.SelectedConversation,
		},
		ResponseURL: p.ResponseURL,
	})
	if err != nil {
		return nil, err
	}

	return &QueuedAction{Action: name, Data: data, Options: options}, nil
}

func (b *Bot) dispatch(ctx context.Context, action QueuedAction) error {
	if b.queue == nil {
		return errors.New("slack: Interactions needs Options.Queue, which laravel.New sets")
	}

	return b.queue(ctx, action)
}

// encoded is an action's name and JSON, as a button or menu carries it.
type encoded struct {
	name string
	json string
	err  error
}

func encode(action Action) encoded {
	if action == nil {
		return encoded{err: errors.New("is nil")}
	}
	data, err := json.Marshal(action, json.Deterministic(true))

	return encoded{name: actionName(action), json: string(data), err: err}
}

// actionName is the name Slack sends back for the action: its ActionName,
// or its type's package path and name.
func actionName(action Action) string {
	if named, ok := action.(interface{ ActionName() string }); ok {
		return named.ActionName()
	}
	typ := reflect.TypeOf(action)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.PkgPath() == "" {
		return typ.String()
	}

	return typ.PkgPath() + "." + typ.Name()
}

// actionID names the action and differs between elements in one block,
// which Slack requires, as an FNV-1a hash of the element's kind and what
// it carries.
func actionID(name, kind, carried string) string {
	h := fnv.New32a()
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write([]byte(carried))

	return fmt.Sprintf("%s#%08x", name, h.Sum32())
}

// now returns the current time.
func now(ctx context.Context) time.Time {
	return scope.Now(ctx)
}
