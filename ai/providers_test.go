package ai_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestAnthropicThinkingAndSamplingFollowTheModelVersion(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`)
	}))
	defer srv.Close()

	client := newTestClient(t)
	prompt := ai.Prompt("Review this contract.").Provider(ai.Anthropic("key").BaseURL(srv.URL))
	for _, tt := range []struct {
		model    string
		thinking string
		sampling bool
	}{
		{"claude-sonnet-4-20250514", "enabled", true},
		{"claude-haiku-4-5-20251001", "enabled", true},
		{"claude-sonnet-4-6", "adaptive", true},
		{"claude-opus-4-7", "adaptive", false},
		{"anthropic/claude-opus-4.8", "adaptive", false},
		{"claude-sonnet-5", "adaptive", false},
		{"claude-opus-5-6", "adaptive", false},
		{"claude-mythos-preview", "adaptive", false},
	} {
		t.Run(tt.model, func(t *testing.T) {
			request := prompt.Model(ai.ModelID(tt.model)).Temperature(0.2).TopP(0.9)
			if _, err := request.Reasoning(ai.ReasoningHigh).Run(client.Context()); err != nil {
				t.Fatal(err)
			}
			thinking, _ := body["thinking"].(map[string]any)
			config, _ := body["output_config"].(map[string]any)
			if thinking["type"] != tt.thinking || (tt.thinking == "adaptive" && config["effort"] != "high") {
				t.Errorf("thinking = %v, effort = %v, want %s thinking", thinking, config["effort"], tt.thinking)
			}
			if body["temperature"] != nil || body["top_p"] != nil {
				t.Error("sent sampling parameters with reasoning enabled")
			}

			if _, err := request.Run(client.Context()); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"temperature", "top_p"} {
				if _, sent := body[key]; sent != tt.sampling {
					t.Errorf("sent %s = %t, want %t", key, sent, tt.sampling)
				}
			}
		})
	}
}

func TestStepsKeepTheUsageObjectTheirProviderReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.UnmarshalRead(r.Body, &body)

		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			// The stream reports the speed when the message starts and counts the searches when it ends.
			for _, event := range []string{
				`{"type":"message_start","message":{"id":"msg_2","usage":{"input_tokens":10,"output_tokens":1,"speed":"fast","server_tool_use":{"web_search_requests":0}}}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5,"server_tool_use":{"web_search_requests":3}}}`,
				`{"type":"message_stop"}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", event)
			}
			return
		}

		fmt.Fprint(w, `{
			"id": "msg_1",
			"stop_reason": "end_turn",
			"content": [{"type": "text", "text": "Hello"}],
			"usage": {"input_tokens": 10, "output_tokens": 5, "speed": "fast", "server_tool_use": {"web_search_requests": 3}}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t)
	prompt := ai.Prompt("Hi").Provider(ai.Anthropic("sk-ant-test").BaseURL(srv.URL))
	prompted, err := prompt.Run(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := prompt.Stream(client.Context()).Finish()
	if err != nil {
		t.Fatal(err)
	}

	want := `{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":3},"speed":"fast"}`
	for name, res := range map[string]*ai.Response[string]{"prompted": prompted, "streamed": streamed} {
		got := res.Steps[0].RawUsage.Clone()
		if err := got.Canonicalize(); err != nil || string(got) != want {
			t.Errorf("%s: RawUsage = %s (%v), want %s", name, got, err, want)
		}
	}
}

func TestAnthropicReplaysFallbackBlocksInPlace(t *testing.T) {
	const (
		fallback     = `{"type":"fallback","from":{"model":"claude-fable-5"},"to":{"model":"claude-opus-4-8"},"trigger":{"type":"refusal","category":"cyber"}}`
		search       = `{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"status"}}`
		searchResult = `{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]}`
	)

	replies := []string{
		// The first model streams part of its answer before it declines.
		"data: " + strings.Join([]string{
			`{"type":"message_start","message":{"model":"claude-fable-5"}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"old"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Let me "}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_old","name":"ping"}}`,
			`{"type":"content_block_stop","index":2}`,
			`{"type":"content_block_start","index":3,"content_block":` + search + `}`,
			`{"type":"content_block_stop","index":3}`,
			`{"type":"content_block_start","index":4,"content_block":` + searchResult + `}`,
			`{"type":"content_block_stop","index":4}`,
			`{"type":"content_block_start","index":5,"content_block":{"type":"server_tool_use","id":"srvtoolu_unanswered","name":"web_search","input":{}}}`,
			`{"type":"content_block_stop","index":5}`,
			`{"type":"content_block_start","index":6,"content_block":` + fallback + `}`,
			`{"type":"content_block_stop","index":6}`,
			`{"type":"content_block_start","index":7,"content_block":{"type":"thinking"}}`,
			`{"type":"content_block_delta","index":7,"delta":{"type":"signature_delta","signature":"new"}}`,
			`{"type":"content_block_stop","index":7}`,
			`{"type":"content_block_start","index":8,"content_block":{"type":"text"}}`,
			`{"type":"content_block_delta","index":8,"delta":{"type":"text_delta","text":"check."}}`,
			`{"type":"content_block_stop","index":8}`,
			`{"type":"content_block_start","index":9,"content_block":{"type":"tool_use","id":"toolu_new","name":"ping"}}`,
			`{"type":"content_block_stop","index":9}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
			`{"type":"message_stop"}`,
		}, "\n\ndata: ") + "\n\n",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n" +
			`data: {"type":"message_stop"}` + "\n\n",
		// Without streaming, the fallback block always comes first.
		`{"model":"claude-opus-4-8","stop_reason":"tool_use","content":[` + fallback + `,
			{"type":"text","text":"Checking."},
			{"type":"tool_use","id":"toolu_1","name":"ping","input":{}}]}`,
		`{"stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}`,
	}
	type request struct {
		Messages []struct {
			Content jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	var sent []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		_, _ = w.Write([]byte(replies[len(sent)]))
		sent = append(sent, body)
	}))
	defer srv.Close()

	client := newTestClient(t)
	ping := ai.Function("ping", "Ping.", func(context.Context, struct{}) (string, error) { return "pong", nil })
	prompt := ai.Prompt("Is it up?").Provider(ai.Anthropic("sk-ant-test").BaseURL(srv.URL)).Tools(ping)

	res, err := prompt.Stream(client.Context()).Finish()
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if step := res.Steps[0]; step.Text != "Let me check." || step.Model != "claude-opus-4-8" || len(step.ToolCalls) != 1 {
		t.Fatalf("unexpected first step: %+v", step)
	}
	if _, err := prompt.Run(client.Context()); err != nil {
		t.Fatalf("run: %v", err)
	}

	assertJSON := func(got jsontext.Value, want string) {
		t.Helper()
		wantJSON := jsontext.Value(want)
		if err := errors.Join(got.Canonicalize(), wantJSON.Canonicalize()); err != nil {
			t.Fatal(err)
		}
		if string(got) != string(wantJSON) {
			t.Fatalf("replayed content:\n got %s\nwant %s", got, wantJSON)
		}
	}
	assertJSON(sent[1].Messages[1].Content, `[{"type":"text","text":"Let me "},`+search+`,`+searchResult+`,`+fallback+`,
		{"type":"thinking","thinking":"","signature":"new"},
		{"type":"text","text":"check."},
		{"type":"tool_use","id":"toolu_new","name":"ping","input":{}}]`)
	assertJSON(sent[3].Messages[1].Content, `[`+fallback+`,
		{"type":"text","text":"Checking."},
		{"type":"tool_use","id":"toolu_1","name":"ping","input":{}}]`)
}

func TestAnthropicTurnsWithWebSearchesGoBackUnchanged(t *testing.T) {
	const (
		paused    = `[{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"Tulsa tax rate"}},{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://example.com/tulsa","title":"Tulsa","encrypted_content":"EqgfCioIARgB","page_age":null}]}]`
		callsTool = `[{"type":"text","text":"The rate is "},{"type":"text","text":"8.5%.","citations":[{"type":"web_search_result_location","url":"https://example.com/tulsa","title":"Tulsa","encrypted_index":"Eo8B","cited_text":"8.5%"}]},{"type":"server_tool_use","id":"srvtoolu_2","name":"web_search","input":{"query":"Tulsa"}},{"type":"tool_use","id":"toolu_1","name":"save_note","input":{"text":"8.5%"}}]`
		done      = `[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_2","content":[]},{"type":"text","text":"Done."}]`
	)
	replies := []struct{ stopReason, content string }{{"pause_turn", paused}, {"tool_use", callsTool}, {"end_turn", done}}

	type noteIn struct {
		Text string `json:"text"`
	}
	saveNote := ai.Function("save_note", "Save a note", func(_ context.Context, in noteIn) (string, error) {
		return "Saved: " + in.Text, nil
	})
	contentOf := func(t *testing.T, request map[string]any, message int) any {
		t.Helper()
		return request["messages"].([]any)[message].(map[string]any)["content"]
	}
	decode := func(t *testing.T, raw string) any {
		t.Helper()
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%t", streaming), func(t *testing.T) {
			var requests []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					t.Error(err)
				}
				reply := replies[len(requests)]
				requests = append(requests, body)
				if streaming {
					writeAnthropicStream(t, w, reply.stopReason, reply.content)
					return
				}
				fmt.Fprintf(w, `{"id":"msg_1","model":"m","stop_reason":%q,"content":%s}`, reply.stopReason, reply.content)
			}))
			defer srv.Close()

			client := newTestClient(t)
			pending := ai.Prompt("Find the tax rate in Tulsa.").
				Provider(ai.Anthropic("key").BaseURL(srv.URL)).
				Tools(ai.WebSearch(), saveNote)
			run := func() (*ai.Response[string], error) { return pending.Run(client.Context()) }
			if streaming {
				run = pending.Stream(client.Context()).Finish
			}
			res, err := run()
			if err != nil {
				t.Fatal(err)
			}

			if res.Text != "Done." || len(requests) != 3 {
				t.Fatalf("text = %q after %d requests, want %q after 3", res.Text, len(requests), "Done.")
			}
			if got, want := contentOf(t, requests[2], 1), decode(t, paused); !reflect.DeepEqual(got, want) {
				t.Errorf("paused turn went back as\n%v\nwant\n%v", got, want)
			}
			if got, want := contentOf(t, requests[2], 2), decode(t, callsTool); !reflect.DeepEqual(got, want) {
				t.Errorf("tool turn went back as\n%v\nwant\n%v", got, want)
			}
		})
	}
}

