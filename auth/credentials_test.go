package auth

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCodesMatchLastSixDigitsOfRFC6238SHA1Vectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/rfc6238-sha1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Secret  string  `json:"secret"`
		Vectors [][]any `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var secret twoFactorSecret
	copy(secret[:], fixture.Secret)

	for _, entry := range fixture.Vectors {
		seconds := int64(entry[0].(float64))
		expected := entry[1].(string)
		want := expected[len(expected)-6:]
		if got := totpCode(secret, totpStep(time.Unix(seconds, 0))); got != want {
			t.Errorf("totpCode at %ds = %q, want %q", seconds, got, want)
		}
	}
}

func TestTwoFactorCredentialsRefuseJSONAndRedactFormatting(t *testing.T) {
	creds, err := GenerateTwoFactorCredentials(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(creds.RecoveryCodes()) != 8 {
		t.Fatalf("got %d recovery codes, want 8", len(creds.RecoveryCodes()))
	}
	if len(creds.CurrentCode(t.Context())) != 6 {
		t.Fatalf("got code %q, want 6 digits", creds.CurrentCode(t.Context()))
	}

	// Mutating the returned slice must not affect the credentials.
	codes := creds.RecoveryCodes()
	first := codes[0]
	codes[0] = "mutated"
	if creds.RecoveryCodes()[0] != first {
		t.Error("RecoveryCodes returned a slice backed by internal state")
	}

	if _, err := json.Marshal(creds); err == nil {
		t.Error("json.Marshal(TwoFactorCredentials) succeeded, want error")
	}

	secretKey := creds.secret.setupKey()
	for _, formatted := range []string{
		fmt.Sprintf("%v", creds),
		fmt.Sprintf("%+v", creds),
		fmt.Sprintf("%#v", creds),
		creds.String(),
		creds.GoString(),
	} {
		if strings.Contains(formatted, secretKey) || strings.Contains(formatted, first) {
			t.Errorf("formatted credentials leaked secret or recovery code: %q", formatted)
		}
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("creds", "two_factor", creds)
	if strings.Contains(buf.String(), secretKey) || strings.Contains(buf.String(), first) {
		t.Errorf("slog leaked credentials: %s", buf.String())
	}
}

func TestTwoFactorSetupEncodesURLRendersSVGAndRedacts(t *testing.T) {
	setup := TwoFactorSetup{
		secret:  "JBSWY3DPEHPK3PXP",
		account: "taylor+test@laravel.com",
		issuer:  "Laravel App",
	}

	wantURL := "otpauth://totp/Laravel%20App:taylor%2Btest%40laravel.com?secret=JBSWY3DPEHPK3PXP&issuer=Laravel%20App"
	if got := setup.OTPAuthURL(); got != wantURL {
		t.Errorf("OTPAuthURL = %q, want %q", got, wantURL)
	}

	svg, err := setup.QRCodeSVG()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(svg, "<svg ") || !strings.HasSuffix(svg, "</svg>") || !strings.Contains(svg, `viewBox="0 0 `) {
		t.Errorf("unexpected QRCodeSVG output: %q", svg[:min(len(svg), 120)])
	}

	for _, formatted := range []string{
		fmt.Sprintf("%v", setup),
		fmt.Sprintf("%#v", setup),
		setup.String(),
		setup.GoString(),
	} {
		if strings.Contains(formatted, setup.secret) {
			t.Errorf("formatted setup leaked secret: %q", formatted)
		}
	}
}
