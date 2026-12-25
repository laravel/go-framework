package ai

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/str"
)

type typeSafeProvider struct {
	name   string
	cfg    config.AITypeSafe
	client *http.Client
}

func newTypeSafeProvider(name string, cfg config.AITypeSafe, client *http.Client) *typeSafeProvider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.typesafe.ai/v1"
	}
	if cfg.ClassificationModel == "" {
		cfg.ClassificationModel = "jev-1.14.0"
	}
	return &typeSafeProvider{name: name, cfg: cfg, client: client}
}

func (p *typeSafeProvider) Name() string                       { return p.name }
func (p *typeSafeProvider) DefaultClassificationModel() string { return p.cfg.ClassificationModel }

func (p *typeSafeProvider) Classify(ctx context.Context, req ClassificationRequest) (*ClassificationProviderResponse, error) {
	if p.cfg.APIKey == "" {
		return nil, fmt.Errorf("ai: provider %q has no TYPESAFE_API_KEY configured", p.name)
	}
	body, err := classificationBody(p.name, req)
	if err != nil {
		return nil, err
	}
	if len(req.Input.Attachments) > 0 {
		assets := make(map[string]any, len(req.Input.Attachments))
		refs := make([]string, 0, len(req.Input.Attachments))
		for _, att := range req.Input.Attachments {
			if att.Data == "" {
				return nil, &UnsupportedAttachmentError{Provider: p.name, Message: "TypeSafe requires image contents instead of a remote URL"}
			}
			var format string
			switch strings.ToLower(att.MediaType) {
			case "image/png":
				format = "png"
			case "image/jpeg", "image/jpg":
				format = "jpg"
			default:
				return nil, &UnsupportedAttachmentError{Provider: p.name, Message: "TypeSafe requires a PNG or JPEG image"}
			}
			ref := str.UUID()
			assets[ref] = map[string]string{"type": "image", "format": format, "data_base64": att.Data}
			refs = append(refs, ref)
		}
		body["assets"] = assets
		body["state"] = map[string]any{"input": body["state"], "images": refs}
		req.Headers = mergeHeaders(req.Headers, map[string]string{"TypeSafe-Danger-Zone-Images": "true"})
	}
	endpoint := trimTrailingSlash(p.cfg.BaseURL) + "/systemone"
	return sendClassificationRequest(ctx, p.client, p.name, endpoint, p.cfg.APIKey, p.cfg.Headers, req, body)
}

func sendClassificationRequest(
	ctx context.Context,
	client *http.Client,
	provider string,
	endpoint string,
	apiKey string,
	providerHeaders map[string]string,
	req ClassificationRequest,
	body map[string]any,
) (*ClassificationProviderResponse, error) {
	headers := mergeHeaders(providerHeaders, req.Headers, map[string]string{"Authorization": "Bearer " + apiKey})
	respBytes, err := doJSONRequest(ctx, client, provider, endpoint, headers, body, req.Timeout)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(respBytes, &payload); err != nil {
		return nil, &ProviderError{Provider: provider, Message: fmt.Sprintf("invalid classification response JSON: %v", err)}
	}
	return parseClassificationResponse(provider, req.Model, req.Questions, payload)
}

func classificationBody(provider string, req ClassificationRequest) (map[string]any, error) {
	body := maps.Clone(req.ProviderOptions)
	if body == nil {
		body = map[string]any{}
	}
	body["model"] = req.Model
	body["state"] = req.Input.StateValue()

	if len(req.Input.Attachments) > 32 {
		return nil, &ProviderError{
			Provider: provider,
			Message:  fmt.Sprintf("provider %q accepts at most 32 images per classification request (got %d)", provider, len(req.Input.Attachments)),
		}
	}

	body["questions"] = encodeQuestionsMap(req.Questions)
	return body, nil
}

