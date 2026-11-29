package aws

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// profiles are the shared config and credentials files' profiles and SSO
// sessions, by name.
type profiles struct {
	profiles map[string]map[string]string
	sessions map[string]map[string]string
}

func section(sections map[string]map[string]string, name string) map[string]string {
	if sections[name] == nil {
		sections[name] = map[string]string{}
	}

	return sections[name]
}

// loadProfiles reads the config file, then the credentials file, whose
// settings win where both have one.
func (e environment) loadProfiles() (profiles, error) {
	p := profiles{profiles: map[string]map[string]string{}, sessions: map[string]map[string]string{}}

	err := readINI(e.path("AWS_CONFIG_FILE", "config"), func(header string) map[string]string {
		fields := strings.Fields(header)
		switch {
		case header == "default":
			return section(p.profiles, "default")
		case len(fields) == 2 && fields[0] == "profile":
			return section(p.profiles, fields[1])
		case len(fields) == 2 && fields[0] == "sso-session":
			return section(p.sessions, fields[1])
		}

		return nil
	})
	if err != nil {
		return p, err
	}
	err = readINI(e.path("AWS_SHARED_CREDENTIALS_FILE", "credentials"), func(header string) map[string]string {
		return section(p.profiles, header)
	})

	return p, err
}

// path returns the file that variable names, or the one in ~/.aws.
func (e environment) path(variable, name string) string {
	path := e.getenv(variable)
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(e.home, rest)
	}

	return cmp.Or(path, filepath.Join(e.home, ".aws", name))
}

