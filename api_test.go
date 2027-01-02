package laravel_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/api"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/middleware"
	"go.laravel.com/model"
	"go.laravel.com/numeric"
	"go.laravel.com/pagination"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

type apiTestUser struct {
	model.Model

	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Password  string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (apiTestUser) TableName() string { return "users" }

func (u apiTestUser) AuthIdentifier() string    { return itoa(u.ID) }
func (u apiTestUser) AuthPassword() string      { return u.Password }
func (u apiTestUser) AuthRememberToken() string { return "" }

type apiTestProject struct {
	model.Model

	ID           int64               `json:"id"`
	TeamID       int64               `json:"team_id"`
	UserID       int64               `json:"user_id"`
	ArchivedByID *int64              `json:"archived_by_id"`
	Name         string              `json:"name"`
	Slug         string              `json:"slug"`
	Region       string              `json:"region"`
	Status       string              `json:"status"`
	CreatedAt    time.Time           `json:"created_at"`
	UpdatedAt    time.Time           `json:"updated_at"`
	Owner        *apiTestUser        `json:"owner,omitzero" model:"belongs_to,foreign_key=user_id"`
	ArchivedBy   *apiTestUser        `json:"archived_by,omitzero" model:"belongs_to,foreign_key=archived_by_id"`
	Deployments  []apiTestDeployment `json:"deployments,omitzero" model:"has_many,foreign_key=project_id"`
}

func (apiTestProject) TableName() string { return "projects" }

type apiTestDeployment struct {
	model.Model

	ID        int64     `json:"id"`
	TeamID    int64     `json:"team_id"`
	ProjectID int64     `json:"project_id"`
	Commit    string    `json:"commit"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (apiTestDeployment) TableName() string { return "deployments" }

type userResource struct {
	api.Resource[apiTestUser]

	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type deploymentResource struct {
	api.Resource[apiTestDeployment]

	ID     int64  `json:"id" api:"sortable"`
	Commit string `json:"commit"`
	Status string `json:"status" api:"filterable"`
}

type projectResource struct {
	api.Resource[apiTestProject]

	ID          int64                       `json:"id" api:"sortable" description:"Unique project identifier"`
	Name        string                      `json:"name" api:"filterable,sortable"`
	Slug        string                      `json:"slug" api:"filterable"`
	Region      string                      `json:"region" api:"filterable,sortable"`
	Status      string                      `json:"status" api:"filterable"`
	DeployURL   string                      `json:"deploy_url" api:"computed" description:"Live project URL"`
	Owner       *userResource               `json:"owner,omitzero" api:"includable"`
	ArchivedBy  api.Included[*userResource] `json:"archived_by,omitzero" api:"includable"`
	Deployments []deploymentResource        `json:"deployments,omitzero" api:"includable,limit=2"`
}

func (r *projectResource) Compute(p apiTestProject) {
	r.DeployURL = "https://" + p.Slug + ".example.app"
}

type createProjectInput struct {
	Name        string          `json:"name" description:"Display name" example:"Acme"`
	Region      string          `json:"region" example:"us-east-1"`
	Description string          `json:"description,omitempty"`
	Tags        []string        `json:"tags,omitempty"`
	Budget      numeric.Decimal `json:"budget,omitempty"`
	LaunchDate  *date.Date      `json:"launch_date,omitempty"`
	OwnerEmail  string          `json:"owner_email,omitempty"`
}

func (f *createProjectInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Min(2), rule.Max(80)),
		rule.Field(&f.Region, rule.Required, rule.In("us-east-1", "eu-west-1", "ap-south-1")),
		rule.Field(&f.Description, rule.Max(500)),
		rule.Field(&f.Tags, rule.Max(5), rule.Each(rule.Distinct, rule.Max(30))),
		rule.Field(&f.OwnerEmail, rule.Email),
	)
}

type updateProjectInput struct {
	Name   validation.Sometimes[string]  `json:"name"`
	Region validation.Sometimes[string]  `json:"region"`
	Notes  validation.Sometimes[*string] `json:"notes"`
}

func (f *updateProjectInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Min(2), rule.Max(80)),
		rule.Field(&f.Region, rule.Required, rule.In("us-east-1", "eu-west-1", "ap-south-1")),
	)
}

type searchProjectsQuery struct {
	Q     string `json:"q" description:"Search term"`
	Limit int    `json:"limit"`
}

func (f *searchProjectsQuery) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Q, rule.Required, rule.Min(2)),
		rule.Field(&f.Limit, rule.Between(1, 100)),
	)
}

type jobAcceptedResource struct {
	JobID string `json:"job_id"`
}

func apiTestMigrations() []db.Migration {
	return []db.Migration{
		{
			Name: "0001_api_test_tables",
			Run: func(ctx context.Context) error {
				if err := schema.Create(ctx, "users", func(t *schema.Blueprint) {
					t.ID()
					t.String("name")
					t.String("email").Unique()
					t.String("password")
					t.Timestamps()
				}); err != nil {
					return err
				}
				if err := auth.CreateTokensTable(ctx); err != nil {
					return err
				}
				if err := schema.Create(ctx, "projects", func(t *schema.Blueprint) {
					t.ID()
					t.BigInteger("team_id")
					t.BigInteger("user_id")
					t.BigInteger("archived_by_id").Nullable()
					t.String("name")
					t.String("slug").Unique()
					t.String("region")
					t.String("status")
					t.Timestamps()
				}); err != nil {
					return err
				}
				return schema.Create(ctx, "deployments", func(t *schema.Blueprint) {
					t.ID()
					t.BigInteger("team_id")
					t.BigInteger("project_id")
					t.String("commit")
					t.String("status")
					t.Timestamps()
				})
			},
		},
	}
}

func newAPITestOptions(env config.Environment) laravel.Options {
	return laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: apiTestMigrations(),
		API: api.Config{
			Title:       "Acme API",
			Version:     "2.0.0",
			Description: "Manage projects and deployments.",
		},
		Configure: func(cfg *config.Config, _ *config.Env) {
			if env != "" {
				cfg.App.Env = env
			}
			cfg.App.Name = "Acme"
			cfg.App.URL = "https://api.acme.test"
			cfg.Database.URL = "sqlite::memory:"
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[apiTestUser]{})
			m.Tokens = true
			m.StatefulAPI = true
		},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				// Plain non-API route should not leak into OpenAPI.
				route.Get("/internal-ping", func(*web.Request) *web.Response {
					return web.JSON(map[string]bool{"ok": true})
				})

				v1 := api.On(route.Prefix("/v1"))

				// Public health/search endpoints.
				v1.Get("/search", api.With(func(r *web.Request, q searchProjectsQuery) ([]projectResource, error) {
					limit := q.Limit
					if limit == 0 {
						limit = 10
					}
					rows, err := model.Query[apiTestProject]().
						Where("name", "like", "%"+q.Q+"%").
						Limit(limit).
						Get(r)
					if err != nil {
						return nil, err
					}
					return api.FromSlice[projectResource](rows), nil
				})).ID("projects.search").Summary("Search projects").Tag("Projects").Public()

				// Custom API key auth route.
				apiKeyGuard := auth.Via(func(r *web.Request) (*apiTestUser, error) {
					if r.Header.Get("X-API-Key") != "secret-key" {
						return nil, nil
					}
					u := apiTestUser{ID: 99, Name: "Bot", Email: "bot@example.com"}
					return &u, nil
				})
				v1.Get("/webhooks/{hook}", api.Handle(func(r *web.Request) (*jobAcceptedResource, error) {
					return &jobAcceptedResource{JobID: r.PathValue("hook")}, nil
				})).
					ID("webhooks.show").
					Summary("Inspect webhook").
					Tag("Webhooks").
					Where("hook", routing.UUID).
					Middleware(apiKeyGuard).
					Security(api.APIKeyHeader("X-API-Key"))

				// Authenticated project routes.
				v1.Tag("Projects").Middleware(auth.Authenticate{}).Group(func(v1 *api.Router) {
					v1.Get("/projects", api.With(func(r *web.Request, q api.Query[projectResource]) (*pagination.Paginator[projectResource], error) {
						return api.Apply(q, model.Query[apiTestProject]().WhereEq("team_id", int64(1)).OrderBy("id")).
							Filter("search", func(b *model.Builder[apiTestProject], term string) *model.Builder[apiTestProject] {
								return b.Where("name", "like", "%"+term+"%")
							}).
							Constrain("deployments", func(b *model.Builder[apiTestDeployment]) *model.Builder[apiTestDeployment] {
								return b.WhereEq("team_id", int64(1)).OrderByDesc("id")
							}).
							Paginate(r, r.Page(2))
					})).
						Name("projects.index").
						Summary("List projects").
						Filter("search", "Substring match against project name.").
						Middleware(auth.RequireScopes("projects:read"), middleware.Throttle{})

					v1.Get("/projects-simple", api.With(func(r *web.Request, q api.Query[projectResource]) (*pagination.SimplePaginator[projectResource], error) {
						return api.Apply(q, model.Query[apiTestProject]().OrderBy("id")).SimplePaginate(r, r.Page(2))
					})).ID("projects.simple")

					v1.Get("/projects-cursor", api.With(func(r *web.Request, q api.Query[projectResource]) (*pagination.CursorPaginator[projectResource], error) {
						return api.Apply(q, model.Query[apiTestProject]().OrderBy("id")).CursorPaginate(r, r.Page(2))
					})).ID("projects.cursor")

					v1.Post("/projects", api.With(func(r *web.Request, in createProjectInput) (*api.Created[projectResource], error) {
						user := auth.User[apiTestUser](r)
						p := apiTestProject{
							TeamID: 1,
							UserID: user.ID,
							Name:   in.Name,
							Slug:   strings.ToLower(strings.ReplaceAll(in.Name, " ", "-")),
							Region: in.Region,
							Status: "active",
						}
						if err := model.Create(r, &p); err != nil {
							return nil, err
						}
						return api.NewCreated(api.From[projectResource](p)).WithHeader("X-Project-Slug", p.Slug), nil
					})).
						Name("projects.store").
						Summary("Create a project").
						Middleware(auth.RequireAnyScope("projects:write", "projects:admin")).
						Example("basic", createProjectInput{
							Name:       "Billing API",
							Region:     "us-east-1",
							Tags:       []string{"core"},
							OwnerEmail: "owner@acme.test",
						})

					v1.Get("/projects/{api_test_project}", api.With(func(r *web.Request, inc api.Includes[projectResource]) (*projectResource, error) {
						project, err := model.FromRoute[apiTestProject](r)
						if err != nil {
							return nil, err
						}
						return api.Load(r, inc.Constrain("deployments", func(b *model.Builder[apiTestDeployment]) *model.Builder[apiTestDeployment] {
							return b.WhereEq("team_id", project.TeamID).OrderByDesc("id")
						}), &project)
					})).
						Name("projects.show").
						Summary("Show a project")

					v1.Get("/projects/by-slug/{api_test_project:slug}", api.With(func(r *web.Request, inc api.Includes[projectResource]) (*projectResource, error) {
						project, err := model.FromRoute[apiTestProject](r)
						if err != nil {
							return nil, err
						}
						return api.Load(r, inc, &project)
					})).
						Name("projects.by-slug").
						Summary("Show a project by slug")

					v1.Patch("/projects/{api_test_project}", api.With(func(r *web.Request, in updateProjectInput) (*projectResource, error) {
						project, err := model.FromRoute[apiTestProject](r)
						if err != nil {
							return nil, err
						}
						if err := model.Update(r, &project, db.Values{
							"name":   in.Name,
							"region": in.Region,
						}); err != nil {
							return nil, err
						}
						res := api.From[projectResource](project)
						return &res, nil
					})).
						Name("projects.update").
						Summary("Update a project")

					v1.Delete("/projects/{api_test_project}", api.Action(func(r *web.Request) error {
						project, err := model.FromRoute[apiTestProject](r)
						if err != nil {
							return err
						}
						return model.Delete(r, &project)
					})).
						Name("projects.destroy").
						Summary("Delete a project").
						Param("api_test_project", api.ModelParam[apiTestProject]().Description("Project ID"))

					v1.Post("/projects/{api_test_project}/deploy", api.Handle(func(r *web.Request) (*api.Accepted[jobAcceptedResource], error) {
						return api.NewAccepted(jobAcceptedResource{JobID: "job_" + r.PathValue("api_test_project")}), nil
					})).
						ID("projects.deploy").
						Summary("Trigger deployment")
				})
			},
		},
	}
}

func seedAPITestData(t *testing.T, client *laraveltest.Client) (apiTestUser, apiTestProject, apiTestProject) {
	t.Helper()
	ctx := client.Context()

	user := apiTestUser{Name: "Taylor", Email: "taylor@laravel.com", Password: "secret"}
	if err := model.Create(ctx, &user); err != nil {
		t.Fatal(err)
	}

	p1 := apiTestProject{TeamID: 1, UserID: user.ID, Name: "Alpha", Slug: "alpha", Region: "us-east-1", Status: "active"}
	p2 := apiTestProject{TeamID: 1, UserID: user.ID, Name: "Beta", Slug: "beta", Region: "eu-west-1", Status: "paused"}
	p3 := apiTestProject{TeamID: 1, UserID: user.ID, Name: "Gamma", Slug: "gamma", Region: "us-east-1", Status: "active"}
	otherTeam := apiTestProject{TeamID: 2, UserID: user.ID, Name: "Other Team", Slug: "other", Region: "us-east-1", Status: "active"}
	for _, p := range []*apiTestProject{&p1, &p2, &p3, &otherTeam} {
		if err := model.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	// Two deployments in team 1 and one leaked team-2 deployment for p1 (tests Constrain isolation!).
	d1 := apiTestDeployment{TeamID: 1, ProjectID: p1.ID, Commit: "aaa111", Status: "ready"}
	d2 := apiTestDeployment{TeamID: 1, ProjectID: p1.ID, Commit: "bbb222", Status: "ready"}
	dOther := apiTestDeployment{TeamID: 2, ProjectID: p1.ID, Commit: "secret", Status: "ready"}
	for _, d := range []*apiTestDeployment{&d1, &d2, &dOther} {
		if err := model.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}

	return user, p1, p2
}

func TestAPIRuntimeCRUDFilteringSortingAndIncludes(t *testing.T) {
	client := laraveltest.New(t, newAPITestOptions(config.Testing), laraveltest.RefreshDatabase)
	user, p1, p2 := seedAPITestData(t, client)

	authed := client.ActingAs(&user)

	// Index: filtering, custom filter, sorting, computed field, pagination + WithQueryString.
	res := authed.GetJSON("/api/v1/projects?filter[status]=active&sort=-name")
	res.AssertOK()
	var page struct {
		Data        []map[string]any `json:"data"`
		Total       int              `json:"total"`
		NextPageURL *string          `json:"next_page_url"`
	}
	if err := json.Unmarshal([]byte(res.Body), &page); err != nil {
		t.Fatalf("unmarshal index response: %v", err)
	}
	if page.Total != 2 || len(page.Data) != 2 {
		t.Fatalf("expected 2 active team-1 projects, got total=%d len=%d", page.Total, len(page.Data))
	}
	if page.Data[0]["name"] != "Gamma" || page.Data[1]["name"] != "Alpha" {
		t.Fatalf("unexpected sort order: %v, %v", page.Data[0]["name"], page.Data[1]["name"])
	}
	if page.Data[1]["deploy_url"] != "https://alpha.example.app" {
		t.Fatalf("expected computed deploy_url, got %v", page.Data[1]["deploy_url"])
	}
	// Unrequested includes must be omitted from JSON.
	if _, hasOwner := page.Data[1]["owner"]; hasOwner {
		t.Fatal("unrequested owner include should be omitted")
	}
	if _, hasDeps := page.Data[1]["deployments"]; hasDeps {
		t.Fatal("unrequested deployments include should be omitted")
	}
	if _, hasArch := page.Data[1]["archived_by"]; hasArch {
		t.Fatal("unrequested archived_by include should be omitted")
	}

	// Custom filter + pagination preserves query params in next_page_url.
	pRes := authed.GetJSON("/api/v1/projects?sort=name")
	pRes.AssertOK()
	if err := json.Unmarshal([]byte(pRes.Body), &page); err != nil {
		t.Fatal(err)
	}
	if page.NextPageURL == nil || !strings.Contains(*page.NextPageURL, "sort=name") {
		t.Fatalf("expected next_page_url to preserve sort=name, got %v", page.NextPageURL)
	}

	searchRes := authed.GetJSON("/api/v1/projects?filter[search]=Bet")
	searchRes.AssertOK()
	if err := json.Unmarshal([]byte(searchRes.Body), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0]["name"] != "Beta" {
		t.Fatalf("custom search filter failed: %+v", page.Data)
	}

	// SimplePaginator and CursorPaginator both work cleanly, including cursor tie-breaking on non-unique sort columns.
	authed.GetJSON("/api/v1/projects-simple").AssertOK().AssertJSONPath("per_page", 2)
	cursorPage1 := authed.GetJSON("/api/v1/projects-cursor?sort=-region")
	cursorPage1.AssertOK().AssertJSONPath("per_page", 2)
	var cp1 struct {
		Data       []map[string]any `json:"data"`
		NextCursor *string          `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(cursorPage1.Body), &cp1); err != nil {
		t.Fatal(err)
	}
	if cp1.NextCursor == nil || len(cp1.Data) != 2 {
		t.Fatalf("expected next_cursor and 2 rows on cursor page 1, got %+v", cp1)
	}
	cursorPage2 := authed.GetJSON("/api/v1/projects-cursor?sort=-region&cursor=" + *cp1.NextCursor)
	cursorPage2.AssertOK()
	var cp2 struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(cursorPage2.Body), &cp2); err != nil {
		t.Fatal(err)
	}
	if len(cp2.Data) != 2 || cp2.Data[0]["id"] == cp1.Data[1]["id"] {
		t.Fatalf("expected distinct remaining rows on cursor page 2, p1=%+v p2=%+v", cp1.Data, cp2.Data)
	}

	// Includes: owner populated, archived_by explicitly null, deployments constrained to team 1 and empty array for p2.
	incRes := authed.GetJSON("/api/v1/projects?include=owner,archived_by,deployments&sort=name")
	incRes.AssertOK()
	if err := json.Unmarshal([]byte(incRes.Body), &page); err != nil {
		t.Fatal(err)
	}
	alpha := page.Data[0]
	beta := page.Data[1]
	owner, ok := alpha["owner"].(map[string]any)
	if !ok || owner["email"] != "taylor@laravel.com" {
		t.Fatalf("expected owner include on alpha, got %#v", alpha["owner"])
	}
	archVal, hasArch := alpha["archived_by"]
	if !hasArch || archVal != nil {
		t.Fatalf("expected explicit null archived_by when included, has=%v val=%#v", hasArch, archVal)
	}
	deps, ok := alpha["deployments"].([]any)
	if !ok || len(deps) != 2 {
		t.Fatalf("expected 2 team-1 deployments (team-2 filtered by Constrain), got %#v", alpha["deployments"])
	}
	if deps[0].(map[string]any)["commit"] != "bbb222" {
		t.Fatalf("expected descending deployment order from Constrain, got %#v", deps[0])
	}
	betaDeps, ok := beta["deployments"].([]any)
	if !ok || len(betaDeps) != 0 {
		t.Fatalf("expected empty JSON array for loaded empty deployments on beta, got %#v", beta["deployments"])
	}

	// Single-record Show with Includes + Constrain and custom {project:slug} binding.
	showRes := authed.GetJSON("/api/v1/projects/" + itoa(p1.ID) + "?include=owner,deployments")
	showRes.AssertOK().
		AssertJSONPath("name", "Alpha").
		AssertJSONPath("owner.name", "Taylor").
		AssertJSONPath("deployments.0.commit", "bbb222")

	authed.GetJSON("/api/v1/projects/by-slug/beta?include=deployments").
		AssertOK().
		AssertJSONPath("name", "Beta")

	// Bounded per-parent include limit=2: adding a 3rd team-1 deployment to p1 causes 400 instead of silent truncation!
	d3 := apiTestDeployment{TeamID: 1, ProjectID: p1.ID, Commit: "ccc333", Status: "ready"}
	if err := model.Create(client.Context(), &d3); err != nil {
		t.Fatal(err)
	}
	authed.GetJSON("/api/v1/projects?include=deployments").AssertStatus(http.StatusBadRequest)
	authed.GetJSON("/api/v1/projects/" + itoa(p1.ID) + "?include=deployments").AssertStatus(http.StatusBadRequest)

	// Invalid filters, sorts, and includes return 400 Bad Request.
	authed.GetJSON("/api/v1/projects?filter[unknown]=x").AssertStatus(http.StatusBadRequest)
	authed.GetJSON("/api/v1/projects?filter=bad").AssertStatus(http.StatusBadRequest)
	authed.GetJSON("/api/v1/projects?sort=secret").AssertStatus(http.StatusBadRequest)
	authed.GetJSON("/api/v1/projects?include=owner.team").AssertStatus(http.StatusBadRequest)
	authed.GetJSON("/api/v1/projects?include=nope").AssertStatus(http.StatusBadRequest)

	// Strict query struct on GET returns 400 on missing required param or out-of-range limit.
	client.GetJSON("/api/v1/search").AssertStatus(http.StatusBadRequest)
	client.GetJSON("/api/v1/search?q=Al&limit=999").AssertStatus(http.StatusBadRequest)
	client.GetJSON("/api/v1/search?q=Al&limit=5").AssertOK()

	// Store: 201 Created + custom header + 422 validation error + scope check.
	authed.WithScopes("projects:read").PostJSON("/api/v1/projects", map[string]any{
		"name":   "Forbidden",
		"region": "us-east-1",
	}).AssertForbidden()

	authed.PostJSON("/api/v1/projects", map[string]any{
		"name":   "A",
		"region": "mars-1",
	}).AssertUnprocessable()

	created := authed.PostJSON("/api/v1/projects", map[string]any{
		"name":   "Delta",
		"region": "us-east-1",
	})
	created.AssertCreated().
		AssertHeader("X-Project-Slug", "delta").
		AssertJSONPath("deploy_url", "https://delta.example.app")

	// Update with Sometimes[T]: omitting region keeps existing region.
	authed.PatchJSON("/api/v1/projects/"+itoa(p2.ID), map[string]any{
		"name": "Beta Renamed",
	}).AssertOK().
		AssertJSONPath("name", "Beta Renamed").
		AssertJSONPath("region", "eu-west-1")

	// Accepted (202).
	authed.PostJSON("/api/v1/projects/"+itoa(p2.ID)+"/deploy", nil).
		AssertStatus(http.StatusAccepted).
		AssertJSONPath("job_id", "job_"+itoa(p2.ID))

	// Destroy (204 No Content).
	authed.DeleteJSON("/api/v1/projects/" + itoa(p2.ID)).AssertNoContent()
	authed.GetJSON("/api/v1/projects/" + itoa(p2.ID)).AssertNotFound()

	// Custom API key guard route.
	client.GetJSON("/api/v1/webhooks/9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d").AssertUnauthorized()
	client.WithHeader("X-API-Key", "secret-key").
		GetJSON("/api/v1/webhooks/9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d").
		AssertOK().
		AssertJSONPath("job_id", "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d")
}