func TestAnthropicLeavesOutSearchesThatCanNoLongerBeAnswered(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		fmt.Fprint(w, `{"id":"msg_1","model":"m","stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}`)
	}))
	defer srv.Close()

	replay := func(data string) ai.ContentPart {
		return ai.ReplayPart(ai.ReplayBlock{Provider: "anthropic", Data: []byte(data)})
	}
	_, err := ai.Prompt("Never mind.").
		Provider(ai.Anthropic("key").BaseURL(srv.URL)).
		Messages(
			ai.Message{Role: ai.RoleAssistant, Parts: []ai.ContentPart{
				replay(`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_trimmed","content":[]}`),
				replay(`{"type":"server_tool_use","id":"srvtoolu_unanswered","name":"web_search","input":{}}`),
				ai.TextPart("I'll look."),
			}},
		).
		Run(newTestClient(t).Context())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "srvtoolu_") || !strings.Contains(body, "I'll look.") {
		t.Fatalf("request kept a search Anthropic would reject: %s", body)
	}
}

func writeAnthropicStream(t *testing.T, w http.ResponseWriter, stopReason, content string) {
	t.Helper()
	var blocks []map[string]any
	if err := json.Unmarshal([]byte(content), &blocks); err != nil {
		t.Fatal(err)
	}
	send := func(event map[string]any) {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Error(err)
		}
		fmt.Fprintf(w, "data: %s\n\n", raw)
	}

	for index, block := range blocks {
		var deltas []map[string]any
		switch block["type"] {
		case "text":
			deltas = append(deltas, map[string]any{"type": "text_delta", "text": block["text"]})
			citations, _ := block["citations"].([]any)
			for _, citation := range citations {
				deltas = append(deltas, map[string]any{"type": "citations_delta", "citation": citation})
			}
			block = map[string]any{"type": "text", "text": ""}
		case "tool_use", "server_tool_use":
			input, err := json.Marshal(block["input"])
			if err != nil {
				t.Error(err)
			}
			deltas = append(deltas, map[string]any{"type": "input_json_delta", "partial_json": string(input)})
			block["input"] = map[string]any{}
		}
		send(map[string]any{"type": "content_block_start", "index": index, "content_block": block})
		for _, delta := range deltas {
			send(map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
		}
		send(map[string]any{"type": "content_block_stop", "index": index})
	}
	send(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason}})
	send(map[string]any{"type": "message_stop"})
}

func TestProviderRequestsKeepToolDefinitionsAndResultsStable(t *testing.T) {
	type search struct {
		Query string `json:"query"`
		Limit int    `json:"limit,omitempty"`
		Area  string `json:"area"`
	}
	type result struct {
		Source string `json:"source,omitempty"`
		Answer string `json:"answer"`
	}
	tool := ai.Function("search", "Search the docs", func(context.Context, search) (map[string]string, error) {
		return map[string]string{"title": "Queries", "url": "/queries", "section": "Database"}, nil
	})
	ctx := newTestClient(t).Context()
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				requests = append(requests, string(body))
				reason, content := "end_turn", `[{"type":"text","text":"{\"source\":\"/queries\",\"answer\":\"Use join.\"}"}]`
				if !strings.Contains(string(body), `"tool_result"`) {
					reason, content = "tool_use", `[{"type":"tool_use","id":"toolu_1","name":"search","input":{"query":"joins","area":"db"}}]`
				}
				if stream {
					writeAnthropicStream(t, w, reason, content)
					return
				}
				fmt.Fprintf(w, `{"stop_reason":%q,"content":%s}`, reason, content)
			}))
			defer srv.Close()

			prompt := ai.Structured[result]("How do I join tables?").Provider(ai.Anthropic("key").BaseURL(srv.URL)).Tools(tool)
			const runs = 8
			for range runs {
				var err error
				if stream {
					_, err = prompt.Stream(ctx).Finish()
				} else {
					_, err = prompt.Run(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(requests) != 2*runs {
				t.Fatalf("expected two requests per run, got %d total", len(requests))
			}
			for i, body := range requests {
				if body != requests[i%2] {
					t.Fatalf("request changed at step %d:\n%s\n%s", i%2+1, requests[i%2], body)
				}
			}
			if !strings.Contains(requests[0], `"properties":{"query":{"type":"string"},"limit":{"type":"integer"},"area":{"type":"string"}}`) ||
				!strings.Contains(requests[0], `"required":["source","answer"]`) {
				t.Fatalf("schema fields lost declaration order: %s", requests[0])
			}
		})
	}
}

