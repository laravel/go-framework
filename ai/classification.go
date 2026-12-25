package ai

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/web"
)

// QuestionKind identifies one classification question type.
type QuestionKind string

const (
	QuestionBoolean QuestionKind = "noul"
	QuestionChoice  QuestionKind = "choice"
	QuestionScore   QuestionKind = "score"
)

// ChoiceOption defines one candidate option in a choice classification question.
type ChoiceOption struct {
	Key         string `json:"key"`
	Description string `json:"description,omitzero"`
}

// Option builds a [ChoiceOption] with an optional description.
func Option(key string, description ...string) ChoiceOption {
	desc := ""
	if len(description) > 0 {
		desc = description[0]
	}
	return ChoiceOption{Key: key, Description: desc}
}

// Question defines one question asked in a classification request.
type Question struct {
	Key              string         `json:"key"`
	Kind             QuestionKind   `json:"kind"`
	Instructions     string         `json:"instructions"`
	TrueDescription  string         `json:"true_description,omitzero"`
	FalseDescription string         `json:"false_description,omitzero"`
	Options          []ChoiceOption `json:"options,omitzero"`
	Levels           []string       `json:"levels,omitzero"`
}

// BooleanQuestion builds a yes/no [Question].
func BooleanQuestion(key, instructions string) Question {
	return Question{Key: key, Kind: QuestionBoolean, Instructions: instructions}
}

// ChoiceQuestion builds a multiple-choice [Question].
func ChoiceQuestion(key, instructions string, options ...ChoiceOption) Question {
	return Question{
		Key:          key,
		Kind:         QuestionChoice,
		Instructions: instructions,
		Options:      append([]ChoiceOption(nil), options...),
	}
}

// ScoreQuestion builds an ordered-scale [Question].
func ScoreQuestion(key, instructions string, levels ...string) Question {
	return Question{
		Key:          key,
		Kind:         QuestionScore,
		Instructions: instructions,
		Levels:       append([]string(nil), levels...),
	}
}

// ClassificationInput is the subject evaluated by a classification model: text,
// structured JSON, media attachments, or a combination.
type ClassificationInput struct {
	Text        string       `json:"text,omitzero"`
	Context     any          `json:"context,omitzero"`
	HasContext  bool         `json:"-"`
	Attachments []Attachment `json:"attachments,omitzero"`
}

// StateValue returns the normalized JSON state value sent to evaluate-format
// classification APIs (Cloudflare Clef 2 / TypeSafe Jev).
func (in ClassificationInput) StateValue() any {
	if !in.HasContext {
		return in.Text
	}
	if in.Text == "" {
		return in.Context
	}
	if m, ok := in.Context.(map[string]any); ok {
		cp := maps.Clone(m)
		if cp == nil {
			cp = map[string]any{}
		}
		if _, exists := cp["text"]; !exists {
			cp["text"] = in.Text
		}
		return cp
	}
	return map[string]any{
		"text":    in.Text,
		"context": in.Context,
	}
}

// BooleanAnswer is the calibrated probability result of a yes/no question.
type BooleanAnswer struct {
	Probability float64 `json:"probability"`
	Confidence  float64 `json:"confidence"`
}

// NewBooleanAnswer builds a [BooleanAnswer], deriving confidence from
// distance to 0.5 when confidence is omitted or negative.
func NewBooleanAnswer(probability float64, confidence ...float64) BooleanAnswer {
	conf := math.Abs(probability-0.5) * 2
	if len(confidence) > 0 && confidence[0] >= 0 {
		conf = confidence[0]
	}
	return BooleanAnswer{Probability: probability, Confidence: conf}
}

// IsTrue reports whether Probability >= 0.5.
func (a BooleanAnswer) IsTrue() bool { return a.Probability >= 0.5 }

// IsFalse reports whether Probability < 0.5.
func (a BooleanAnswer) IsFalse() bool { return a.Probability < 0.5 }

// IsTrueAbove reports whether Probability >= threshold.
func (a BooleanAnswer) IsTrueAbove(threshold float64) bool { return a.Probability >= threshold }

// IsFalseAbove reports whether (1 - Probability) >= threshold.
func (a BooleanAnswer) IsFalseAbove(threshold float64) bool { return (1 - a.Probability) >= threshold }

// IsConfident reports whether Confidence >= threshold.
func (a BooleanAnswer) IsConfident(threshold float64) bool { return a.Confidence >= threshold }

// ChoiceAnswer is the result of a multiple-choice classification question.
type ChoiceAnswer struct {
	Choice        string             `json:"choice"`
	Probability   float64            `json:"probability"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities,omitzero"`
}

// IsConfident reports whether Probability >= threshold.
func (a ChoiceAnswer) IsConfident(threshold float64) bool { return a.Probability >= threshold }

