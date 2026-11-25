// Package slack builds Slack messages with Block Kit, posts them as
// notifications, and runs the actions behind their buttons and menus.
//
// Many teams watch Slack for deploys, payments, and alerts, so a
// notification can post there through [Channel]. A [Message] holds blocks,
// such as a [Section] and [Actions]:
//
//	slack.Message{
//		Text: slack.Markdownf("%s was deployed", site.Name),
//		Blocks: []slack.Block{
//			slack.Header{Text: "Deployment finished"},
//			slack.Section{Text: slack.Markdownf("Deployed `%s` to *%s*.", commit, site.Name)},
//			slack.Actions{Elements: []slack.Element{slack.Button{Label: "View deployment", URL: url, Style: slack.Primary}}},
//		},
//	}
//
// Text from your users goes through [Escape] or [Markdownf], so it can't
// mention a whole channel or add links. [Mention], [Link], and [Date]
// build markup. A [Button] or menu may run an [Action] when someone uses
// it, which [Interactions] receives from Slack.
package slack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"

	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/scope"
)

// A Recorder receives what the application would post to Slack, in place
// of Slack, such as slacktest.Fake: notifications' messages, and the
// responses of actions.
type Recorder interface {
	// Record receives one post. Requests may record at the same time.
	Record(post Post)
}

// A Post is a message on its way to Slack, as a [Recorder] receives it:
// a notification's message, or an action's response to the click that ran
// it.
type Post struct {
	// Route is where a notification's message goes. For a response, its
	// Channel is the channel of the message that was clicked.
	Route Route
	// Message is the message, checked against Slack's limits. A response
	// that deletes the message has none.
	Message Message
	// Response is how an action answered its click, or empty for a
	// notification's message.
	Response Response
}

// A Response is how an action answered the click that ran it, as a [Post]
// records it.
type Response string

const (
	// Replied is a message that only the person who clicked sees, from
	// [Interaction.Reply].
	Replied Response = "reply"
	// Updated replaced the clicked message, with [Interaction.Update].
	Updated Response = "update"
	// Deleted deleted the clicked message, with [Interaction.Delete].
	Deleted Response = "delete"
)

// Options describe a [Bot].
type Options struct {
	// Actions are a value of each action type that the application's
	// buttons and menus run, such as actions.Refund{}, so the
	// interactions handler and the queue worker can find an action's type
	// by its name.
	Actions []Action
	// Queue pushes the actions that [Interactions] queues. laravel.New
	// sets it.
	Queue QueueFunc
	// Logger receives a debug line for each message posted. Nil means
	// [slog.Default].
	Logger *slog.Logger
}

// A Bot is the application's Slack app: it posts messages. laravel.New
// builds the application's, and [Channel] posts through the bot of the
// application in its ctx.
type Bot struct {
	recorder fake.Slot[Recorder]
	logger   *slog.Logger
	actions  map[string]reflect.Type
	queue    QueueFunc
}

// New returns the bot that options describe. It fails when an action is
// nil or two action types share a name, and the bot it returns then leaves
// those actions out.
func New(options Options) (*Bot, error) {
	b := &Bot{
		logger:  cmp.Or(options.Logger, slog.Default()),
		actions: map[string]reflect.Type{},
		queue:   options.Queue,
	}
	var errs []error
	for _, action := range options.Actions {
		if action == nil {
			errs = append(errs, errors.New("slack: an action is nil: list a value of each action type, such as actions.Refund{}"))
			continue
		}
		name, typ := actionName(action), reflect.TypeOf(action)
		if other, ok := b.actions[name]; ok && other != typ {
			errs = append(errs, fmt.Errorf("slack: %s and %s are both named %s: give one an ActionName method", other, typ, name))
			continue
		}
		b.actions[name] = typ
	}

	return b, errors.Join(errs...)
}

// Fake makes r receive every post and every action's response in place of
// Slack, from now on, once the bot has checked them. It reports false, and
// changes nothing, when the bot has a fake already. slacktest.New calls it.
func (b *Bot) Fake(r Recorder) bool {
	return b.recorder.Set(r)
}

// from returns the bot of the application that ctx carries. function names
// the exported function that needed it, for the panic.
func from(ctx context.Context, function string) *Bot {
	return scope.Get[interface{ Slack() *Bot }](ctx, function).Slack()
}