func TestOpenAPIGenerationSecurityAndExport(t *testing.T) {
	client := laraveltest.New(t, newAPITestOptions(config.Local), laraveltest.RefreshDatabase)

	doc, err := api.DocumentFor(client.Context())
	if err != nil {
		t.Fatalf("DocumentFor failed: %v", err)
	}
	if doc.OpenAPI != "3.1.2" {
		t.Fatalf("expected OpenAPI 3.1.2, got %q", doc.OpenAPI)
	}
	if doc.Info.Title != "Acme API" || doc.Info.Version != "2.0.0" {
		t.Fatalf("unexpected info: %+v", doc.Info)
	}

	// Non-API internal route must not appear in OpenAPI.
	if _, leaked := doc.Paths["/api/internal-ping"]; leaked {
		t.Fatal("non-api route leaked into OpenAPI document")
	}

	// Verify projects.index operation: filters, custom filter, sort, include, page, scopes, 429 throttle, bearer+session.
	indexOp := doc.Paths["/api/v1/projects"]["get"].(map[string]any)
	if indexOp["operationId"] != "projects.index" || indexOp["summary"] != "List projects" {
		t.Fatalf("unexpected index op metadata: %#v", indexOp)
	}
	if desc, _ := indexOp["description"].(string); !strings.Contains(desc, "`projects:read`") {
		t.Fatalf("expected scope note in index description, got %q", desc)
	}
	indexResps := indexOp["responses"].(map[string]any)
	for _, code := range []string{"200", "400", "401", "403", "429"} {
		if _, ok := indexResps[code]; !ok {
			t.Fatalf("expected response %s on projects.index", code)
		}
	}

	// OpenAPI 3.1 requires empty scope arrays for http/bearer security requirements.
	secReqs := indexOp["security"].([]map[string][]string)
	if len(secReqs) != 2 || len(secReqs[0]["bearer"]) != 0 || len(secReqs[1]["session"]) != 0 {
		t.Fatalf("expected bearer + session with empty scope arrays, got %#v", secReqs)
	}

	// Check parameters on projects.index.
	paramNames := map[string]bool{}
	for _, raw := range indexOp["parameters"].([]map[string]any) {
		paramNames[raw["name"].(string)] = true
	}
	for _, want := range []string{"filter[name]", "filter[slug]", "filter[region]", "filter[status]", "filter[search]", "sort", "include", "page"} {
		if !paramNames[want] {
			t.Fatalf("missing query parameter %q on projects.index (got %v)", want, paramNames)
		}
	}

	// Verify cursor pagination query parameter on projects.cursor.
	cursorOp := doc.Paths["/api/v1/projects-cursor"]["get"].(map[string]any)
	hasCursorParam := false
	for _, raw := range cursorOp["parameters"].([]map[string]any) {
		if raw["name"] == "cursor" {
			hasCursorParam = true
		}
	}
	if !hasCursorParam {
		t.Fatal("expected cursor query parameter on CursorPaginator endpoint")
	}

	// Verify validation rules projected into createProjectInput schema.
	createSchema := doc.Components.Schemas["createProjectInput"]
	props := createSchema["properties"].(map[string]any)
	nameSchema := props["name"].(map[string]any)
	if nameSchema["minLength"] != 2 || nameSchema["maxLength"] != 80 || nameSchema["description"] != "Display name" {
		t.Fatalf("unexpected name schema: %#v", nameSchema)
	}
	regionSchema := props["region"].(map[string]any)
	if enums, ok := regionSchema["enum"].([]any); !ok || len(enums) != 3 {
		t.Fatalf("expected region enum from rule.In, got %#v", regionSchema)
	}
	emailSchema := props["owner_email"].(map[string]any)
	if emailSchema["format"] != "email" {
		t.Fatalf("expected email format, got %#v", emailSchema)
	}
	reqFields := createSchema["required"].([]string)
	if len(reqFields) != 2 || reqFields[0] != "name" || reqFields[1] != "region" {
		t.Fatalf("expected required=[name region] from Rules(), got %v", reqFields)
	}

	// Verify Sometimes[T] keeps UpdateProject fields optional, and Sometimes[*string] is nullable.
	updateSchema := doc.Components.Schemas["updateProjectInput"]
	if _, hasReq := updateSchema["required"]; hasReq {
		t.Fatalf("expected no required fields on UpdateProject with Sometimes, got %#v", updateSchema["required"])
	}
	notesSchema := updateSchema["properties"].(map[string]any)["notes"].(map[string]any)
	if types, ok := notesSchema["type"].([]any); !ok || len(types) != 2 || types[1] != "null" {
		t.Fatalf("expected nullable notes schema, got %#v", notesSchema)
	}

	// Verify path parameter inference: integer from model on Show & Destroy, string from {project:slug}, uuid from Where.
	showParams := doc.Paths["/api/v1/projects/{api_test_project}"]["get"].(map[string]any)["parameters"].([]map[string]any)
	if showParams[0]["schema"].(map[string]any)["type"] != "integer" {
		t.Fatalf("expected inferred integer path param on Show, got %#v", showParams[0])
	}
	slugParams := doc.Paths["/api/v1/projects/by-slug/{api_test_project}"]["get"].(map[string]any)["parameters"].([]map[string]any)
	if slugParams[0]["schema"].(map[string]any)["type"] != "string" {
		t.Fatalf("expected inferred string path param for {project:slug}, got %#v", slugParams[0])
	}
	destroyParams := doc.Paths["/api/v1/projects/{api_test_project}"]["delete"].(map[string]any)["parameters"].([]map[string]any)
	if destroyParams[0]["schema"].(map[string]any)["type"] != "integer" || destroyParams[0]["description"] != "Project ID" {
		t.Fatalf("expected explicit ModelParam on Destroy, got %#v", destroyParams[0])
	}
	hookParams := doc.Paths["/api/v1/webhooks/{hook}"]["get"].(map[string]any)["parameters"].([]map[string]any)
	if hookParams[0]["schema"].(map[string]any)["format"] != "uuid" {
		t.Fatalf("expected uuid format from routing.UUID Where constraint, got %#v", hookParams[0])
	}

	// Verify RequireAnyScope description on Store and APIKeyHeader security scheme on webhooks.
	storeOp := doc.Paths["/api/v1/projects"]["post"].(map[string]any)
	if desc, _ := storeOp["description"].(string); !strings.Contains(desc, "at least one token scope") {
		t.Fatalf("expected RequireAnyScope note, got %q", desc)
	}
	if _, ok := doc.Components.SecuritySchemes["api_key_x_api_key"]; !ok {
		t.Fatalf("expected api_key_x_api_key scheme, got %#v", doc.Components.SecuritySchemes)
	}

	// Verify public route has no security array.
	searchOp := doc.Paths["/api/v1/search"]["get"].(map[string]any)
	if _, hasSec := searchOp["security"]; hasSec {
		t.Fatalf("expected no security on Public() endpoint, got %#v", searchOp["security"])
	}

	// Verify no documentation route is automatically added to the application.
	client.Get("/docs/api").AssertNotFound()

	// Verify api:export CLI command writes deterministic OpenAPI JSON to file.
	outFile := filepath.Join(t.TempDir(), "openapi.json")
	client.CommandArgs([]string{"api:export", "--output", outFile}).AssertSuccessful()
	fileBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("failed reading exported openapi.json: %v", err)
	}
	expectedBytes, err := doc.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(fileBytes)) != string(expectedBytes) {
		t.Fatal("api:export file output differed from Document.JSON()")
	}
}

