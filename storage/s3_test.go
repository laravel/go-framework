package storage

import (
	"strings"
	"testing"
	"time"

	"go.laravel.com/config"
)

func TestS3BaseURLFollowsRecoveredRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("HOME", t.TempDir())

	opened, err := newS3(config.S3Disk{
		Bucket:      "acme",
		Credentials: config.AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bucket := opened.(*s3)
	disk := &Disk{name: "s3", driver: bucket}

	// Simulate an initial fallback to us-east-1 before IMDS recovers.
	if link, err := disk.URL(t.Context(), "invoices/1.pdf"); err != nil || link != "https://acme.s3.us-east-1.amazonaws.com/invoices/1.pdf" {
		t.Fatalf("initial URL = %q, %v", link, err)
	}

	// Once region discovery recovers to eu-west-1, both the host and the
	// SigV4 credential scope must use eu-west-1.
	bucket.region = func() string { return "eu-west-1" }

	if link, err := disk.URL(t.Context(), "invoices/1.pdf"); err != nil || link != "https://acme.s3.eu-west-1.amazonaws.com/invoices/1.pdf" {
		t.Errorf("URL after region recovery = %q, %v; want eu-west-1 host", link, err)
	}
	signed, err := disk.TemporaryURL(t.Context(), "invoices/1.pdf", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(signed, "https://acme.s3.eu-west-1.amazonaws.com/invoices/1.pdf?") || !strings.Contains(signed, "%2Feu-west-1%2Fs3%2Faws4_request") {
		t.Errorf("TemporaryURL after region recovery = %s, want eu-west-1 host and signing scope", signed)
	}
}
