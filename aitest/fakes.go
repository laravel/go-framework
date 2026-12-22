package aitest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/ai"
	"go.laravel.com/cache"
	"go.laravel.com/internal/fake"
)

// valid 1x1 transparent PNG
var defaultFakePNG, _ = base64.StdEncoding.DecodeString(
	"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=",
)

// minimal valid MP3 frame bytes
var defaultFakeMP3 = []byte{0xff, 0xfb, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00}

// =========================================================================
// Embeddings Fake
// =========================================================================

// RecordedEmbedding captures one embedding request sent through [EmbeddingsFake].
type RecordedEmbedding struct {
	Provider   string
	Model      string
	Inputs     []ai.EmbeddingInput
	Dimensions int
	Purpose    ai.EmbeddingPurpose
}

// Texts returns all plain-text input strings in this request.
func (r RecordedEmbedding) Texts() []string {
	var out []string
	for _, in := range r.Inputs {
		if in.Text != "" {
			out = append(out, in.Text)
		}
	}
	return out
}

// Contains reports whether any input text contains substr.
func (r RecordedEmbedding) Contains(substr string) bool {
	for _, in := range r.Inputs {
		if strings.Contains(in.Text, substr) {
			return true
		}
	}
	return false
}

// EmbeddingsFake intercepts [ai.Embed] and [ai.Embeddings] calls in tests.
type EmbeddingsFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []embeddingScript
	dynamic      func(RecordedEmbedding) ([]ai.Embedding, error)
	preventStray bool
	recorded     []RecordedEmbedding
	memCache     *cache.Cache
}

type embeddingScript struct {
	vectors []ai.Embedding
	err     error
}

// FakeEmbeddings installs a deterministic [EmbeddingsFake] on client with its
// own isolated in-memory cache.
func FakeEmbeddings(client interface{ Context() context.Context }) *EmbeddingsFake {
	f := &EmbeddingsFake{
		memCache: cache.New(cache.NewMemoryStore(), "aitest-emb"),
	}
	f.t = fake.Install(client, "aitest.FakeEmbeddings", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeEmbeddings(f)
	})
	return f
}

// Respond queues explicit embedding vectors for subsequent calls.
func (f *EmbeddingsFake) Respond(vectors ...ai.Embedding) *EmbeddingsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, embeddingScript{vectors: append([]ai.Embedding(nil), vectors...)})
	return f
}

// RespondErr queues an error for the next embedding call.
func (f *EmbeddingsFake) RespondErr(err error) *EmbeddingsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, embeddingScript{err: err})
	return f
}

// RespondFunc computes embedding vectors dynamically from each recorded request.
func (f *EmbeddingsFake) RespondFunc(fn func(RecordedEmbedding) ([]ai.Embedding, error)) *EmbeddingsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted embedding calls with an error.
func (f *EmbeddingsFake) PreventStray() *EmbeddingsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// Cache returns the isolated in-memory cache used while this fake is active.
func (f *EmbeddingsFake) Cache() *cache.Cache { return f.memCache }

// Embed implements [ai.EmbeddingFakeHook].
func (f *EmbeddingsFake) Embed(_ context.Context, providerName string, req ai.EmbeddingRequest) (*ai.EmbeddingProviderResponse, bool, error) {
	rec := RecordedEmbedding{
		Provider:   providerName,
		Model:      req.Model,
		Inputs:     slices.Clone(req.Inputs),
		Dimensions: req.Dimensions,
		Purpose:    req.Purpose,
	}

	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	if len(f.queue) > 0 {
		item := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		if item.err != nil {
			return nil, true, item.err
		}
		return &ai.EmbeddingProviderResponse{
			Embeddings: item.vectors,
			Usage:      ai.Usage{InputTokens: uint64(len(req.Inputs) * 4)},
			Model:      req.Model,
		}, true, nil
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if dyn != nil {
		vecs, err := dyn(rec)
		if err != nil {
			return nil, true, err
		}
		return &ai.EmbeddingProviderResponse{
			Embeddings: vecs,
			Usage:      ai.Usage{InputTokens: uint64(len(req.Inputs) * 4)},
			Model:      req.Model,
		}, true, nil
	}
	if stray {
		return nil, true, fmt.Errorf("aitest: unexpected embedding request to %s (%d inputs)", providerName, len(req.Inputs))
	}

	dims := req.Dimensions
	if dims <= 0 {
		dims = 1536
	}
	vecs := make([]ai.Embedding, len(req.Inputs))
	for i, in := range req.Inputs {
		vecs[i] = deterministicEmbedding(in, dims)
	}
	return &ai.EmbeddingProviderResponse{
		Embeddings: vecs,
		Usage:      ai.Usage{InputTokens: uint64(len(req.Inputs) * 4)},
		Model:      req.Model,
	}, true, nil
}

// Recorded returns a copy of all recorded embedding requests.
func (f *EmbeddingsFake) Recorded() []RecordedEmbedding {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertGenerated fails the test unless at least one recorded request matches pred.
func (f *EmbeddingsFake) AssertGenerated(pred func(RecordedEmbedding) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			return
		}
	}
	f.t.Fatalf("aitest: no recorded embedding request matched predicate (recorded %d)", len(f.Recorded()))
}