func TestOpenAIChoosesStrictModePerSchema(t *testing.T) {
	type product struct {
		Options map[string]string `json:"options,omitempty"`
	}
	type result struct {
		Details any `json:"details"`
	}
	add := ai.Function("add_to_cart", "Add a product.", func(context.Context, product) (string, error) {
		return "Added", nil
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
			return
		}

		var format map[string]any
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			format = body["response_format"].(map[string]any)["json_schema"].(map[string]any)
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"details\":42}"}}]}`)
		} else {
			tools := body["tools"].([]any)
			cart := tools[0].(map[string]any)
			if cart["strict"] != false || !reflect.DeepEqual(cart["parameters"], ai.MustSchemaOf[product]().Raw) {
				t.Errorf("expected the original optional map, got %v", cart)
			}
			if tools[1].(map[string]any)["strict"] != true {
				t.Errorf("expected a strict tool, got %v", tools[1])
			}
			format = body["text"].(map[string]any)["format"].(map[string]any)
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"details\":42}"}]}]}`)
		}
		if format["strict"] != false {
			t.Errorf("expected non-strict output, got %v", format)
		}
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	for _, provider := range []ai.ProviderTarget{ai.OpenAI("key").BaseURL(srv.URL), ai.Ollama(srv.URL)} {
		_, err := ai.Structured[result]("Add a red shirt.").Provider(provider).
			Tools(add, ai.Client("checkout", "Check out.", ai.NoInput)).Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTextOptionsFollowEachFailoverTarget(t *testing.T) {
	var primary, fallback map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			primary = body
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}

		fallback = body
		fmt.Fprint(w, `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"Hi"}]}]}`)
	}))
	defer srv.Close()

	_, err := ai.Agent("assistant").Option("store", true).Prompt("Hi").
		Failover(
			ai.OpenAICompatible(srv.URL, "key").Option("name", "local").Option("enable_thinking", true).Option("store", false),
			ai.Gemini("key").BaseURL(srv.URL).Option("background", false),
		).
		Option("gemini", map[string]any{"background": true}).
		Run(newTestClient(t).Context())
	if err != nil {
		t.Fatal(err)
	}
	if primary["store"] != true || primary["enable_thinking"] != true || primary["name"] != nil || primary["gemini"] != nil {
		t.Errorf("unexpected compatible request: %v", primary)
	}
	if fallback["store"] != true || fallback["background"] != true || fallback["enable_thinking"] != nil {
		t.Errorf("unexpected Gemini request: %v", fallback)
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

func TestOpenAIReplaysOutputItemsWithToolResults(t *testing.T) {
	items := []string{
		`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"first"}`,
		`{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking."}]}`,
		`{"type":"web_search_call","id":"ws_1","status":"completed"}`,
		`{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"second"}`,
	}
	wantJSON := `[` + strings.Join(items, ",") + `,
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"\"sunny\""}]`
	var want []map[string]any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	items = slices.Insert(items, 3, `{"type":"file_search_call","id":"fs_1","status":"completed"}`)
	items = append(items, `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"wether","arguments":"{}"}`)

	type location struct {
		City string `json:"city"`
	}
	weather := ai.Function("weather", "Look up the weather", func(context.Context, location) (string, error) {
		return "sunny", nil
	})
	ctx := newTestClient(t).Context()
	for name, provider := range map[string]ai.ProviderTarget{
		"openai": ai.OpenAI("key"),
		"xai":    ai.XAI("key"),
		"cloud":  ai.LaravelCloud("key").WithModel(ai.ModelID("openai/gpt-6.2-sol")),
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", name, stream), func(t *testing.T) {
				var body struct {
					Input []map[string]any `json:"input"`
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					first := body.Input == nil
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Error(err)
					}
					output := items
					if !first {
						output = nil
					}
					reply := `{"status":"completed","output":[` + strings.Join(output, ",") + `]}`
					if !stream {
						fmt.Fprint(w, reply)
						return
					}
					if first {
						fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"Checking."}`+"\n\n")
					}
					for i, item := range output {
						fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":%d,\"item\":%s}\n\n", i, item)
					}
					fmt.Fprint(w, `data: {"type":"response.completed","response":`+reply+"}\n\n")
				}))
				defer srv.Close()

				prompt := ai.Prompt("Weather in Paris?").Provider(provider.BaseURL(srv.URL)).Tools(weather).
					RepairToolCall(func(context.Context, ai.ToolRepairContext) (*ai.ToolCall, error) {
						return &ai.ToolCall{Name: "weather", Arguments: []byte(`{"city":"Paris"}`)}, nil
					})
				var err error
				if stream {
					_, err = prompt.Stream(ctx).Finish()
				} else {
					_, err = prompt.Run(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				if input := body.Input; len(input) == 0 || !reflect.DeepEqual(input[1:], want) {
					t.Fatalf("unexpected input after tool call: %v", input)
				}
			})
		}
	}
}

func TestOpenAIOptionalFieldsAcceptNull(t *testing.T) {
	type contact struct {
		Name  string  `json:"name"`
		Phone *string `json:"phone"`
		Plan  string  `json:"plan,omitempty" ai:"enum=free|pro"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
			return
		}
		for _, key := range []string{"text", "format", "schema", "properties", "plan"} {
			body, _ = body[key].(map[string]any)
		}
		if !reflect.DeepEqual(body["enum"], []any{"free", "pro", nil}) {
			t.Errorf("unexpected plan enum: %v", body["enum"])
		}

		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[
			{"type":"output_text","text":"{\"name\":\"Ana\",\"phone\":null,\"plan\":null}"}
		]}]}`)
	}))
	defer srv.Close()

	res, err := ai.Structured[contact]("Ana wrote to us.").
		Provider(ai.OpenAI("key").BaseURL(srv.URL)).
		Run(newTestClient(t).Context())
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != (contact{Name: "Ana"}) {
		t.Fatalf("unexpected contact: %+v", res.Output)
	}
}

func TestOpenAIRefusalsKeepTheirTextAndSkipStructuredOutputRepair(t *testing.T) {
	const response = `{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"I can't help."}]}]}`
	for name, test := range map[string]struct {
		target ai.ProviderTarget
		reply  string
		events []string
	}{
		"responses": {
			target: ai.OpenAI("key"),
			reply:  response,
			events: []string{
				`{"type":"response.refusal.delta","delta":"I can't"}`,
				`{"type":"response.refusal.delta","delta":" help."}`,
				`{"type":"response.completed","response":` + response + `}`,
			},
		},
		"chat completions": {
			target: ai.OpenAICompatible("", "key").WithModel(ai.ModelID("llama-3.3")),
			reply:  `{"choices":[{"message":{"content":null,"refusal":"I can't help."},"finish_reason":"stop"}]}`,
			events: []string{
				`{"choices":[{"delta":{"refusal":"I can't"}}]}`,
				`{"choices":[{"delta":{"refusal":" help."}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`[DONE]`,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				var body map[string]any
				_ = json.UnmarshalRead(r.Body, &body)
				if body["stream"] == true {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, event := range test.events {
						fmt.Fprintf(w, "data: %s\n\n", event)
					}
					return
				}
				_, _ = io.WriteString(w, test.reply)
			}))
			defer srv.Close()

			ctx := newTestClient(t).Context()
			prompt := ai.Prompt("Extract invoice").Provider(test.target.BaseURL(srv.URL))
			check := func(res *ai.Response[string], err error) {
				t.Helper()
				if err != nil || res.Text != "I can't help." || res.FinishReason != ai.FinishContentFilter {
					t.Errorf("expected a refusal, got %+v, %v", res, err)
				}
			}
			check(prompt.Run(ctx))
			check(prompt.Stream(ctx).Finish())

			_, err := prompt.Output[invoiceExtract]().Run(ctx)
			invalid, ok := errors.AsType[*ai.InvalidOutputError](err)
			if !ok || !strings.Contains(invalid.Message, "refused") || !strings.Contains(invalid.Message, "I can't help.") {
				t.Errorf("expected a refusal error, got %v", err)
			}
			if n := requests.Load(); n != 3 {
				t.Errorf("got %d requests, want 3 without a repair", n)
			}
		})
	}
}

