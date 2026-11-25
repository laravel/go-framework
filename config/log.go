package config

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// Log holds the logger's settings.
type Log struct {
	// Level is the lowest level that is logged, unless a channel or package
	// has a level of its own, from LOG_LEVEL: debug, info, warning, or
	// error. It also accepts warn for warning, notice for info, and
	// critical, alert, and emergency for error.
	Level slog.Level
	// Levels overrides Level for named packages, such as "sms" or
	// "app/orders", from comma-separated entries in LOG_LEVEL like
	// "info,sms=debug".
	Levels map[string]slog.Level
	// Format is text or json, unless a channel has a format of its own,
	// from LOG_FORMAT.
	Format string
	// Channels are where log lines are written, from the comma-separated
	// LOG_CHANNEL, such as stderr,daily. Every channel receives every line
	// at or above its level.
	Channels []LogChannel
	// Days is how many days of files the daily channel keeps, from
	// LOG_DAILY_DAYS. Zero keeps them all.
	Days int
}

// LogChannel is a destination for log lines.
type LogChannel struct {
	// Name is where the channel writes: stderr, stdout, daily, which
	// writes a file per day in storage/logs, such as
	// laravel-2026-11-12.log, or laravel-cloud-socket, which writes to
	// Laravel Cloud's Logs page through [LaravelCloud.Socket]. A daily file
	// starts at midnight in the server's time zone.
	Name string
	// Level is the lowest level the channel writes, from
	// LOG_<NAME>_LEVEL, such as LOG_DAILY_LEVEL or
	// LOG_LARAVEL_CLOUD_SOCKET_LEVEL. Nil means [Log.Level].
	Level slog.Leveler
	// Format is text or json, from LOG_<NAME>_FORMAT, such as
	// LOG_DAILY_FORMAT. Empty means [Log.Format]. The laravel-cloud-socket
	// channel always writes Laravel Cloud's JSON.
	Format string
}

func logFromEnv(env *Env) Log {
	names := Value(env, "LOG_CHANNEL", []string{"stderr"}, parseLogChannels)
	channels := make([]LogChannel, len(names))
	for i, name := range names {
		channels[i].Name = name
		prefix := "LOG_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		if _, ok := env.Lookup(prefix + "_LEVEL"); ok {
			channels[i].Level = Value(env, prefix+"_LEVEL", slog.LevelInfo, parseLevel)
		}
		channels[i].Format = Value(env, prefix+"_FORMAT", "", parseLogFormat)
	}

	levelSpec := Value(env, "LOG_LEVEL", parsedLevels{base: slog.LevelInfo}, parseLogLevels)

	return Log{
		Level:    levelSpec.base,
		Levels:   levelSpec.packages,
		Format:   Value(env, "LOG_FORMAT", "text", parseLogFormat),
		Channels: channels,
		Days:     Value(env, "LOG_DAILY_DAYS", 14, parseCount),
	}
}

type parsedLevels struct {
	base     slog.Level
	packages map[string]slog.Level
}

func parseLogLevels(value string) (parsedLevels, error) {
	out := parsedLevels{base: slog.LevelInfo}
	var baseSet bool
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if pkg, lvl, ok := strings.Cut(part, "="); ok {
			pkg = strings.TrimSpace(pkg)
			if pkg == "" {
				return parsedLevels{}, errors.New("isn't a log level: debug, info, warning, or error")
			}
			parsed, err := parseLevel(strings.TrimSpace(lvl))
			if err != nil {
				return parsedLevels{}, err
			}
			if out.packages == nil {
				out.packages = map[string]slog.Level{}
			}
			out.packages[pkg] = parsed
			continue
		}
		if baseSet {
			return parsedLevels{}, errors.New("isn't a log level: debug, info, warning, or error")
		}
		parsed, err := parseLevel(part)
		if err != nil {
			return parsedLevels{}, err
		}
		out.base = parsed
		baseSet = true
	}
	if !baseSet && len(out.packages) == 0 {
		return parsedLevels{}, errors.New("isn't a log level: debug, info, warning, or error")
	}

	return out, nil
}

var errChannels = errors.New("isn't a list of the log channels stderr, stdout, daily, and laravel-cloud-socket")

func parseLogChannels(value string) ([]string, error) {
	var names []string
	for name := range strings.SplitSeq(value, ",") {
		switch name = strings.ToLower(strings.TrimSpace(name)); {
		case name == "":
		case !slices.Contains([]string{"stderr", "stdout", "daily", "laravel-cloud-socket"}, name):
			return nil, errChannels
		case slices.Contains(names, name):
			return nil, fmt.Errorf("lists %s twice", name)
		default:
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, errChannels
	}

	return names, nil
}

// parseLevel accepts slog's level names and Laravel's, which have more levels
// than slog does.
func parseLevel(value string) (slog.Level, error) {
	switch strings.ToLower(value) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "notice":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error", "critical", "alert", "emergency":
		return slog.LevelError, nil
	}

	return 0, errors.New("isn't a log level: debug, info, warning, or error")
}

func parseLogFormat(value string) (string, error) {
	switch format := strings.ToLower(value); format {
	case "text", "json":
		return format, nil
	}

	return "", errors.New("isn't text or json")
}