// readINI reads the settings of each section that sectionFor returns a map
// for. Indented lines, which hold a service's nested settings, are skipped.
func readINI(path string, sectionFor func(header string) map[string]string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("aws: reading %s: %w", path, err)
	}

	var current map[string]string
	for line := range strings.Lines(string(data)) {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if header, ok := strings.CutPrefix(line, "["); ok {
			header, _, _ = strings.Cut(header, "]")
			current = sectionFor(strings.TrimSpace(header))
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || current == nil {
			continue
		}
		for _, comment := range []string{" #", " ;", "\t#", "\t;"} {
			value, _, _ = strings.Cut(value, comment)
		}
		current[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}

	return nil
}

func (e environment) fromProfile(ctx context.Context) (Credentials, error) {
	name := e.getenv("AWS_PROFILE")
	explicit := name != ""
	name = cmp.Or(name, "default")

	p, err := e.loadProfiles()
	if err != nil {
		return Credentials{}, err
	}
	if _, ok := p.profiles[name]; !ok {
		if explicit {
			return Credentials{}, fmt.Errorf("aws: AWS_PROFILE is set to %s, which isn't a profile in %s or %s", name, e.path("AWS_CONFIG_FILE", "config"), e.path("AWS_SHARED_CREDENTIALS_FILE", "credentials"))
		}

		return Credentials{}, notLoaded{reason: "the shared config and credentials files have no default profile"}
	}

	return e.profileCredentials(ctx, p, name, nil, explicit)
}

// profileCredentials returns the credentials of the named profile. A
// profile that another names as its source_profile uses its own keys when
// it has them, even when it also assumes a role. visited holds the
// profiles that led here, to catch a cycle.
func (e environment) profileCredentials(ctx context.Context, p profiles, name string, visited []string, requiredHere bool) (Credentials, error) {
	if slices.Contains(visited, name) {
		return Credentials{}, fmt.Errorf("aws: the profiles %s name each other as their source_profile", strings.Join(append(visited, name), ", "))
	}
	isSource := len(visited) > 0
	visited = append(visited, name)
	profile, ok := p.profiles[name]
	if !ok {
		return Credentials{}, fmt.Errorf("aws: the %s profile names %s as its source_profile, but there's no such profile", visited[len(visited)-2], name)
	}

	static, hasStatic := Credentials{AccessKeyID: profile["aws_access_key_id"], SecretAccessKey: profile["aws_secret_access_key"], SessionToken: profile["aws_session_token"]}, profile["aws_access_key_id"] != ""
	if hasStatic && profile["aws_secret_access_key"] == "" {
		return Credentials{}, fmt.Errorf("aws: the %s profile has an aws_access_key_id but no aws_secret_access_key", name)
	}
	if isSource && hasStatic {
		return static, nil
	}

	switch {
	case profile["role_arn"] != "":
		return e.fromRole(ctx, p, name, profile, visited)
	case profile["sso_session"] != "" || profile["sso_start_url"] != "":
		return e.fromSSO(ctx, p, name, profile)
	case profile["credential_process"] != "":
		return e.fromProcess(ctx, name, profile["credential_process"])
	case hasStatic:
		return static, nil
	case requiredHere:
		return Credentials{}, fmt.Errorf("aws: the %s profile has no credentials", name)
	}

	return Credentials{}, notLoaded{reason: "the default profile has no credentials"}
}

// fromRole assumes the profile's role_arn through STS, with the credentials
// its source_profile or credential_source gives, or with its
// web_identity_token_file.
func (e environment) fromRole(ctx context.Context, p profiles, name string, profile map[string]string, visited []string) (Credentials, error) {
	role, session, region := profile["role_arn"], profile["role_session_name"], cmp.Or(profile["region"], e.region())
	var source providerFunc
	switch credentialSource := profile["credential_source"]; {
	case profile["source_profile"] != "":
		source = func(ctx context.Context) (Credentials, error) {
			return e.profileCredentials(ctx, p, profile["source_profile"], visited, true)
		}
	case credentialSource == "Environment":
		source = e.fromEnvironment
	case credentialSource == "Ec2InstanceMetadata":
		source = e.fromInstance
	case credentialSource == "EcsContainer":
		source = e.fromContainer
	case credentialSource != "":
		return Credentials{}, fmt.Errorf("aws: the %s profile's credential_source is %s: use Environment, Ec2InstanceMetadata, or EcsContainer", name, credentialSource)
	case profile["web_identity_token_file"] != "":
		return e.assumeRoleWithWebIdentity(ctx, region, role, session, profile["web_identity_token_file"])
	default:
		return Credentials{}, fmt.Errorf("aws: the %s profile has a role_arn but no source_profile, credential_source, or web_identity_token_file", name)
	}
	if profile["mfa_serial"] != "" {
		return Credentials{}, fmt.Errorf("aws: the %s profile needs an MFA code, which a server can't enter", name)
	}
	duration := time.Hour
	if seconds := profile["duration_seconds"]; seconds != "" {
		parsed, err := strconv.Atoi(seconds)
		if err != nil {
			return Credentials{}, fmt.Errorf("aws: the %s profile's duration_seconds is %q, which isn't a number", name, seconds)
		}
		duration = time.Duration(parsed) * time.Second
	}

	return e.assumeRole(ctx, source, region, role, session, profile["external_id"], duration)
}

// fromSSO trades the token that `aws sso login` cached for the profile's
// role.
func (e environment) fromSSO(ctx context.Context, p profiles, name string, profile map[string]string) (Credentials, error) {
	region, cacheKey := profile["sso_region"], profile["sso_start_url"]
	if sessionName := profile["sso_session"]; sessionName != "" {
		session, ok := p.sessions[sessionName]
		if !ok {
			return Credentials{}, fmt.Errorf("aws: the %s profile's sso_session is %s, but there's no [sso-session %s] section", name, sessionName, sessionName)
		}
		region, cacheKey = session["sso_region"], sessionName
	}
	account, role := profile["sso_account_id"], profile["sso_role_name"]
	if region == "" || account == "" || role == "" {
		return Credentials{}, fmt.Errorf("aws: the %s profile's SSO login needs sso_region, sso_account_id, and sso_role_name", name)
	}
	accessToken, err := e.ssoToken(ctx, name, region, cacheKey)
	if err != nil {
		return Credentials{}, err
	}

	endpoint := strings.TrimRight(cmp.Or(e.getenv("AWS_ENDPOINT_URL_SSO"), "https://portal.sso."+region+".amazonaws.com"), "/")
	query := url.Values{"account_id": {account}, "role_name": {role}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/federation/credentials?"+query.Encode(), nil)
	if err != nil {
		return Credentials{}, err
	}
	req.Header.Set("X-Amz-Sso_bearer_token", accessToken)
	var answer struct {
		RoleCredentials struct {
			AccessKeyID     string `json:"accessKeyId"`
			SecretAccessKey string `json:"secretAccessKey"`
			SessionToken    string `json:"sessionToken"`
			Expiration      int64  `json:"expiration"`
		} `json:"roleCredentials"`
	}
	if err := fetchJSON(e.client, req, &answer); err != nil {
		return Credentials{}, fmt.Errorf("aws: the %s profile's SSO role %s: %w", name, role, err)
	}
	given := answer.RoleCredentials

	return Credentials{AccessKeyID: given.AccessKeyID, SecretAccessKey: given.SecretAccessKey, SessionToken: given.SessionToken, Expires: time.UnixMilli(given.Expiration)}, nil
}

// ssoToken returns the access token that `aws sso login` cached. Within
// the refresh window of its expiry, it refreshes the token through SSO OIDC
// with the cached refresh token, as the AWS SDKs do, and updates the cache.
// A token that can't be refreshed works until it expires.
func (e environment) ssoToken(ctx context.Context, name, region, cacheKey string) (string, error) {
	sum := sha1.Sum([]byte(cacheKey))
	path := filepath.Join(e.home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json")
	cached, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("aws: the %s profile has no SSO login: run aws sso login --profile %s", name, name)
	}
	var token struct {
		AccessToken           string `json:"accessToken"`
		ExpiresAt             string `json:"expiresAt"`
		RefreshToken          string `json:"refreshToken"`
		ClientID              string `json:"clientId"`
		ClientSecret          string `json:"clientSecret"`
		RegistrationExpiresAt string `json:"registrationExpiresAt"`
	}
	if err := json.Unmarshal(cached, &token); err != nil {
		return "", fmt.Errorf("aws: reading the %s profile's SSO login: %w", name, err)
	}
	now, expires := e.now(), cacheTime(token.ExpiresAt)
	if now.Add(refreshWindow).Before(expires) {
		return token.AccessToken, nil
	}

	refreshed, err := e.refreshSSOToken(ctx, region, token.ClientID, token.ClientSecret, token.RefreshToken, cacheTime(token.RegistrationExpiresAt))
	switch {
	case err == nil:
	case now.Before(expires):
		return token.AccessToken, nil
	default:
		return "", fmt.Errorf("aws: the %s profile's SSO login has expired, and %w: run aws sso login --profile %s", name, err, name)
	}

	// The cache keeps fields this doesn't read, such as startUrl, for the
	// AWS CLI.
	var fields map[string]any
	if json.Unmarshal(cached, &fields) == nil {
		fields["accessToken"] = refreshed.AccessToken
		fields["expiresAt"] = now.Add(time.Duration(refreshed.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
		if refreshed.RefreshToken != "" {
			fields["refreshToken"] = refreshed.RefreshToken
		}
		if updated, err := json.Marshal(fields); err == nil {
			_ = os.WriteFile(path, updated, 0o600)
		}
	}

	return refreshed.AccessToken, nil
}

type ssoRefresh struct {
	AccessToken  string `json:"accessToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	RefreshToken string `json:"refreshToken"`
}

// refreshSSOToken trades a refresh token for a new access token, with the
// client that `aws sso login` registered.
func (e environment) refreshSSOToken(ctx context.Context, region, clientID, clientSecret, refreshToken string, registrationExpires time.Time) (ssoRefresh, error) {
	if refreshToken == "" || clientID == "" || clientSecret == "" {
		return ssoRefresh{}, errors.New("its cache has no refresh token")
	}
	if !registrationExpires.IsZero() && !e.now().Before(registrationExpires) {
		return ssoRefresh{}, errors.New("its client registration has expired")
	}
	body, err := json.Marshal(map[string]string{"clientId": clientID, "clientSecret": clientSecret, "grantType": "refresh_token", "refreshToken": refreshToken})
	if err != nil {
		return ssoRefresh{}, err
	}
	endpoint := strings.TrimRight(cmp.Or(e.getenv("AWS_ENDPOINT_URL_SSO_OIDC"), "https://oidc."+region+".amazonaws.com"), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/token", bytes.NewReader(body))
	if err != nil {
		return ssoRefresh{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	var refreshed ssoRefresh
	if err := fetchJSON(e.client, req, &refreshed); err != nil {
		return ssoRefresh{}, fmt.Errorf("refreshing it %w", err)
	}
	if refreshed.AccessToken == "" {
		return ssoRefresh{}, errors.New("refreshing it answered no access token")
	}

	return refreshed, nil
}

// cacheTime reads a time from the SSO cache, which older versions of the
// AWS CLI wrote as 2026-11-12T16:00:00UTC. It returns the zero time for
// one it can't read, which counts as expired.
func cacheTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05UTC"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}

	return time.Time{}
}

// fromProcess runs a profile's credential_process with the shell, and reads
// the credentials it prints.
func (e environment) fromProcess(ctx context.Context, name, command string) (Credentials, error) {
	shell := []string{"sh", "-c", command}
	if runtime.GOOS == "windows" {
		shell = []string{"cmd.exe", "/C", command}
	}
	out, err := exec.CommandContext(ctx, shell[0], shell[1:]...).Output()
	if exited, ok := errors.AsType[*exec.ExitError](err); ok {
		return Credentials{}, fmt.Errorf("aws: the %s profile's credential_process failed: %w: %s", name, err, strings.TrimSpace(string(exited.Stderr)))
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("aws: the %s profile's credential_process: %w", name, err)
	}

	var printed struct {
		Version         int    `json:"Version"`
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		SessionToken    string `json:"SessionToken"`
		Expiration      string `json:"Expiration"`
	}
	if err := json.Unmarshal(out, &printed); err != nil || printed.Version != 1 || printed.AccessKeyID == "" {
		return Credentials{}, fmt.Errorf("aws: the %s profile's credential_process didn't print version 1 credentials as JSON", name)
	}
	credentials := Credentials{AccessKeyID: printed.AccessKeyID, SecretAccessKey: printed.SecretAccessKey, SessionToken: printed.SessionToken}
	if printed.Expiration != "" {
		if credentials.Expires, err = time.Parse(time.RFC3339, printed.Expiration); err != nil {
			return Credentials{}, fmt.Errorf("aws: the %s profile's credential_process printed the expiration %q: %w", name, printed.Expiration, err)
		}
	}

	return credentials, nil
}