func TestOpenAICompatibleStreamsKeepToolCallsApart(t *testing.T) {
	paris := []string{`call_a weather {"city":"Paris"}`}
	both := append(paris, `call_b weather {"city":"Rome"}`)

	for name, test := range map[string]struct {
		deltas []string
		want   []string
	}{
		"no index": {[]string{
			`{"id":"call_a","function":{"name":"weather","arguments":"{\"city\":\"Paris\"}"}}`,
			`{"id":"call_b","function":{"name":"weather","arguments":"{\"city\":\"Rome\"}"}}`,
		}, both},
		"one shared index": {[]string{
			`{"index":0,"id":"call_a","function":{"name":"weather","arguments":"{\"city\":\"Paris\"}"}}`,
			`{"index":0,"id":"call_b","function":{"name":"weather","arguments":"{\"city\":\"Rome\"}"}}`,
		}, both},
		"continuations without an index or ID": {[]string{
			`{"id":"call_a","function":{"name":"weather","arguments":""}}`,
			`{"function":{"arguments":"{\"city\":\"Paris\"}"}}`,
			`{"id":"call_b","function":{"name":"weather","arguments":""}}`,
			`{"function":{"arguments":"{\"city\":\"Rome\"}"}}`,
		}, both},
		"interleaved continuations with only an index": {[]string{
			`{"index":0,"id":"call_a","function":{"name":"weather","arguments":""}}`,
			`{"index":1,"id":"call_b","function":{"name":"weather","arguments":""}}`,
			`{"index":1,"function":{"arguments":"{\"city\":\"Rome\"}"}}`,
			`{"index":0,"function":{"arguments":"{\"city\":\"Paris\"}"}}`,
		}, both},
		"indexes counted from one": {[]string{
			`{"index":1,"id":"call_a","function":{"name":"weather","arguments":"{\"city\":\"Paris\"}"}}`,
		}, paris},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, delta := range test.deltas {
					fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[%s]}}]}\n\n", delta)
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer srv.Close()

			stream := ai.Prompt("What is the weather in Paris and in Rome?").
				Tools(ai.Client("weather", "The weather in a city.", ai.Schema{Raw: map[string]any{"type": "object"}})).
				Provider(ai.OpenAICompatible(srv.URL, "key").WithModel(ai.ModelID("llama-3.3"))).
				Stream(newTestClient(t).Context())
			var got []string
			for event, err := range stream.Events() {
				if err != nil {
					t.Fatal(err)
				}
				if event.Kind == ai.StreamEventToolCall {
					call := event.ToolCall
					got = append(got, fmt.Sprintf("%s %s %s", call.ID, call.Name, call.Arguments))
				}
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("tool calls = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWebSearchDomainFilters(t *testing.T) {
	client := newTestClient(t)
	allowed := ai.AllowedDomains("go.dev", "pkg.go.dev")
	blocked := ai.BlockedDomains("example.com")

	for _, test := range []struct {
		name     string
		provider ai.ProviderTarget
		option   ai.WebSearchOption
		want     string
	}{
		{"OpenAI allowed", ai.OpenAI("key"), allowed, `[{"filters":{"allowed_domains":["go.dev","pkg.go.dev"]},"type":"web_search"}]`},
		{"OpenAI blocked", ai.OpenAI("key"), blocked, `[{"filters":{"blocked_domains":["example.com"]},"type":"web_search"}]`},
		{"xAI allowed", ai.XAI("key"), allowed, `[{"filters":{"allowed_domains":["go.dev","pkg.go.dev"]},"type":"web_search"}]`},
		{"xAI blocked", ai.XAI("key"), blocked, `[{"filters":{"excluded_domains":["example.com"]},"type":"web_search"}]`},
		{"Gemini unrestricted", ai.Gemini("key"), nil, `[{"type":"google_search"}]`},
		{"Gemini allowed", ai.Gemini("key"), allowed, ""},
		{"Gemini blocked", ai.Gemini("key"), blocked, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.want == "" {
					t.Error("sent a restricted search to Gemini")
				}
				var body struct {
					Tools jsontext.Value `json:"tools"`
				}
				if err := json.UnmarshalRead(r.Body, &body); err != nil {
					t.Error(err)
				}
				if err := body.Tools.Canonicalize(); err != nil || string(body.Tools) != test.want {
					t.Errorf("sent tools %s, want %s", body.Tools, test.want)
				}
				fmt.Fprint(w, `{"status":"completed","output":[]}`)
			}))
			defer srv.Close()

			_, err := ai.Prompt("What changed in Go?").
				Provider(test.provider.BaseURL(srv.URL)).
				Tools(ai.WebSearch(test.option)).
				Run(client.Context())
			if test.want == "" {
				if err == nil || !strings.Contains(err.Error(), "domain") {
					t.Fatalf("expected a domain filter error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGeminiInteractionsAndLaravelCloudDualRouting(t *testing.T) {
	var seenGoogKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	c1, err := ai.Prompt("Claude via cloud").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Run(client.Context())
	if err != nil || c1.Text != "Cloud Claude" || c1.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("Cloud Claude failed: err=%v resp=%+v", err, c1)
	}
	c2, err := ai.Prompt("OpenAI via cloud").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Model(ai.ModelID("openai/gpt-6.2-sol")).
		Run(client.Context())
	if err != nil || c2.Text != "Cloud OpenAI" {
		t.Fatalf("Cloud OpenAI failed: err=%v resp=%+v", err, c2)
	}

	_, err = ai.Prompt("See URL").
		Provider(ai.LaravelCloud("lc-key").BaseURL(srv.URL)).
		Attach(ai.FromURL("https://example.com/a.png", "image/png")).
		Run(client.Context())
	var unsup *ai.UnsupportedAttachmentError
	if !errors.As(err, &unsup) || unsup.StatusCode() != 422 {
		t.Fatalf("expected UnsupportedAttachmentError (422) on Laravel Cloud, got %v", err)
	}
}

func TestOpenAICompatibleAttachments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		want := []map[string]any{
			{"type": "text", "text": "Compare the invoice and voice note."},
			{"type": "file", "file": map[string]any{"filename": "invoice.pdf", "file_data": "data:application/pdf;base64,JVBERg=="}},
			{"type": "input_audio", "input_audio": map[string]any{"format": "mp3", "data": "SUQz"}},
		}
		if len(body.Messages) != 1 || !reflect.DeepEqual(body.Messages[0].Content, want) {
			t.Errorf("unexpected messages: %+v", body.Messages)
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"They match."}}]}`)
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	_, err := ai.Prompt("Compare the invoice and voice note.").
		Attach(
			ai.FromBytes([]byte("%PDF"), "application/pdf").Name("invoice.pdf"),
			ai.FromBytes([]byte("ID3"), "audio/mpeg"),
		).
		Provider(ai.Ollama(srv.URL)).
		Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	_, err = ai.Prompt("Read the invoice.").
		Attach(ai.FromURL("https://example.com/invoice.pdf", "application/pdf")).
		Provider(ai.OpenAICompatible(srv.URL, "key")).
		Stream(ctx).Finish()
	if _, ok := errors.AsType[*ai.UnsupportedAttachmentError](err); !ok {
		t.Fatalf("expected UnsupportedAttachmentError, got %v", err)
	}
}

func TestProviderHTTPErrorClassification(t *testing.T) {
	client := newTestClient(t)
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

	_, err := ai.Prompt("x").Provider(ai.OpenAI("k").BaseURL(errSrv.URL)).Header("X-Mode", "429").Run(client.Context())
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

func TestOpenAICompatibleClassifiesErrorsInSuccessfulResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event string
		switch r.Header.Get("X-Mode") {
		case "rate-limit":
			event = `{"error":{"code":429,"message":"Slow down"}}`
		case "choice":
			event = `{"choices":[{"delta":{"content":"Partial"},"error":{"code":502,"message":"Upstream failed"}}]}`
		default:
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Invalid key: sk-test"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", event)
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	provider := ai.OpenAICompatible(srv.URL, "sk-test")
	_, err := ai.Prompt("Hi").Provider(provider).Run(ctx)
	if e, ok := errors.AsType[*ai.ProviderError](err); !ok || e.Status != 400 || e.Retryable || e.Message != "Invalid key: [redacted]" {
		t.Errorf("expected a non-retryable 400 with a redacted key, got %v", err)
	}

	_, err = ai.Prompt("Hi").Provider(provider).Header("X-Mode", "rate-limit").Stream(ctx).Finish()
	if _, ok := errors.AsType[*ai.RateLimitedError](err); !ok {
		t.Errorf("expected a rate limit error, got %v", err)
	}

	_, err = ai.Prompt("Hi").Provider(provider).Header("X-Mode", "choice").Stream(ctx).Finish()
	if e, ok := errors.AsType[*ai.ProviderError](err); !ok || e.Status != 502 || e.Message != "Upstream failed" {
		t.Errorf("expected the choice's error, got %v", err)
	}
}

func TestStreamsCutOffBeforeTheProviderFinishesFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var event string
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			event = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half an ans"}}`
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			event = `{"choices":[{"delta":{"content":"half an ans"},"finish_reason":null}]}`
		case strings.Contains(r.URL.Path, "/interactions"):
			event = `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"half an ans"}}`
		default:
			event = `{"type":"response.output_text.delta","item_id":"msg_1","delta":"half an ans"}`
		}
		_, _ = io.WriteString(w, "data: "+event+"\n\n")
	}))
	defer srv.Close()

	client := newTestClient(t)
	for name, target := range map[string]ai.ProviderTarget{
		"anthropic":         ai.Anthropic("key").BaseURL(srv.URL),
		"openai-compatible": ai.OpenAICompatible(srv.URL, "key"),
		"openai":            ai.OpenAI("key").BaseURL(srv.URL),
		"gemini":            ai.Gemini("key").BaseURL(srv.URL),
	} {
		res, err := ai.Prompt("Hi").Provider(target).Stream(client.Context()).Finish()
		if providerErr, ok := errors.AsType[*ai.ProviderError](err); !ok || providerErr.Provider != name {
			t.Errorf("%s: expected a ProviderError, got response %+v and error %v", name, res, err)
		}
	}
}

