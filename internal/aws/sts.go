package aws

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// stsEndpoint returns STS's URL for region and the region its requests are
// signed for. AWS_ENDPOINT_URL_STS or AWS_ENDPOINT_URL replace it, such as
// for a local emulator.
func (e environment) stsEndpoint(region string) (string, string) {
	if override := cmp.Or(e.getenv("AWS_ENDPOINT_URL_STS"), e.getenv("AWS_ENDPOINT_URL")); override != "" {
		return strings.TrimRight(override, "/") + "/", cmp.Or(region, "us-east-1")
	}
	switch {
	case region == "":
		return "https://sts.amazonaws.com/", "us-east-1"
	case strings.HasPrefix(region, "cn-"):
		return "https://sts." + region + ".amazonaws.com.cn/", region
	}

	return "https://sts." + region + ".amazonaws.com/", region
}

// sessionName is the role session name to use when none is configured.
func (e environment) sessionName(configured string) string {
	return cmp.Or(configured, "laravel-"+strconv.FormatInt(e.now().Unix(), 10))
}

// assumeRole asks STS for a role's credentials, signing the request with
// the credentials of source.
func (e environment) assumeRole(ctx context.Context, source Provider, region, role, session, externalID string, duration time.Duration) (Credentials, error) {
	form := url.Values{
		"Action":          {"AssumeRole"},
		"RoleArn":         {role},
		"RoleSessionName": {e.sessionName(session)},
		"DurationSeconds": {strconv.Itoa(int(duration / time.Second))},
	}
	if externalID != "" {
		form.Set("ExternalId", externalID)
	}

	return e.callSTS(ctx, region, form, source)
}

// assumeRoleWithWebIdentity trades the token in tokenFile for a role's
// credentials. The token is read on each call, since it rotates.
func (e environment) assumeRoleWithWebIdentity(ctx context.Context, region, role, session, tokenFile string) (Credentials, error) {
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return Credentials{}, fmt.Errorf("aws: reading the web identity token: %w", err)
	}
	form := url.Values{
		"Action":           {"AssumeRoleWithWebIdentity"},
		"RoleArn":          {role},
		"RoleSessionName":  {e.sessionName(session)},
		"WebIdentityToken": {strings.TrimSpace(string(token))},
	}

	return e.callSTS(ctx, region, form, nil)
}

// callSTS sends an STS action, signed with source's credentials unless
// source is nil, and returns the credentials STS answers with.
func (e environment) callSTS(ctx context.Context, region string, form url.Values, source Provider) (Credentials, error) {
	action := form.Get("Action")
	form.Set("Version", "2011-06-15")
	body := form.Encode()
	endpoint, signingRegion := e.stsEndpoint(region)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return Credentials{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	if source != nil {
		if err := (Signer{Credentials: source, Region: signingRegion, Service: "sts"}).Sign(ctx, req, PayloadHash([]byte(body))); err != nil {
			return Credentials{}, fmt.Errorf("aws: the credentials to call %s with: %w", action, required(err))
		}
	}

	answer, err := send(e.client, req)
	if _, failed := errors.AsType[*httpError](err); failed {
		var problem struct {
			Error struct {
				Code    string
				Message string
			}
		}
		if xml.Unmarshal(answer, &problem) == nil && problem.Error.Code != "" {
			return Credentials{}, fmt.Errorf("aws: STS %s for %s answered %s: %s", action, form.Get("RoleArn"), problem.Error.Code, problem.Error.Message)
		}
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("aws: STS %s for %s: %w", action, form.Get("RoleArn"), err)
	}

	var result struct {
		Result struct {
			Credentials struct {
				AccessKeyID     string `xml:"AccessKeyId"`
				SecretAccessKey string
				SessionToken    string
				Expiration      time.Time
			}
		} `xml:",any"`
	}
	if err := xml.Unmarshal(answer, &result); err != nil {
		return Credentials{}, fmt.Errorf("aws: reading STS's answer to %s: %w", action, err)
	}
	given := result.Result.Credentials
	if given.AccessKeyID == "" {
		return Credentials{}, fmt.Errorf("aws: STS answered %s without credentials", action)
	}

	return Credentials{AccessKeyID: given.AccessKeyID, SecretAccessKey: given.SecretAccessKey, SessionToken: given.SessionToken, Expires: given.Expiration}, nil
}