func TestAPIDocsRequiresLocalEnvAndReadsEnvConfig(t *testing.T) {
	prod := laraveltest.New(t, newAPITestOptions(config.Production), laraveltest.RefreshDatabase)
	prod.Command("api:docs").AssertFailed()

	envClient := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Env: config.NewEnv(map[string]string{
			"API_TITLE":   "Projects API",
			"API_VERSION": "3.2.1",
			"API_SERVER":  "https://sandbox.example.com/",
		}),
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database.URL = "sqlite::memory:"
		},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				api.On(route).Get("/ping", api.Handle(func(*web.Request) (string, error) { return "pong", nil }))
			},
		},
	})

	doc, err := api.DocumentFor(envClient.Context())
	if err != nil {
		t.Fatalf("DocumentFor failed: %v", err)
	}
	if doc.Info.Title != "Projects API" || doc.Info.Version != "3.2.1" {
		t.Fatalf("unexpected info from env: %+v", doc.Info)
	}
	if len(doc.Servers) != 1 || doc.Servers[0].URL != "https://sandbox.example.com" {
		t.Fatalf("unexpected servers from env: %+v", doc.Servers)
	}
}

func TestOpenAPIRejectsInvalidExamplesDuplicateIDsAndBadResourceTags(t *testing.T) {
	// Invalid example failing rule.In / rule.Min.
	t.Run("invalid example", func(t *testing.T) {
		app, err := laravel.New(laravel.Options{
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					v1 := api.On(route)
					v1.Post("/projects", api.With(func(_ *web.Request, _ createProjectInput) (*projectResource, error) {
						return nil, nil
					})).Example("bad", createProjectInput{Name: "A", Region: "invalid-region"})
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		if _, err := app.OpenAPI(); err == nil || !strings.Contains(err.Error(), "failed schema validation") {
			t.Fatalf("expected schema validation error for bad example, got %v", err)
		}
	})

	// Duplicate operationId.
	t.Run("duplicate operationId", func(t *testing.T) {
		app, err := laravel.New(laravel.Options{
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					v1 := api.On(route)
					v1.Get("/a", api.Handle(func(*web.Request) (jobAcceptedResource, error) { return jobAcceptedResource{}, nil })).ID("dup.op")
					v1.Get("/b", api.Handle(func(*web.Request) (jobAcceptedResource, error) { return jobAcceptedResource{}, nil })).ID("dup.op")
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		if _, err := app.OpenAPI(); err == nil || !strings.Contains(err.Error(), "duplicate operationId") {
			t.Fatalf("expected duplicate operationId error, got %v", err)
		}
	})

	// Computed field without Compute(M) method.
	t.Run("missing Compute method", func(t *testing.T) {
		type badResource struct {
			api.Resource[apiTestProject]
			ID    int64  `json:"id"`
			Extra string `json:"extra" api:"computed"`
		}
		app, err := laravel.New(laravel.Options{
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					api.On(route).Get("/bad", api.Handle(func(*web.Request) (badResource, error) {
						return badResource{}, nil
					}))
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		if _, err := app.OpenAPI(); err == nil || !strings.Contains(err.Error(), "Compute") {
			t.Fatalf("expected missing Compute error, got %v", err)
		}
	})

	// Limit on belongs_to relationship.
	t.Run("limit on single relation", func(t *testing.T) {
		type badIncludeResource struct {
			api.Resource[apiTestProject]
			ID    int64         `json:"id"`
			Owner *userResource `json:"owner,omitzero" api:"includable,limit=5"`
		}
		app, err := laravel.New(laravel.Options{
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					api.On(route).Get("/bad-inc", api.Handle(func(*web.Request) (badIncludeResource, error) {
						return badIncludeResource{}, nil
					}))
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		if _, err := app.OpenAPI(); err == nil || !strings.Contains(err.Error(), "collection relationships") {
			t.Fatalf("expected limit-on-single-relation error, got %v", err)
		}
	})
}

func itoa(n int64) string {
	return string(func() []byte {
		b, _ := json.Marshal(n)
		return b
	}())
}

func TestAPIResourceRoutesRawAndJSONEnvelope(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: apiTestMigrations(),
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database.URL = "sqlite::memory:"
		},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				v1 := api.On(route.Prefix("/v1"))
				v1.Resource("deployments", api.ResourceRoutes{
					Index: api.Handle(func(*web.Request) (*api.Response[[]deploymentResource], error) {
						return api.JSON([]deploymentResource{{ID: 1, Commit: "abc", Status: "ready"}}).
							WithHeader("X-Total-Count", "1"), nil
					}).Summary("List deployments"),
					Destroy: api.Action(func(*web.Request) error { return nil }).Summary("Delete deployment"),
				})
				v1.Get("/export", api.Raw(func(*web.Request) *web.Response {
					return web.Text("ok")
				})).ID("export.raw").Summary("Raw export").Response(http.StatusOK, "Plain text export")
			},
		},
	}, laraveltest.RefreshDatabase)

	client.GetJSON("/api/v1/deployments").
		AssertOK().
		AssertHeader("X-Total-Count", "1").
		AssertJSONPath("0.commit", "abc")

	client.DeleteJSON("/api/v1/deployments/1").AssertNoContent()
	client.Get("/api/v1/export").AssertOK().AssertSee("ok")

	doc, err := api.DocumentFor(client.Context())
	if err != nil {
		t.Fatalf("DocumentFor failed: %v", err)
	}
	if _, ok := doc.Paths["/api/v1/deployments"]["get"]; !ok {
		t.Fatal("missing GET /api/v1/deployments from Router.Resource")
	}
	if _, ok := doc.Paths["/api/v1/deployments/{deployment}"]["delete"]; !ok {
		t.Fatal("missing DELETE /api/v1/deployments/{deployment} from Router.Resource")
	}
	if op := doc.Paths["/api/v1/export"]["get"].(map[string]any); op["operationId"] != "export.raw" {
		t.Fatalf("unexpected raw endpoint op: %#v", op)
	}
}

type apiRequiredInput struct {
	Email string `json:"email,omitempty"`
	Team  *int64 `json:"team"`
}

func (f *apiRequiredInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email),
		rule.Field(&f.Team, rule.Required),
	)
}

type apiPatchInput struct {
	Name   validation.Sometimes[string] `json:"name"`
	Status validation.Sometimes[string] `json:"status"`
}

func (f *apiPatchInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Min(2)),
		rule.Field(&f.Status, rule.In("active", "paused")),
	)
}