func TestToolCallsCutOffByTheTokenLimitDoNotRun(t *testing.T) {
	type refund struct {
		Summary string `json:"summary"`
	}
	type input struct {
		OrderID *int `json:"order_id"`
	}

	const (
		openAICall = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"refund_order","arguments":"{}"}`
		openAI     = `{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[` + openAICall + `]}`
		chatCalls  = `{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"refund_order","arguments":"{}"}}]}`
		gemini     = `{"id":"int_1","status":"incomplete","steps":[{"type":"function_call","id":"call_1","name":"refund_order","arguments":{}}]}`
	)
	anthropic := func(stopReason string) (string, []string) {
		return `{"id":"msg_1","stop_reason":"` + stopReason + `","content":[{"type":"tool_use","id":"call_1","name":"refund_order","input":{}}]}`,
			[]string{
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"refund_order","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"` + stopReason + `"}}`,
				`{"type":"message_stop"}`,
			}
	}
	maxTokens, maxTokensEvents := anthropic("max_tokens")
	contextWindow, contextWindowEvents := anthropic("model_context_window_exceeded")

	for name, test := range map[string]struct {
		target ai.ProviderTarget
		reply  string
		events []string
		// Gemini sends a call whole, so a client never sees its input start.
		wholeCalls bool
	}{
		"anthropic":                {target: ai.Anthropic("key"), reply: maxTokens, events: maxTokensEvents},
		"anthropic context window": {target: ai.Anthropic("key"), reply: contextWindow, events: contextWindowEvents},
		"openai": {target: ai.OpenAI("key"), reply: openAI, events: []string{
			`{"type":"response.output_item.added","item":` + openAICall + `}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{}"}`,
			`{"type":"response.output_item.done","item":` + openAICall + `}`,
			`{"type":"response.incomplete","response":` + openAI + `}`,
		}},
		"openai compatible": {
			target: ai.OpenAICompatible("", "key").WithModel(ai.ModelID("llama-3.3")),
			reply:  `{"choices":[{"message":` + chatCalls + `,"finish_reason":"length"}]}`,
			events: []string{`{"choices":[{"delta":` + chatCalls + `,"finish_reason":"length"}]}`},
		},
		"gemini": {target: ai.Gemini("key"), reply: gemini, events: []string{
			`{"event_type":"interaction.completed","interaction":` + gemini + `}`,
		}, wholeCalls: true},
	} {
		t.Run(name, func(t *testing.T) {
			var requests []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.UnmarshalRead(r.Body, &body)
				requests = append(requests, body)
				if len(requests)%2 == 0 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
					_, _ = io.WriteString(w, test.reply)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, event := range test.events {
					fmt.Fprintf(w, "data: %s\n\n", event)
				}
			}))
			defer srv.Close()

			refundOrder := ai.Function("refund_order", "Refund an order, or the latest order when no ID is given.",
				func(_ context.Context, in input) (string, error) {
					t.Errorf("refunded %v", in.OrderID)
					return "Refunded", nil
				})
			var steps []ai.Step
			// The empty reply isn't a refund, so the agent asks again, which fails here.
			prompt := ai.Output[refund](ai.Prompt("Refund order 4")).
				Tools(refundOrder).
				Provider(test.target.BaseURL(srv.URL)).
				OnStepFinish(func(_ context.Context, step ai.Step) error {
					steps = append(steps, step)
					return nil
				})
			ctx := newTestClient(t).Context()

			if _, err := prompt.Run(ctx); err == nil {
				t.Error("the prompt succeeded")
			}
			var inputErrors []string
			for event, err := range prompt.Stream(ctx).Events() {
				if err != nil {
					break
				}
				switch event.Kind {
				case ai.StreamEventToolCall:
					t.Errorf("the cut-off call was requested: %+v", event.ToolCall)
				case ai.StreamEventToolInputError:
					inputErrors = append(inputErrors, event.CallID)
				}
			}
			if !test.wholeCalls && !slices.Equal(inputErrors, []string{"call_1"}) {
				t.Errorf("input errors = %q", inputErrors)
			}

			if len(steps) != 2 {
				t.Fatalf("ran %d steps, want 2", len(steps))
			}
			for _, step := range steps {
				if step.FinishReason != ai.FinishLength || len(step.ToolCalls) > 0 {
					t.Errorf("unexpected step: %+v", step)
				}
			}
			for _, request := range []map[string]any{requests[1], requests[3]} {
				history, _ := json.Marshal([]any{request["input"], request["messages"]})
				if strings.Contains(string(history), "call_1") || strings.Contains(string(history), `{"role":"assistant"}`) {
					t.Errorf("the next request replays the cut-off reply: %s", history)
				}
			}
		})
	}
}

