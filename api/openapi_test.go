package api

import (
	"slices"
	"testing"

	"go.laravel.com/internal/apispec"
)

func TestHandlerDefaultOperationIDAndTag(t *testing.T) {
	tests := []struct {
		handler string
		wantID  string
		wantTag string
	}{
		{"app/handlers/projects.Index", "listProjects", "Projects"},
		{"app/handlers/projects.Show", "getProject", "Projects"},
		{"app/handlers/projects.Store", "createProject", "Projects"},
		{"app/handlers/projects.Update", "updateProject", "Projects"},
		{"app/handlers/projects.Destroy", "deleteProject", "Projects"},
		{"app/handlers/billing.Currencies", "currencies", "Billing"},
		{"app/handlers/api_tokens.(*Handler).Store", "createApiToken", "Api Tokens"},
		{"main.index", "get_api_projects", ""},
		{"go.laravel.com_test.TestAPI.func1", "get_api_projects", ""},
	}

	variant := openAPIPathVariant{path: "/api/projects"}
	for _, tc := range tests {
		meta := &endpointMeta{handlerName: tc.handler}
		gotID := operationIDFor(apispec.RouteInfo{URI: "/api/projects"}, meta, variant, "get", false, 0, false)
		if gotID != tc.wantID {
			t.Errorf("operationIDFor(%q) = %q, want %q", tc.handler, gotID, tc.wantID)
		}
		gotTags := effectiveTags(meta)
		var wantTags []string
		if tc.wantTag != "" {
			wantTags = []string{tc.wantTag}
		}
		if !slices.Equal(gotTags, wantTags) {
			t.Errorf("effectiveTags(%q) = %v, want %v", tc.handler, gotTags, wantTags)
		}
	}
}