// AssertGeneratedTimes fails the test unless exactly n embedding requests ran.
func (f *EmbeddingsFake) AssertGeneratedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d embedding requests, got %d", n, got)
	}
}

// AssertNotGenerated fails the test if any recorded request matches pred.
func (f *EmbeddingsFake) AssertNotGenerated(pred func(RecordedEmbedding) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching embedding request recorded: %+v", rec)
		}
	}
}

// AssertNothingGenerated fails the test if any embedding request ran.
func (f *EmbeddingsFake) AssertNothingGenerated() {
	f.t.Helper()
	f.AssertGeneratedTimes(0)
}

// FakeEmbedding generates a deterministic normalized unit vector of dimensions
// length, useful for seeding vector columns or scripting embedding replies in
// tests.
func FakeEmbedding(dimensions int) ai.Embedding {
	return FakeEmbeddingFor("laravel-ai-fake-embedding", dimensions)
}

// FakeEmbeddingFor generates a deterministic normalized unit vector seeded by
// seed with dimensions length. Two calls with the same seed and dimensions
// return identical vectors.
func FakeEmbeddingFor(seed string, dimensions int) ai.Embedding {
	if dimensions <= 0 {
		dimensions = 1536
	}
	return deterministicEmbedding(ai.TextEmbedding(seed), dimensions)
}

func deterministicEmbedding(in ai.EmbeddingInput, dims int) ai.Embedding {
	h := sha256.New()
	_, _ = h.Write([]byte(in.Text))
	for _, att := range in.Attachments {
		_, _ = h.Write([]byte(att.MediaType))
		_, _ = h.Write([]byte(att.URL))
		_, _ = h.Write([]byte(att.Data))
	}
	seed := h.Sum(nil)

	vec := make(ai.Embedding, dims)
	var sumSq float64
	state := binary.LittleEndian.Uint64(seed[0:8])
	for i := range dims {
		// xorshift64*
		state ^= state >> 12
		state ^= state << 25
		state ^= state >> 27
		v := float64(int64(state*2685821657736338717)) / float64(math.MaxInt64)
		vec[i] = float32(v)
		sumSq += v * v
	}
	if sumSq > 0 {
		inv := float32(1 / math.Sqrt(sumSq))
		for i := range vec {
			vec[i] *= inv
		}
	}
	return vec
}

// =========================================================================
// Classification Fake
// =========================================================================

// RecordedClassification captures one classification request sent through
// [ClassificationFake].
type RecordedClassification struct {
	Provider  string
	Model     string
	Input     ai.ClassificationInput
	Questions []ai.Question
}

// Contains reports whether the input text or serialized state contains substr.
func (r RecordedClassification) Contains(substr string) bool {
	if strings.Contains(r.Input.Text, substr) {
		return true
	}
	raw, _ := json.Marshal(r.Input.StateValue())
	return strings.Contains(string(raw), substr)
}

// HasQuestion reports whether a question with key was asked.
func (r RecordedClassification) HasQuestion(key string) bool {
	for _, q := range r.Questions {
		if q.Key == key {
			return true
		}
	}
	return false
}

// Question returns the question with key, if present.
func (r RecordedClassification) Question(key string) (ai.Question, bool) {
	for _, q := range r.Questions {
		if q.Key == key {
			return q, true
		}
	}
	return ai.Question{}, false
}

// ClassificationReply builds a scripted multi-question reply for
// [ClassificationFake].
type ClassificationReply struct {
	answers ai.ClassificationAnswers
	err     error
}

// NewClassificationReply creates an empty [ClassificationReply].
func NewClassificationReply() ClassificationReply {
	return ClassificationReply{answers: ai.ClassificationAnswers{}}
}

// Boolean adds a scripted yes/no probability for key.
func (r ClassificationReply) Boolean(key string, probability float64) ClassificationReply {
	cp := r.clone()
	ans := ai.NewBooleanAnswer(probability)
	cp.answers[key] = ai.ClassificationAnswer{Kind: ai.QuestionBoolean, Boolean: &ans}
	return cp
}

// Decide adds a scripted yes/no probability for a single-question
// [ai.PendingClassification.Decide] call.
func (r ClassificationReply) Decide(probability float64) ClassificationReply {
	return r.Boolean("decision", probability)
}