func encodeQuestionsMap(questions []Question) map[string]any {
	out := make(map[string]any, len(questions))
	for _, q := range questions {
		switch q.Kind {
		case QuestionBoolean:
			entry := map[string]any{
				"type":         "noul",
				"instructions": q.Instructions,
			}
			if q.TrueDescription != "" || q.FalseDescription != "" {
				criteria := map[string]any{}
				if q.TrueDescription != "" {
					criteria["true"] = q.TrueDescription
				}
				if q.FalseDescription != "" {
					criteria["false"] = q.FalseDescription
				}
				entry["criteria"] = criteria
			}
			out[q.Key] = entry
		case QuestionChoice:
			criteria := make(map[string]any, len(q.Options))
			for _, opt := range q.Options {
				desc := opt.Description
				if desc == "" {
					desc = opt.Key
				}
				criteria[opt.Key] = desc
			}
			out[q.Key] = map[string]any{
				"type":         "choice",
				"instructions": q.Instructions,
				"criteria":     criteria,
			}
		case QuestionScore:
			out[q.Key] = map[string]any{
				"type":         "score",
				"instructions": q.Instructions,
				"criteria":     q.Levels,
			}
		}
	}
	return out
}

func parseClassificationResponse(provider, requestedModel string, questions []Question, payload map[string]any) (*ClassificationProviderResponse, error) {
	var usage Usage
	u := mapField(payload, "usage")
	usage.InputTokens = firstUint64Field(u, "input_tokens", "total_input_tokens", "prompt_tokens", "total_tokens")
	usage.OutputTokens = firstUint64Field(u, "output_tokens", "total_output_tokens")
	answers, err := parseClassificationAnswers(provider, questions, payload)
	if err != nil {
		if len(u) > 0 {
			err.Usage = &usage
		}
		return nil, err
	}
	model := stringField(payload, "model")
	if model == "" {
		model = requestedModel
	}
	return &ClassificationProviderResponse{Answers: answers, Usage: usage, Model: model}, nil
}

func parseClassificationAnswers(provider string, questions []Question, payload map[string]any) (ClassificationAnswers, *ProviderError) {
	answersObj := mapField(payload, "answers")
	if answersObj == nil {
		return nil, &ProviderError{Provider: provider, Message: "classification response missing `answers` object"}
	}

	parsed := make(ClassificationAnswers, len(questions))
	for _, q := range questions {
		raw, ok := answersObj[q.Key].(map[string]any)
		if !ok {
			return nil, &ProviderError{Provider: provider, Message: fmt.Sprintf("classification response missing answer for question %q", q.Key)}
		}
		switch q.Kind {
		case QuestionBoolean:
			ans, err := parseBooleanAnswer(provider, q.Key, raw)
			if err != nil {
				return nil, err
			}
			parsed[q.Key] = ClassificationAnswer{Kind: QuestionBoolean, Boolean: &ans}
		case QuestionChoice:
			ans, err := parseChoiceAnswer(provider, q.Key, raw)
			if err != nil {
				return nil, err
			}
			parsed[q.Key] = ClassificationAnswer{Kind: QuestionChoice, Choice: &ans}
		case QuestionScore:
			ans, err := parseScoreAnswer(provider, q.Key, q.Levels, raw)
			if err != nil {
				return nil, err
			}
			parsed[q.Key] = ClassificationAnswer{Kind: QuestionScore, Score: &ans}
		}
	}

	return parsed, nil
}

func parseBooleanAnswer(provider, key string, raw map[string]any) (BooleanAnswer, *ProviderError) {
	prob, ok := firstFloat64Field(raw, "noul", "probability", "value")
	if !ok {
		return BooleanAnswer{}, &ProviderError{Provider: provider, Message: fmt.Sprintf("boolean answer %q missing numeric `noul` / `probability` field", key)}
	}
	if conf, ok := raw["confidence"].(float64); ok {
		return NewBooleanAnswer(prob, conf), nil
	}
	return NewBooleanAnswer(prob), nil
}

