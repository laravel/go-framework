package ai_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.laravel.com/ai"
)

func TestAnthropicWireSyncStreamAndTokenNormalization(t *testing.T) {
	var seenPath, seenKey, seenVersion string
	var seenBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenKey = r.Header.Get("x-api-key")
		seenVersion = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)

		if stream, _ := seenBody["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			events := []string{
				`{"type":"message_start","message":{"id":"msg_s1","model":"claude-sonnet-5-5","usage":{"input_tokens":10,"cache_read_input_tokens":40,"cache_creation_input_tokens":5,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo!"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`,
				`{"type":"message_stop"}`,
			}
			for _, ev := range events {
				fmt.Fprintf(w, "data: %s\n\n", ev)
				flusher.Flush()
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_1",
			"model": "claude-sonnet-5-5",
			"stop_reason": "end_turn",
			"content": [
				{"type": "thinking", "thinking": "Step by step", "signature": "sig_1"},
				{"type": "text", "text": "{\"ok\":true}"}
			],
			"usage": {
				"input_tokens": 12,
				"cache_read_input_tokens": 100,
				"cache_creation_input_tokens": 20,
				"output_tokens": 18
			}
		}`))
	}))
	defer srv.Close()

	client := newTestClient(t)
	type out struct {
		OK bool `json:"ok"`
	}
	res, err := ai.Prompt("Check").
		Provider(ai.Anthropic("sk-ant-test").BaseURL(srv.URL)).
		Reasoning(ai.ReasoningLow).
		Output[out]().
		Run(client.Context())
	if err != nil {
		t.Fatalf("Anthropic sync: %v", err)
	}
	if seenPath != "/v1/messages" || seenKey != "sk-ant-test" || seenVersion != "2023-06-01" {
		t.Fatalf("headers/path mismatch: path=%q key=%q ver=%q", seenPath, seenKey, seenVersion)
	}
	if !res.Output.OK {
		t.Fatal("expected Output.OK = true")
	}
	// Anthropic normalizes InputTokens = input (12) + cache_read (100) + cache_write (20) = 132.
	if res.Usage.InputTokens != 132 || res.Usage.CacheReadTokens != 100 || res.Usage.CacheWriteTokens != 20 || res.Usage.UncachedInputTokens() != 32 {
		t.Fatalf("unexpected Anthropic usage: %+v", res.Usage)
	}
	if oc, ok := seenBody["output_config"].(map[string]any); !ok || oc["format"] == nil || oc["effort"] != "low" {
		t.Fatalf("expected output_config with format+effort, got %+v", seenBody["output_config"])
	}

	// Stream check.
	streamRes, err := ai.Prompt("Hi").
		Provider(ai.Anthropic("sk-ant-test").BaseURL(srv.URL)).
		Stream(client.Context()).
		Finish()
	if err != nil {
		t.Fatalf("Anthropic stream: %v", err)
	}
	if streamRes.Text != "Hello!" || streamRes.Usage.InputTokens != 55 || streamRes.Usage.OutputTokens != 7 {
		t.Fatalf("unexpected stream result: text=%q usage=%+v", streamRes.Text, streamRes.Usage)
	}
}

func TestOpenAIResponsesAndCompatibleWire(t *testing.T) {
	var seenAuth, seenPath string
	var seenStore any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		seenStore = body["store"]

		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id": "chatcmpl_1",
				"model": "llama3.2",
				"choices": [{"finish_reason":"stop","message":{"role":"assistant","content":"Local hello"}}],
				"usage": {"prompt_tokens": 8, "completion_tokens": 3}
			}`))
			return
		}

		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			lines := []string{
				`{"type":"response.created","response":{"id":"resp_s1","model":"gpt-6-luna"}}`,
				`{"type":"response.output_text.delta","delta":"Open"}`,
				`{"type":"response.output_text.delta","delta":"AI!"}`,
				`{"type":"response.completed","response":{"id":"resp_s1","model":"gpt-6-luna","status":"completed","usage":{"input_tokens":20,"output_tokens":6,"input_tokens_details":{"cached_tokens":5},"output_tokens_details":{"reasoning_tokens":2}}}}`,
			}
			for _, l := range lines {
				fmt.Fprintf(w, "data: %s\n\n", l)
				flusher.Flush()
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_1",
			"model": "gpt-6.2-sol",
			"status": "completed",
			"output": [{"type":"message","content":[{"type":"output_text","text":"Hello from Responses"}]}],
			"usage": {"input_tokens": 30, "output_tokens": 10, "input_tokens_details":{"cached_tokens":10}}
		}`))
	}))
	defer srv.Close()

	client := newTestClient(t)

	res, err := ai.Prompt("Hi").
		Provider(ai.OpenAI("sk-oa-test").BaseURL(srv.URL + "/v1")).
		Run(client.Context())
	if err != nil {
		t.Fatalf("OpenAI sync: %v", err)
	}
	if seenPath != "/v1/responses" || seenAuth != "Bearer sk-oa-test" || seenStore != false {
		t.Fatalf("unexpected request: path=%q auth=%q store=%v", seenPath, seenAuth, seenStore)
	}
	if res.Text != "Hello from Responses" || res.Usage.InputTokens != 30 || res.Usage.CacheReadTokens != 10 {
		t.Fatalf("unexpected OpenAI response: %+v", res)
	}

	sRes, err := ai.Prompt("Hi stream").
		Provider(ai.OpenAI("sk-oa-test").BaseURL(srv.URL + "/v1")).
		Model(ai.Cheapest).
		Stream(client.Context()).
		Finish()
	if err != nil {
		t.Fatalf("OpenAI stream: %v", err)
	}
	if sRes.Text != "OpenAI!" || sRes.Usage.ReasoningTokens != 2 || sRes.Usage.CacheReadTokens != 5 {
		t.Fatalf("unexpected OpenAI stream: text=%q usage=%+v", sRes.Text, sRes.Usage)
	}

	// OpenAI-compatible (Ollama).
	oRes, err := ai.Prompt("Hi local").
		Provider(ai.Ollama(srv.URL + "/v1")).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Ollama sync: %v", err)
	}
	if oRes.Text != "Local hello" || oRes.Usage.InputTokens != 8 {
		t.Fatalf("unexpected Ollama response: %+v", oRes)
	}
}

func TestGeminiInteractionsAndLaravelCloudDualRouting(t *testing.T) {
	var seenPaths []string
	var seenGoogKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.RequestURI())
		if k := r.Header.Get("x-goog-api-key"); k != "" {
			seenGoogKey = k
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/v1beta/interactions"):
			_, _ = w.Write([]byte(`{
				"id": "int_1",
				"model": "gemini-4-hydrogen",
				"status": "completed",
				"steps": [
					{"type":"thought","summary":[{"text":"Thinking"}]},
					{"type":"model_output","content":[{"type":"text","text":"Hello Gemini"}]}
				],
				"usage": {
					"total_input_tokens": 14,
					"total_output_tokens": 6,
					"total_thought_tokens": 11,
					"total_cached_tokens": 4
				}
			}`))
		case strings.HasSuffix(r.URL.Path, "/v1/anthropic/v1/messages"):
			_, _ = w.Write([]byte(`{
				"id": "msg_cloud",
				"model": "claude-sonnet-5-5",
				"stop_reason": "end_turn",
				"content": [{"type":"text","text":"Cloud Claude"}],
				"usage": {"input_tokens": 5, "output_tokens": 4}
			}`))
		case strings.HasSuffix(r.URL.Path, "/v1/openai/v1/responses"):
			_, _ = w.Write([]byte(`{
				"id": "resp_cloud",
				"model": "openai/gpt-6.2-sol",
				"status": "completed",
				"output": [{"type":"message","content":[{"type":"output_text","text":"Cloud OpenAI"}]}],
				"usage": {"input_tokens": 6, "output_tokens": 5}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := newTestClient(t)

	// Gemini Interactions + thought token inclusion in OutputTokens.
	gRes, err := ai.Prompt("Hi Gemini").
		Provider(ai.Gemini("gk-test").BaseURL(srv.URL)).
		Model(ai.Cheapest).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Gemini sync: %v", err)
	}
	if seenGoogKey != "gk-test" || gRes.Text != "Hello Gemini" || gRes.Reasoning != "Thinking" {
		t.Fatalf("unexpected Gemini response: key=%q text=%q reasoning=%q", seenGoogKey, gRes.Text, gRes.Reasoning)
	}
	if gRes.Usage.OutputTokens != 17 || gRes.Usage.ReasoningTokens != 11 || gRes.Usage.CacheReadTokens != 4 {
		t.Fatalf("unexpected Gemini usage: %+v", gRes.Usage)
	}

	// Laravel Cloud dual routing: Claude -> /v1/anthropic/v1/messages, OpenAI -> /v1/openai/v1/responses.
	c1, err := ai.Prompt("Claude via cloud").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Run(client.Context())
	if err != nil || c1.Text != "Cloud Claude" {
		t.Fatalf("Cloud Claude failed: err=%v resp=%+v", err, c1)
	}
	c2, err := ai.Prompt("OpenAI via cloud").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Model(ai.ModelID("openai/gpt-6.2-sol")).
		Run(client.Context())
	if err != nil || c2.Text != "Cloud OpenAI" {
		t.Fatalf("Cloud OpenAI failed: err=%v resp=%+v", err, c2)
	}

	// Laravel Cloud rejects remote URL attachments clearly.
	_, err = ai.Prompt("See URL").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Attach(ai.FromURL("https://example.com/a.png", "image/png")).
		Run(client.Context())
	if err == nil || !strings.Contains(err.Error(), "remote file URLs") {
		t.Fatalf("expected remote URL rejection on Laravel Cloud, got %v", err)
	}

	// Verify HTTP error classification (429, 529, 402).
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Mode") {
		case "429":
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
		case "529":
			w.WriteHeader(529)
			_, _ = w.Write([]byte(`{"error":{"type":"overloaded_error","message":"busy"}}`))
		case "402":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient credits"}}`))
		}
	}))
	defer errSrv.Close()

	_, err = ai.Prompt("x").Provider(ai.OpenAI("k").BaseURL(errSrv.URL)).Header("X-Mode", "429").Run(client.Context())
	var rl *ai.RateLimitedError
	if !errors.As(err, &rl) || rl.RetryAfter.Seconds() != 5 {
		t.Fatalf("expected RateLimitedError(5s), got %v", err)
	}
	_, err = ai.Prompt("x").Provider(ai.OpenAI("k").BaseURL(errSrv.URL)).Header("X-Mode", "529").Run(client.Context())
	var ov *ai.OverloadedError
	if !errors.As(err, &ov) {
		t.Fatalf("expected OverloadedError, got %v", err)
	}
	_, err = ai.Prompt("x").Provider(ai.OpenAI("k").BaseURL(errSrv.URL)).Header("X-Mode", "402").Run(client.Context())
	var ic *ai.InsufficientCreditsError
	if !errors.As(err, &ic) {
		t.Fatalf("expected InsufficientCreditsError, got %v", err)
	}
}