// Choice adds a scripted winning choice and probability for key.
func (r ClassificationReply) Choice(key, choice string, probability float64) ClassificationReply {
	cp := r.clone()
	ans := ai.ChoiceAnswer{
		Choice:        choice,
		Probability:   probability,
		Confidence:    probability,
		Probabilities: map[string]float64{choice: probability},
	}
	cp.answers[key] = ai.ClassificationAnswer{Kind: ai.QuestionChoice, Choice: &ans}
	return cp
}

// ChoiceProbabilities adds a scripted choice probability distribution for key,
// selecting the highest-probability key as the winner.
func (r ClassificationReply) ChoiceProbabilities(key string, probabilities map[string]float64) ClassificationReply {
	cp := r.clone()
	bestKey := ""
	bestProb := -1.0
	probs := make(map[string]float64, len(probabilities))
	for k, p := range probabilities {
		probs[k] = p
		if p > bestProb || (p == bestProb && k < bestKey) {
			bestKey = k
			bestProb = p
		}
	}
	if bestProb < 0 {
		bestProb = 0
	}
	ans := ai.ChoiceAnswer{
		Choice:        bestKey,
		Probability:   bestProb,
		Confidence:    bestProb,
		Probabilities: probs,
	}
	cp.answers[key] = ai.ClassificationAnswer{Kind: ai.QuestionChoice, Choice: &ans}
	return cp
}

// Choose adds a scripted winning choice and probability for a single-question
// [ai.PendingClassification.Choose] call.
func (r ClassificationReply) Choose(choice string, probability float64) ClassificationReply {
	return r.Choice("choice", choice, probability)
}

// Score adds a scripted score and optional level probabilities for key.
func (r ClassificationReply) Score(key string, score float64, probabilities ...float64) ClassificationReply {
	cp := r.clone()
	conf := 0.0
	for _, p := range probabilities {
		if p > conf {
			conf = p
		}
	}
	ans := ai.ScoreAnswer{
		Score:         score,
		Confidence:    conf,
		Probabilities: append([]float64(nil), probabilities...),
	}
	cp.answers[key] = ai.ClassificationAnswer{Kind: ai.QuestionScore, Score: &ans}
	return cp
}

// Rate adds a scripted score and optional level probabilities for a
// single-question [ai.PendingClassification.Rate] call.
func (r ClassificationReply) Rate(score float64, probabilities ...float64) ClassificationReply {
	return r.Score("score", score, probabilities...)
}

func (r ClassificationReply) clone() ClassificationReply {
	cp := ClassificationReply{
		answers: make(ai.ClassificationAnswers, len(r.answers)),
		err:     r.err,
	}
	for k, v := range r.answers {
		cp.answers[k] = v
	}
	return cp
}

// ClassificationFake intercepts [ai.Classify] and [ai.ClassifyAs] calls in tests.
type ClassificationFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []any
	dynamic      func(RecordedClassification) (any, error)
	preventStray bool
	recorded     []RecordedClassification
}

// FakeClassification installs a [ClassificationFake] on client.
func FakeClassification(client interface{ Context() context.Context }) *ClassificationFake {
	f := &ClassificationFake{}
	f.t = fake.Install(client, "aitest.FakeClassification", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeClassification(f)
	})
	return f
}

// Respond queues one or more replies. Each reply may be a bool, float64
// probability, choice string, [ClassificationReply], or error.
func (f *ClassificationFake) Respond(replies ...any) *ClassificationFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, replies...)
	return f
}

