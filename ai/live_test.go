package ai_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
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

func TestLiveMediaEmbeddingsAndClassificationGauntlet(t *testing.T) {
	if os.Getenv("LARAVEL_AI_LIVE") == "" {
		t.Skip("set LARAVEL_AI_LIVE=1 to run live media, embeddings, and classification tests")
	}

	client := newTestClient(t)
	ctx := client.Context()

	t.Run("embeddings/openai", func(t *testing.T) {
		if os.Getenv("OPENAI_API_KEY") == "" {
			t.Skip("OPENAI_API_KEY unset")
		}
		res, err := ai.Embeddings("Napa Valley wine", "Go web framework").
			Provider(ai.Provider("openai")).
			Dimensions(256).
			Run(ctx)
		if err != nil {
			t.Fatalf("OpenAI embeddings: %v", err)
		}
		if len(res.Embeddings) != 2 || len(res.Embeddings[0]) != 256 {
			t.Fatalf("unexpected dims: %d x %d", len(res.Embeddings), len(res.Embeddings[0]))
		}
		t.Logf("[openai embeddings] model=%s dims=%d tokens=%d", res.Model, len(res.Embeddings[0]), res.Usage.InputTokens)
	})

	t.Run("embeddings/gemini", func(t *testing.T) {
		if os.Getenv("GEMINI_API_KEY") == "" {
			t.Skip("GEMINI_API_KEY unset")
		}
		res, err := ai.Embed("Napa Valley wine").
			Provider(ai.Provider("gemini")).
			ForDocument().
			Dimensions(256).
			Run(ctx)
		if err != nil {
			t.Fatalf("Gemini embeddings: %v", err)
		}
		if len(res.Embedding) != 256 {
			t.Fatalf("unexpected dims: %d", len(res.Embedding))
		}
		t.Logf("[gemini embeddings] model=%s dims=%d", res.Model, len(res.Embedding))
	})

	t.Run("embeddings/laravel-cloud-nova", func(t *testing.T) {
		if os.Getenv("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY") == "" {
			t.Skip("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY unset")
		}
		pngBytes := decodeTestPNG()
		res, err := ai.Embeddings("A sunlit vineyard").
			Input(ai.FromBytes(pngBytes, "image/png")).
			ForDocument().
			Provider(ai.Provider("laravel-cloud")).
			Run(ctx)
		if err != nil {
			t.Fatalf("Laravel Cloud Nova embeddings: %v", err)
		}
		if len(res.Embeddings) != 2 || len(res.Embeddings[0]) == 0 || len(res.Embeddings[1]) == 0 {
			t.Fatalf("unexpected Nova response: %d vectors", len(res.Embeddings))
		}
		t.Logf("[laravel-cloud nova] model=%s dims=%d", res.Model, len(res.Embeddings[0]))
	})

	t.Run("classification/typesafe", func(t *testing.T) {
		key := os.Getenv("TYPESAFE_API_KEY")
		if key == "" {
			t.Skip("TYPESAFE_API_KEY unset")
		}
		provider := ai.TypeSafe(key)
		billing, err := ai.Classify("I was charged twice for the same order.").Decide("Is this a billing issue?").Provider(provider).Run(ctx)
		if err != nil || !billing.Result.IsTrue() || billing.Usage.InputTokens == 0 {
			t.Fatalf("billing classification: %+v, %v", billing, err)
		}

		for _, c := range []color.RGBA{{R: 255, A: 255}, {B: 255, A: 255}} {
			img := image.NewRGBA(image.Rect(0, 0, 320, 320))
			draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				t.Fatal(err)
			}
			res, err := ai.Classify("Check this upload").Attach(ai.FromBytes(buf.Bytes(), "image/png")).
				Decide("Is the image mostly red?").Provider(provider).Run(ctx)
			if err != nil || res.Result.IsTrue() != (c.R == 255) {
				t.Fatalf("image %v: %+v, %v", c, res, err)
			}
		}
	})

	t.Run("classification/laravel-cloud", func(t *testing.T) {
		if os.Getenv("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY") == "" {
			t.Skip("LARAVEL_CLOUD_MODEL_GATEWAY_API_KEY unset")
		}
		type triage struct {
			IsUrgent   bool            `json:"is_urgent" ask:"Does this customer message convey urgency?" ai:"threshold=0.6"`
			Department ai.ChoiceAnswer `json:"department" ask:"Which team should handle this?" ai:"options=billing|shipping|technical"`
			Sentiment  ai.ScoreAnswer  `json:"sentiment" ask:"How frustrated is the customer?" ai:"levels=Calm|Frustrated|Very angry"`
		}
		res, err := ai.ClassifyAs[triage]("URGENT: You double charged my credit card $500 and I need a refund immediately!").
			Provider(ai.Provider("laravel-cloud")).
			Run(ctx)
		if err != nil {
			t.Fatalf("Laravel Cloud classification: %v", err)
		}
		if res.Result.Department.Choice != "billing" {
			t.Fatalf("expected billing department, got %+v", res.Result.Department)
		}
		t.Logf("[laravel-cloud classify] model=%s urgent=%v dept=%s(%.2f) frustration=%.2f",
			res.Model, res.Result.IsUrgent, res.Result.Department.Choice, res.Result.Department.Probability, res.Result.Sentiment.Score)
	})

	t.Run("media/openai", func(t *testing.T) {
		if os.Getenv("OPENAI_API_KEY") == "" {
			t.Skip("OPENAI_API_KEY unset")
		}
		aud, err := ai.Audio("Hello from Laravel for Go.").Female().Provider(ai.Provider("openai")).Run(ctx)
		if err != nil {
			t.Fatalf("OpenAI audio: %v", err)
		}
		if len(aud.Bytes) < 500 {
			t.Fatalf("OpenAI audio too small: %d bytes", len(aud.Bytes))
		}
		tr, err := ai.Transcribe(ai.FromBytes(aud.Bytes, aud.MimeType).Name("speech.mp3")).
			Language("en").
			Provider(ai.Provider("openai")).
			Run(ctx)
		if err != nil {
			t.Fatalf("OpenAI transcribe: %v", err)
		}
		if !strings.Contains(strings.ToLower(tr.Text), "laravel") {
			t.Fatalf("OpenAI transcribe mismatch: %q", tr.Text)
		}
		img, err := ai.Image("A minimalist red geometric cube on white background").
			Square().
			Quality(ai.ImageQualityLow).
			Provider(ai.Provider("openai")).
			Run(ctx)
		if err != nil {
			t.Fatalf("OpenAI image: %v", err)
		}
		if len(img.Bytes()) < 1000 || !strings.HasPrefix(img.MimeType(), "image/") {
			t.Fatalf("OpenAI image invalid: len=%d mime=%q", len(img.Bytes()), img.MimeType())
		}
		t.Logf("[openai media] audio=%dB transcript=%q image=%dB(%s)", len(aud.Bytes), tr.Text, len(img.Bytes()), img.MimeType())
	})

	t.Run("media/gemini", func(t *testing.T) {
		if os.Getenv("GEMINI_API_KEY") == "" {
			t.Skip("GEMINI_API_KEY unset")
		}
		aud, err := ai.Audio("Laravel makes building web applications enjoyable.").Female().Provider(ai.Provider("gemini")).Run(ctx)
		if err != nil {
			t.Fatalf("Gemini audio: %v", err)
		}
		if aud.MimeType != "audio/wav" || len(aud.Bytes) < 500 || string(aud.Bytes[:4]) != "RIFF" {
			t.Fatalf("Gemini WAV invalid: len=%d mime=%q", len(aud.Bytes), aud.MimeType)
		}
		tr, err := ai.Transcribe(ai.FromBytes(aud.Bytes, "audio/wav").Name("speech.wav")).
			Language("en").
			Diarize().
			Provider(ai.Provider("gemini")).
			Run(ctx)
		if err != nil {
			t.Fatalf("Gemini transcribe: %v", err)
		}
		if !strings.Contains(strings.ToLower(tr.Text), "laravel") {
			t.Fatalf("Gemini transcribe mismatch: %q", tr.Text)
		}
		img, err := ai.Image("A simple blue circle on white paper").
			Square().
			Quality(ai.ImageQualityLow).
			Provider(ai.Provider("gemini")).
			Run(ctx)
		if err != nil {
			t.Fatalf("Gemini image: %v", err)
		}
		if len(img.Bytes()) < 1000 {
			t.Fatalf("Gemini image too small: %d", len(img.Bytes()))
		}
		t.Logf("[gemini media] wav=%dB transcript=%q segs=%d image=%dB(%s)", len(aud.Bytes), tr.Text, len(tr.Segments), len(img.Bytes()), img.MimeType())
	})

	t.Run("media/elevenlabs", func(t *testing.T) {
		if os.Getenv("ELEVENLABS_API_KEY") == "" {
			t.Skip("ELEVENLABS_API_KEY unset")
		}
		aud, err := ai.Audio("Welcome to Laravel Go.").Female().Provider(ai.Provider("eleven")).Run(ctx)
		if err != nil {
			t.Fatalf("ElevenLabs audio: %v", err)
		}
		if len(aud.Bytes) < 500 {
			t.Fatalf("ElevenLabs audio too small: %d", len(aud.Bytes))
		}
		tr, err := ai.Transcribe(ai.FromBytes(aud.Bytes, aud.MimeType).Name("eleven.mp3")).
			Language("en").
			Diarize().
			Provider(ai.Provider("eleven")).
			Run(ctx)
		if err != nil {
			t.Fatalf("ElevenLabs transcribe: %v", err)
		}
		if !strings.Contains(strings.ToLower(tr.Text), "laravel") || len(tr.Segments) == 0 {
			t.Fatalf("ElevenLabs transcribe mismatch: text=%q segs=%d", tr.Text, len(tr.Segments))
		}
		t.Logf("[elevenlabs media] audio=%dB transcript=%q segs=%d", len(aud.Bytes), tr.Text, len(tr.Segments))
	})

	t.Run("media/xai", func(t *testing.T) {
		if os.Getenv("XAI_API_KEY") == "" {
			t.Skip("XAI_API_KEY unset")
		}
		img, err := ai.Image("A simple green cube on a white studio table").
			Square().
			Quality(ai.ImageQualityLow).
			Provider(ai.Provider("xai")).
			Run(ctx)
		if err != nil {
			t.Fatalf("xAI image: %v", err)
		}
		if len(img.Bytes()) < 1000 || !strings.HasPrefix(img.MimeType(), "image/") {
			t.Fatalf("xAI image invalid: len=%d mime=%q", len(img.Bytes()), img.MimeType())
		}
		edited, err := ai.Image("Change the cube color to bright red").
			Attach(ai.FromBytes(img.Bytes(), img.MimeType()).Name("cube.jpg")).
			Square().
			Quality(ai.ImageQualityLow).
			Provider(ai.Provider("xai")).
			Run(ctx)
		if err != nil {
			t.Fatalf("xAI image edit: %v", err)
		}
		if len(edited.Bytes()) < 1000 {
			t.Fatalf("xAI edited image too small: %d", len(edited.Bytes()))
		}
		t.Logf("[xai media] image=%dB(%s) edited=%dB(%s)", len(img.Bytes()), img.MimeType(), len(edited.Bytes()), edited.MimeType())
	})
}

func decodeTestPNG() []byte {
	return []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
}
