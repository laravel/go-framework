package config

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// Log holds the application's logging configuration.
type Log struct {
	// Level sets the minimum log level emitted unless a channel or package
	// overrides it, read from LOG_LEVEL. Supported levels are debug, info,
	// warning, and error; warn maps to warning, notice maps to info, and
	// critical, alert, and emergency map to error.
	Level slog.Level
	// Levels overrides [Log.Level] for specific package prefixes, such as "sms"
	// or "app/orders", parsed from comma-separated entries in LOG_LEVEL like
	// "info,sms=debug".
	Levels map[string]slog.Level
	// Format sets the default output format (text or json) unless a channel
	// specifies its own, read from LOG_FORMAT.
	Format string
	// Channels lists the active log destinations, read from the comma-separated
	// LOG_CHANNEL, such as stderr,daily. Each channel receives every log entry
	// at or above its configured level.
	Channels []LogChannel
	// Days sets how many days of log files the daily channel retains, read from
	// LOG_DAILY_DAYS. Zero keeps all daily log files.
	Days int
}

// LogChannel configures a single log output destination.
type LogChannel struct {
	// Name selects where the channel writes: stderr, stdout, daily (one file
	// per day in storage/logs, such as laravel-2026-11-12.log, rotating at
	// midnight in the server's local time zone), or laravel-cloud-socket (which
	// streams entries to Laravel Cloud through [LaravelCloud.Socket]).
	Name string
	// Level sets the minimum log level for this channel, read from
	// LOG_<NAME>_LEVEL, such as LOG_DAILY_LEVEL or
	// LOG_LARAVEL_CLOUD_SOCKET_LEVEL. When nil, the channel uses [Log.Level].
	Level slog.Leveler
	// Format sets the output format (text or json) for this channel, read from
	// LOG_<NAME>_FORMAT, such as LOG_DAILY_FORMAT. When empty, the channel uses
	// [Log.Format]. The laravel-cloud-socket channel always writes Laravel
	// Cloud's JSON format.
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