// RespondFunc computes a reply dynamically from each recorded classification.
func (f *ClassificationFake) RespondFunc(fn func(RecordedClassification) (any, error)) *ClassificationFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted classification calls with an error.
func (f *ClassificationFake) PreventStray() *ClassificationFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// Classify implements [ai.ClassificationFakeHook].
func (f *ClassificationFake) Classify(_ context.Context, providerName string, req ai.ClassificationRequest) (*ai.ClassificationProviderResponse, bool, error) {
	rec := RecordedClassification{
		Provider:  providerName,
		Model:     req.Model,
		Input:     req.Input,
		Questions: slices.Clone(req.Questions),
	}

	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	var next any
	hasNext := false
	if len(f.queue) > 0 {
		next = f.queue[0]
		f.queue = f.queue[1:]
		hasNext = true
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if !hasNext && dyn != nil {
		v, err := dyn(rec)
		if err != nil {
			return nil, true, err
		}
		next = v
		hasNext = true
	}

	if hasNext {
		if err, ok := next.(error); ok {
			return nil, true, err
		}
		answers, err := materializeClassificationReply(req.Questions, next)
		if err != nil {
			return nil, true, err
		}
		return &ai.ClassificationProviderResponse{
			Answers: answers,
			Usage:   ai.Usage{InputTokens: 12},
			Model:   req.Model,
		}, true, nil
	}

	if stray {
		return nil, true, fmt.Errorf("aitest: unexpected classification request to %s (%d questions)", providerName, len(req.Questions))
	}

	return &ai.ClassificationProviderResponse{
		Answers: defaultClassificationAnswers(req.Questions),
		Usage:   ai.Usage{InputTokens: 12},
		Model:   req.Model,
	}, true, nil
}

func materializeClassificationReply(questions []ai.Question, val any) (ai.ClassificationAnswers, error) {
	switch v := val.(type) {
	case ClassificationReply:
		if v.err != nil {
			return nil, v.err
		}
		out := make(ai.ClassificationAnswers, len(questions))
		for _, q := range questions {
			if ans, ok := v.answers[q.Key]; ok {
				if ans.Score != nil && len(ans.Score.Legend) == 0 {
					cp := *ans.Score
					cp.Legend = slices.Clone(q.Levels)
					ans.Score = &cp
				}
				out[q.Key] = ans
			}
		}
		return out, nil
	case bool:
		if len(questions) != 1 || questions[0].Kind != ai.QuestionBoolean {
			return nil, fmt.Errorf("aitest: bool shorthand requires a single boolean question")
		}
		prob := 0.05
		if v {
			prob = 0.95
		}
		ans := ai.NewBooleanAnswer(prob)
		return ai.ClassificationAnswers{questions[0].Key: {Kind: ai.QuestionBoolean, Boolean: &ans}}, nil
	case int:
		return materializeClassificationReply(questions, float64(v))
	case float64:
		if len(questions) != 1 {
			return nil, fmt.Errorf("aitest: shorthand reply requires a single question (got %d)", len(questions))
		}
		q := questions[0]
		switch q.Kind {
		case ai.QuestionBoolean:
			ans := ai.NewBooleanAnswer(v)
			return ai.ClassificationAnswers{q.Key: {Kind: ai.QuestionBoolean, Boolean: &ans}}, nil
		case ai.QuestionScore:
			probs := scoreProbabilitiesForValue(v, len(q.Levels))
			ans := ai.ScoreAnswer{Score: v, Confidence: 0.9, Probabilities: probs, Legend: slices.Clone(q.Levels)}
			return ai.ClassificationAnswers{q.Key: {Kind: ai.QuestionScore, Score: &ans}}, nil
		default:
			return nil, fmt.Errorf("aitest: numeric shorthand does not match %s question %q", q.Kind, q.Key)
		}
	case string:
		if len(questions) != 1 || questions[0].Kind != ai.QuestionChoice {
			return nil, fmt.Errorf("aitest: string shorthand requires a single choice question")
		}
		q := questions[0]
		if len(q.Options) > 0 && !slices.ContainsFunc(q.Options, func(opt ai.ChoiceOption) bool { return opt.Key == v }) {
			return nil, fmt.Errorf("aitest: classification reply %q is not a valid option for question %q", v, q.Key)
		}
		ans := ai.ChoiceAnswer{
			Choice:        v,
			Probability:   0.95,
			Confidence:    0.95,
			Probabilities: map[string]float64{v: 0.95},
		}
		return ai.ClassificationAnswers{q.Key: {Kind: ai.QuestionChoice, Choice: &ans}}, nil
	default:
		return nil, fmt.Errorf("aitest: unsupported classification fake reply type %T", val)
	}
}

func scoreProbabilitiesForValue(score float64, levelCount int) []float64 {
	if levelCount <= 0 {
		return nil
	}
	idx := int(math.Round(score))
	if idx < 0 {
		idx = 0
	}
	if idx >= levelCount {
		idx = levelCount - 1
	}
	probs := make([]float64, levelCount)
	if levelCount == 1 {
		probs[0] = 1.0
		return probs
	}
	rest := 0.1 / float64(levelCount-1)
	for i := range probs {
		if i == idx {
			probs[i] = 0.9
		} else {
			probs[i] = rest
		}
	}
	return probs
}

func defaultClassificationAnswers(questions []ai.Question) ai.ClassificationAnswers {
	out := make(ai.ClassificationAnswers, len(questions))
	for _, q := range questions {
		switch q.Kind {
		case ai.QuestionBoolean:
			ans := ai.NewBooleanAnswer(0.9)
			out[q.Key] = ai.ClassificationAnswer{Kind: ai.QuestionBoolean, Boolean: &ans}
		case ai.QuestionChoice:
			choice := ""
			if len(q.Options) > 0 {
				choice = q.Options[0].Key
			}
			ans := ai.ChoiceAnswer{
				Choice:        choice,
				Probability:   0.9,
				Confidence:    0.9,
				Probabilities: map[string]float64{choice: 0.9},
			}
			out[q.Key] = ai.ClassificationAnswer{Kind: ai.QuestionChoice, Choice: &ans}
		case ai.QuestionScore:
			ans := ai.ScoreAnswer{
				Score:         0,
				Confidence:    0.9,
				Probabilities: []float64{0.9},
				Legend:        slices.Clone(q.Levels),
			}
			out[q.Key] = ai.ClassificationAnswer{Kind: ai.QuestionScore, Score: &ans}
		}
	}
	return out
}

// Recorded returns a copy of all recorded classification requests.
func (f *ClassificationFake) Recorded() []RecordedClassification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertClassified fails unless at least one recorded request matches pred.
func (f *ClassificationFake) AssertClassified(pred func(RecordedClassification) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			return
		}
	}
	f.t.Fatalf("aitest: no recorded classification matched predicate (recorded %d)", len(f.Recorded()))
}

