package ai_test

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com"
	"go.laravel.com/ai"
	"go.laravel.com/aitest"
	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
	"go.laravel.com/laraveltest"
	"go.laravel.com/storage"
)

func encodeBase64Float32s(vals ...float32) string {
	buf := make([]byte, len(vals)*4)
	for i, v := range vals {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func TestEmbeddingsFakesCachingDeduplicationBatchingAndStreaming(t *testing.T) {
	var genEvents, doneEvents atomic.Int32
	client := newTestClient(t, func(o *laravel.Options) {
		o.Listeners = []laravel.Listener{
			laravel.Listen(func(_ context.Context, _ ai.GeneratingEmbeddings) error {
				genEvents.Add(1)
				return nil
			}),
			laravel.Listen(func(_ context.Context, _ ai.EmbeddingsGenerated) error {
				doneEvents.Add(1)
				return nil
			}),
		}
	})
	fake := aitest.FakeEmbeddings(client)

	// 1. Deterministic dimensions + caching (second call hits cache, zero provider call).
	r1, err := ai.Embed("Napa Valley has great wine.").Dimensions(8).ForDocument().Cache().Run(client.Context())
	if err != nil {
		t.Fatalf("first Embed: %v", err)
	}
	if len(r1.Embedding) != 8 || r1.Cached {
		t.Fatalf("first Embed dims=%d cached=%v", len(r1.Embedding), r1.Cached)
	}
	r2, err := ai.Embed("Napa Valley has great wine.").Dimensions(8).ForDocument().Header("X-Tenant", "acme").Cache().Run(client.Context())
	if err != nil {
		t.Fatalf("cached Embed: %v", err)
	}
	if !r2.Cached || ai.CosineSimilarity(r1.Embedding, r2.Embedding) < 0.9999 {
		t.Fatalf("expected cache hit with identical vector, cached=%v", r2.Cached)
	}
	fake.AssertGeneratedTimes(1)

	// 2. Within-batch deduplication & individual partial cache hits preserve input order.
	batch, err := ai.Embeddings(
		"Napa Valley has great wine.",
		"Fresh item A",
		"Fresh item A",
		"Fresh item B",
	).Dimensions(8).ForDocument().Cache().Run(client.Context())
	if err != nil {
		t.Fatalf("batch Embeddings: %v", err)
	}
	if len(batch.Embeddings) != 4 || batch.CacheHits != 1 {
		t.Fatalf("batch len=%d cacheHits=%d, want 4 and 1", len(batch.Embeddings), batch.CacheHits)
	}
	if ai.CosineSimilarity(batch.Embeddings[1], batch.Embeddings[2]) < 0.9999 {
		t.Fatal("deduplicated items should share identical vectors")
	}
	// Only 2 unique misses ("Fresh item A", "Fresh item B") should have been sent to provider.
	recs := fake.Recorded()
	if len(recs) != 2 || len(recs[1].Inputs) != 2 {
		t.Fatalf("expected 2 unique misses sent to provider, got %+v", recs[1].Inputs)
	}

	// 3. Batching + concurrent streaming with original offsets.
	var seenOffsets []int
	totalVecs := 0
	for chunk, err := range ai.Embeddings("a", "b", "c", "d", "e").Dimensions(4).Batch(2).Concurrency(2).Stream(client.Context()) {
		if err != nil {
			t.Fatalf("stream err: %v", err)
		}
		seenOffsets = append(seenOffsets, chunk.Offset)
		totalVecs += len(chunk.Embeddings)
	}
	if totalVecs != 5 || len(seenOffsets) != 3 {
		t.Fatalf("stream totalVecs=%d chunks=%d", totalVecs, len(seenOffsets))
	}

	// 4. Failover is explicitly rejected on embeddings.
	_, err = ai.Embed("no failover").Provider(ai.Failover(ai.Provider("openai"), ai.Provider("gemini"))).Run(client.Context())
	if err == nil || !strings.Contains(err.Error(), "failover") {
		t.Fatalf("expected failover rejection on embeddings, got %v", err)
	}

	// 5. Events dispatched.
	if genEvents.Load() < 2 || doneEvents.Load() < 2 {
		t.Fatalf("events gen=%d done=%d", genEvents.Load(), doneEvents.Load())
	}
}

func TestEmbeddingsWireAdaptersOpenAIGeminiAndLaravelCloud(t *testing.T) {
	client := newTestClient(t)

	var seenOpenAIBody map[string]any
	var seenGeminiPath string
	var seenCloudBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)

		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/openai/v1/embeddings"):
			seenCloudBody = payload
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"model":"amazon/nova-2-multimodal-embeddings",
				"data":[
					{"index":1,"embedding":"` + encodeBase64Float32s(0.2, 0.8) + `"},
					{"index":0,"embedding":"` + encodeBase64Float32s(0.9, 0.1) + `"}
				],
				"usage":{"prompt_tokens":14}
			}`))
		case strings.HasSuffix(r.URL.Path, "/embeddings"):
			seenOpenAIBody = payload
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"model":"text-embedding-3-small",
				"data":[
					{"index":1,"embedding":"` + encodeBase64Float32s(0.0, 1.0) + `"},
					{"index":0,"embedding":"` + encodeBase64Float32s(1.0, 0.0) + `"}
				],
				"usage":{"prompt_tokens":9}
			}`))
		case strings.Contains(r.URL.Path, ":embedContent"):
			seenGeminiPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"embedding":{"values":[0.25, 0.75]},
				"usageMetadata":{"promptTokenCount":6}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// OpenAI base64 decoding + out-of-order index sorting.
	oaiRes, err := ai.Embeddings("first", "second").
		Provider(ai.OpenAI("k").BaseURL(srv.URL)).
		Dimensions(2).
		Run(client.Context())
	if err != nil {
		t.Fatalf("OpenAI embeddings: %v", err)
	}
	if oaiRes.Embeddings[0][0] != 1.0 || oaiRes.Embeddings[1][1] != 1.0 || oaiRes.Usage.InputTokens != 9 {
		t.Fatalf("OpenAI embeddings mismatch: %+v", oaiRes)
	}
	if seenOpenAIBody["encoding_format"] != "base64" {
		t.Fatalf("expected base64 encoding_format, got %+v", seenOpenAIBody)
	}

	// Gemini multimodal embedding.
	gemRes, err := ai.Embed("A vineyard").
		Attach(ai.FromBytes([]byte{0x89, 'P', 'N', 'G'}, "image/png")).
		Provider(ai.Gemini("k").BaseURL(srv.URL)).
		Dimensions(2).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Gemini embeddings: %v", err)
	}
	if !strings.Contains(seenGeminiPath, "gemini-embedding-2:embedContent") || gemRes.Embedding[1] != 0.75 {
		t.Fatalf("Gemini path=%q res=%+v", seenGeminiPath, gemRes)
	}

	// Laravel Cloud Nova multimodal mix + remote URL 422 rejection.
	lcRes, err := ai.Embeddings("Vineyard caption").
		Input(ai.FromBytes([]byte{0x89, 'P', 'N', 'G'}, "image/png")).
		ForDocument().
		Provider(ai.LaravelCloud("k").BaseURL(srv.URL)).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Laravel Cloud embeddings: %v", err)
	}
	if len(lcRes.Embeddings) != 2 || lcRes.Embeddings[0][0] != 0.9 || seenCloudBody["input_type"] != "search_document" {
		t.Fatalf("Laravel Cloud mismatch: res=%+v body=%+v", lcRes, seenCloudBody)
	}

	_, err = ai.EmbedAttachment(ai.FromURL("https://example.com/a.png", "image/png")).
		Provider(ai.LaravelCloud("k").BaseURL(srv.URL)).
		Run(client.Context())
	var unsup *ai.UnsupportedAttachmentError
	if !errors.As(err, &unsup) || unsup.StatusCode() != 422 {
		t.Fatalf("expected 422 UnsupportedAttachmentError for Laravel Cloud remote URL, got %v", err)
	}
}

