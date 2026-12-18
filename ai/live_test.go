package ai_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"go.laravel.com/ai"
)

func TestLiveProvidersGauntlet(t *testing.T) {
	if os.Getenv("LARAVEL_AI_LIVE") != "1" {
		t.Skip("set LARAVEL_AI_LIVE=1 to run live provider checks")
	}

	client := newTestClient(t)

	type mathInput struct {
		A int `json:"a" description:"First integer"`
		B int `json:"b" description:"Second integer"`
	}
	type mathAnswer struct {
		Sum  int      `json:"sum" description:"The sum of a and b" ai:"min=0,max=100"`
		Note string   `json:"note" description:"One short word" ai:"min_len=1"`
		Tags []string `json:"tags" description:"One or two labels" ai:"max_len=3"`
	}
	addTool := ai.Function("add_numbers", "Add two integers together", func(_ context.Context, in mathInput) (map[string]int, error) {
		return map[string]int{"sum": in.A + in.B}, nil
	})

	providers := []struct {
		name   string
		envKey string
		target ai.ProviderTarget
		model  ai.Model
	}{
		{"openai", "OPENAI_API_KEY", ai.Provider("openai"), ai.Cheapest},
		{"anthropic", "ANTHROPIC_API_KEY", ai.Provider("anthropic"), ai.Cheapest},
		{"gemini", "GEMINI_API_KEY", ai.Provider("gemini"), ai.Cheapest},
		{"laravel-cloud", "LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY", ai.Provider("laravel-cloud"), ai.Cheapest},
		{"laravel-cloud-openai", "LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY", ai.Provider("laravel-cloud"), ai.ModelID("openai/gpt-6-luna")},
		{"xai", "XAI_API_KEY", ai.Provider("xai"), ai.Cheapest},
	}

	for _, tc := range providers {
		t.Run(tc.name, func(t *testing.T) {
			if os.Getenv(tc.envKey) == "" {
				t.Skipf("%s not set", tc.envKey)
			}

			// 1. Plain text generation.
			res, err := ai.Prompt("Reply with only the word PONG.").
				Provider(tc.target).
				Model(tc.model).
				Run(client.Context())
			if err != nil {
				t.Fatalf("text: %v", err)
			}
			if !strings.Contains(strings.ToUpper(res.Text), "PONG") {
				t.Fatalf("text = %q, want PONG", res.Text)
			}
			t.Logf("[%s text] model=%s usage=%+v", tc.name, res.Model, res.Usage)

			// 2. Streaming text.
			var streamed strings.Builder
			sRes, err := ai.Prompt("Reply with only the word HELLO.").
				Provider(tc.target).
				Model(tc.model).
				Stream(client.Context()).
				Finish()
			if err != nil {
				t.Fatalf("stream: %v", err)
			}
			streamed.WriteString(sRes.Text)
			if !strings.Contains(strings.ToUpper(streamed.String()), "HELLO") {
				t.Fatalf("stream text = %q, want HELLO", streamed.String())
			}

			// 3. Structured output (including min/max and slice max_len constraints + Temperature portability).
			stRes, err := ai.Prompt("Compute 19 + 23 and return JSON with sum=42, a short note, and 1 tag.").
				Provider(tc.target).
				Model(tc.model).
				Temperature(0.2).
				Output[mathAnswer]().
				Run(client.Context())
			if err != nil {
				t.Fatalf("structured: %v", err)
			}
			if stRes.Output.Sum != 42 {
				t.Fatalf("structured sum = %d, want 42 (raw=%q)", stRes.Output.Sum, stRes.Text)
			}

			// 4. Tool calling loop + ToolChoiceNone portability.
			noToolRes, err := ai.Prompt("Reply with the word BLOCKED without calling tools.").
				Provider(tc.target).
				Model(tc.model).
				Tools(addTool).
				ToolChoice(ai.ToolChoiceNone).
				Run(client.Context())
			if err != nil {
				t.Fatalf("tool_choice=none: %v", err)
			}
			if strings.TrimSpace(noToolRes.Text) == "" {
				t.Fatalf("tool_choice=none returned empty text")
			}

			toolRes, err := ai.Prompt("Use the add_numbers tool to add 17 and 25, then state the result.").
				Provider(tc.target).
				Model(tc.model).
				Tools(addTool).
				Run(client.Context())
			if err != nil {
				t.Fatalf("tool loop: %v", err)
			}
			if len(toolRes.ToolCalls) == 0 || !strings.Contains(toolRes.Text, "42") {
				t.Fatalf("tool loop calls=%d text=%q", len(toolRes.ToolCalls), toolRes.Text)
			}
		})
	}
}
