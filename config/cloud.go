package config

import (
	"encoding/json/v2"
	"errors"
)

// LaravelCloud holds where the application sends Laravel Cloud its log
// lines and errors. Laravel Cloud sets these variables, so an application
// doesn't set them itself.
type LaravelCloud struct {
	// Socket receives log lines and events, such as
	// unix:///tmp/cloud-init.sock or tcp://127.0.0.1:9000, from
	// LARAVEL_CLOUD_LOG_SOCKET. The laravel-cloud-socket log channel writes
	// to it.
	Socket string
	// Exceptions says how the application reports errors to Laravel
	// Cloud's exceptions page, or nil to keep errors off the page. It's nil
	// until the page supports Laravel Go, as [reportsExceptions] says.
	Exceptions *CloudExceptions
	// CommandUUID ties a command that Laravel Cloud runs, such as one from
	// its Commands page, to its errors, from LARAVEL_CLOUD_COMMAND_UUID.
	CommandUUID string
}

// CloudExceptions says what Laravel Cloud receives with each reported
// error, and which values it receives redacted. A redacted value keeps only
// its length, such as [8 bytes redacted].
type CloudExceptions struct {
	// Stop says Laravel Cloud receives the error instead of the logs. When
	// it's false, the application logs the error too.
	Stop bool `json:"stop"`
	// CaptureRequestPayload says Laravel Cloud receives the input of a
	// failed request.
	CaptureRequestPayload bool `json:"capture_request_payload"`
	// RedactRequestPayloadFields are the input fields to redact, at any
	// depth.
	RedactRequestPayloadFields []string `json:"redact_request_payload_fields"`
	// RedactHeaders are the request headers to redact, in any letter case.
	// An Authorization header keeps its scheme, and a Cookie header keeps
	// the names of its cookies.
	RedactHeaders []string `json:"redact_headers"`
	// RedactCommandInputFields are the command options to redact.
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