// ProbabilityOf returns the probability assigned to option key, if present.
func (a ChoiceAnswer) ProbabilityOf(key string) (float64, bool) {
	p, ok := a.Probabilities[key]
	return p, ok
}

// ScoreAnswer is the result of an ordered-scale classification question.
type ScoreAnswer struct {
	Score         float64   `json:"score"`
	Confidence    float64   `json:"confidence"`
	Probabilities []float64 `json:"probabilities,omitzero"`
	Legend        []string  `json:"legend,omitzero"`
}

// Normalized scales Score into [0, 1] relative to the highest level index.
func (a ScoreAnswer) Normalized() float64 {
	n := max(len(a.Legend), len(a.Probabilities))
	if n <= 1 {
		return 0
	}
	v := a.Score / float64(n-1)
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// TopLevel returns the zero-based index of the most probable level.
func (a ScoreAnswer) TopLevel() (int, bool) {
	if len(a.Probabilities) == 0 {
		return 0, false
	}
	best := 0
	for i := 1; i < len(a.Probabilities); i++ {
		if a.Probabilities[i] > a.Probabilities[best] {
			best = i
		}
	}
	return best, true
}

// TopLabel returns the label of the most probable level, if available.
func (a ScoreAnswer) TopLabel() (string, bool) {
	idx, ok := a.TopLevel()
	if !ok || idx >= len(a.Legend) {
		return "", false
	}
	return a.Legend[idx], true
}

// MeetsNormalized reports whether Normalized() >= threshold.
func (a ScoreAnswer) MeetsNormalized(threshold float64) bool {
	return a.Normalized() >= threshold
}

// ClassificationAnswer holds one decoded answer (boolean, choice, or score).
type ClassificationAnswer struct {
	Kind    QuestionKind   `json:"kind"`
	Boolean *BooleanAnswer `json:"boolean,omitzero"`
	Choice  *ChoiceAnswer  `json:"choice,omitzero"`
	Score   *ScoreAnswer   `json:"score,omitzero"`
}

// ClassificationAnswers maps question keys to their decoded answers.
type ClassificationAnswers map[string]ClassificationAnswer

// Boolean returns the [BooleanAnswer] for key.
func (a ClassificationAnswers) Boolean(key string) (BooleanAnswer, error) {
	ans, ok := a[key]
	if !ok || ans.Boolean == nil {
		return BooleanAnswer{}, fmt.Errorf("ai: missing boolean classification answer %q", key)
	}
	return *ans.Boolean, nil
}

// Choice returns the [ChoiceAnswer] for key.
func (a ClassificationAnswers) Choice(key string) (ChoiceAnswer, error) {
	ans, ok := a[key]
	if !ok || ans.Choice == nil {
		return ChoiceAnswer{}, fmt.Errorf("ai: missing choice classification answer %q", key)
	}
	return *ans.Choice, nil
}

// Score returns the [ScoreAnswer] for key.
func (a ClassificationAnswers) Score(key string) (ScoreAnswer, error) {
	ans, ok := a[key]
	if !ok || ans.Score == nil {
		return ScoreAnswer{}, fmt.Errorf("ai: missing score classification answer %q", key)
	}
	return *ans.Score, nil
}

// ClassificationRequest is the normalized request passed to a
// [ClassificationProvider].
type ClassificationRequest struct {
	Model           string
	Input           ClassificationInput
	Questions       []Question
	ProviderOptions map[string]any
	Headers         map[string]string
	Timeout         time.Duration
}

// ClassificationProviderResponse is the raw response returned by a
// [ClassificationProvider].
type ClassificationProviderResponse struct {
	Answers ClassificationAnswers
	Usage   Usage
	Model   string
}

// ClassificationProvider is implemented by providers that evaluate
// classification questions (Laravel Cloud, TypeSafe, Gemini).
type ClassificationProvider interface {
	Name() string
	DefaultClassificationModel() string
	Classify(ctx context.Context, req ClassificationRequest) (*ClassificationProviderResponse, error)
}

// ClassificationFakeHook is implemented by aitest to intercept classification
// calls during tests.
type ClassificationFakeHook interface {
	Classify(ctx context.Context, providerName string, req ClassificationRequest) (*ClassificationProviderResponse, bool, error)
}

// ClassificationResponse wraps a typed classification result alongside provider
// metadata and token usage.
type ClassificationResponse[T any] struct {
	Result   T                     `json:"result"`
	Answers  ClassificationAnswers `json:"answers,omitzero"`
	Usage    Usage                 `json:"usage"`
	Provider string                `json:"provider"`
	Model    string                `json:"model"`
}

// Boolean returns the [BooleanAnswer] for key from a multi-question response.
func (r *ClassificationResponse[T]) Boolean(key string) (BooleanAnswer, error) {
	return r.Answers.Boolean(key)
}

// Choice returns the [ChoiceAnswer] for key from a multi-question response.
func (r *ClassificationResponse[T]) Choice(key string) (ChoiceAnswer, error) {
	return r.Answers.Choice(key)
}

// Score returns the [ScoreAnswer] for key from a multi-question response.
func (r *ClassificationResponse[T]) Score(key string) (ScoreAnswer, error) {
	return r.Answers.Score(key)
}

type classifyOptions struct {
	input           ClassificationInput
	questions       []Question
	provider        ProviderTarget
	model           string
	timeout         time.Duration
	headers         map[string]string
	providerOptions map[string]map[string]any
}

func (o classifyOptions) clone() classifyOptions {
	cp := o
	cp.input.Attachments = append([]Attachment(nil), o.input.Attachments...)
	cp.questions = append([]Question(nil), o.questions...)
	cp.headers = maps.Clone(o.headers)
	if o.providerOptions != nil {
		cp.providerOptions = make(map[string]map[string]any, len(o.providerOptions))
		for k, v := range o.providerOptions {
			cp.providerOptions[k] = maps.Clone(v)
		}
	}
	return cp
}

// PendingClassification configures and executes a multi-question classification
// request, or narrows into a single-question [PendingBoolean], [PendingChoice],
// or [PendingScore] builder.
type PendingClassification struct {
	opts classifyOptions
}

// Classify starts a classification builder for text.
func Classify(text string) *PendingClassification {
	return &PendingClassification{
		opts: classifyOptions{
			input: ClassificationInput{Text: text},
		},
	}
}

// ClassifyJSON starts a classification builder for a structured JSON value.
func ClassifyJSON(value any) *PendingClassification {
	return &PendingClassification{
		opts: classifyOptions{
			input: ClassificationInput{Context: value, HasContext: true},
		},
	}
}

// ClassifyAttachment starts a classification builder for a media [Attachment].
func ClassifyAttachment(att Attachment) *PendingClassification {
	return &PendingClassification{
		opts: classifyOptions{
			input: ClassificationInput{Attachments: []Attachment{att}},
		},
	}
}

// ClassifyUpload starts a classification builder directly from a [*web.Upload].
func ClassifyUpload(upload *web.Upload) *PendingClassification {
	return ClassifyAttachment(FromUpload(upload))
}

// Context attaches structured JSON context alongside text input.
func (p *PendingClassification) Context(value any) *PendingClassification {
	cp := p.opts.clone()
	cp.input.Context = value
	cp.input.HasContext = true
	return &PendingClassification{opts: cp}
}

// Attach appends a media attachment (image, document, etc.) to the input.
func (p *PendingClassification) Attach(att Attachment) *PendingClassification {
	cp := p.opts.clone()
	cp.input.Attachments = append(cp.input.Attachments, att)
	return &PendingClassification{opts: cp}
}

// Boolean adds a yes/no question under key.
func (p *PendingClassification) Boolean(key, instructions string) *PendingClassification {
	cp := p.opts.clone()
	cp.questions = append(cp.questions, BooleanQuestion(key, instructions))
	return &PendingClassification{opts: cp}
}

// BooleanWithCriteria adds a yes/no question with explicit true/false criteria.
func (p *PendingClassification) BooleanWithCriteria(key, instructions, trueDesc, falseDesc string) *PendingClassification {
	cp := p.opts.clone()
	q := BooleanQuestion(key, instructions)
	q.TrueDescription = trueDesc
	q.FalseDescription = falseDesc
	cp.questions = append(cp.questions, q)
	return &PendingClassification{opts: cp}
}

// Choice adds a multiple-choice question under key. Pass [Option] values (or
// use [PendingClassification.ChoiceKeys] for plain key strings).
func (p *PendingClassification) Choice(key, instructions string, options ...ChoiceOption) *PendingClassification {
	cp := p.opts.clone()
	cp.questions = append(cp.questions, ChoiceQuestion(key, instructions, options...))
	return &PendingClassification{opts: cp}
}

// ChoiceKeys adds a multiple-choice question from plain option key strings.
func (p *PendingClassification) ChoiceKeys(key, instructions string, keys ...string) *PendingClassification {
	opts := make([]ChoiceOption, len(keys))
	for i, k := range keys {
		opts[i] = Option(k)
	}
	return p.Choice(key, instructions, opts...)
}

// Score adds an ordered-scale question with labeled levels.
func (p *PendingClassification) Score(key, instructions string, levels ...string) *PendingClassification {
	cp := p.opts.clone()
	cp.questions = append(cp.questions, ScoreQuestion(key, instructions, levels...))
	return &PendingClassification{opts: cp}
}

// ScoreScale adds an ordered-scale question with numbered levels "1".."n".
func (p *PendingClassification) ScoreScale(key, instructions string, count int) *PendingClassification {
	levels := numberedLevels(count)
	return p.Score(key, instructions, levels...)
}

// Questions appends pre-built [Question] items.
func (p *PendingClassification) Questions(questions ...Question) *PendingClassification {
	cp := p.opts.clone()
	cp.questions = append(cp.questions, questions...)
	return &PendingClassification{opts: cp}
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingClassification) Provider(target ProviderTarget) *PendingClassification {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingClassification{opts: cp}
}

// Failover configures an ordered list of classification providers to try on retryable errors.
func (p *PendingClassification) Failover(targets ...ProviderTarget) *PendingClassification {
	return p.Provider(Failover(targets...))
}

// Model overrides the classification model ID.
func (p *PendingClassification) Model(model string) *PendingClassification {
	cp := p.opts.clone()
	cp.model = model
	return &PendingClassification{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingClassification) Timeout(d time.Duration) *PendingClassification {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingClassification{opts: cp}
}

// Header attaches a custom HTTP header.
func (p *PendingClassification) Header(key, value string) *PendingClassification {
	cp := p.opts.clone()
	if cp.headers == nil {
		cp.headers = map[string]string{}
	}
	cp.headers[key] = value
	return &PendingClassification{opts: cp}
}

// ProviderOption merges a provider-specific option into the request payload.
func (p *PendingClassification) ProviderOption(provider, key string, value any) *PendingClassification {
	cp := p.opts.clone()
	if cp.providerOptions == nil {
		cp.providerOptions = map[string]map[string]any{}
	}
	if cp.providerOptions[provider] == nil {
		cp.providerOptions[provider] = map[string]any{}
	}
	cp.providerOptions[provider][key] = value
	return &PendingClassification{opts: cp}
}

// Decide narrows this builder to a single yes/no question.
func (p *PendingClassification) Decide(instructions string) *PendingBoolean {
	cp := p.opts.clone()
	cp.questions = []Question{BooleanQuestion("decision", instructions)}
	return &PendingBoolean{opts: cp, threshold: 0.5}
}

// Choose narrows this builder to a single multiple-choice question with plain keys.
func (p *PendingClassification) Choose(instructions string, keys ...string) *PendingChoice {
	opts := make([]ChoiceOption, len(keys))
	for i, k := range keys {
		opts[i] = Option(k)
	}
	return p.ChooseOptions(instructions, opts...)
}

// ChooseOptions narrows this builder to a single multiple-choice question with
// [ChoiceOption] descriptions.
func (p *PendingClassification) ChooseOptions(instructions string, options ...ChoiceOption) *PendingChoice {
	cp := p.opts.clone()
	cp.questions = []Question{ChoiceQuestion("choice", instructions, options...)}
	return &PendingChoice{opts: cp}
}

// Rate narrows this builder to a single ordered-scale question with labeled levels.
func (p *PendingClassification) Rate(instructions string, levels ...string) *PendingScore {
	cp := p.opts.clone()
	cp.questions = []Question{ScoreQuestion("score", instructions, levels...)}
	return &PendingScore{opts: cp}
}

// RateScale narrows this builder to a single ordered-scale question with
// numbered levels "1".."count".
func (p *PendingClassification) RateScale(instructions string, count int) *PendingScore {
	return p.Rate(instructions, numberedLevels(count)...)
}

// Run executes all configured questions and returns a [ClassificationResponse]
// holding [ClassificationAnswers].
func (p *PendingClassification) Run(ctx context.Context) (*ClassificationResponse[ClassificationAnswers], error) {
	return runClassification(ctx, p.opts)
}

// PendingBoolean configures and runs a single yes/no classification call.
type PendingBoolean struct {
	opts      classifyOptions
	threshold float64
}

// IfTrue describes when the answer should be true.
func (p *PendingBoolean) IfTrue(description string) *PendingBoolean {
	cp := p.opts.clone()
	cp.questions[0].TrueDescription = description
	return &PendingBoolean{opts: cp, threshold: p.threshold}
}

// IfFalse describes when the answer should be false.
func (p *PendingBoolean) IfFalse(description string) *PendingBoolean {
	cp := p.opts.clone()
	cp.questions[0].FalseDescription = description
	return &PendingBoolean{opts: cp, threshold: p.threshold}
}

// Threshold sets the probability threshold used by [PendingBoolean.Bool]
// (default 0.5).
func (p *PendingBoolean) Threshold(t float64) *PendingBoolean {
	return &PendingBoolean{opts: p.opts.clone(), threshold: t}
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingBoolean) Provider(target ProviderTarget) *PendingBoolean {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingBoolean{opts: cp, threshold: p.threshold}
}

// Failover configures an ordered list of classification providers to try on retryable errors.
func (p *PendingBoolean) Failover(targets ...ProviderTarget) *PendingBoolean {
	return p.Provider(Failover(targets...))
}

// Model overrides the classification model ID.
func (p *PendingBoolean) Model(model string) *PendingBoolean {
	cp := p.opts.clone()
	cp.model = model
	return &PendingBoolean{opts: cp, threshold: p.threshold}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingBoolean) Timeout(d time.Duration) *PendingBoolean {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingBoolean{opts: cp, threshold: p.threshold}
}

// Run evaluates the question and returns the full [BooleanAnswer] response.
func (p *PendingBoolean) Run(ctx context.Context) (*ClassificationResponse[BooleanAnswer], error) {
	raw, err := runClassification(ctx, p.opts)
	if err != nil {
		return nil, err
	}
	ans, err := raw.Boolean("decision")
	if err != nil {
		return nil, err
	}
	return &ClassificationResponse[BooleanAnswer]{
		Result:   ans,
		Answers:  raw.Answers,
		Usage:    raw.Usage,
		Provider: raw.Provider,
		Model:    raw.Model,
	}, nil
}

// Bool evaluates the question and returns whether Probability >= Threshold.
func (p *PendingBoolean) Bool(ctx context.Context) (bool, error) {
	res, err := p.Run(ctx)
	if err != nil {
		return false, err
	}
	return res.Result.IsTrueAbove(p.threshold), nil
}

// Decide is a concise one-shot helper for yes/no decisions on text.
func Decide(ctx context.Context, question, text string) (bool, error) {
	return Classify(text).Decide(question).Bool(ctx)
}

// PendingChoice configures and runs a single multiple-choice classification call.
type PendingChoice struct {
	opts classifyOptions
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingChoice) Provider(target ProviderTarget) *PendingChoice {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingChoice{opts: cp}
}

// Failover configures an ordered list of classification providers to try on retryable errors.
func (p *PendingChoice) Failover(targets ...ProviderTarget) *PendingChoice {
	return p.Provider(Failover(targets...))
}

// Model overrides the classification model ID.
func (p *PendingChoice) Model(model string) *PendingChoice {
	cp := p.opts.clone()
	cp.model = model
	return &PendingChoice{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingChoice) Timeout(d time.Duration) *PendingChoice {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingChoice{opts: cp}
}

// Run evaluates the question and returns the full [ChoiceAnswer] response.
func (p *PendingChoice) Run(ctx context.Context) (*ClassificationResponse[ChoiceAnswer], error) {
	raw, err := runClassification(ctx, p.opts)
	if err != nil {
		return nil, err
	}
	ans, err := raw.Choice("choice")
	if err != nil {
		return nil, err
	}
	return &ClassificationResponse[ChoiceAnswer]{
		Result:   ans,
		Answers:  raw.Answers,
		Usage:    raw.Usage,
		Provider: raw.Provider,
		Model:    raw.Model,
	}, nil
}

// PendingSliceChoice picks one winning item from a typed slice of domain values.
type PendingSliceChoice[T any] struct {
	items     []T
	question  string
	keyFn     func(T) string
	descFn    func(T) string
	opts      classifyOptions
	threshold float64
}

// ChooseFrom picks the best-matching item from items for input using keyFn to
// label each item.
func ChooseFrom[T any](items []T, question, input string, keyFn func(T) string) *PendingSliceChoice[T] {
	return &PendingSliceChoice[T]{
		items:    items,
		question: question,
		keyFn:    keyFn,
		opts: classifyOptions{
			input: ClassificationInput{Text: input},
		},
	}
}

// Describe attaches an optional description function for each candidate item.
func (p *PendingSliceChoice[T]) Describe(fn func(T) string) *PendingSliceChoice[T] {
	cp := *p
	cp.descFn = fn
	return &cp
}

// Threshold requires the winning item's probability to meet threshold.
func (p *PendingSliceChoice[T]) Threshold(t float64) *PendingSliceChoice[T] {
	cp := *p
	cp.threshold = t
	return &cp
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingSliceChoice[T]) Provider(target ProviderTarget) *PendingSliceChoice[T] {
	cp := *p
	cp.opts = p.opts.clone()
	cp.opts.provider = target
	return &cp
}

// Model overrides the classification model ID.
func (p *PendingSliceChoice[T]) Model(model string) *PendingSliceChoice[T] {
	cp := *p
	cp.opts = p.opts.clone()
	cp.opts.model = model
	return &cp
}

// Run classifies input against items and returns the winning item, whether it
// met any configured threshold, and any error.
func (p *PendingSliceChoice[T]) Run(ctx context.Context) (T, bool, error) {
	var zero T
	if len(p.items) == 0 {
		return zero, false, fmt.Errorf("ai: ChooseFrom requires at least one item")
	}
	opts := make([]ChoiceOption, len(p.items))
	byKey := make(map[string]T, len(p.items))
	for i, item := range p.items {
		k := p.keyFn(item)
		desc := ""
		if p.descFn != nil {
			desc = p.descFn(item)
		}
		opts[i] = Option(k, desc)
		byKey[k] = item
	}
	callOpts := p.opts.clone()
	callOpts.questions = []Question{ChoiceQuestion("choice", p.question, opts...)}
	raw, err := runClassification(ctx, callOpts)
	if err != nil {
		return zero, false, err
	}
	ans, err := raw.Choice("choice")
	if err != nil {
		return zero, false, err
	}
	if p.threshold > 0 && ans.Probability < p.threshold {
		return zero, false, nil
	}
	winner, ok := byKey[ans.Choice]
	if !ok {
		return zero, false, fmt.Errorf("ai: classification returned unknown choice %q", ans.Choice)
	}
	return winner, true, nil
}

// PendingScore configures and runs a single ordered-scale classification call.
type PendingScore struct {
	opts classifyOptions
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingScore) Provider(target ProviderTarget) *PendingScore {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingScore{opts: cp}
}

// Failover configures an ordered list of classification providers to try on retryable errors.
func (p *PendingScore) Failover(targets ...ProviderTarget) *PendingScore {
	return p.Provider(Failover(targets...))
}

// Model overrides the classification model ID.
func (p *PendingScore) Model(model string) *PendingScore {
	cp := p.opts.clone()
	cp.model = model
	return &PendingScore{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingScore) Timeout(d time.Duration) *PendingScore {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingScore{opts: cp}
}

// Run evaluates the question and returns the full [ScoreAnswer] response.
func (p *PendingScore) Run(ctx context.Context) (*ClassificationResponse[ScoreAnswer], error) {
	raw, err := runClassification(ctx, p.opts)
	if err != nil {
		return nil, err
	}
	ans, err := raw.Score("score")
	if err != nil {
		return nil, err
	}
	return &ClassificationResponse[ScoreAnswer]{
		Result:   ans,
		Answers:  raw.Answers,
		Usage:    raw.Usage,
		Provider: raw.Provider,
		Model:    raw.Model,
	}, nil
}

// PendingTypedClassification evaluates a struct whose fields carry `ask:"..."`
// and `ai:"..."` tags and decodes all answers directly into T.
type PendingTypedClassification[T any] struct {
	opts classifyOptions
}

// ClassifyAs builds a typed classification request from struct T's tags.
//
// Supported field types:
//   - bool (with optional `ai:"threshold=0.8,true_desc=...,false_desc=..."`)
//   - [BooleanAnswer]
//   - string or named string type (requires `ai:"options=a|b|c"`)
//   - [ChoiceAnswer] (requires `ai:"options=a|b|c"`)
//   - [ScoreAnswer] or float64 (requires `ai:"levels=Low|Med|High"` or `ai:"scale=5"`)
func ClassifyAs[T any](text string) *PendingTypedClassification[T] {
	return &PendingTypedClassification[T]{
		opts: classifyOptions{
			input: ClassificationInput{Text: text},
		},
	}
}

// Context attaches structured JSON context alongside text input.
func (p *PendingTypedClassification[T]) Context(value any) *PendingTypedClassification[T] {
	cp := p.opts.clone()
	cp.input.Context = value
	cp.input.HasContext = true
	return &PendingTypedClassification[T]{opts: cp}
}

// Attach appends a media attachment to the input.
func (p *PendingTypedClassification[T]) Attach(att Attachment) *PendingTypedClassification[T] {
	cp := p.opts.clone()
	cp.input.Attachments = append(cp.input.Attachments, att)
	return &PendingTypedClassification[T]{opts: cp}
}

// Provider selects the classification provider or [Failover] chain.
func (p *PendingTypedClassification[T]) Provider(target ProviderTarget) *PendingTypedClassification[T] {
	cp := p.opts.clone()
	cp.provider = target
	return &PendingTypedClassification[T]{opts: cp}
}

// Failover configures an ordered list of classification providers to try on retryable errors.
func (p *PendingTypedClassification[T]) Failover(targets ...ProviderTarget) *PendingTypedClassification[T] {
	return p.Provider(Failover(targets...))
}

// Model overrides the classification model ID.
func (p *PendingTypedClassification[T]) Model(model string) *PendingTypedClassification[T] {
	cp := p.opts.clone()
	cp.model = model
	return &PendingTypedClassification[T]{opts: cp}
}

// Timeout sets the per-request HTTP timeout.
func (p *PendingTypedClassification[T]) Timeout(d time.Duration) *PendingTypedClassification[T] {
	cp := p.opts.clone()
	cp.timeout = d
	return &PendingTypedClassification[T]{opts: cp}
}

// Run evaluates all questions derived from T and populates a typed response.
func (p *PendingTypedClassification[T]) Run(ctx context.Context) (*ClassificationResponse[T], error) {
	questions, bindings, err := questionsFromStruct[T]()
	if err != nil {
		return nil, err
	}
	opts := p.opts.clone()
	opts.questions = questions
	raw, err := runClassification(ctx, opts)
	if err != nil {
		return nil, err
	}
	var out T
	rv := reflect.ValueOf(&out).Elem()
	for _, b := range bindings {
		fv := rv.FieldByIndex(b.index)
		switch b.kind {
		case QuestionBoolean:
			ans, err := raw.Boolean(b.key)
			if err != nil {
				return nil, err
			}
			if fv.Type() == reflect.TypeFor[BooleanAnswer]() {
				fv.Set(reflect.ValueOf(ans))
			} else {
				fv.SetBool(ans.IsTrueAbove(b.threshold))
			}
		case QuestionChoice:
			ans, err := raw.Choice(b.key)
			if err != nil {
				return nil, err
			}
			if fv.Type() == reflect.TypeFor[ChoiceAnswer]() {
				fv.Set(reflect.ValueOf(ans))
			} else {
				fv.SetString(ans.Choice)
			}
		case QuestionScore:
			ans, err := raw.Score(b.key)
			if err != nil {
				return nil, err
			}
			if fv.Type() == reflect.TypeFor[ScoreAnswer]() {
				fv.Set(reflect.ValueOf(ans))
			} else {
				fv.SetFloat(ans.Score)
			}
		}
	}
	return &ClassificationResponse[T]{
		Result:   out,
		Answers:  raw.Answers,
		Usage:    raw.Usage,
		Provider: raw.Provider,
		Model:    raw.Model,
	}, nil
}

type structQuestionBinding struct {
	index     []int
	key       string
	kind      QuestionKind
	threshold float64
}

func questionsFromStruct[T any]() ([]Question, []structQuestionBinding, error) {
	rt := reflect.TypeFor[T]()
	if rt.Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("ai: ClassifyAs requires a struct type, got %s", rt.Kind())
	}
	var (
		questions []Question
		bindings  []structQuestionBinding
	)
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		ask := strings.TrimSpace(f.Tag.Get("ask"))
		if ask == "" {
			continue
		}
		key := f.Name
		if jt := f.Tag.Get("json"); jt != "" {
			name, _, _ := strings.Cut(jt, ",")
			if name == "-" {
				continue
			}
			if name != "" {
				key = name
			}
		}
		tags := parseClassifyTags(f.Tag.Get("ai"))
		if k := tags["key"]; k != "" {
			key = k
		}

		ft := f.Type
		switch {
		case ft == reflect.TypeFor[BooleanAnswer]() || ft.Kind() == reflect.Bool:
			q := BooleanQuestion(key, ask)
			q.TrueDescription = tags["true_desc"]
			q.FalseDescription = tags["false_desc"]
			thresh := 0.5
			if s := tags["threshold"]; s != "" {
				v, err := strconv.ParseFloat(s, 64)
				if err != nil {
					return nil, nil, fmt.Errorf("ai: field %s invalid threshold %q: %w", f.Name, s, err)
				}
				thresh = v
			}
			questions = append(questions, q)
			bindings = append(bindings, structQuestionBinding{index: f.Index, key: key, kind: QuestionBoolean, threshold: thresh})

		case ft == reflect.TypeFor[ChoiceAnswer]() || ft.Kind() == reflect.String:
			optStr := tags["options"]
			if optStr == "" {
				return nil, nil, fmt.Errorf("ai: choice field %s requires ai:\"options=a|b|c\"", f.Name)
			}
			var opts []ChoiceOption
			for _, rawOpt := range strings.Split(optStr, "|") {
				rawOpt = strings.TrimSpace(rawOpt)
				if rawOpt == "" {
					continue
				}
				k, desc, hasDesc := strings.Cut(rawOpt, ":")
				if hasDesc {
					opts = append(opts, Option(strings.TrimSpace(k), strings.TrimSpace(desc)))
				} else {
					opts = append(opts, Option(k))
				}
			}
			questions = append(questions, ChoiceQuestion(key, ask, opts...))
			bindings = append(bindings, structQuestionBinding{index: f.Index, key: key, kind: QuestionChoice})

		case ft == reflect.TypeFor[ScoreAnswer]() || ft.Kind() == reflect.Float64:
			var levels []string
			if lvl := tags["levels"]; lvl != "" {
				for _, item := range strings.Split(lvl, "|") {
					if s := strings.TrimSpace(item); s != "" {
						levels = append(levels, s)
					}
				}
			} else if sc := tags["scale"]; sc != "" {
				n, err := strconv.Atoi(sc)
				if err != nil || n < 2 {
					return nil, nil, fmt.Errorf("ai: score field %s invalid scale %q", f.Name, sc)
				}
				levels = numberedLevels(n)
			} else {
				return nil, nil, fmt.Errorf("ai: score field %s requires ai:\"levels=a|b|c\" or ai:\"scale=5\"", f.Name)
			}
			questions = append(questions, ScoreQuestion(key, ask, levels...))
			bindings = append(bindings, structQuestionBinding{index: f.Index, key: key, kind: QuestionScore})

		default:
			return nil, nil, fmt.Errorf("ai: unsupported ClassifyAs field type %s on %s", ft, f.Name)
		}
	}
	if len(questions) == 0 {
		return nil, nil, fmt.Errorf("ai: struct %s has no fields with an `ask` tag", rt.Name())
	}
	return questions, bindings, nil
}

func parseClassifyTags(raw string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

func numberedLevels(count int) []string {
	if count < 2 {
		count = 2
	}
	levels := make([]string, count)
	for i := range count {
		levels[i] = strconv.Itoa(i + 1)
	}
	return levels
}

func runClassification(ctx context.Context, opts classifyOptions) (*ClassificationResponse[ClassificationAnswers], error) {
	if len(opts.questions) == 0 {
		return nil, fmt.Errorf("ai: Classify requires at least one question")
	}
	reg := From(ctx)
	candidates, err := reg.resolveClassificationProviders(opts.provider)
	if err != nil {
		return nil, err
	}

	input := opts.input
	if len(input.Attachments) > 0 {
		resolved := make([]Attachment, len(input.Attachments))
		for i, att := range input.Attachments {
			if err := att.resolve(ctx, reg.basePath); err != nil {
				return nil, err
			}
			resolved[i] = att
		}
		input.Attachments = resolved
	}

	var lastErr error
	for idx, cand := range candidates {
		model := opts.model
		if cand.model.tier == modelTierNamed && cand.model.id != "" {
			model = cand.model.id
		}
		if model == "" {
			model = cand.provider.DefaultClassificationModel()
		}

		mergedHeaders := maps.Clone(cand.headers)
		if mergedHeaders == nil {
			mergedHeaders = map[string]string{}
		}
		maps.Copy(mergedHeaders, opts.headers)

		req := ClassificationRequest{
			Model:           model,
			Input:           input,
			Questions:       slices.Clone(opts.questions),
			ProviderOptions: mergeProviderOptions(opts.providerOptions, cand.provider.Name()),
			Headers:         mergedHeaders,
			Timeout:         opts.timeout,
		}

		started := time.Now()
		spanCtx, span := startSpan(ctx, "laravel.ai.classify",
			attribute.String("gen_ai.system", cand.provider.Name()),
			attribute.String("gen_ai.request.model", model),
		)
		dispatchEvent(spanCtx, Classifying{
			Provider:      cand.provider.Name(),
			Model:         model,
			QuestionCount: len(req.Questions),
		})

		var resp *ClassificationProviderResponse
		var callErr error
		if fake := reg.ClassificationFakeHook(); fake != nil {
			if r, handled, err := fake.Classify(spanCtx, cand.provider.Name(), req); handled {
				resp, callErr = r, err
			}
		}
		if resp == nil && callErr == nil {
			resp, callErr = cand.provider.Classify(spanCtx, req)
		}

		if callErr != nil {
			endSpan(span, callErr)
			var usage *Usage
			if providerErr, ok := errors.AsType[*ProviderError](callErr); ok {
				usage = providerErr.Usage
			}
			dispatchEvent(spanCtx, ClassificationFailed{
				Provider:      cand.provider.Name(),
				Model:         model,
				QuestionCount: len(req.Questions),
				Usage:         usage,
				Err:           callErr,
				Duration:      time.Since(started),
			})
			lastErr = callErr
			if idx < len(candidates)-1 && isFailoverEligible(callErr) {
				continue
			}
			return nil, callErr
		}

		resolvedModel := resp.Model
		if resolvedModel == "" {
			resolvedModel = model
		}
		endSpan(span, nil, attribute.Int64("gen_ai.usage.input_tokens", int64(resp.Usage.InputTokens)))
		dispatchEvent(spanCtx, Classified{
			Provider:      cand.provider.Name(),
			Model:         resolvedModel,
			QuestionCount: len(req.Questions),
			Usage:         resp.Usage,
			Duration:      time.Since(started),
		})

		return &ClassificationResponse[ClassificationAnswers]{
			Result:   resp.Answers,
			Answers:  resp.Answers,
			Usage:    resp.Usage,
			Provider: cand.provider.Name(),
			Model:    resolvedModel,
		}, nil
	}
	return nil, lastErr
}

// MarshalJSON serializes [ClassificationResponse] cleanly.
func (in ClassificationInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(in.StateValue())
}