func parseChoiceAnswer(provider, key string, raw map[string]any) (ChoiceAnswer, *ProviderError) {
	choice := stringField(raw, "choice")
	if choice == "" {
		choice = stringField(raw, "value")
	}
	if choice == "" {
		return ChoiceAnswer{}, &ProviderError{Provider: provider, Message: fmt.Sprintf("choice answer %q missing string `choice` field", key)}
	}

	probs := map[string]float64{}
	if pObj := mapField(raw, "probabilities"); pObj != nil {
		for k, v := range pObj {
			if f, ok := v.(float64); ok {
				probs[k] = f
			}
		}
	}

	prob, ok := probs[choice]
	if !ok {
		if f, exists := raw["probability"].(float64); exists {
			prob = f
		}
	}
	conf := prob
	if f, exists := raw["confidence"].(float64); exists {
		conf = f
	}

	return ChoiceAnswer{
		Choice:        choice,
		Probability:   prob,
		Confidence:    conf,
		Probabilities: probs,
	}, nil
}

func parseScoreAnswer(provider, key string, requestedLevels []string, raw map[string]any) (ScoreAnswer, *ProviderError) {
	score, ok := firstFloat64Field(raw, "score", "value")
	if !ok {
		return ScoreAnswer{}, &ProviderError{Provider: provider, Message: fmt.Sprintf("score answer %q missing numeric `score` field", key)}
	}
	probs := parseIndexedFloatList(raw["probabilities"], requestedLevels)
	legend := parseIndexedStringList(raw["legend"], requestedLevels)
	conf := 0.0
	if f, exists := raw["confidence"].(float64); exists {
		conf = f
	} else {
		for _, p := range probs {
			if p > conf {
				conf = p
			}
		}
	}
	return ScoreAnswer{
		Score:         score,
		Confidence:    conf,
		Probabilities: probs,
		Legend:        legend,
	}, nil
}

func parseIndexedFloatList(raw any, requestedLevels []string) []float64 {
	if raw == nil {
		return nil
	}
	if arr, ok := raw.([]any); ok {
		out := make([]float64, 0, len(arr))
		for _, item := range arr {
			if f, ok := item.(float64); ok {
				out = append(out, f)
			}
		}
		return out
	}
	if obj, ok := raw.(map[string]any); ok {
		type pair struct {
			idx int
			val float64
		}
		var indexed []pair
		for k, v := range obj {
			idx, err := strconv.Atoi(k)
			f, ok := v.(float64)
			if err == nil && ok {
				indexed = append(indexed, pair{idx: idx, val: f})
			}
		}
		if len(indexed) > 0 {
			sort.Slice(indexed, func(i, j int) bool { return indexed[i].idx < indexed[j].idx })
			out := make([]float64, len(indexed))
			for i, p := range indexed {
				out[i] = p.val
			}
			return out
		}
		if len(requestedLevels) > 0 {
			out := make([]float64, 0, len(requestedLevels))
			for _, lvl := range requestedLevels {
				if f, ok := obj[lvl].(float64); ok {
					out = append(out, f)
				}
			}
			if len(out) == len(requestedLevels) {
				return out
			}
		}
	}
	return nil
}

func parseIndexedStringList(raw any, requestedLevels []string) []string {
	if arr, ok := raw.([]any); ok {
		var out []string
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if obj, ok := raw.(map[string]any); ok {
		type pair struct {
			idx int
			val string
		}
		var indexed []pair
		for k, v := range obj {
			idx, err := strconv.Atoi(k)
			s, ok := v.(string)
			if err == nil && ok {
				indexed = append(indexed, pair{idx: idx, val: s})
			}
		}
		if len(indexed) > 0 {
			sort.Slice(indexed, func(i, j int) bool { return indexed[i].idx < indexed[j].idx })
			out := make([]string, len(indexed))
			for i, p := range indexed {
				out[i] = p.val
			}
			return out
		}
	}
	return append([]string(nil), requestedLevels...)
}

func firstFloat64Field(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return v, true
		}
	}
	return 0, false
}

func firstUint64Field(m map[string]any, keys ...string) uint64 {
	for _, k := range keys {
		if v := uint64Field(m, k); v > 0 {
			return v
		}
	}
	return 0
}