// AssertClassifiedTimes fails unless exactly n classification requests ran.
func (f *ClassificationFake) AssertClassifiedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d classification requests, got %d", n, got)
	}
}

// AssertNotClassified fails if any recorded classification matches pred.
func (f *ClassificationFake) AssertNotClassified(pred func(RecordedClassification) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching classification recorded: %+v", rec)
		}
	}
}

// AssertNothingClassified fails if any classification request ran.
func (f *ClassificationFake) AssertNothingClassified() {
	f.t.Helper()
	f.AssertClassifiedTimes(0)
}

// =========================================================================
// Images Fake
// =========================================================================

// RecordedImage captures one image generation request sent through [ImagesFake].
type RecordedImage struct {
	Provider    string
	Model       string
	Prompt      string
	Size        ai.ImageSize
	Quality     ai.ImageQuality
	Attachments []ai.Attachment
	Mask        *ai.Attachment
}

// Contains reports whether Prompt contains substr.
func (r RecordedImage) Contains(substr string) bool { return strings.Contains(r.Prompt, substr) }

// IsSquare reports whether Size is [ai.ImageSizeSquare].
func (r RecordedImage) IsSquare() bool { return r.Size == ai.ImageSizeSquare }

// IsPortrait reports whether Size is [ai.ImageSizePortrait].
func (r RecordedImage) IsPortrait() bool { return r.Size == ai.ImageSizePortrait }

// IsLandscape reports whether Size is [ai.ImageSizeLandscape].
func (r RecordedImage) IsLandscape() bool { return r.Size == ai.ImageSizeLandscape }

type imageScript struct {
	images []ai.GeneratedImage
	err    error
}

// ImagesFake intercepts [ai.Image] calls in tests.
type ImagesFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []imageScript
	dynamic      func(RecordedImage) ([]ai.GeneratedImage, error)
	preventStray bool
	recorded     []RecordedImage
}

// FakeImages installs an [ImagesFake] on client. By default every call returns
// a valid 1x1 PNG image.
func FakeImages(client interface{ Context() context.Context }) *ImagesFake {
	f := &ImagesFake{}
	f.t = fake.Install(client, "aitest.FakeImages", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeImages(f)
	})
	return f
}

// Respond queues raw PNG bytes for the next image call.
func (f *ImagesFake) Respond(data []byte) *ImagesFake {
	return f.RespondImages(ai.NewGeneratedImage(slices.Clone(data), "image/png"))
}

// RespondImages queues one or more [ai.GeneratedImage] results for the next call.
func (f *ImagesFake) RespondImages(images ...ai.GeneratedImage) *ImagesFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, imageScript{images: append([]ai.GeneratedImage(nil), images...)})
	return f
}

// RespondErr queues an error for the next image call.
func (f *ImagesFake) RespondErr(err error) *ImagesFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, imageScript{err: err})
	return f
}

// RespondFunc computes images dynamically from each recorded request.
func (f *ImagesFake) RespondFunc(fn func(RecordedImage) ([]ai.GeneratedImage, error)) *ImagesFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted image calls with an error.
func (f *ImagesFake) PreventStray() *ImagesFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// GenerateImage implements [ai.ImageFakeHook].
func (f *ImagesFake) GenerateImage(_ context.Context, providerName string, req ai.ImageRequest) (*ai.ImageProviderResponse, bool, error) {
	rec := RecordedImage{
		Provider:    providerName,
		Model:       req.Model,
		Prompt:      req.Prompt,
		Size:        req.Size,
		Quality:     req.Quality,
		Attachments: slices.Clone(req.Attachments),
		Mask:        req.Mask,
	}

	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	if len(f.queue) > 0 {
		item := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		if item.err != nil {
			return nil, true, item.err
		}
		return &ai.ImageProviderResponse{Images: item.images, Model: req.Model}, true, nil
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if dyn != nil {
		imgs, err := dyn(rec)
		if err != nil {
			return nil, true, err
		}
		return &ai.ImageProviderResponse{Images: imgs, Model: req.Model}, true, nil
	}
	if stray {
		return nil, true, fmt.Errorf("aitest: unexpected image request to %s: %q", providerName, req.Prompt)
	}
	return &ai.ImageProviderResponse{
		Images: []ai.GeneratedImage{ai.NewGeneratedImage(slices.Clone(defaultFakePNG), "image/png")},
		Model:  req.Model,
	}, true, nil
}

// Recorded returns a copy of all recorded image requests.
func (f *ImagesFake) Recorded() []RecordedImage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertGenerated fails unless at least one recorded request matches pred.
func (f *ImagesFake) AssertGenerated(pred func(RecordedImage) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			return
		}
	}
	f.t.Fatalf("aitest: no recorded image request matched predicate (recorded %d)", len(f.Recorded()))
}