func TestStreamsFailOverOnlyBeforeTheFirstOutput(t *testing.T) {
	client := newTestClient(t)
	for name, delta := range map[string]string{
		"before output":  "",
		"after text":     `{"type":"text_delta","text":"Your order "}`,
		"after citation": `{"type":"citations_delta","citation":{"url":"https://example.com/orders"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if strings.HasSuffix(r.URL.Path, "/chat/completions") {
					if delta != "" {
						t.Error("contacted the fallback after streaming output")
					}
					fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"backup"},"finish_reason":"stop"}]}`+"\n\n")
					return
				}

				if delta != "" {
					fmt.Fprintf(w, `data: {"type":"content_block_delta","index":0,"delta":%s}`+"\n\n", delta)
				}
				fmt.Fprint(w, `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}`+"\n\n")
			}))
			defer srv.Close()

			var failure error
			res, err := ai.Prompt("Where is my order?").
				Failover(ai.Anthropic("key").BaseURL(srv.URL), ai.OpenAICompatible(srv.URL, "key")).
				Stream(client.Context()).
				OnError(func(_ context.Context, err error) { failure = err }).
				Finish()
			if delta == "" {
				if err != nil || failure != nil || res.Text != "backup" {
					t.Fatalf("expected the backup reply, got %+v, error %v, OnError %v", res, err, failure)
				}
				return
			}

			if _, ok := errors.AsType[*ai.OverloadedError](err); !ok || failure != err {
				t.Fatalf("expected the overload from Finish and OnError, got %v and %v", err, failure)
			}
		})
	}
}

func TestPromptsFailOverWhenAProviderTimesOut(t *testing.T) {
	answer := func(text string, delay time.Duration) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			reply := `{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]}]}`
			if strings.Contains(string(body), `"stream":true`) {
				w.Header().Set("Content-Type", "text/event-stream")
				_ = http.NewResponseController(w).Flush()
				reply = `data: {"type":"response.output_text.delta","item_id":"msg_1","delta":"` + text + `"}` + "\n\n" +
					`data: {"type":"response.completed","response":` + reply + `}` + "\n\n"
			}
			select {
			case <-time.After(delay):
				_, _ = io.WriteString(w, reply)
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	slow, fast := answer("slow", 5*time.Second), answer("fast", 0)

	client := newTestClient(t)
	prompt := ai.Prompt("Hi").Timeout(500 * time.Millisecond)
	backup := prompt.Provider(ai.Failover(ai.OpenAI("key").BaseURL(slow.URL), ai.OpenAI("key").BaseURL(fast.URL)))

	if res, err := backup.Run(client.Context()); err != nil || res.Output != "fast" {
		t.Errorf("run: got response %+v and error %v", res, err)
	}
	if res, err := backup.Stream(client.Context()).Finish(); err != nil || res.Output != "fast" {
		t.Errorf("stream: got response %+v and error %v", res, err)
	}

	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	backup = prompt.Provider(ai.Failover(ai.OpenAI("key").BaseURL(down.URL), ai.OpenAI("key").BaseURL(fast.URL)))
	if res, err := backup.Stream(client.Context()).Finish(); err != nil || res.Output != "fast" {
		t.Errorf("refused stream: got response %+v and error %v", res, err)
	}

	_, err := prompt.Provider(ai.OpenAI("key").BaseURL(slow.URL)).Run(client.Context())
	if !errors.Is(err, ai.ErrCancelled) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("without a backup: got error %v", err)
	}
}