func TestClassificationFakesTypedStructAndWireAdapters(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.FakeClassification(client)

	// 1. Boolean shorthand + threshold.
	fake.Respond(true)
	isSpam, err := ai.Classify("Free crypto giveaway!").Decide("Is this spam?").Threshold(0.85).Bool(client.Context())
	if err != nil || !isSpam {
		t.Fatalf("Decide: isSpam=%v err=%v", isSpam, err)
	}
	fake.AssertClassified(func(r aitest.RecordedClassification) bool {
		return r.Contains("Free crypto")
	})

	// 2. ChooseFrom on domain structs.
	type dept struct {
		Name string
		Desc string
	}
	depts := []dept{
		{Name: "billing", Desc: "Payments and refunds"},
		{Name: "shipping", Desc: "Lost packages"},
	}
	fake.Respond("shipping")
	winner, ok, err := ai.ChooseFrom(depts, "Which team?", "My box never arrived", func(d dept) string { return d.Name }).
		Describe(func(d dept) string { return d.Desc }).
		Threshold(0.8).
		Run(client.Context())
	if err != nil || !ok || winner.Name != "shipping" {
		t.Fatalf("ChooseFrom: winner=%+v ok=%v err=%v", winner, ok, err)
	}

	// 3. Typed struct ClassifyAs[T] with bool threshold, ChoiceAnswer, and ScoreAnswer.
	type ticketTriage struct {
		IsUrgent    bool            `json:"is_urgent" ask:"Does this convey urgency?" ai:"threshold=0.8"`
		Department  ai.ChoiceAnswer `json:"department" ask:"Which team?" ai:"options=billing|shipping|technical"`
		Frustration ai.ScoreAnswer  `json:"frustration" ask:"How frustrated?" ai:"levels=Calm|Frustrated|Very angry"`
	}
	fake.Respond(
		aitest.NewClassificationReply().
			Boolean("is_urgent", 0.92).
			Choice("department", "billing", 0.88).
			Score("frustration", 1.6, 0.05, 0.30, 0.65),
	)
	triage, err := ai.ClassifyAs[ticketTriage]("Double charged my card!!").Run(client.Context())
	if err != nil {
		t.Fatalf("ClassifyAs: %v", err)
	}
	if !triage.Result.IsUrgent || triage.Result.Department.Choice != "billing" {
		t.Fatalf("triage mismatch: %+v", triage.Result)
	}
	topLbl, ok := triage.Result.Frustration.TopLabel()
	if !ok || topLbl != "Very angry" || !triage.Result.Frustration.MeetsNormalized(0.75) {
		t.Fatalf("frustration score mismatch: %+v", triage.Result.Frustration)
	}

	// 4. Wire test against Laravel Cloud / TypeSafe / Gemini evaluate formats + failover.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/cloudflare/v1/evaluate"):
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case strings.HasSuffix(r.URL.Path, "/v1beta/decisions"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"model":"gemini-decision-2",
				"answers":{
					"urgent":{"noul":0.91},
					"clarity":{"score":1.5,"probabilities":{"0":0.1,"1":0.3,"2":0.6},"legend":{"0":"Poor","1":"OK","2":"Great"}}
				},
				"usage":{"input_tokens":20}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client2 := newTestClient(t)
	res, err := ai.Classify("Database is down").
		Boolean("urgent", "Is this urgent?").
		Score("clarity", "How clear?", "Poor", "OK", "Great").
		Provider(ai.Failover(
			ai.LaravelCloud("lc-k").BaseURL(srv.URL),
			ai.Gemini("gem-k").BaseURL(srv.URL),
		)).
		Run(client2.Context())
	if err != nil {
		t.Fatalf("classification failover failed: %v", err)
	}
	if res.Provider != "gemini" {
		t.Fatalf("expected failover to gemini, got %q", res.Provider)
	}
	urg, _ := res.Boolean("urgent")
	clr, _ := res.Score("clarity")
	if !urg.IsTrueAbove(0.9) || clr.Normalized() != 0.75 {
		t.Fatalf("wire answers mismatch: urg=%+v clr=%+v", urg, clr)
	}
}

func TestImagesAudioTranscriptionsFakesStorageAndWireAdapters(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{}, laraveltest.FakeDisk())
	imgFake := aitest.FakeImages(client)
	audFake := aitest.FakeAudio(client)
	trFake := aitest.FakeTranscriptions(client)

	// 1. Images fake + StoreAs + DataURL + Response.
	img, err := ai.Image("A sunrise over Lisbon").Landscape().Quality(ai.ImageQualityHigh).Run(client.Context())
	if err != nil {
		t.Fatalf("Image: %v", err)
	}
	if img.MimeType() != "image/png" || !strings.HasPrefix(img.DataURL(), "data:image/png;base64,") {
		t.Fatalf("unexpected image mime/dataURL: %q", img.MimeType())
	}
	storedPath, err := img.StoreAs(client.Context(), "posters", "lisbon.png")
	if err != nil || storedPath != "posters/lisbon.png" {
		t.Fatalf("StoreAs: path=%q err=%v", storedPath, err)
	}
	exists, _ := storage.From(client.Context()).Exists(client.Context(), storedPath)
	if !exists {
		t.Fatal("stored image not found on disk")
	}
	imgFake.AssertGenerated(func(r aitest.RecordedImage) bool {
		return r.Contains("Lisbon") && r.IsLandscape()
	})

	// 2. Audio fake + Store + Response.
	aud, err := ai.Audio("Welcome to Laravel Go.").Female().Instructions("Speak warmly.").Run(client.Context())
	if err != nil {
		t.Fatalf("Audio: %v", err)
	}
	audPath, err := aud.Store(client.Context(), "announcements")
	if err != nil || !strings.HasPrefix(audPath, "announcements/") || !strings.HasSuffix(audPath, ".mp3") {
		t.Fatalf("Audio Store: path=%q err=%v", audPath, err)
	}
	audFake.AssertGenerated(func(r aitest.RecordedAudio) bool {
		return r.Contains("Laravel") && r.IsFemale()
	})

	// 3. Transcriptions fake + diarized segments.
	trFake.RespondSegments("Hello team.", ai.TranscriptionSegment{
		Text:         "Hello team.",
		Speaker:      "Speaker 1",
		StartSeconds: 0.0,
		EndSeconds:   1.5,
	})
	tr, err := ai.Transcribe(ai.FromStorage(audPath)).Language("en").Diarize().Run(client.Context())
	if err != nil || tr.Text != "Hello team." || len(tr.Segments) != 1 {
		t.Fatalf("Transcribe: %+v err=%v", tr, err)
	}
	trFake.AssertGenerated(func(r aitest.RecordedTranscription) bool {
		return r.Language == "en" && r.IsDiarized()
	})

	// 4. Wire tests: Gemini PCM->WAV, ElevenLabs TTS/STT, xAI image edit, OpenAI diarization guard.
	png1x1 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
	pcmB64 := base64.StdEncoding.EncodeToString(make([]byte, 48))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1beta/interactions"):
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"type":"audio"`) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"outputs":[{"type":"audio","data":"` + pcmB64 + `","sample_rate":24000,"channels":1}],"usage":{"total_input_tokens":5}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"outputs":[{"type":"image","data":"` + png1x1 + `","mime_type":"image/png"}],"usage":{"total_input_tokens":5}}`))
		case strings.Contains(r.URL.Path, "/text-to-speech/"):
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte{0xff, 0xfb, 0x90, 0x00})
		case strings.HasSuffix(r.URL.Path, "/speech-to-text"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"Ship it","audio_duration_secs":1.2,"words":[{"type":"word","text":"Ship","speaker_id":"speaker_0","start":0.0,"end":0.4}]}`))
		case strings.HasSuffix(r.URL.Path, "/images/generations"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + png1x1 + `","mime_type":"image/png"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client2 := newTestClient(t)

	// Gemini audio wraps raw PCM into a valid RIFF/WAVE file automatically.
	gemAud, err := ai.Audio("Hi").Provider(ai.Gemini("k").BaseURL(srv.URL)).Run(client2.Context())
	if err != nil {
		t.Fatalf("Gemini audio: %v", err)
	}
	if gemAud.MimeType != "audio/wav" || len(gemAud.Bytes) != 44+48 || string(gemAud.Bytes[:4]) != "RIFF" || string(gemAud.Bytes[8:12]) != "WAVE" {
		t.Fatalf("expected valid WAV header from Gemini PCM, len=%d mime=%q", len(gemAud.Bytes), gemAud.MimeType)
	}

	// ElevenLabs TTS + diarized STT.
	elAud, err := ai.Audio("Breaking news").Male().
		Provider(ai.ElevenLabs("k").BaseURL(srv.URL)).
		ProviderOption("eleven", "output_format", "mp3_44100_128").
		Timeout(10 * time.Second).
		Run(client2.Context())
	if err != nil || elAud.MimeType != "audio/mpeg" {
		t.Fatalf("ElevenLabs audio: %+v err=%v", elAud, err)
	}
	elTr, err := ai.Transcribe(ai.FromBytes(elAud.Bytes, "audio/mpeg")).
		Diarize().
		Provider(ai.ElevenLabs("k").BaseURL(srv.URL)).
		Run(client2.Context())
	if err != nil || elTr.Text != "Ship it" || len(elTr.Segments) != 1 || elTr.Usage.AudioSeconds == nil {
		t.Fatalf("ElevenLabs transcribe: %+v err=%v", elTr, err)
	}

	// xAI image generation + mask rejection guard.
	xaiImg, err := ai.Image("Neon cube").Square().Quality(ai.ImageQualityLow).Provider(ai.XAI("k").BaseURL(srv.URL)).Run(client2.Context())
	if err != nil || xaiImg.MimeType() != "image/png" {
		t.Fatalf("xAI image: %+v err=%v", xaiImg, err)
	}
	_, err = ai.Image("Edit").Mask(ai.FromBytes([]byte{1}, "image/png")).Provider(ai.XAI("k").BaseURL(srv.URL)).Run(client2.Context())
	if err == nil || !strings.Contains(err.Error(), "mask") {
		t.Fatalf("expected xAI mask rejection, got %v", err)
	}

	// OpenAI explicit gpt-transcribe diarization guard.
	_, err = ai.Transcribe(ai.FromBytes(elAud.Bytes, "audio/mpeg")).Model("gpt-transcribe").Diarize().Provider(ai.OpenAI("k").BaseURL(srv.URL)).Run(client2.Context())
	if err == nil || !strings.Contains(err.Error(), "diarization") {
		t.Fatalf("expected OpenAI gpt-transcribe diarization error, got %v", err)
	}
}