// AssertGeneratedTimes fails unless exactly n image requests ran.
func (f *ImagesFake) AssertGeneratedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d image requests, got %d", n, got)
	}
}

// AssertNotGenerated fails if any recorded image request matches pred.
func (f *ImagesFake) AssertNotGenerated(pred func(RecordedImage) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching image request recorded: %+v", rec)
		}
	}
}

// AssertNothingGenerated fails if any image request ran.
func (f *ImagesFake) AssertNothingGenerated() {
	f.t.Helper()
	f.AssertGeneratedTimes(0)
}

// =========================================================================
// Audio Fake
// =========================================================================

// RecordedAudio captures one speech synthesis request sent through [AudioFake].
type RecordedAudio struct {
	Provider     string
	Model        string
	Text         string
	Voice        ai.Voice
	Instructions string
}

// Contains reports whether Text contains substr.
func (r RecordedAudio) Contains(substr string) bool { return strings.Contains(r.Text, substr) }

// IsFemale reports whether Voice is [ai.VoiceFemale].
func (r RecordedAudio) IsFemale() bool { return r.Voice.IsFemale() }

// IsMale reports whether Voice is [ai.VoiceMale].
func (r RecordedAudio) IsMale() bool { return r.Voice.IsMale() }

type audioScript struct {
	data     []byte
	mimeType string
	err      error
}

// AudioFake intercepts [ai.Audio] calls in tests.
type AudioFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []audioScript
	dynamic      func(RecordedAudio) ([]byte, string, error)
	preventStray bool
	recorded     []RecordedAudio
}

// FakeAudio installs an [AudioFake] on client.
func FakeAudio(client interface{ Context() context.Context }) *AudioFake {
	f := &AudioFake{}
	f.t = fake.Install(client, "aitest.FakeAudio", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeAudio(f)
	})
	return f
}

// Respond queues raw MP3 bytes for the next audio call.
func (f *AudioFake) Respond(data []byte) *AudioFake {
	return f.RespondWithMime(data, "audio/mpeg")
}

// RespondWithMime queues raw audio bytes with an explicit MIME type.
func (f *AudioFake) RespondWithMime(data []byte, mimeType string) *AudioFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, audioScript{data: slices.Clone(data), mimeType: mimeType})
	return f
}

// RespondErr queues an error for the next audio call.
func (f *AudioFake) RespondErr(err error) *AudioFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, audioScript{err: err})
	return f
}

// RespondFunc computes audio bytes and MIME type dynamically from each request.
func (f *AudioFake) RespondFunc(fn func(RecordedAudio) ([]byte, string, error)) *AudioFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted audio calls with an error.
func (f *AudioFake) PreventStray() *AudioFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// GenerateAudio implements [ai.AudioFakeHook].
func (f *AudioFake) GenerateAudio(_ context.Context, providerName string, req ai.AudioRequest) (*ai.AudioProviderResponse, bool, error) {
	rec := RecordedAudio{
		Provider:     providerName,
		Model:        req.Model,
		Text:         req.Text,
		Voice:        req.Voice,
		Instructions: req.Instructions,
	}

	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	if len(f.queue) > 0 {
		item := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		if item.err != nil {
			return nil, true, item.err
		}
		return &ai.AudioProviderResponse{Bytes: item.data, MimeType: item.mimeType, Model: req.Model}, true, nil
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if dyn != nil {
		data, mime, err := dyn(rec)
		if err != nil {
			return nil, true, err
		}
		return &ai.AudioProviderResponse{Bytes: data, MimeType: mime, Model: req.Model}, true, nil
	}
	if stray {
		return nil, true, fmt.Errorf("aitest: unexpected audio request to %s: %q", providerName, req.Text)
	}
	return &ai.AudioProviderResponse{
		Bytes:    slices.Clone(defaultFakeMP3),
		MimeType: "audio/mpeg",
		Model:    req.Model,
	}, true, nil
}

// Recorded returns a copy of all recorded audio requests.
func (f *AudioFake) Recorded() []RecordedAudio {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertGenerated fails unless at least one recorded audio request matches pred.
func (f *AudioFake) AssertGenerated(pred func(RecordedAudio) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			return
		}
	}
	f.t.Fatalf("aitest: no recorded audio request matched predicate (recorded %d)", len(f.Recorded()))
}

