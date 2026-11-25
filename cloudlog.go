package laravel

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"slices"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/cloud"
	"github.com/laravel/go-framework/internal/values"
	"github.com/laravel/go-framework/web"
)

// cloudLines writes the laravel-cloud-socket channel's lines to Laravel
// Cloud's socket, in the JSON of Laravel Classic's Monolog channel: the
// message, the record's attributes as its context, the level as Monolog
// numbers and names it, the environment as its channel, and the request's
// ID, the work, and the context's values as its extra. The line of a
// request that Laravel Cloud's proxy gave a Cloud-Request-ID carries it as
// cloud_request_id.
type cloudLines struct {
	socket  *cloud.Socket
	level   slog.Leveler
	channel string
	// attrs are the attributes that WithAttrs added, each in the groups
	// that were open then.
	attrs  []groupedAttr
	groups []string
}

type groupedAttr struct {
	groups []string
	attr   slog.Attr
}

func newCloudLines(cfg *config.Config, level slog.Leveler) *cloudLines {
	return &cloudLines{socket: cloud.NewSocket(cfg.Cloud.Socket), level: level, channel: string(cfg.App.Env)}
}

func (h *cloudLines) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

func (h *cloudLines) WithAttrs(attrs []slog.Attr) slog.Handler {
	with := *h
	with.attrs = slices.Clone(h.attrs)
	for _, attr := range attrs {
		with.attrs = append(with.attrs, groupedAttr{h.groups, attr})
	}

	return &with
}

func (h *cloudLines) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	with := *h
	with.groups = append(slices.Clone(h.groups), name)

	return &with
}

// Handle writes the record's line. A line that Laravel Cloud's socket
// doesn't take is dropped, which the socket says on standard error.
func (h *cloudLines) Handle(ctx context.Context, record slog.Record) error {
	lineContext := map[string]any{}
	for _, grouped := range h.attrs {
		putAttr(lineContext, grouped.groups, grouped.attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		putAttr(lineContext, h.groups, attr)
		return true
	})

	extra := map[string]any{}
	if id := web.RequestID(ctx); id != "" {
		extra["request_id"] = id
	}
	for _, attr := range slices.Concat(values.Entry(ctx), values.Logged(ctx)) {
		putAttr(extra, nil, attr)
	}

	level, levelName := monologLevel(record.Level)
	line := map[string]any{
		"message":    record.Message,
		"context":    lineContext,
		"level":      level,
		"level_name": levelName,
		"channel":    h.channel,
		"datetime":   record.Time.UTC().Format("2006-01-02T15:04:05.000000+00:00"),
		"extra":      extra,
	}
	if id := cloud.RequestID(ctx); id != "" {
		line["cloud_request_id"] = id
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		return err
	}
	_ = h.socket.Send(append(encoded, '\n'))

	return nil
}

// monologLevel returns the number and name that Monolog gives a level.
func monologLevel(level slog.Level) (int, string) {
	switch {
	case level < slog.LevelInfo:
		return 100, "DEBUG"
	case level < slog.LevelWarn:
		return 200, "INFO"
	case level < slog.LevelError:
		return 300, "WARNING"
	}

	return 400, "ERROR"
}

// putAttr puts attr into object, inside the groups, as an object of its own
// for a group. An empty key, or a group without a name, adds nothing of its
// own.
func putAttr(object map[string]any, groups []string, attr slog.Attr) {
	value := attr.Value.Resolve()
	if attr.Equal(slog.Attr{}) {
		return
	}
	for _, group := range groups {
		inner, ok := object[group].(map[string]any)
		if !ok {
			inner = map[string]any{}
			object[group] = inner
		}
		object = inner
	}

	if value.Kind() == slog.KindGroup {
		if attr.Key != "" {
			groups = []string{attr.Key}
		} else {
			groups = nil
		}
		for _, member := range value.Group() {
			putAttr(object, groups, member)
		}

		return
	}

	object[attr.Key] = jsonValue(value)
}

// jsonValue returns a value as JSON holds it. A duration, an error, or a
// value that JSON can't encode is its text.
func jsonValue(value slog.Value) any {
	switch value.Kind() {
	case slog.KindDuration:
		return value.Duration().String()
	case slog.KindAny:
		if err, ok := value.Any().(error); ok {
			return err.Error()
		}
		if _, err := json.Marshal(value.Any()); err != nil {
			return fmt.Sprint(value.Any())
		}
	}

	return value.Any()
}