type apiValueComputeResource struct {
	api.Resource[apiTestProject]
	ID  int64  `json:"id"`
	URL string `json:"url" api:"computed"`
}

func (apiValueComputeResource) Compute(apiTestProject) {}

func TestAPIRegressions(t *testing.T) {
	t.Run("preloaded relations stay omitted unless included", func(t *testing.T) {
		client := laraveltest.New(t, newAPITestOptions(config.Testing), laraveltest.RefreshDatabase)
		ctx := client.Context()

		owner := apiTestUser{Name: "Taylor", Email: "taylor@example.com"}
		if err := model.Create(ctx, &owner); err != nil {
			t.Fatal(err)
		}
		p1 := apiTestProject{TeamID: 1, UserID: owner.ID, Name: "Cloud", Slug: "cloud", Status: "active"}
		if err := model.Create(ctx, &p1); err != nil {
			t.Fatal(err)
		}
		d1 := apiTestDeployment{ProjectID: p1.ID, TeamID: 1, Commit: "abc123", Status: "ready"}
		if err := model.Create(ctx, &d1); err != nil {
			t.Fatal(err)
		}

		base := model.Query[apiTestProject]().WhereEq("id", p1.ID).With("deployments")
		rows, err := api.Apply(api.Query[projectResource]{}, base).Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || len(rows[0].Deployments) != 0 {
			t.Fatalf("expected unloaded deployments when not included, got %+v", rows)
		}

		loadedModel, err := base.First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		res, err := api.Load(ctx, api.Includes[projectResource]{}, &loadedModel)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Deployments) != 0 {
			t.Fatalf("expected Load without include to omit preloaded deployments, got %d", len(res.Deployments))
		}
	})

	t.Run("routing, methods, responses, pointers, and custom cookie", func(t *testing.T) {
		type simpleQuery struct {
			Locale string `json:"locale"`
		}

		client := laraveltest.New(t, laravel.Options{
			Drivers:    []db.Driver{sqlite.Driver},
			Migrations: apiTestMigrations(),
			Configure: func(cfg *config.Config, _ *config.Env) {
				cfg.Database.URL = "sqlite::memory:"
				cfg.Session.Cookie = "custom_board_session"
			},
			Middleware: func(m *laravel.Middleware, _ *config.Config) {
				m.Web.Append(auth.Session[apiTestUser]{})
				m.Tokens = true
				m.StatefulAPI = true
			},
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					v1 := api.On(route.Prefix("/v1"))

					v1.Middleware(auth.Authenticate{}).Group(func(authed *api.Router) {
						authed.Get("/private/{project}", api.Handle(func(*web.Request) (*projectResource, error) {
							return api.From[*projectResource](apiTestProject{ID: 1, Name: "Portal", Slug: "portal"}), nil
						})).Response(http.StatusNotFound, "Custom missing message.")
						authed.Get("/public", api.Handle(func(*web.Request) (string, error) {
							return "open", nil
						})).Public()
					})

					v1.Match([]string{http.MethodHead}, "/ping", api.With(func(_ *web.Request, q searchProjectsQuery) (string, error) {
						return q.Q, nil
					}))
					v1.Match([]string{http.MethodGet, http.MethodPost}, "/echo", api.With(func(_ *web.Request, q *searchProjectsQuery) (string, error) {
						return q.Q, nil
					}))
					v1.Post("/created-val", api.Handle(func(*web.Request) (api.Created[string], error) {
						return *api.NewCreated("made"), nil
					}))
					v1.Get("/prefs", api.With(func(_ *web.Request, q simpleQuery) (string, error) {
						return q.Locale, nil
					}))
					v1.Get("/regions/{region?}", api.Handle(func(r *web.Request) (string, error) {
						return r.PathValue("region"), nil
					})).Name("regions.show")
					v1.Get("/query-strict", api.With(func(_ *web.Request, q api.Query[projectResource]) (map[string]string, error) {
						return q.Filters(), nil
					}))
					v1.Get("/override-filter", api.With(func(_ *web.Request, q api.Query[projectResource]) (map[string]string, error) {
						return q.Filters(), nil
					})).Filter("status", "Match comma-separated statuses.")
					v1.Patch("/patch/{project}", api.With(func(_ *web.Request, in apiPatchInput) (string, error) {
						return in.Name.Value, nil
					})).Example("rename", apiPatchInput{Name: validation.Sometimes[string]{Present: true, Value: "Renamed"}})

					{
						type Result struct {
							Name string `json:"name"`
						}
						v1.Get("/names", api.Handle(func(r *web.Request) (*pagination.Paginator[Result], error) {
							return pagination.New([]Result{{Name: "Portal"}}, 1, r.Page(2)), nil
						}))
					}
					{
						type Result struct {
							Price int `json:"price"`
						}
						v1.Get("/prices", api.Handle(func(r *web.Request) (*pagination.Paginator[Result], error) {
							return pagination.New([]Result{{Price: 42}}, 1, r.Page(2)), nil
						}))
					}
				},
			},
		}, laraveltest.RefreshDatabase)

		// .Public() strips auth.Authenticate{} at runtime.
		client.GetJSON("/api/v1/public").AssertOK().AssertExactJSON("open")
		client.GetJSON("/api/v1/private/1").AssertUnauthorized()

		// Value-type Created[T] returns 201 with unwrapped payload.
		client.PostJSON("/api/v1/created-val", nil).AssertCreated().AssertExactJSON("made")

		// Pointer input works on both GET and POST.
		client.GetJSON("/api/v1/echo?q=hello").AssertOK().AssertExactJSON("hello")
		client.PostJSON("/api/v1/echo", map[string]any{"q": "hello"}).AssertOK().AssertExactJSON("hello")

		// api.Query rejects unknown/invalid filters before Apply, while allowing route-declared custom overrides.
		client.GetJSON("/api/v1/query-strict?filter[unknown]=x").AssertStatus(http.StatusBadRequest)
		client.GetJSON("/api/v1/query-strict?filter[id]=notanint").AssertStatus(http.StatusBadRequest)
		client.GetJSON("/api/v1/override-filter?filter[status]=active,paused").AssertOK()

		// Optional route serves both forms.
		client.GetJSON("/api/v1/regions").AssertOK().AssertExactJSON("")
		client.GetJSON("/api/v1/regions/eu").AssertOK().AssertExactJSON("eu")

		// Pointer resource projection works.
		user := apiTestUser{Name: "Taylor", Email: "taylor@example.com"}
		if err := model.Create(client.Context(), &user); err != nil {
			t.Fatal(err)
		}
		client.ActingAs(&user).GetJSON("/api/v1/private/1").AssertOK().AssertJSONPath("name", "Portal")

		doc, err := api.DocumentFor(client.Context())
		if err != nil {
			t.Fatalf("DocumentFor failed: %v", err)
		}

		if got := doc.Components.SecuritySchemes["session"]["name"]; got != "custom_board_session" {
			t.Fatalf("session cookie = %v, want custom_board_session", got)
		}
		if doc.Paths["/api/v1/ping"]["head"] == nil {
			t.Fatal("explicit HEAD route missing from OpenAPI")
		}
		echoGet := doc.Paths["/api/v1/echo"]["get"].(map[string]any)
		echoPost := doc.Paths["/api/v1/echo"]["post"].(map[string]any)
		if echoGet["requestBody"] != nil || echoGet["parameters"] == nil {
			t.Fatalf("mixed GET should document query parameters only: %#v", echoGet)
		}
		if echoPost["requestBody"] == nil {
			t.Fatalf("mixed POST should document requestBody: %#v", echoPost)
		}
		if doc.Paths["/api/v1/regions"]["get"] == nil || doc.Paths["/api/v1/regions/{region}"]["get"] == nil {
			t.Fatal("optional route must emit both path variants")
		}
		prefsParams := doc.Paths["/api/v1/prefs"]["get"].(map[string]any)["parameters"].([]map[string]any)
		if prefsParams[0]["required"] == true {
			t.Fatalf("query struct without Rules() should be optional: %#v", prefsParams[0])
		}
		overrideParams := doc.Paths["/api/v1/override-filter"]["get"].(map[string]any)["parameters"].([]map[string]any)
		foundOverride := false
		for _, p := range overrideParams {
			if p["name"] == "filter[status]" {
				foundOverride = p["description"] == "Match comma-separated statuses."
			}
		}
		if !foundOverride {
			t.Fatalf("route .Filter override not reflected in OpenAPI: %#v", overrideParams)
		}
		// Top-level pointer output unwraps to direct $ref (no anyOf null), and
		// description-only .Response(404, ...) keeps the ErrorResponse schema.
		privateRes := doc.Paths["/api/v1/private/{project}"]["get"].(map[string]any)["responses"].(map[string]any)
		okSchema := privateRes["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if okSchema["$ref"] != "#/components/schemas/projectResource" {
			t.Fatalf("expected direct $ref for *projectResource, got %#v", okSchema)
		}
		notFoundResp := privateRes["404"].(map[string]any)
		if notFoundResp["description"] != "Custom missing message." || notFoundResp["content"] == nil {
			t.Fatalf("description-only 404 override should keep content schema: %#v", notFoundResp)
		}
		// Same-named paginator item types get distinct paginator schemas.
		namesRes, _ := json.Marshal(doc.Paths["/api/v1/names"]["get"].(map[string]any)["responses"], json.Deterministic(true))
		pricesRes, _ := json.Marshal(doc.Paths["/api/v1/prices"]["get"].(map[string]any)["responses"], json.Deterministic(true))
		if string(namesRes) == string(pricesRes) {
			t.Fatalf("same-named paginator items collided: %s", namesRes)
		}
	})

	t.Run("required rule enforces omitempty and non-null pointer", func(t *testing.T) {
		for _, bad := range []apiRequiredInput{{Team: new(int64(7))}, {Email: "a@example.com"}} {
			app, err := laravel.New(laravel.Options{
				Routes: laravel.Routes{
					API: func(route *routing.Router, _ *config.Config) {
						api.On(route).Post("/invite", api.ActionWith(func(*web.Request, apiRequiredInput) error {
							return nil
						})).Example("bad", bad)
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, docErr := app.OpenAPI()
			app.Close()
			if docErr == nil {
				t.Fatalf("expected OpenAPI example validation error for %#v", bad)
			}
		}
	})

	t.Run("value receiver Compute rejected", func(t *testing.T) {
		app, err := laravel.New(laravel.Options{
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					api.On(route).Get("/bad-compute", api.Handle(func(*web.Request) (apiValueComputeResource, error) {
						return apiValueComputeResource{}, nil
					}))
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()

		if _, err := app.OpenAPI(); err == nil || !strings.Contains(err.Error(), "pointer receiver") {
			t.Fatalf("expected pointer receiver Compute error, got %v", err)
		}
	})

	t.Run("manual conditional fields, Includes strictness, and default include limit", func(t *testing.T) {
		type conditionalProject struct {
			api.Resource[apiTestProject]
			ID            int64                `json:"id"`
			Name          string               `json:"name"`
			InternalNotes *string              `json:"internal_notes,omitzero" api:"manual"`
			Deployments   []deploymentResource `json:"deployments,omitzero" api:"includable"`
		}

		client := laraveltest.New(t, laravel.Options{
			Drivers:    []db.Driver{sqlite.Driver},
			Migrations: apiTestMigrations(),
			Configure: func(cfg *config.Config, _ *config.Env) {
				cfg.Database.URL = "sqlite::memory:"
			},
			Routes: laravel.Routes{
				API: func(route *routing.Router, _ *config.Config) {
					v1 := api.On(route.Prefix("/v1"))
					v1.Get("/projects/{api_test_project}", api.With(func(r *web.Request, inc api.Includes[conditionalProject]) (*conditionalProject, error) {
						p, err := model.FromRoute[apiTestProject](r)
						if err != nil {
							return nil, err
						}
						res, err := api.Load(r, inc, &p)
						if err != nil {
							return nil, err
						}
						if r.URL.Query().Get("admin") == "1" {
							res.InternalNotes = new("vip")
						}
						return res, nil
					}))
				},
			},
		}, laraveltest.RefreshDatabase)

		ctx := client.Context()
		owner := apiTestUser{Name: "Taylor", Email: "taylor@example.com"}
		if err := model.Create(ctx, &owner); err != nil {
			t.Fatal(err)
		}
		p := apiTestProject{TeamID: 1, UserID: owner.ID, Name: "Atlas", Slug: "atlas", Status: "active"}
		if err := model.Create(ctx, &p); err != nil {
			t.Fatal(err)
		}

		// Manual field omitted by default, present when populated.
		client.GetJSON("/api/v1/projects/" + itoa(p.ID)).AssertOK().AssertExactJSON(map[string]any{
			"id":   p.ID,
			"name": "Atlas",
		})
		client.GetJSON("/api/v1/projects/" + itoa(p.ID) + "?admin=1").AssertOK().AssertExactJSON(map[string]any{
			"id":             p.ID,
			"name":           "Atlas",
			"internal_notes": "vip",
		})

		// api.Includes rejects filter and sort query parameters with 400.
		client.GetJSON("/api/v1/projects/" + itoa(p.ID) + "?sort=name").AssertStatus(http.StatusBadRequest)
		client.GetJSON("/api/v1/projects/" + itoa(p.ID) + "?filter[name]=Atlas").AssertStatus(http.StatusBadRequest)

		// OpenAPI marks manual omitzero field as optional.
		doc, err := api.DocumentFor(ctx)
		if err != nil {
			t.Fatalf("DocumentFor failed: %v", err)
		}
		schema := doc.Components.Schemas["conditionalProject"]
		reqs, _ := schema["required"].([]string)
		if slices.Contains(reqs, "internal_notes") {
			t.Fatalf("expected manual omitzero field to be optional in OpenAPI, got required=%v", reqs)
		}

		// Default collection include limit (100) rejects 101 related rows.
		for i := range 101 {
			d := apiTestDeployment{ProjectID: p.ID, TeamID: 1, Commit: itoa(int64(i)), Status: "ready"}
			if err := model.Create(ctx, &d); err != nil {
				t.Fatal(err)
			}
		}
		client.GetJSON("/api/v1/projects/" + itoa(p.ID) + "?include=deployments").AssertStatus(http.StatusBadRequest)

		// HasInclude / Has panic on undeclared include names.
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("expected Query.HasInclude to panic on unknown include")
				}
			}()
			_ = (api.Query[conditionalProject]{}).HasInclude("typo")
		}()
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("expected Includes.Has to panic on unknown include")
				}
			}()
			_ = (api.Includes[conditionalProject]{}).Has("typo")
		}()
	})
}