func TestStepMiddlewareReplaysTheCachedAnswer(t *testing.T) {
	var request struct {
		Input []map[string]any `json:"input"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.UnmarshalRead(r.Body, &request); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"status":"completed","steps":[
			{"type":"thought","signature":"sig"},
			{"type":"model_output","content":[{"type":"text","text":"Pickup is at 12:00."}]}
		]}`)
	}))
	defer srv.Close()

	ctx := newDBTestClient(t).Context()
	owner := ai.OwnerFor("alice")
	provider := ai.Gemini("key").BaseURL(srv.URL)
	const answer = "Pickup is at noon."
	var cached []byte
	prompt := ai.Prompt("When can I collect my order?").Provider(provider).Use(ai.Middleware{
		Step: func(ctx context.Context, step *ai.PendingStep, next ai.NextStep) (ai.StepOutcome, error) {
			if cached != nil {
				var hit ai.StepOutcome
				err := json.Unmarshal(cached, &hit.Step)
				return hit, err
			}

			outcome, err := next(ctx, step)
			if err != nil {
				return outcome, err
			}
			outcome.Step.Text = answer
			cached, err = json.Marshal(outcome.Step)
			return outcome, err
		},
	})
	first, err := prompt.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Messages[1].Text(); got != answer {
		t.Errorf("edited message = %q, want %q", got, answer)
	}

	var streamed string
	var id ai.ConversationID
	for event, err := range prompt.ForUser(owner).Stream(ctx).Events() {
		if err != nil {
			t.Fatal(err)
		}
		switch event.Kind {
		case ai.StreamEventTextDelta:
			streamed += event.Delta
		case ai.StreamEventFinish:
			id = event.Response.ConversationID
			if got := event.Response.Messages[1].Text(); got != answer {
				t.Errorf("cached message = %q, want %q", got, answer)
			}
		}
	}
	if streamed != answer {
		t.Errorf("streamed %q, want %q", streamed, answer)
	}

	if _, err := ai.Prompt("Repeat that time").Provider(provider).Continue(id, owner).Run(ctx); err != nil {
		t.Fatal(err)
	}
	want := []any{map[string]any{"type": "text", "text": answer}}
	if input := request.Input; len(input) != 4 || input[1]["signature"] != "sig" || !reflect.DeepEqual(input[2]["content"], want) {
		t.Fatalf("Gemini received %v, want the thought signature and %q", request.Input, answer)
	}
}