// AssertGeneratedTimes fails unless exactly n audio requests ran.
func (f *AudioFake) AssertGeneratedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d audio requests, got %d", n, got)
	}
}

// AssertNotGenerated fails if any recorded audio request matches pred.
func (f *AudioFake) AssertNotGenerated(pred func(RecordedAudio) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching audio request recorded: %+v", rec)
		}
	}
}

// AssertNothingGenerated fails if any audio request ran.
func (f *AudioFake) AssertNothingGenerated() {
	f.t.Helper()
	f.AssertGeneratedTimes(0)
}

// =========================================================================
// Transcriptions Fake
// =========================================================================

// RecordedTranscription captures one transcription request sent through
// [TranscriptionsFake].
type RecordedTranscription struct {
	Provider string
	Model    string
	Audio    ai.Attachment
	Language string
	Diarized bool
}

// IsDiarized reports whether diarization was requested.
func (r RecordedTranscription) IsDiarized() bool { return r.Diarized }

type transcriptionScript struct {
	text     string
	segments []ai.TranscriptionSegment
	err      error
}

// TranscriptionsFake intercepts [ai.Transcribe] calls in tests.
type TranscriptionsFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []transcriptionScript
	dynamic      func(RecordedTranscription) (string, []ai.TranscriptionSegment, error)
	preventStray bool
	recorded     []RecordedTranscription
}

// FakeTranscriptions installs a [TranscriptionsFake] on client.
func FakeTranscriptions(client interface{ Context() context.Context }) *TranscriptionsFake {
	f := &TranscriptionsFake{}
	f.t = fake.Install(client, "aitest.FakeTranscriptions", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeTranscriptions(f)
	})
	return f
}

// Respond queues plain transcript text for the next transcription call.
func (f *TranscriptionsFake) Respond(text string) *TranscriptionsFake {
	return f.RespondSegments(text)
}

// RespondSegments queues transcript text and diarized speaker segments.
func (f *TranscriptionsFake) RespondSegments(text string, segments ...ai.TranscriptionSegment) *TranscriptionsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, transcriptionScript{
		text:     text,
		segments: append([]ai.TranscriptionSegment(nil), segments...),
	})
	return f
}

// RespondErr queues an error for the next transcription call.
func (f *TranscriptionsFake) RespondErr(err error) *TranscriptionsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, transcriptionScript{err: err})
	return f
}

// RespondFunc computes transcript text and segments dynamically from each call.
func (f *TranscriptionsFake) RespondFunc(fn func(RecordedTranscription) (string, []ai.TranscriptionSegment, error)) *TranscriptionsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted transcription calls with an error.
func (f *TranscriptionsFake) PreventStray() *TranscriptionsFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// Transcribe implements [ai.TranscriptionFakeHook].
func (f *TranscriptionsFake) Transcribe(_ context.Context, providerName string, req ai.TranscriptionRequest) (*ai.TranscriptionProviderResponse, bool, error) {
	rec := RecordedTranscription{
		Provider: providerName,
		Model:    req.Model,
		Audio:    req.Audio,
		Language: req.Language,
		Diarized: req.Diarize,
	}

	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	if len(f.queue) > 0 {
		item := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		if item.err != nil {
			return nil, true, item.err
		}
		return &ai.TranscriptionProviderResponse{
			Text:     item.text,
			Segments: item.segments,
			Model:    req.Model,
		}, true, nil
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if dyn != nil {
		txt, segs, err := dyn(rec)
		if err != nil {
			return nil, true, err
		}
		return &ai.TranscriptionProviderResponse{
			Text:     txt,
			Segments: segs,
			Model:    req.Model,
		}, true, nil
	}
	if stray {
		return nil, true, fmt.Errorf("aitest: unexpected transcription request to %s", providerName)
	}
	return &ai.TranscriptionProviderResponse{
		Text:  "Fake transcription text.",
		Model: req.Model,
	}, true, nil
}

// Recorded returns a copy of all recorded transcription requests.
func (f *TranscriptionsFake) Recorded() []RecordedTranscription {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertGenerated fails unless at least one recorded request matches pred.
func (f *TranscriptionsFake) AssertGenerated(pred func(RecordedTranscription) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			return
		}
	}
	f.t.Fatalf("aitest: no recorded transcription matched predicate (recorded %d)", len(f.Recorded()))
}

// AssertGeneratedTimes fails unless exactly n transcription requests ran.
func (f *TranscriptionsFake) AssertGeneratedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d transcription requests, got %d", n, got)
	}
}

// AssertNotGenerated fails if any recorded transcription matches pred.
func (f *TranscriptionsFake) AssertNotGenerated(pred func(RecordedTranscription) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching transcription recorded: %+v", rec)
		}
	}
}

// AssertNothingGenerated fails if any transcription request ran.
func (f *TranscriptionsFake) AssertNothingGenerated() {
	f.t.Helper()
	f.AssertGeneratedTimes(0)
}

