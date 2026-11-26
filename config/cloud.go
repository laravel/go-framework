package config

import (
	"encoding/json/v2"
	"errors"
)

// LaravelCloud holds the settings Laravel uses to send log lines and errors to
// Laravel Cloud. Laravel Cloud sets these environment variables automatically,
// so applications do not configure them by hand.
type LaravelCloud struct {
	// Socket is the address that receives log lines and events, such as
	// unix:///tmp/cloud-init.sock or tcp://127.0.0.1:9000, read from
	// LARAVEL_CLOUD_LOG_SOCKET. The laravel-cloud-socket log channel writes to
	// this address.
	Socket string
	// Exceptions configures how the application reports errors to Laravel
	// Cloud's exceptions page, or nil to keep errors off that page. It remains
	// nil while Laravel Cloud's exceptions page does not support Laravel Go.
	Exceptions *CloudExceptions
	// CommandUUID associates errors from a command launched by Laravel Cloud
	// with that command run, read from LARAVEL_CLOUD_COMMAND_UUID.
	CommandUUID string
}

// CloudExceptions configures what Laravel sends to Laravel Cloud with each
// reported error and which fields it redacts. Redacted values keep only their
// byte length, such as [8 bytes redacted].
type CloudExceptions struct {
	// Stop sends reported errors only to Laravel Cloud instead of writing them
	// to the application's log channels. When false, the application logs the
	// error as well.
	Stop bool `json:"stop"`
	// CaptureRequestPayload includes the failing request's input payload with
	// reported errors.
	CaptureRequestPayload bool `json:"capture_request_payload"`
	// RedactRequestPayloadFields lists input field names to redact at any
	// nesting depth.
	RedactRequestPayloadFields []string `json:"redact_request_payload_fields"`
	// RedactHeaders lists request header names to redact, matched without
	// regard to letter case. An Authorization header keeps its scheme, and a
	// Cookie header keeps its cookie names.
	RedactHeaders []string `json:"redact_headers"`
	// RedactCommandInputFields lists command option names to redact.
	RedactCommandInputFields []string `json:"redact_command_input_fields"`
}

// reportsExceptions says whether the JSON in LARAVEL_CLOUD_EXCEPTIONS sets
// [LaravelCloud.Exceptions]. Laravel Cloud's exceptions page doesn't support
// Laravel Go yet, so reported errors reach Laravel Cloud as log lines.
const reportsExceptions = false

func cloudFromEnv(env *Env) LaravelCloud {
	cloud := LaravelCloud{
		Socket:      env.String("LARAVEL_CLOUD_LOG_SOCKET", "unix:///tmp/cloud-init.sock"),
		CommandUUID: env.String("LARAVEL_CLOUD_COMMAND_UUID", ""),
	}
	if reportsExceptions {
		cloud.Exceptions = Value(env, "LARAVEL_CLOUD_EXCEPTIONS", (*CloudExceptions)(nil), parseCloudExceptions)
	}

	return cloud
}

// parseCloudExceptions reads Laravel Cloud's JSON, in which each setting it
// leaves out keeps its default.
func parseCloudExceptions(value string) (*CloudExceptions, error) {
	exceptions := &CloudExceptions{
		Stop:                       true,
		RedactRequestPayloadFields: []string{"_token", "password", "password_confirmation", "current_password"},
		RedactHeaders:              []string{"Authorization", "Cookie", "Proxy-Authorization", "X-CSRF-TOKEN", "X-XSRF-TOKEN"},
		RedactCommandInputFields:   []string{"token", "password", "key", "secret"},
	}
	if err := json.Unmarshal([]byte(value), exceptions); err != nil {
		return nil, errors.New("isn't Laravel Cloud's JSON description of exception reporting")
	}

	return exceptions, nil
}