func TestGeminiReplaysAssistantStepsWithRepairedToolCalls(t *testing.T) {
	var body struct {
		Input []map[string]any `json:"input"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first := body.Input == nil
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		if first {
			fmt.Fprint(w, `{"status":"requires_action","steps":[
				{"type":"thought","signature":"sig"},
				{"type":"model_output","content":[{"type":"text","text":"Checking."}]},
				{"type":"google_search_call","signature":"search"},
				{"type":"function_call","name":"wether","arguments":{"place":"Paris"},"signature":"call"}
			]}`)
			return
		}
		fmt.Fprint(w, `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"Sunny."}]}]}`)
	}))
	defer srv.Close()

	type location struct {
		City string `json:"city"`
	}
	weather := ai.Function("weather", "Look up the weather", func(context.Context, location) (string, error) {
		return "sunny", nil
	})
	previous := ai.Message{Role: ai.RoleAssistant, Parts: []ai.ContentPart{
		ai.ReplayPart(ai.ReplayBlock{Provider: "gemini", Kind: "thought", Data: []byte(`{"type":"thought","signature":"old"}`)}),
		ai.TextPart("Paris."),
	}}
	_, err := ai.Prompt("What's the weather there?").
		Provider(ai.Gemini("key").BaseURL(srv.URL)).
		Messages(ai.UserMessage("Where's the Eiffel Tower?"), previous).
		Tools(weather).
		RepairToolCall(func(context.Context, ai.ToolRepairContext) (*ai.ToolCall, error) {
			return &ai.ToolCall{Name: "weather", Arguments: []byte(`{"city":"Paris"}`)}, nil
		}).Run(newTestClient(t).Context())
	if err != nil {
		t.Fatal(err)
	}

	input := body.Input
	if len(input) != 9 || input[8]["type"] != "function_result" {
		t.Fatalf("unexpected Gemini input: %v", input)
	}
	id, _ := input[8]["call_id"].(string)
	var want []map[string]any
	if err := json.Unmarshal([]byte(fmt.Sprintf(`[
		{"type":"thought","signature":"old"},
		{"type":"model_output","content":[{"type":"text","text":"Paris."}]},
		{"type":"user_input","content":[{"type":"text","text":"What's the weather there?"}]},
		{"type":"thought","signature":"sig"},
		{"type":"model_output","content":[{"type":"text","text":"Checking."}]},
		{"type":"google_search_call","signature":"search"},
		{"type":"function_call","id":%q,"name":"weather","arguments":{"city":"Paris"},"signature":"call"}
	]`, id)), &want); err != nil {
		t.Fatal(err)
	}
	if id == "" || !reflect.DeepEqual(input[1:8], want) {
		t.Fatalf("unexpected Gemini replay: %v", input)
	}
}

func TestProviderCompatibilityFixes(t *testing.T) {
	client := newTestClient(t)

	var sawAnthropicBody map[string]any
	var sawOpenAIBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(bodyBytes, &payload)

		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			sawAnthropicBody = payload
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"msg_fix",
				"content":[
					{"type":"text","text":"{\"score\":4,\"tags\":[\"a\"]}","citations":[
						{"url":"https://docs.example.com","title":"Docs"},
						{"url":"https://docs.example.com","title":"Docs"}
					]}
				],
				"stop_reason":"end_turn",
				"usage":{"input_tokens":5,"output_tokens":5}
			}`))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			sawOpenAIBody = payload
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"resp_fix",
				"status":"completed",
				"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],
				"usage":{"input_tokens":5,"output_tokens":2}
			}`))
		case strings.HasSuffix(r.URL.Path, "/interactions"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"int_fix",
				"status":"completed",
				"outputs":[{
					"type":"text",
					"text":"Grounded reply",
					"annotations":[
						{"type":"url_citation","url":"https://laravel.com","title":"Laravel"},
						{"type":"url_citation","url":"https://laravel.com","title":"Laravel"}
					]
				}],
				"usage":{"total_input_tokens":5,"total_output_tokens":3}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	type constrained struct {
		Score int      `json:"score" ai:"min=1,max=5"`
		Tags  []string `json:"tags" ai:"max_len=3"`
	}
	dummyTool := ai.Function("noop", "Noop", func(_ context.Context, _ struct{}) (string, error) { return "ok", nil })

	// Anthropic: strips min/max/maxItems from output_config, omits temperature on Claude 5.x,
	// omits tools on ToolChoiceNone (no prior tool history), and deduplicates citations.
	anthRes, err := ai.Prompt("Score").
		Provider(ai.Anthropic("k").BaseURL(srv.URL)).
		Model(ai.ModelID("claude-sonnet-5-5")).
		Temperature(0.2).
		Tools(dummyTool).
		ToolChoice(ai.ToolChoiceNone).
		Output[constrained]().
		Run(client.Context())
	if err != nil {
		t.Fatalf("Anthropic structured failed: %v", err)
	}
	if anthRes.Output.Score != 4 {
		t.Fatalf("score = %d, want 4", anthRes.Output.Score)
	}
	if _, hasTemp := sawAnthropicBody["temperature"]; hasTemp {
		t.Fatalf("Claude 5.x request should omit temperature: %+v", sawAnthropicBody)
	}
	if _, hasTools := sawAnthropicBody["tools"]; hasTools {
		t.Fatalf("Anthropic ToolChoiceNone without tool history should omit tools: %+v", sawAnthropicBody)
	}
	rawBody, _ := json.Marshal(sawAnthropicBody)
	if strings.Contains(string(rawBody), `"minimum"`) || strings.Contains(string(rawBody), `"maxItems"`) {
		t.Fatalf("Anthropic output_config should strip unsupported schema keywords: %s", rawBody)
	}
	if len(anthRes.Citations) != 1 {
		t.Fatalf("Anthropic citations should be deduplicated, got %d", len(anthRes.Citations))
	}

	// OpenAI: omits temperature on GPT-6.x.
	_, err = ai.Prompt("Hi").
		Provider(ai.OpenAI("k").BaseURL(srv.URL)).
		Model(ai.ModelID("gpt-6.1-luna")).
		Temperature(0.2).
		Run(client.Context())
	if err != nil {
		t.Fatalf("OpenAI GPT-6.x failed: %v", err)
	}
	if _, hasTemp := sawOpenAIBody["temperature"]; hasTemp {
		t.Fatalf("OpenAI GPT-6.x request should omit temperature: %+v", sawOpenAIBody)
	}

	// Gemini: extracts deduplicated url_citation annotations from outputs.
	gemRes, err := ai.Prompt("Search").
		Provider(ai.Gemini("k").BaseURL(srv.URL)).
		Model(ai.Cheapest).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Gemini grounding failed: %v", err)
	}
	if len(gemRes.Citations) != 1 || gemRes.Citations[0].URL != "https://laravel.com" {
		t.Fatalf("Gemini citations = %+v", gemRes.Citations)
	}
}

func TestProviderErrorsRedactAnAPIKeyThatTheProviderQuotes(t *testing.T) {
	const key = "gsk-6d7e8f9a0b1c"
	const quoted = `{"type":"error","error":{"message":"Invalid API Key: ` + key + `"}}`
	client := newTestClient(t)

	rejects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, quoted)
	}))
	defer rejects.Close()
	streams := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", quoted)
	}))
	defer streams.Close()

	for name, provider := range map[string]ai.ProviderTarget{
		"rejected compatible": ai.OpenAICompatible(rejects.URL, key),
		"rejected anthropic":  ai.Anthropic(key).BaseURL(rejects.URL),
		"streamed openai":     ai.OpenAI(key).BaseURL(streams.URL),
		"streamed anthropic":  ai.Anthropic(key).BaseURL(streams.URL),
		"streamed gemini":     ai.Gemini(key).BaseURL(streams.URL),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ai.Prompt("Hi").Provider(provider).Model(ai.ModelID("some-model")).Stream(client.Context()).Finish()
			if err == nil || !strings.HasSuffix(err.Error(), "Invalid API Key: [redacted]") {
				t.Fatalf("error = %v, want the provider's message with the key redacted", err)
			}
		})
	}
}

func TestAnthropicPromptCachingAndSSEErrorMapping(t *testing.T) {
	client := newTestClient(t)

	var capturedBody map[string]any
	sseErrorType := ""
	sseErrorMsg := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		capturedBody = body

		if sseErrorType != "" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":%q,\"message\":%q}}\n\n", sseErrorType, sseErrorMsg)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"msg_cache_1",
			"model":"claude-sonnet-5-5",
			"content":[{"type":"text","text":"Cached reply"}],
			"stop_reason":"end_turn",
			"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":500,"cache_read_input_tokens":200}
		}`)
	}))
	defer srv.Close()

	type pingIn struct {
		Host string `json:"host"`
	}
	ping := ai.Function("ping", "Ping a host.", func(_ context.Context, in pingIn) (string, error) {
		return "pong:" + in.Host, nil
	})

	// 1. Prompt caching emits ephemeral cache_control on system block and last tool definition.
	res, err := ai.Agent("docs").
		Instructions("Long reference documentation.").
		Tools(ping).
		CacheInstructions(true).
		CacheToolDefinitions(true).
		Provider(ai.Anthropic("sk-ant").BaseURL(srv.URL)).
		Prompt("Explain caching").
		Run(client.Context())
	if err != nil {
		t.Fatalf("Anthropic cached Run failed: %v", err)
	}
	if res.Usage.CacheWriteTokens != 500 || res.Usage.CacheReadTokens != 200 {
		t.Fatalf("unexpected cache usage: %+v", res.Usage)
	}
	sysBlocks, ok := capturedBody["system"].([]any)
	if !ok || len(sysBlocks) != 1 {
		t.Fatalf("expected system array with cache_control, got %#v", capturedBody["system"])
	}
	sysMap, _ := sysBlocks[0].(map[string]any)
	if cc, _ := sysMap["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("system block missing ephemeral cache_control: %#v", sysMap)
	}
	toolBlocks, ok := capturedBody["tools"].([]any)
	if !ok || len(toolBlocks) != 1 {
		t.Fatalf("expected tools array, got %#v", capturedBody["tools"])
	}
	toolMap, _ := toolBlocks[0].(map[string]any)
	if cc, _ := toolMap["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("last tool block missing ephemeral cache_control: %#v", toolMap)
	}

	// 2. Anthropic SSE error events map to exact typed errors & retryability.
	sseErrorType, sseErrorMsg = "rate_limit_error", "too many requests"
	_, err = ai.Prompt("Hi").Provider(ai.Anthropic("sk-ant").BaseURL(srv.URL)).Stream(client.Context()).Finish()
	var rl *ai.RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("expected *ai.RateLimitedError for SSE rate_limit_error, got %T: %v", err, err)
	}

	sseErrorType, sseErrorMsg = "overloaded_error", "server busy"
	_, err = ai.Prompt("Hi").Provider(ai.Anthropic("sk-ant").BaseURL(srv.URL)).Stream(client.Context()).Finish()
	var ov *ai.OverloadedError
	if !errors.As(err, &ov) {
		t.Fatalf("expected *ai.OverloadedError for SSE overloaded_error, got %T: %v", err, err)
	}

	sseErrorType, sseErrorMsg = "billing_error", "credit balance is too low"
	_, err = ai.Prompt("Hi").Provider(ai.Anthropic("sk-ant").BaseURL(srv.URL)).Stream(client.Context()).Finish()
	var ic *ai.InsufficientCreditsError
	if !errors.As(err, &ic) {
		t.Fatalf("expected *ai.InsufficientCreditsError for SSE billing_error, got %T: %v", err, err)
	}

	sseErrorType, sseErrorMsg = "invalid_request_error", "bad tool schema"
	_, err = ai.Prompt("Hi").Provider(ai.Anthropic("sk-ant").BaseURL(srv.URL)).Stream(client.Context()).Finish()
	var pe *ai.ProviderError
	if !errors.As(err, &pe) || pe.Status != 400 || pe.Retryable {
		t.Fatalf("expected non-retryable 400 *ai.ProviderError, got %#v (%v)", pe, err)
	}
}

func TestOpenAICompatibleKeepsNumericContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)

		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, content := range []string{`"The price is $"`, `1000000`, `"."`} {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", content)
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":1000000}}]}`)
	}))
	defer srv.Close()

	client := newTestClient(t)
	provider := ai.OpenAICompatible(srv.URL+"/v1", "")

	streamed, err := ai.Prompt("What is the price?").Provider(provider).Model(ai.ModelID("llama-3.3")).Stream(client.Context()).Finish()
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if streamed.Text != "The price is $1000000." {
		t.Errorf("streamed text = %q, want %q", streamed.Text, "The price is $1000000.")
	}

	res, err := ai.Prompt("What is the price?").Provider(provider).Model(ai.ModelID("llama-3.3")).Run(client.Context())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Text != "1000000" {
		t.Errorf("text = %q, want %q", res.Text, "1000000")
	}
}
