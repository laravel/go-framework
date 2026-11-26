package laravel

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/config"
	"go.laravel.com/internal/cloud"
	"go.laravel.com/internal/symbol"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/terminal"
	"go.laravel.com/internal/values"
	"go.laravel.com/web"
)

// newLogger returns the logger of an application without one of its own,
// which writes to each configured channel, and the outputs that [App.Close]
// closes: the daily channel's files and Laravel Cloud's log writer. Text lines
// on standard error and standard output show requests as short lines in the
// local environment. JSON channels and laravel-cloud-socket write structured
// JSON lines with [slog.NewJSONHandler], UTC timestamps, lowercase levels,
// "message" in place of "msg", and log.With values nested under "context". The
// error lists the channels that are invalid, which the logger leaves out.
func newLogger(cfg *config.Config) (*slog.Logger, io.Closer, error) {
	var (
		textHandlers []slog.Handler
		jsonHandlers []slog.Handler
		outputs      logOutputs
		errs         []error
		listed       = map[string]bool{}
	)
	for _, channel := range cfg.Log.Channels {
		format := cmp.Or(channel.Format, cfg.Log.Format)
		var w io.Writer
		switch {
		case listed[channel.Name]:
			errs = append(errs, fmt.Errorf("log: the %s channel is listed twice", channel.Name))
		case channel.Name == "laravel-cloud-socket":
			// The channel writes JSON whatever the configured format...
			outputs.cloud = newCloudWriter(cfg.Cloud.Socket)
			jsonHandlers = append(jsonHandlers, channelLevels(cfg, channel, newJSONHandler(outputs.cloud, minLevel(cfg, channel))))
		case format != "text" && format != "json":
			errs = append(errs, fmt.Errorf("log: the %s channel's format is %q, which isn't text or json", channel.Name, format))
		case channel.Name == "stderr":
			// Lines go above a command's progress bars, not through them.
			w = terminal.Stderr
		case channel.Name == "stdout":
			w = os.Stdout
		case channel.Name == "daily":
			outputs.files = &dailyFiles{dir: cfg.App.StoragePath("logs"), days: cfg.Log.Days}
			if err := os.MkdirAll(outputs.files.dir, 0o755); err != nil {
				errs = append(errs, fmt.Errorf("log: log files can't be written in %s: %w", outputs.files.dir, err))
			}
			w = outputs.files
		default:
			errs = append(errs, fmt.Errorf("log: %q isn't a log channel: stderr, stdout, daily, or laravel-cloud-socket", channel.Name))
		}
		listed[channel.Name] = true
		if w == nil {
			continue
		}

		var handler slog.Handler
		if format == "json" {
			handler = newJSONHandler(w, minLevel(cfg, channel))
		} else {
			handler = slog.NewTextHandler(w, &slog.HandlerOptions{Level: minLevel(cfg, channel)})
			if cfg.App.Env == config.Local && channel.Name != "daily" {
				handler = requestLines{handler, w, terminal.Detect(w)}
			}
		}
		handler = channelLevels(cfg, channel, handler)
		if channel.Name != "daily" {
			handler = consoleChannel{handler}
		}
		if format == "json" {
			jsonHandlers = append(jsonHandlers, handler)
		} else {
			textHandlers = append(textHandlers, handler)
		}
	}

	var branches []slog.Handler
	if len(textHandlers) > 0 {
		branches = append(branches, newContextHandler(slog.NewMultiHandler(textHandlers...), false))
	}
	if len(jsonHandlers) > 0 {
		branches = append(branches, newContextHandler(slog.NewMultiHandler(jsonHandlers...), true))
	}

	return slog.New(slog.NewMultiHandler(branches...)), outputs, errors.Join(errs...)
}

// newJSONHandler returns a JSON [slog.Handler] writing to w with UTC
// timestamps, lowercase level names, and "message" in place of "msg".
func newJSONHandler(w io.Writer, level slog.Leveler) slog.Handler {
	return slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: replaceJSONAttr,
	})
}

func replaceJSONAttr(groups []string, attr slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return attr
	}
	switch attr.Key {
	case slog.TimeKey:
		if attr.Value.Kind() == slog.KindTime {
			return slog.Time(slog.TimeKey, attr.Value.Time().UTC())
		}
	case slog.LevelKey:
		if level, ok := attr.Value.Any().(slog.Level); ok {
			return slog.String(slog.LevelKey, levelName(level))
		}
	case slog.MessageKey:
		attr.Key = "message"
	}

	return attr
}

// levelName returns the lowercase name a JSON line gives level.
func levelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "debug"
	case level < slog.LevelWarn:
		return "info"
	case level < slog.LevelError:
		return "warning"
	}

	return "error"
}

