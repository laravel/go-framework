package validation_test

import (
	"encoding/json/jsontext"
	"io"
	"strings"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type stubFile struct {
	name string
}

func (f stubFile) Name() string               { return f.name }
func (stubFile) Size() int64                  { return 1 }
func (stubFile) ContentType() string          { return "text/plain" }
func (stubFile) Extension() string            { return "txt" }
func (stubFile) Open() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }

type fileForm struct {
	Name  string         `json:"name"`
	Files []string       `json:"files"`
	Meta  map[string]any `json:"meta"`
}

func TestValidateDoesNotMutateInputDataWhenFilesArePresent(t *testing.T) {
	data := map[string]any{
		"name":  "report",
		"files": []any{"keep"},
		"meta":  map[string]any{"owner": "ada"},
	}
	form := fileForm{Name: "report"}
	_, err := (validation.Validator{}).Validate(t.Context(), validation.Input{
		Target: &form,
		Data:   data,
		Files: map[jsontext.Pointer][]validation.File{
			jsontext.Pointer("/files/0"): {stubFile{name: "report.txt"}},
		},
	})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}

	if got := data["files"].([]any)[0]; got != "keep" {
		t.Fatalf("input data was mutated: files[0] = %v, want keep", got)
	}
	if got := data["meta"].(map[string]any)["owner"]; got != "ada" {
		t.Fatalf("sibling branch was mutated: meta.owner = %v, want ada", got)
	}
}

type Role struct {
	Name string `json:"name"`
}

type pointerEmbedForm struct {
	*Role
	Title string `json:"title"`
}

func (f *pointerEmbedForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required),
		rule.Field(&f.Title, rule.Required),
	)
}

func TestFieldReferencesResolveThroughEmbeddedPointer(t *testing.T) {
	form := &pointerEmbedForm{Role: &Role{Name: "ada"}, Title: "engineer"}
	failed, err := (validation.Validator{Rules: form.Rules()}).Validate(t.Context(), validation.Input{
		Target: form,
		Data:   map[string]any{"name": "ada", "title": "engineer"},
	})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(failed) != 0 {
		t.Fatalf("got failures %v, want none", failed)
	}
}

type dottedJSONName struct {
	Value string `json:"a.b"`
}

func TestSchemaPanicsAreReplayedFromTheCachedPlan(t *testing.T) {
	for run := 1; run <= 2; run++ {
		func() {
			defer func() {
				recovered := recover()
				if recovered == nil {
					t.Fatalf("run %d: expected a schema panic", run)
				}
				if text := recovered.(string); !strings.Contains(text, "contains validation path syntax") {
					t.Fatalf("run %d: panic = %q", run, text)
				}
			}()
			_, _ = (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &dottedJSONName{}})
		}()
	}
}

type badRulesShape struct {
	Name string `json:"name"`
}

func (*badRulesShape) Rules() (validation.Rules, error) { return validation.Rules{}, nil }

func TestSchemaPlanCachesPerFlags(t *testing.T) {
	// Caller-supplied rules skip the root's own Rules check. The plan for that
	// flag combination must not hide the bad signature from a later call that
	// does run the root's Rules method.
	form := &badRulesShape{Name: "ada"}
	if _, err := validation.Validate(t.Context(), form, rule.Field(&form.Name, rule.Required)); err != nil {
		t.Fatalf("Validate with supplied rules: %v", err)
	}

	defer func() {
		if recover() == nil {
			t.Fatal("expected the cached plan to replay the bad Rules signature panic")
		}
	}()
	_, _ = validation.Validate(t.Context(), form)
}