func TestElevenLabsVoices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	defer srv.Close()

	client := newTestClient(t)
	speech := ai.Audio("Hello").Provider(ai.ElevenLabs("key").BaseURL(srv.URL))
	for _, tc := range []struct {
		request *ai.PendingAudio
		voiceID string
	}{
		{speech, "QtY3JBOUKEB5xzrRfOKc"},
		{speech.Female(), "QtY3JBOUKEB5xzrRfOKc"},
		{speech.Male(), "fnYMz3F5gMEDGMWcH1ex"},
		{speech.Voice("my-voice"), "my-voice"},
	} {
		audio, err := tc.request.Run(client.Context())
		if err != nil {
			t.Fatal(err)
		}
		if want := "/text-to-speech/" + tc.voiceID; string(audio.Bytes) != want {
			t.Errorf("ElevenLabs path = %q, want %q", audio.Bytes, want)
		}
	}
}

func TestEmbeddingStreamSharesCacheWithRunAndReportsUsage(t *testing.T) {
	var genEvents atomic.Int32
	var lastHits, lastMisses atomic.Int32
	var lastTokens atomic.Uint64
	client := laraveltest.New(t, laravel.Options{
		Listeners: []laravel.Listener{
			laravel.Listen(func(_ context.Context, e ai.EmbeddingsGenerated) error {
				genEvents.Add(1)
				lastHits.Store(int32(e.CacheHits))
				lastMisses.Store(int32(e.CacheMisses))
				lastTokens.Store(e.Usage.TotalTokens())
				return nil
			}),
		},
	})
	ctx := client.Context()

	embFake := aitest.FakeEmbeddings(client)
	var streamed int
	for batch, err := range ai.Embeddings("alpha", "beta", "gamma").Batch(2).Cache().Stream(ctx) {
		if err != nil {
			t.Fatalf("Stream first pass: %v", err)
		}
		streamed += len(batch.Embeddings)
	}
	if streamed != 3 || genEvents.Load() != 1 || lastHits.Load() != 0 || lastMisses.Load() != 3 || lastTokens.Load() == 0 {
		t.Fatalf("first Stream: count=%d events=%d hits=%d misses=%d tokens=%d",
			streamed, genEvents.Load(), lastHits.Load(), lastMisses.Load(), lastTokens.Load())
	}
	callsAfterFirst := len(embFake.Recorded())

	var billedTokens uint64
	for batch, err := range ai.Embeddings("alpha", "beta", "gamma").Batch(2).Cache().Stream(ctx) {
		if err != nil {
			t.Fatalf("Stream second pass: %v", err)
		}
		billedTokens += batch.Usage.TotalTokens()
	}
	if billedTokens != 0 || len(embFake.Recorded()) != callsAfterFirst || genEvents.Load() != 2 || lastHits.Load() != 3 || lastMisses.Load() != 0 {
		t.Fatalf("second Stream should hit cache: tokens=%d calls=%d->%d events=%d hits=%d",
			billedTokens, callsAfterFirst, len(embFake.Recorded()), genEvents.Load(), lastHits.Load())
	}

	runRes, err := ai.Embeddings("alpha", "beta").Cache().Run(ctx)
	if err != nil || runRes.CacheHits != 2 {
		t.Fatalf("Run after Stream: hits=%d err=%v", runRes.CacheHits, err)
	}
}