// spanEvents attaches every handled record (including pre-attached WithAttrs
// and WithGroup attributes) as an event on ctx's active span once, regardless
// of which channels or Options.LogHandler wrappers are configured. When
// overrides is set, records suppressed by package-level filtering are skipped.
type spanEvents struct {
	slog.Handler

	base      slog.Leveler
	overrides map[string]slog.Level
	group     string
	attrs     []attribute.KeyValue
}

func (h spanEvents) Handle(ctx context.Context, record slog.Record) error {
	if len(h.overrides) == 0 || record.Level >= packageLevel(record.PC, h.base, h.overrides) {
		ctx = telemetry.AddLogEvent(ctx, record, h.group, h.attrs)
	}

	return h.Handler.Handle(ctx, record)
}

func (h spanEvents) WithAttrs(attrs []slog.Attr) slog.Handler {
	return spanEvents{
		Handler:   h.Handler.WithAttrs(attrs),
		base:      h.base,
		overrides: h.overrides,
		group:     h.group,
		attrs:     append(slices.Clip(h.attrs), telemetry.EventAttrs(h.group, attrs...)...),
	}
}

func (h spanEvents) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	return spanEvents{
		Handler:   h.Handler.WithGroup(name),
		base:      h.base,
		overrides: h.overrides,
		group:     telemetry.JoinGroup(h.group, name),
		attrs:     h.attrs,
	}
}

// contextHandler attaches request IDs, work tags, and log.With values at the
// top level of each record, even when WithGroup is active. When groupContext
// is true, log.With values are nested under "context".
type contextHandler struct {
	slog.Handler

	ungrouped    slog.Handler
	grouped      []func(slog.Handler) slog.Handler
	groupContext bool
}

func newContextHandler(inner slog.Handler, groupContext bool) contextHandler {
	return contextHandler{Handler: inner, ungrouped: inner, groupContext: groupContext}
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	attrs := h.contextAttrs(ctx)
	switch {
	case len(attrs) == 0:
		return h.Handler.Handle(ctx, record)
	case len(h.grouped) == 0:
		record = record.Clone()
		record.AddAttrs(attrs...)

		return h.Handler.Handle(ctx, record)
	}

	inner := h.ungrouped.WithAttrs(attrs)
	for _, apply := range h.grouped {
		inner = apply(inner)
	}

	return inner.Handle(ctx, record)
}

func (h contextHandler) contextAttrs(ctx context.Context) []slog.Attr {
	var attrs []slog.Attr
	if h.groupContext {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			attrs = append(attrs,
				slog.String("trace_id", sc.TraceID().String()),
				slog.String("span_id", sc.SpanID().String()),
			)
		}
	}
	if id := web.RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	if id := cloud.RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("cloud_request_id", id))
	}
	attrs = append(attrs, values.Entry(ctx)...)
	if logged := values.Logged(ctx); len(logged) > 0 {
		if h.groupContext {
			attrs = append(attrs, slog.GroupAttrs("context", logged...))
		} else {
			attrs = append(attrs, logged...)
		}
	}

	return attrs
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(h.grouped) == 0 {
		return newContextHandler(h.Handler.WithAttrs(attrs), h.groupContext)
	}

	return h.with(func(inner slog.Handler) slog.Handler { return inner.WithAttrs(attrs) })
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	return h.with(func(inner slog.Handler) slog.Handler { return inner.WithGroup(name) })
}

func (h contextHandler) with(apply func(slog.Handler) slog.Handler) contextHandler {
	return contextHandler{
		Handler:      apply(h.Handler),
		ungrouped:    h.ungrouped,
		grouped:      append(slices.Clip(h.grouped), apply),
		groupContext: h.groupContext,
	}
}

// minLevel returns the lowest level the channel writes: its own level, or
// a lower one that a package's override asks for.
func minLevel(cfg *config.Config, channel config.LogChannel) slog.Level {
	lowest := cmp.Or[slog.Leveler](channel.Level, cfg.Log.Level).Level()
	for _, lvl := range cfg.Log.Levels {
		lowest = min(lowest, lvl)
	}

	return lowest
}

// minBaseLevel returns the lowest non-overridden level across cfg's configured
// log channels, or cfg.Log.Level when no channels are configured.
func minBaseLevel(cfg *config.Config) slog.Level {
	if len(cfg.Log.Channels) == 0 {
		return cfg.Log.Level
	}
	lowest := cmp.Or[slog.Leveler](cfg.Log.Channels[0].Level, cfg.Log.Level).Level()
	for _, channel := range cfg.Log.Channels[1:] {
		lowest = min(lowest, cmp.Or[slog.Leveler](channel.Level, cfg.Log.Level).Level())
	}

	return lowest
}

