package ai_test

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/ai"
	"go.laravel.com/aitest"
)

func TestRerankWireFormatsAndFailover(t *testing.T) {
	requests := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		requests[r.URL.Path+" "+r.Header.Get("Authorization")] = body

		response := ""
		switch {
		case r.URL.Path == "/cohere/rerank":
			response = `{"results":[{"index":2,"relevance_score":0.91},{"index":0,"relevance_score":0.12}],"meta":{"billed_units":{"input_tokens":192}}}`
		case r.URL.Path == "/voyage/rerank" && body["query"] == "overloaded":
			w.WriteHeader(http.StatusServiceUnavailable)
			response = `{"detail":"Try again later."}`
		case r.URL.Path == "/voyage/rerank":
			response = `{"data":[{"index":1,"relevance_score":0.45}],"model":"rerank-3","usage":{"total_tokens":8}}`
		case body["query"] == "out of range":
			response = `{"results":[{"index":3,"relevance_score":0.5}]}`
		default:
			response = `{"results":[{"index":1,"relevance_score":-0.2}],"model":"jina-reranker-v3.5","usage":{"total_tokens":15}}`
		}
		_, _ = w.Write([]byte(response))
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	cohere := ai.Cohere("cohere-key").BaseURL(srv.URL + "/cohere")
	voyage := ai.VoyageAI("voyage-key").BaseURL(srv.URL + "/voyage")
	jina := ai.Jina("jina-key").BaseURL(srv.URL + "/jina")
	documents := []string{"Billing", "Shipping", "Passwords"}

	got, err := ai.Rerank(documents, "How do I reset my password?").
		Limit(2).
		Provider(cohere).
		ProviderOption("cohere", "max_tokens_per_doc", 512).
		Run(ctx)
	if err != nil {
		t.Fatalf("Cohere rerank: %v", err)
	}
	want := &ai.RerankingResponse{
		Results: []ai.RankedDocument{
			{Index: 2, Document: "Passwords", Score: 0.91},
			{Index: 0, Document: "Billing", Score: 0.12},
		},
		Usage:    ai.Usage{InputTokens: 192},
		Provider: "cohere",
		Model:    "rerank-v5.0-pro",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Cohere response mismatch (-want +got):\n%s", diff)
	}
	wantBody := map[string]any{
		"model":              "rerank-v5.0-pro",
		"query":              "How do I reset my password?",
		"documents":          []any{"Billing", "Shipping", "Passwords"},
		"top_n":              2.0,
		"max_tokens_per_doc": 512.0,
	}
	if diff := cmp.Diff(wantBody, requests["/cohere/rerank Bearer cohere-key"]); diff != "" {
		t.Errorf("Cohere request mismatch (-want +got):\n%s", diff)
	}

	got, err = ai.Rerank(documents, "Where is my order?").Limit(1).Provider(voyage).Run(ctx)
	if err != nil {
		t.Fatalf("Voyage rerank: %v", err)
	}
	if got.Results[0].Document != "Shipping" || got.Usage.InputTokens != 8 {
		t.Errorf("unexpected Voyage response: %+v", got)
	}
	if topK := requests["/voyage/rerank Bearer voyage-key"]["top_k"]; topK != 1.0 {
		t.Errorf("Voyage top_k = %v, want 1", topK)
	}

	got, err = ai.Rerank(documents, "overloaded").Failover(voyage, jina).Run(ctx)
	if err != nil {
		t.Fatalf("failover rerank: %v", err)
	}
	if got.Provider != "jina" || got.Results[0].Score != -0.2 {
		t.Errorf("unexpected failover response: %+v", got)
	}
	if _, limited := requests["/jina/rerank Bearer jina-key"]["top_n"]; limited {
		t.Error("Jina request has a top_n without a limit")
	}

	_, err = ai.Rerank(documents, "out of range").Provider(jina).Run(ctx)
	var providerErr *ai.ProviderError
	if !errors.As(err, &providerErr) || !strings.Contains(err.Error(), "ranked document 3 of 3") {
		t.Errorf("expected an out-of-range error, got %v", err)
	}

	_, err = ai.Rerank(documents, "query").Provider(ai.OpenAI("k")).Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "does not support reranking") {
		t.Errorf("expected an unsupported provider error, got %v", err)
	}
}

func TestFakeReranking(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.FakeReranking(client).Respond(
		ai.RankedDocument{Index: 2, Score: 0.9},
		ai.RankedDocument{Index: 0, Score: 0.4},
	)
	documents := []string{"Billing", "Shipping", "Passwords"}

	nothing, err := ai.Rerank(nil, "empty").Run(client.Context())
	if err != nil || len(nothing.Results) != 0 {
		t.Fatalf("reranking nothing: %+v err=%v", nothing, err)
	}
	fake.AssertNothingReranked()

	scripted, err := ai.Rerank(documents, "reset password").Run(client.Context())
	if err != nil {
		t.Fatalf("scripted rerank: %v", err)
	}
	if scripted.Results[0].Document != "Passwords" || scripted.Results[1].Document != "Billing" {
		t.Errorf("unexpected scripted results: %+v", scripted.Results)
	}

	original, err := ai.Rerank(documents, "anything").Limit(2).Run(client.Context())
	if err != nil {
		t.Fatalf("default rerank: %v", err)
	}
	if len(original.Results) != 2 || original.Results[0].Index != 0 || original.Results[0].Score <= original.Results[1].Score {
		t.Errorf("unexpected default results: %+v", original.Results)
	}

	fake.AssertReranked(func(req aitest.RecordedReranking) bool {
		return req.Query == "anything" && req.Limit == 2 && slices.Equal(req.Documents, documents)
	})
	fake.AssertRerankedTimes(2)
}