func TestEmbeddingStreamAndRunReadBatchesFromTheSelectedStore(t *testing.T) {
	t.Setenv("AI_EMBEDDINGS_CACHE_INDIVIDUALLY", "false")
	client := newDBTestClient(t, db.Migration{Name: "2026_01_02_000000_create_cache_tables", Run: cache.CreateTables})
	ctx := client.Context()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]},{"index":1,"embedding":[0,1]}]}`))
	}))
	defer srv.Close()

	batch := ai.Embeddings("alpha", "beta").Provider(ai.OpenAI("key").BaseURL(srv.URL)).Cache().CacheStore("database")
	for range 2 {
		for _, err := range batch.Stream(ctx) {
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	res, err := batch.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.CacheHits != 2 || requests.Load() != 1 {
		t.Fatalf("got %d cache hits and %d provider requests, want 2 hits and 1 request", res.CacheHits, requests.Load())
	}
}

func TestImageRejectsNilUpload(t *testing.T) {
	client := newTestClient(t)
	aitest.FakeImages(client)
	if _, err := ai.Image("paint it").Upload(nil).Run(client.Context()); err == nil || !strings.Contains(err.Error(), "upload attachment is nil") {
		t.Fatalf("expected nil upload error, got %v", err)
	}
}

func TestAudioStoreUsesTheMimeTypeForGeneratedFilenames(t *testing.T) {
	ctx := laraveltest.New(t, laravel.Options{}, laraveltest.FakeDisk()).Context()

	for _, test := range []struct{ mimeType, extension string }{
		{"audio/aac", ".aac"},
		{"audio/unknown", ".bin"},
		{"application/octet-stream", ".bin"},
	} {
		audio := ai.AudioResponse{Bytes: []byte("speech"), MimeType: test.mimeType}
		path, err := audio.Store(ctx, "narrations")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(path, test.extension) {
			t.Errorf("stored %s as %q, want extension %s", test.mimeType, path, test.extension)
		}
	}
}

func TestAudioStoreAsInfersExtensionFromMimeType(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{}, laraveltest.FakeDisk())
	ctx := client.Context()
	audFake := aitest.FakeAudio(client)
	audFake.RespondWithMime([]byte("RIFF....WAVE"), "audio/wav")
	aud, err := ai.Audio("hello").Provider(ai.Provider("")).Run(ctx)
	if err != nil || aud.Extension() != "wav" {
		t.Fatalf("Audio with empty provider / Extension(): ext=%q err=%v", aud.Extension(), err)
	}
	stored, err := aud.StoreAs(ctx, "narrations", "doc-1")
	if err != nil || stored != "narrations/doc-1.wav" {
		t.Fatalf("StoreAs auto extension: path=%q err=%v", stored, err)
	}
}

func TestClassificationFakeValidatesChoiceAndRatingShorthand(t *testing.T) {
	client := newTestClient(t)
	ctx := client.Context()
	clsFake := aitest.FakeClassification(client)
	clsFake.Respond("bogus")
	if _, err := ai.Classify("hi").Choose("Pick", "billing", "shipping").Run(ctx); err == nil {
		t.Fatal("expected unknown choice key error")
	}
	clsFake.Respond(true)
	if _, err := ai.Classify("hi").Rate("Clarity?", "Unclear", "Adequate", "Clear").Run(ctx); err == nil {
		t.Fatal("expected bool shorthand rejection for Rate")
	}
	clsFake.Respond(2.0)
	rateRes, err := ai.Classify("hi").Rate("Clarity?", "Unclear", "Adequate", "Clear").Run(ctx)
	if err != nil {
		t.Fatalf("Rate numeric shorthand: %v", err)
	}
	if label, ok := rateRes.Result.TopLabel(); !ok || label != "Clear" {
		t.Fatalf("Rate TopLabel = (%q, %v), want (Clear, true)", label, ok)
	}
}

func TestDiarizedTranscriptionSegments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/speech-to-text"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"text":"Hello world. Hi there.",
				"audio_duration_secs":3.5,
				"words":[
					{"type":"word","text":"Hello","speaker_id":"speaker_0","start":0.0,"end":0.4},
					{"type":"spacing","text":" "},
					{"type":"word","text":"world.","speaker_id":"speaker_0","start":0.4,"end":0.9},
					{"type":"spacing","text":" "},
					{"type":"word","text":"Hi","speaker_id":"speaker_1","start":1.2,"end":1.5},
					{"type":"spacing","text":" "},
					{"type":"word","text":"there.","speaker_id":"speaker_1","start":1.5,"end":2.0}
				]
			}`))
		case strings.HasSuffix(r.URL.Path, "/audio/transcriptions"):
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "gpt-4o-transcribe-diarize") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"expected auto-selected diarize model"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"text":"Hello there.",
				"segments":[{"speaker":"A","text":" Hello there. ","start":0.0,"end":3.8500000000000005}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	elTr, err := ai.Transcribe(ai.FromBytes([]byte("mp3"), "audio/mpeg")).
		Diarize().
		Provider(ai.ElevenLabs("k").BaseURL(srv.URL)).
		Run(ctx)
	if err != nil || len(elTr.Segments) != 2 || elTr.Segments[0].Text != "Hello world." || elTr.Segments[1].Text != "Hi there." {
		t.Fatalf("ElevenLabs merged segments: %+v err=%v", elTr, err)
	}

	oaTr, err := ai.Transcribe(ai.FromBytes([]byte("mp3"), "audio/mpeg")).
		Diarize().
		Provider(ai.OpenAI("k").BaseURL(srv.URL)).
		Run(ctx)
	if err != nil || len(oaTr.Segments) != 1 || oaTr.Segments[0].Text != "Hello there." || oaTr.Segments[0].EndSeconds != 3.85 {
		t.Fatalf("OpenAI auto-diarize & trim/round: %+v err=%v", oaTr, err)
	}
}