// channelLevels filters the channel's records by its level and the
// packages' overrides, when the configuration has some. Without them, the
// handler's own level filters the records.
func channelLevels(cfg *config.Config, channel config.LogChannel, handler slog.Handler) slog.Handler {
	if len(cfg.Log.Levels) == 0 {
		return handler
	}

	return packageLevels{Handler: handler, base: cmp.Or[slog.Leveler](channel.Level, cfg.Log.Level), overrides: cfg.Log.Levels}
}

// logOutputs are the outputs of the logger's channels that [App.Close]
// closes: the daily channel's files and the writer to Laravel Cloud's socket,
// each nil without its channel.
type logOutputs struct {
	files *dailyFiles
	cloud *cloudWriter
}

func (o logOutputs) Close() error {
	var errs []error
	if o.cloud != nil {
		errs = append(errs, o.cloud.Close())
	}
	if o.files != nil {
		errs = append(errs, o.files.Close())
	}

	return errors.Join(errs...)
}

const (
	// maxPendingCloudLines is the most log lines buffered while Laravel Cloud's
	// socket is slow or unreachable.
	maxPendingCloudLines = 10_000
	// cloudFlushTimeout is the longest App.Close waits for buffered log lines
	// to reach Laravel Cloud's socket.
	cloudFlushTimeout = 5 * time.Second
)

// cloudWriter sends JSON log lines to Laravel Cloud's socket from a
// background goroutine so a slow or unreachable socket never blocks the code
// that logged. Lines arriving when the buffer is full are dropped, with a
// single notice written to standard error until a line is buffered again.
type cloudWriter struct {
	socket  *cloud.Socket
	pending chan []byte
	done    chan struct{}

	mu       sync.Mutex
	closed   bool
	dropping bool
}

func newCloudWriter(address string) *cloudWriter {
	w := &cloudWriter{
		socket:  cloud.SocketAt(address),
		pending: make(chan []byte, maxPendingCloudLines),
		done:    make(chan struct{}),
	}
	go w.run()

	return w
}

func (w *cloudWriter) run() {
	defer close(w.done)
	for line := range w.pending {
		_ = w.socket.Send(line)
	}
}

func (w *cloudWriter) Write(p []byte) (int, error) {
	// slog.JSONHandler reuses p after Write returns, so copy before queuing...
	line := bytes.Clone(p)

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return len(p), nil
	}
	select {
	case w.pending <- line:
		w.dropping = false
		w.mu.Unlock()
	default:
		notify := !w.dropping
		w.dropping = true
		w.mu.Unlock()
		if notify {
			fmt.Fprintf(os.Stderr, "Laravel Cloud: EVENTS_DROPPED %s log buffer is full\n", w.socket.Address())
		}
	}

	return len(p), nil
}

// Close stops accepting new lines and waits up to cloudFlushTimeout for the
// buffered lines to be sent or dropped by the socket.
func (w *cloudWriter) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.pending)
	}
	w.mu.Unlock()

	timer := time.NewTimer(cloudFlushTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
	}

	return nil
}

// dailyFiles writes to a file for each day in dir, such as
// laravel-2026-11-12.log, and removes the oldest files beyond the newest
// days of them.
type dailyFiles struct {
	dir  string
	days int

	mu   sync.Mutex
	day  string
	file *os.File
}

func (d *dailyFiles) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if day := time.Now().Format(time.DateOnly); day != d.day || d.file == nil {
		if err := d.open(day); err != nil {
			return 0, err
		}
	}

	return d.file.Write(p)
}

