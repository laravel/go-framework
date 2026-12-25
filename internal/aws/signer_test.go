package aws

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// The get-vanilla case of AWS's Signature Version 4 test suite.
func TestSignMatchesAWSTestSuite(t *testing.T) {
	s := Signer{Region: "us-east-1", Service: "service"}
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)

	s.signAt(Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}, req, PayloadHash(nil), time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))

	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization:\n got %s\nwant %s", got, want)
	}
}

// The example in AWS's guide to presigned URLs, "Authenticating Requests:
// Using Query Parameters".
func TestPresignMatchesAWSExample(t *testing.T) {
	s := Signer{Region: "us-east-1", Service: "s3"}
	link := &url.URL{Scheme: "https", Host: "examplebucket.s3.amazonaws.com", Path: "/test.txt"}

	got := s.presignAt(Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}, "GET", link, nil, 24*time.Hour, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))

	want := "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if got != want {
		t.Errorf("presign:\n got %s\nwant %s", got, want)
	}
}