func TestTranscriptionNormalizesMimeParameters(t *testing.T) {
	type uploadedPart struct {
		filename    string
		contentType string
	}
	var got []uploadedPart

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("MultipartReader: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("NextPart: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if part.FormName() == "file" {
				got = append(got, uploadedPart{
					filename:    part.FileName(),
					contentType: part.Header.Get("Content-Type"),
				})
			}
			_, _ = io.Copy(io.Discard, part)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer srv.Close()

	ctx := newTestClient(t).Context()
	if _, err := ai.Transcribe(ai.FromBytes([]byte("webm"), "audio/webm;codecs=opus")).
		Provider(ai.OpenAI("k").BaseURL(srv.URL)).
		Run(ctx); err != nil {
		t.Fatalf("OpenAI webm: %v", err)
	}
	if _, err := ai.Transcribe(ai.FromBytes([]byte("mp4"), "Audio/MP4; codecs=mp4a.40.2")).
		Provider(ai.OpenAI("k").BaseURL(srv.URL)).
		Run(ctx); err != nil {
		t.Fatalf("OpenAI mp4: %v", err)
	}
	if _, err := ai.Transcribe(ai.FromBytes([]byte("webm"), "audio/webm;codecs=opus")).
		Provider(ai.ElevenLabs("k").BaseURL(srv.URL)).
		Run(ctx); err != nil {
		t.Fatalf("ElevenLabs webm: %v", err)
	}

	want := []uploadedPart{
		{filename: "file.webm", contentType: "audio/webm"},
		{filename: "file.m4a", contentType: "audio/mp4"},
		{filename: "file.webm", contentType: "audio/webm"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("upload %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSimilaritySearchToolAndSimilarToWithPostgres(t *testing.T) {
	pgURL := os.Getenv("LARAVEL_TEST_POSTGRES_URL")
	if pgURL == "" {
		t.Skip("set LARAVEL_TEST_POSTGRES_URL to test pgvector similarity search")
	}
	t.Setenv("DATABASE_URL", pgURL)

	client := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{postgres.Driver},
	})
	ctx := client.Context()

	schema := db.From(ctx).Schema()
	if err := schema.EnsureVectorExtension(ctx); err != nil {
		t.Fatalf("EnsureVectorExtension: %v", err)
	}
	const table = "ai_similarity_test_docs"
	_ = schema.DropIfExists(ctx, table)
	t.Cleanup(func() { _ = schema.DropIfExists(ctx, table) })

	if err := schema.Create(ctx, table, func(tb *db.Blueprint) {
		tb.ID()
		tb.String("title")
		tb.Boolean("published")
		tb.Vector("embedding", 3).Index()
	}); err != nil {
		t.Fatalf("Create table: %v", err)
	}

	if err := db.Table(table).Insert(ctx,
		db.Values{"title": "Napa Wine Guide", "published": true, "embedding": ai.Embedding{1, 0, 0}},
		db.Values{"title": "Draft Napa Notes", "published": false, "embedding": ai.Embedding{1, 0, 0}},
		db.Values{"title": "Redis Caching", "published": true, "embedding": ai.Embedding{0, 1, 0}},
	); err != nil {
		t.Fatalf("Insert docs: %v", err)
	}

	embFake := aitest.FakeEmbeddings(client)
	embFake.RespondFunc(func(rec aitest.RecordedEmbedding) ([]ai.Embedding, error) {
		out := make([]ai.Embedding, len(rec.Inputs))
		for i, in := range rec.Inputs {
			if strings.Contains(strings.ToLower(in.Text), "wine") {
				out[i] = ai.Embedding{0.99, 0.1, 0}
			} else {
				out[i] = ai.Embedding{0, 1, 0}
			}
		}
		return out, nil
	})

	type doc struct {
		ID        int64        `db:"id" json:"id"`
		Title     string       `db:"title" json:"title"`
		Published bool         `db:"published" json:"published"`
		Embedding ai.Embedding `db:"embedding" json:"embedding"`
	}

	// 1. ai.SimilarTo query helper.
	q, err := ai.SimilarTo(ctx, db.Table(table).WhereEq("published", true), "embedding", "best wine", 0.7)
	if err != nil {
		t.Fatalf("SimilarTo: %v", err)
	}
	docs, err := q.Limit(5).Get[doc](ctx)
	if err != nil {
		t.Fatalf("Get docs: %v", err)
	}
	if len(docs) != 1 || docs[0].Title != "Napa Wine Guide" {
		t.Fatalf("expected only published Napa Wine Guide, got %+v", docs)
	}

	// 2. Built-in ai.SimilaritySearch agent tool strips the embedding column from JSON output.
	textFake := aitest.New(client).PreventStrayPrompts()
	textFake.Respond(
		aitest.Call("similarity_search", map[string]any{"query": "best wine"}),
		aitest.Text("Read Napa Wine Guide."),
	)
	searchTool := ai.SimilaritySearch[doc](table, "embedding").
		MinSimilarity(0.7).
		Limit(5).
		Query(func(q *db.Query) *db.Query { return q.WhereEq("published", true) })

	res, err := ai.Prompt("Find articles about wine").Tools(searchTool).Run(ctx)
	if err != nil {
		t.Fatalf("agent similarity_search run: %v", err)
	}
	if len(res.ToolResults) != 1 {
		t.Fatalf("expected 1 tool result, got %d", len(res.ToolResults))
	}
	outJSON := string(res.ToolResults[0].Output)
	if !strings.Contains(outJSON, "Napa Wine Guide") || strings.Contains(outJSON, "Draft Napa Notes") || strings.Contains(outJSON, `"embedding"`) {
		t.Fatalf("unexpected similarity_search output (should include published match and strip embedding): %s", outJSON)
	}

	// 3. Direct db.Embed on Insert and string inputs to WhereVectorSimilarTo / OrderByVectorDistance.
	callsBefore := len(embFake.Recorded())
	if err := db.Table(table).Insert(ctx,
		db.Values{"title": "Sonoma Wine Trail", "published": true, "embedding": db.Embed("Sonoma wine vineyards")},
		db.Values{"title": "Go Concurrency", "published": true, "embedding": db.Embed("goroutines and channels")},
	); err != nil {
		t.Fatalf("Insert with db.Embed: %v", err)
	}
	if len(embFake.Recorded()) != callsBefore+1 {
		t.Fatalf("expected multi-row db.Embed insert to batch into 1 embedding call, got %d", len(embFake.Recorded())-callsBefore)
	}
	lastInsertCall := embFake.Recorded()[len(embFake.Recorded())-1]
	if lastInsertCall.Purpose != ai.PurposeDocument || len(lastInsertCall.Inputs) != 2 {
		t.Fatalf("expected PurposeDocument batch of 2, got purpose=%q len=%d", lastInsertCall.Purpose, len(lastInsertCall.Inputs))
	}

	callsBeforeQuery := len(embFake.Recorded())
	directDocs, err := db.Table(table).
		WhereEq("published", true).
		WhereVectorSimilarTo("embedding", "sonoma wine tour", 0.7).
		Limit(5).
		Get[doc](ctx)
	if err != nil {
		t.Fatalf("WhereVectorSimilarTo(string): %v", err)
	}
	if len(directDocs) != 2 {
		t.Fatalf("expected 2 published wine docs, got %+v", directDocs)
	}
	if len(embFake.Recorded()) != callsBeforeQuery+1 {
		t.Fatalf("expected WhereVectorSimilarTo(string) to deduplicate WHERE+ORDER BY into 1 call, got %d", len(embFake.Recorded())-callsBeforeQuery)
	}
	if embFake.Recorded()[len(embFake.Recorded())-1].Purpose != ai.PurposeQuery {
		t.Fatalf("expected PurposeQuery, got %q", embFake.Recorded()[len(embFake.Recorded())-1].Purpose)
	}

	orderedDocs, err := db.Table(table).
		WhereEq("published", true).
		OrderByVectorDistance("embedding", "sonoma wine tour").
		Limit(2).
		Get[doc](ctx)
	if err != nil || len(orderedDocs) != 2 {
		t.Fatalf("OrderByVectorDistance(string): %+v err=%v", orderedDocs, err)
	}
}

func TestTypeSafeClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer ts-test" {
			t.Errorf("unexpected TypeSafe request to %s", r.URL.Path)
		}
		var body struct {
			Model string `json:"model"`
			State struct {
				Input  map[string]string `json:"input"`
				Images []string          `json:"images"`
			} `json:"state"`
			Assets map[string]map[string]string `json:"assets"`
			Images []string                     `json:"images"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		if body.Model != "jev-1.14.0" || body.State.Input["text"] != "Check this upload" || body.State.Input["category"] != "photo" {
			t.Errorf("unexpected model or state: %+v", body)
		}
		if r.Header.Get("TypeSafe-Danger-Zone-Images") != "true" || body.Images != nil || len(body.Assets) != 2 || len(body.State.Images) != 2 {
			t.Errorf("unexpected image request: %+v", body)
		} else {
			for i, format := range []string{"png", "jpg"} {
				asset := body.Assets[body.State.Images[i]]
				if asset["type"] != "image" || asset["format"] != format || asset["data_base64"] != base64.StdEncoding.EncodeToString([]byte(format)) {
					t.Errorf("unexpected asset %d: %+v", i, asset)
				}
			}
		}
		_, _ = w.Write([]byte(`{"answers":{"safe":{"noul":0.97}},"usage":{"input_tokens":64}}`))
	}))
	defer srv.Close()

	res, err := ai.Classify("Check this upload").Context(map[string]any{"category": "photo"}).
		Attach(ai.FromBytes([]byte("png"), "image/png")).Attach(ai.FromBytes([]byte("jpg"), "image/jpeg")).
		Boolean("safe", "Is this content safe?").Provider(ai.TypeSafe("ts-test").BaseURL(srv.URL + "/v1/")).Run(newTestClient(t).Context())
	if err != nil || res.Usage.InputTokens != 64 {
		t.Fatalf("TypeSafe response: %+v, %v", res, err)
	}
}

func TestClassificationFailurePreservesUsage(t *testing.T) {
	var failed []ai.ClassificationFailed
	client := newTestClient(t, func(o *laravel.Options) {
		o.Listeners = []laravel.Listener{laravel.Listen(func(_ context.Context, event ai.ClassificationFailed) error {
			failed = append(failed, event)
			return nil
		})}
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("TypeSafe-Danger-Zone-Images") != "" {
			t.Error("text request enabled images")
		}
		_, _ = w.Write([]byte(`{"answers":{"billing":{"noul":0.98}},"usage":{"input_tokens":120,"output_tokens":3}}`))
	}))
	defer srv.Close()

	_, err := ai.Classify("I was charged twice.").
		Boolean("billing", "Is this about billing?").Boolean("urgent", "Is this urgent?").
		Provider(ai.TypeSafe("ts-test").BaseURL(srv.URL)).Run(client.Context())
	want := ai.Usage{InputTokens: 120, OutputTokens: 3}
	if e, ok := errors.AsType[*ai.ProviderError](err); !ok || e.Usage == nil || *e.Usage != want {
		t.Fatalf("expected a provider error with usage, got %v", err)
	}
	if len(failed) != 1 || failed[0].Usage == nil || *failed[0].Usage != want || failed[0].QuestionCount != 2 {
		t.Fatalf("unexpected classification failures: %+v", failed)
	}
}

func TestLaravelCloudAndTypeSafeGatewayGuards(t *testing.T) {
	var hits atomic.Int32
	var lastPath string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model":"cloudflare/clef-2",
			"answers":{"refund":{"type":"noul","noul":0.93}},
			"usage":{"input_tokens":40,"output_tokens":0}
		}`))
	}))
	defer srv.Close()

	client := newTestClient(t)
	ctx := client.Context()
	cloud := func() ai.ProviderTarget { return ai.LaravelCloud("lc-gw-key").BaseURL(srv.URL) }

	// 1. Criteria keys are sent as "true" / "false", and both clef and jev models hit /v1/cloudflare/v1/evaluate.
	for _, model := range []string{"cloudflare/clef-2", "jev-1.14.0"} {
		_, err := ai.Classify("I want my money back").
			BooleanWithCriteria("refund", "Is this a refund request?", "Asks for money back", "General inquiry").
			Provider(cloud()).
			Model(model).
			Run(ctx)
		if err != nil {
			t.Fatalf("model %s: %v", model, err)
		}
		if lastPath != "/v1/cloudflare/v1/evaluate" {
			t.Fatalf("model %s hit %q, want /v1/cloudflare/v1/evaluate", model, lastPath)
		}
		qs, _ := lastBody["questions"].(map[string]any)
		refund, _ := qs["refund"].(map[string]any)
		criteria, _ := refund["criteria"].(map[string]any)
		if criteria["true"] != "Asks for money back" || criteria["false"] != "General inquiry" {
			t.Fatalf("unexpected criteria keys: %#v", criteria)
		}
	}

	hitsBeforeGuards := hits.Load()

	// 2. Attachment-only classification refused before sending.
	if _, err := ai.ClassifyAttachment(ai.FromBytes([]byte("png"), "image/png")).
		Boolean("red", "Is it red?").
		Provider(cloud()).
		Run(ctx); err == nil || !strings.Contains(err.Error(), "needs text") {
		t.Fatalf("expected attachment-only refusal, got %v", err)
	}

	// 3. GIF and remote URL attachments on Clef refused before sending.
	if _, err := ai.Classify("A photo").
		Attach(ai.FromBytes([]byte("gif"), "image/gif")).
		Boolean("red", "Is it red?").
		Provider(cloud()).
		Run(ctx); err == nil || !strings.Contains(err.Error(), "image/gif") {
		t.Fatalf("expected GIF refusal, got %v", err)
	}
	if _, err := ai.Classify("A photo").
		Attach(ai.FromURL("https://example.com/a.png", "image/png")).
		Boolean("red", "Is it red?").
		Provider(cloud()).
		Run(ctx); err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("expected remote URL refusal, got %v", err)
	}

	// 4. Provider tools refused before sending on both Claude and OpenAI models via Cloud gateway.
	for _, model := range []string{"anthropic/claude-haiku-5-5", "openai/gpt-6.2-sol"} {
		if _, err := ai.Prompt("Hi").
			Provider(cloud()).
			Model(ai.ModelID(model)).
			Tools(ai.WebSearch()).
			Run(ctx); err == nil || !strings.Contains(err.Error(), "provider tools") {
			t.Fatalf("model %s expected provider tools refusal, got %v", model, err)
		}
	}

	if hits.Load() != hitsBeforeGuards {
		t.Fatalf("expected 0 HTTP requests for refused gateway inputs, got %d", hits.Load()-hitsBeforeGuards)
	}
}