func (d *dailyFiles) open(day string) error {
	if d.file != nil {
		_ = d.file.Close()
		d.file = nil
	}
	file, err := os.OpenFile(filepath.Join(d.dir, "laravel-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	d.day, d.file = day, file

	if d.days > 0 {
		// Dates sort by name, so the oldest files come first.
		old, _ := filepath.Glob(filepath.Join(d.dir, "laravel-[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9].log"))
		for _, name := range old[:max(len(old)-d.days, 0)] {
			_ = os.Remove(name)
		}
	}

	return nil
}

// Close closes the day's file. A later line opens it again.
func (d *dailyFiles) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.file == nil {
		return nil
	}
	err := d.file.Close()
	d.file = nil

	return err
}

// requestLines writes the request log as short lines, such as
// GET     200  /users/7  1.5ms, and passes every other record to the handler
// it wraps. The status follows the padded method so it lines up whatever the
// path's length.
type requestLines struct {
	slog.Handler
	w      io.Writer
	colors terminal.Colors
}

func (h requestLines) Handle(ctx context.Context, record slog.Record) error {
	// The message is METHOD PATH STATUS, and a path may hold spaces.
	method, rest, _ := strings.Cut(record.Message, " ")
	path := rest[:max(strings.LastIndexByte(rest, ' '), 0)]

	status, duration := int64(0), -1.0
	record.Attrs(func(attr slog.Attr) bool {
		switch value := attr.Value; {
		case attr.Key == "status" && value.Kind() == slog.KindInt64:
			status = value.Int64()
		case attr.Key == "duration_ms" && value.Kind() == slog.KindFloat64:
			duration = value.Float64()
		}

		return true
	})
	if record.Level > slog.LevelInfo || status == 0 || duration < 0 || path == "" {
		return h.Handler.Handle(ctx, record)
	}

	tone := map[int64]terminal.Tone{2: terminal.Success, 3: terminal.Info, 4: terminal.Warning, 5: terminal.Error}[status/100]
	elapsed := terminal.Elapsed(time.Duration(duration * float64(time.Millisecond)))
	line := fmt.Sprintf("%s %s  %s  %s\n",
		terminal.Accent.Paint(fmt.Sprintf("%-7s", method), h.colors),
		tone.Paint(strconv.FormatInt(status, 10), h.colors),
		path,
		terminal.Muted.Paint(elapsed, h.colors),
	)
	_, err := io.WriteString(h.w, line)

	return err
}

func (h requestLines) WithAttrs(attrs []slog.Attr) slog.Handler {
	return requestLines{h.Handler.WithAttrs(attrs), h.w, h.colors}
}

// WithGroup returns the wrapped handler's group, since the request log's
// attributes would be in it.
func (h requestLines) WithGroup(name string) slog.Handler {
	return h.Handler.WithGroup(name)
}

// consoleChannel leaves out the report of a command's failure, whose error
// the console prints on the same terminal, and passes every other record to
// the handler it wraps. The daily files keep the report.
type consoleChannel struct{ slog.Handler }

func (h consoleChannel) Handle(ctx context.Context, record slog.Record) error {
	if record.Level >= slog.LevelError && ctx.Value(printedKey{}) != nil {
		return nil
	}

	return h.Handler.Handle(ctx, record)
}

func (h consoleChannel) WithAttrs(attrs []slog.Attr) slog.Handler {
	return consoleChannel{h.Handler.WithAttrs(attrs)}
}

func (h consoleChannel) WithGroup(name string) slog.Handler {
	return consoleChannel{h.Handler.WithGroup(name)}
}

// packageLevels filters records by their caller's Go package when
// config.Log.Levels sets per-package overrides such as "sms=debug".
type packageLevels struct {
	slog.Handler
	base      slog.Leveler
	overrides map[string]slog.Level
}

func (h packageLevels) Handle(ctx context.Context, record slog.Record) error {
	if record.Level < packageLevel(record.PC, h.base, h.overrides) {
		return nil
	}

	return h.Handler.Handle(ctx, record)
}

func packageLevel(pc uintptr, base slog.Leveler, overrides map[string]slog.Level) slog.Level {
	need := base.Level()
	if pc != 0 {
		frame, _ := runtime.CallersFrames([]uintptr{pc}).Next()
		if pkg := callerPackage(frame.Function); pkg != "" {
			if lvl, ok := matchPackageLevel(pkg, overrides); ok {
				need = lvl
			}
		}
	}

	return need
}

func (h packageLevels) WithAttrs(attrs []slog.Attr) slog.Handler {
	return packageLevels{h.Handler.WithAttrs(attrs), h.base, h.overrides}
}

func (h packageLevels) WithGroup(name string) slog.Handler {
	return packageLevels{h.Handler.WithGroup(name), h.base, h.overrides}
}

// callerPackage returns the Go import path of the package that defined fn,
// such as "go.laravel.com/sms".
func callerPackage(fn string) string {
	slash := strings.LastIndexByte(fn, '/')
	if dot := strings.IndexByte(fn[slash+1:], '.'); dot >= 0 {
		fn = fn[:slash+1+dot]
	}

	return symbol.Unescape(fn)
}

// matchPackageLevel finds the most specific override matching pkg, by full
// import path or trailing path segments (such as "sms" or "app/orders").
func matchPackageLevel(pkg string, overrides map[string]slog.Level) (slog.Level, bool) {
	if lvl, ok := overrides[pkg]; ok {
		return lvl, true
	}
	var (
		bestLen int
		bestLvl slog.Level
		matched bool
	)
	for pattern, lvl := range overrides {
		if strings.HasSuffix(pkg, "/"+pattern) && len(pattern) > bestLen {
			bestLen, bestLvl, matched = len(pattern), lvl, true
		}
	}

	return bestLvl, matched
}
