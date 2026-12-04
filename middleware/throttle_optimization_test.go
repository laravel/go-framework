package middleware

import (
	"net/http/httptest"
	"testing"

	"go.laravel.com/rate"
	"go.laravel.com/web"
)

func TestThrottleKeyGeneration(t *testing.T) {
	t.Run("generates consistent keys", func(t *testing.T) {
		m := Throttle{Limit: rate.PerMinute(60)}
		r := httptest.NewRequest("GET", "/test", nil)
		req := &web.Request{Request: r}

		key1 := m.key(req, m.Limit)
		key2 := m.key(req, m.Limit)

		if key1 != key2 {
			t.Errorf("keys should be consistent: %q != %q", key1, key2)
		}
	})

	t.Run("bucket keys work correctly", func(t *testing.T) {
		m := Throttle{Bucket: "api-users"}
		r := httptest.NewRequest("GET", "/test", nil)
		req := &web.Request{Request: r}

		key := m.key(req, rate.PerMinute(60))

		if key == "" {
			t.Error("key should not be empty")
		}

		// Key should contain bucket name
		expectedSubstr := "|bucket:api-users"
		if !contains(key, expectedSubstr) {
			t.Errorf("key %q should contain %q", key, expectedSubstr)
		}
	})

	t.Run("custom By keys work correctly", func(t *testing.T) {
		m := Throttle{By: "team:42"}
		r := httptest.NewRequest("GET", "/test", nil)
		req := &web.Request{Request: r}

		key := m.key(req, rate.PerMinute(60))

		expectedSubstr := "|by:team:42"
		if !contains(key, expectedSubstr) {
			t.Errorf("key %q should contain %q", key, expectedSubstr)
		}
	})

	t.Run("global keys work correctly", func(t *testing.T) {
		m := Throttle{Global: true}
		r := httptest.NewRequest("GET", "/test", nil)
		req := &web.Request{Request: r}

		key := m.key(req, rate.PerMinute(60))

		expectedSubstr := "|global"
		if !contains(key, expectedSubstr) {
			t.Errorf("key %q should contain %q", key, expectedSubstr)
		}
	})

	t.Run("handles special characters in bucket name", func(t *testing.T) {
		// Before: strconv.Quote would add quotes and escaping
		// After: direct concatenation, special chars preserved as-is
		testCases := []string{
			"simple-bucket",
			"bucket_with_underscore",
			"bucket:with:colons",
			"bucket|with|pipes",
		}

		for _, bucketName := range testCases {
			m := Throttle{Bucket: bucketName}
			r := httptest.NewRequest("GET", "/test", nil)
			req := &web.Request{Request: r}

			key := m.key(req, rate.PerMinute(60))

			// Key should contain the bucket name as-is
			if !contains(key, bucketName) {
				t.Errorf("key %q should contain bucket name %q", key, bucketName)
			}
		}
	})
}

func TestThrottleKeyPerformance(t *testing.T) {
	m := Throttle{Limit: rate.PerMinute(60)}
	r := httptest.NewRequest("GET", "/test", nil)
	req := &web.Request{Request: r}

	// Warmup
	for i := 0; i < 100; i++ {
		m.key(req, m.Limit)
	}

	// Should complete quickly (this is not a benchmark, just a smoke test)
	for i := 0; i < 1000; i++ {
		key := m.key(req, m.Limit)
		if key == "" {
			t.Fatal("key should not be empty")
		}
	}
}

// Benchmark to verify optimization improves performance
func BenchmarkThrottleKey(b *testing.B) {
	m := Throttle{Bucket: "api-users"}
	r := httptest.NewRequest("GET", "/test", nil)
	req := &web.Request{Request: r}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.key(req, rate.PerMinute(60))
	}
}

func BenchmarkThrottleKeyWithBy(b *testing.B) {
	m := Throttle{By: "team:42"}
	r := httptest.NewRequest("GET", "/test", nil)
	req := &web.Request{Request: r}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.key(req, rate.PerMinute(60))
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && findSubstring(s, substr)
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
