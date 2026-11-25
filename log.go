package laravel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/terminal"
	"github.com/laravel/go-framework/web"
)

// newLogger returns the logger of an application without one of its own,
// which writes to each configured channel, and the daily channel's files,
// which [App.Close] closes, or nil without that channel. Text lines on
// standard error and standard output show requests as short lines in the
// local environment. The error lists the channels that are invalid, which
// the logger leaves out.
func newLogger(cfg *config.Config) (*slog.Logger, *dailyFiles, error) {
	var (
		handlers []slog.Handler
		cloud    slog.Handler
		files    *dailyFiles
		errs     []error
		listed   = map[string]bool{}
	)
	for _, channel := range cfg.Log.Channels {
		format := cmp.Or(channel.Format, cfg.Log.Format)
		var w io.Writer
		switch {
		case listed[channel.Name]:
			errs = append(errs, fmt.Errorf("log: the %s channel is listed twice", channel.Name))
		case channel.Name == "laravel-cloud-socket":
			// The channel writes Laravel Cloud's JSON whatever the format...
			cloud = channelLevels(cfg, channel, newCloudLines(cfg, minLevel(cfg, channel)))
		case format != "text" && format != "json":
			errs = append(errs, fmt.Errorf("log: the %s channel's format is %q, which isn't text or json", channel.Name, format))
		case channel.Name == "stderr":
			// Lines go above a command's progress bars, not through them.
			w = terminal.Stderr
		case channel.Name == "stdout":
			w = os.Stdout
		case channel.Name == "daily":
			files = &dailyFiles{dir: cfg.App.StoragePath("logs"), days: cfg.Log.Days}
			if err := os.MkdirAll(files.dir, 0o755); err != nil {
				errs = append(errs, fmt.Errorf("log: log files can't be written in %s: %w", files.dir, err))
			}
			w = files
		default:
			errs = append(errs, fmt.Errorf("log: %q isn't a log channel: stderr, stdout, daily, or laravel-cloud-socket", channel.Name))
		}
		listed[channel.Name] = true
		if w == nil {
			continue
		}

		options := &slog.HandlerOptions{Level: minLevel(cfg, channel)}
		var handler slog.Handler = slog.NewTextHandler(w, options)
		switch {
		case format == "json":
			handler = slog.NewJSONHandler(w, options)
		case cfg.App.Env == config.Local && channel.Name != "daily":
			handler = requestLines{handler, w, terminal.Detect(w)}
		}
		handler = channelLevels(cfg, channel, handler)
		if channel.Name != "daily" {
			handler = consoleChannel{handler}
		}
		handlers = append(handlers, handler)
	}

	logger := web.LogHandler(slog.NewMultiHandler(handlers...))
	if cloud != nil {
		// Laravel Cloud's lines keep the context's values apart from the
		// record's, so its channel reads them from the context itself...
		logger = slog.NewMultiHandler(logger, cloud)
	}

	return slog.New(logger), files, errors.Join(errs...)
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

// channelLevels filters the channel's records by its level and the
// packages' overrides, when the configuration has some. Without them, the
// handler's own level filters the records.
func channelLevels(cfg *config.Config, channel config.LogChannel, handler slog.Handler) slog.Handler {
	if len(cfg.Log.Levels) == 0 {
		return handler
	}

	return packageLevels{Handler: handler, base: cmp.Or[slog.Leveler](channel.Level, cfg.Log.Level), overrides: cfg.Log.Levels}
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
// GET /users/7  200  1.5ms, and passes every other record to the handler
// it wraps.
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
		path,
		tone.Paint(strconv.FormatInt(status, 10), h.colors),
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
	need := h.base.Level()
	if record.PC != 0 {
		frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
		if pkg := callerPackage(frame.Function); pkg != "" {
			if lvl, ok := matchPackageLevel(pkg, h.overrides); ok {
				need = lvl
			}
		}
	}
	if record.Level < need {
		return nil
	}

	return h.Handler.Handle(ctx, record)
}

func (h packageLevels) WithAttrs(attrs []slog.Attr) slog.Handler {
	return packageLevels{h.Handler.WithAttrs(attrs), h.base, h.overrides}
}

func (h packageLevels) WithGroup(name string) slog.Handler {
	return packageLevels{h.Handler.WithGroup(name), h.base, h.overrides}
}

// callerPackage returns the Go import path of the package that defined fn,
// such as "github.com/laravel/go-framework/sms".
func callerPackage(fn string) string {
	slash := strings.LastIndexByte(fn, '/')
	if slash < 0 {
		dot := strings.IndexByte(fn, '.')
		if dot < 0 {
			return fn
		}
		return fn[:dot]
	}
	dot := strings.IndexByte(fn[slash+1:], '.')
	if dot < 0 {
		return fn
	}

	return fn[:slash+1+dot]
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