func TestServiceReportsWhatEachProviderSupports(t *testing.T) {
	registry := ai.From(newTestClient(t).Context())

	for name, want := range map[string]string{
		"anthropic":     "text",
		"openai":        "text image audio transcription embeddings",
		"gemini":        "text image audio transcription embeddings classification",
		"laravel-cloud": "text embeddings classification",
		"xai":           "text image",
		"eleven":        "audio transcription",
		"typesafe":      "classification",
		"ollama":        "text image audio transcription embeddings",
		"missing":       "",
	} {
		service, _ := registry.Service(name)

		var supported []string
		if _, ok := service.(ai.TextProvider); ok {
			supported = append(supported, "text")
		}
		if _, ok := service.(ai.ImageProvider); ok {
			supported = append(supported, "image")
		}
		if _, ok := service.(ai.AudioProvider); ok {
			supported = append(supported, "audio")
		}
		if _, ok := service.(ai.TranscriptionProvider); ok {
			supported = append(supported, "transcription")
		}
		if _, ok := service.(ai.EmbeddingProvider); ok {
			supported = append(supported, "embeddings")
		}
		if _, ok := service.(ai.ClassificationProvider); ok {
			supported = append(supported, "classification")
		}

		if got := strings.Join(supported, " "); got != want {
			t.Errorf("%s supports %q, want %q", name, got, want)
		}
	}
}