// =========================================================================
// Reranking Fake
// =========================================================================

// RecordedReranking captures one reranking request sent through
// [RerankingFake].
type RecordedReranking struct {
	Provider  string
	Model     string
	Documents []string
	Query     string
	Limit     int
}

type rerankingScript struct {
	results []ai.RankedDocument
	err     error
}

// RerankingFake intercepts [ai.Rerank] calls in tests.
type RerankingFake struct {
	t            testing.TB
	mu           sync.Mutex
	queue        []rerankingScript
	dynamic      func(RecordedReranking) ([]ai.RankedDocument, error)
	preventStray bool
	recorded     []RecordedReranking
}

// FakeReranking installs a [RerankingFake] on client. Without scripted
// responses, documents keep their original order, with descending scores.
func FakeReranking(client interface{ Context() context.Context }) *RerankingFake {
	f := &RerankingFake{}
	f.t = fake.Install(client, "aitest.FakeReranking", "keep the fake that call returned, and assert on it", func(app interface{ AI() *ai.Registry }) bool {
		return app.AI().FakeReranking(f)
	})
	return f
}

// Respond queues the results of the next reranking call, most relevant first.
// Each result needs only an Index and a Score.
func (f *RerankingFake) Respond(results ...ai.RankedDocument) *RerankingFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, rerankingScript{results: results})
	return f
}

// RespondErr queues an error for the next reranking call.
func (f *RerankingFake) RespondErr(err error) *RerankingFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, rerankingScript{err: err})
	return f
}

// RespondFunc computes results dynamically from each call.
func (f *RerankingFake) RespondFunc(fn func(RecordedReranking) ([]ai.RankedDocument, error)) *RerankingFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dynamic = fn
	return f
}

// PreventStray rejects unscripted reranking calls with an error.
func (f *RerankingFake) PreventStray() *RerankingFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preventStray = true
	return f
}

// Rerank implements [ai.RerankingFakeHook].
func (f *RerankingFake) Rerank(_ context.Context, providerName string, req ai.RerankingRequest) (*ai.RerankingProviderResponse, bool, error) {
	results, err := f.respond(RecordedReranking{
		Provider:  providerName,
		Model:     req.Model,
		Documents: slices.Clone(req.Documents),
		Query:     req.Query,
		Limit:     req.Limit,
	})
	if err != nil {
		return nil, true, err
	}
	return &ai.RerankingProviderResponse{Results: results, Model: req.Model}, true, nil
}

func (f *RerankingFake) respond(rec RecordedReranking) ([]ai.RankedDocument, error) {
	f.mu.Lock()
	f.recorded = append(f.recorded, rec)
	if len(f.queue) > 0 {
		item := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		return item.results, item.err
	}
	dyn := f.dynamic
	stray := f.preventStray
	f.mu.Unlock()

	if dyn != nil {
		return dyn(rec)
	}
	if stray {
		return nil, fmt.Errorf("aitest: unexpected reranking request to %s", rec.Provider)
	}
	return rankInOriginalOrder(rec), nil
}

func rankInOriginalOrder(rec RecordedReranking) []ai.RankedDocument {
	count := len(rec.Documents)
	if rec.Limit > 0 {
		count = min(count, rec.Limit)
	}
	results := make([]ai.RankedDocument, count)
	for i := range results {
		results[i] = ai.RankedDocument{Index: i, Score: 1 - float64(i)/float64(len(rec.Documents))}
	}
	return results
}

// Recorded returns a copy of all recorded reranking requests.
func (f *RerankingFake) Recorded() []RecordedReranking {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// AssertReranked fails unless at least one recorded request matches pred.
func (f *RerankingFake) AssertReranked(pred func(RecordedReranking) bool) {
	f.t.Helper()
	if !slices.ContainsFunc(f.Recorded(), pred) {
		f.t.Fatalf("aitest: no recorded reranking matched predicate (recorded %d)", len(f.Recorded()))
	}
}

// AssertRerankedTimes fails unless exactly n reranking requests ran.
func (f *RerankingFake) AssertRerankedTimes(n int) {
	f.t.Helper()
	if got := len(f.Recorded()); got != n {
		f.t.Fatalf("aitest: expected %d reranking requests, got %d", n, got)
	}
}

// AssertNotReranked fails if any recorded reranking matches pred.
func (f *RerankingFake) AssertNotReranked(pred func(RecordedReranking) bool) {
	f.t.Helper()
	for _, rec := range f.Recorded() {
		if pred(rec) {
			f.t.Fatalf("aitest: unexpected matching reranking recorded: %+v", rec)
		}
	}
}

// AssertNothingReranked fails if any reranking request ran.
func (f *RerankingFake) AssertNothingReranked() {
	f.t.Helper()
	f.AssertRerankedTimes(0)
}
