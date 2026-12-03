package model_test

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
	"go.laravel.com/validation"
)

// ActiveScope keeps the active rows of any model it's given to, as Laravel's
// ActiveScope class does.
type ActiveScope[T any] struct{}

func (ActiveScope[T]) Apply(query *model.Builder[T], _ *T) *model.Builder[T] {
	return query.Where("active", "=", true)
}

// Player has a scope from its ScopedBy method, which stands in for Laravel's
// ScopedBy attribute, and a named function from its Booted method, as
// Laravel's EloquentClosureGlobalScopesTestModel has.
type Player struct {
	ID            int64
	Name          string
	Email         string
	Active        bool
	Approved      bool
	ShouldApprove bool
	SquadID       *int64

	Squad *Squad `model:"belongs_to"`
}

func (Player) TableName() string { return "scopetest_players" }

func (Player) ScopedBy() []model.Scope[Player] {
	return []model.Scope[Player]{ActiveScope[Player]{}}
}

func (Player) Booted() {
	model.AddGlobalScopeAs("by_name", model.ScopeFunc[Player](func(query *model.Builder[Player]) *model.Builder[Player] {
		return query.OrderBy("name")
	}))
}

func (Player) IsApproved(q *model.Builder[Player]) *model.Builder[Player] {
	return q.Where("approved", "=", true).OrWhere("should_approve", "=", false)
}

func (Player) IsNotApproved(q *model.Builder[Player]) *model.Builder[Player] {
	return q.Where("approved", "=", false).OrWhere("should_approve", "=", true).WithoutGlobalScope(ActiveScope[Player]{})
}

// ListedPlayer reads the players table with a global scope that holds an OR,
// as Laravel's EloquentClosureGlobalScopesWithOrTestModel does.
type ListedPlayer struct {
	ID     int64
	Name   string
	Email  string
	Active bool
}

func (ListedPlayer) TableName() string { return "scopetest_players" }

func (ListedPlayer) Booted() {
	model.AddGlobalScopeAs("or_scope", model.ScopeFunc[ListedPlayer](func(query *model.Builder[ListedPlayer]) *model.Builder[ListedPlayer] {
		return query.Where("email", "=", "taylor@gmail.com").OrWhere("email", "=", "someone@else.com")
	}))
	model.AddGlobalScopes[ListedPlayer](
		model.ScopeFunc[ListedPlayer](func(query *model.Builder[ListedPlayer]) *model.Builder[ListedPlayer] {
			return query.OrderBy("name")
		}),
		ActiveScope[ListedPlayer]{},
	)
}

// OpenScope is a scope of one model.
type OpenScope struct{}

func (OpenScope) Apply(query *model.Builder[Squad], _ *Squad) *model.Builder[Squad] {
	return query.Where("open", "=", true)
}

// Squad has a global scope of its own, and players that have theirs.
type Squad struct {
	ID   int64
	Name string
	Open bool

	Players      []Player `model:"has_many"`
	PlayersCount int      `model:"count"`
}

func (Squad) TableName() string { return "scopetest_squads" }

func (Squad) Booted() { model.AddGlobalScope(OpenScope{}) }

type Attachable interface{ attachable() }

type CurrentScope struct{}

func (CurrentScope) Apply(query *model.Builder[Leaflet], _ *Leaflet) *model.Builder[Leaflet] {
	return query.Where("withdrawn", "=", false)
}

// Leaflet is the parent of a morph_to relationship, and hides its withdrawn
// rows.
type Leaflet struct {
	ID        int64
	Title     string
	Withdrawn bool
}

func (Leaflet) TableName() string { return "scopetest_leaflets" }

func (*Leaflet) attachable() {}

func (Leaflet) ScopedBy() []model.Scope[Leaflet] { return []model.Scope[Leaflet]{CurrentScope{}} }

type Memo struct {
	ID             int64
	Body           string
	AttachableType string
	AttachableID   int64

	Attachable Attachable `model:"morph_to"`
}

func (Memo) TableName() string { return "scopetest_memos" }

// Activated gives the model that embeds it the ActiveScope, as a trait or a
// parent class gives a Laravel model its scopes.
type Activated[T any] struct{}

func (Activated[T]) ScopedBy() []model.Scope[T] { return []model.Scope[T]{ActiveScope[T]{}} }

type Trainee struct {
	Activated[Trainee]

	ID     int64
	Name   string
	Active bool
}

func (Trainee) TableName() string { return "scopetest_players" }

const (
	players = `"scopetest_players"`
	squads  = `"scopetest_squads"`
)

// checkSQL compares the SQL and bindings of q, which is never run.
func checkSQL[T any](t *testing.T, q *model.Builder[T], wantSQL string, wantArgs ...any) {
	t.Helper()
	sql, args, err := q.ToSQL(db.Unavailable(nil).Context(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	if sql != wantSQL {
		t.Errorf("the SQL is\n\t%s\nwant\n\t%s", sql, wantSQL)
	}
	if diff := cmp.Diff(append([]any{}, wantArgs...), append([]any{}, args...)); diff != "" {
		t.Errorf("the bindings differ (-want +got):\n%s", diff)
	}
}

// Laravel: testGlobalScopeIsApplied, testClassNameGlobalScopeIsApplied,
// testGlobalScopeInAttributeIsApplied, and testClosureGlobalScopeIsApplied.
func TestAGlobalScopeConstrainsEveryQuery(t *testing.T) {
	checkSQL(t, model.Query[Player](),
		`select `+players+`.* from `+players+` where (`+players+`."active" = ?) order by `+players+`."name" asc`,
		true)
	checkSQL(t, model.Query[Squad](),
		`select `+squads+`.* from `+squads+` where (`+squads+`."open" = ?)`,
		true)
}

// Laravel: testGlobalScopeInInheritedAttributeIsApplied and
// testGlobalScopeInParentClassAttributeIsApplied. Go has no parent classes,
// so the scopes come from an embedded struct.
func TestAModelTakesTheGlobalScopesOfAStructItEmbeds(t *testing.T) {
	checkSQL(t, model.Query[Trainee](),
		`select `+players+`.* from `+players+` where (`+players+`."active" = ?)`,
		true)
}

// Laravel: testGlobalScopeCanBeRemoved and testClosureGlobalScopeCanBeRemoved.
func TestWithoutGlobalScopeRemovesOneScope(t *testing.T) {
	checkSQL(t, model.Query[Player]().WithoutGlobalScope(ActiveScope[Player]{}),
		`select `+players+`.* from `+players+` order by `+players+`."name" asc`)
	checkSQL(t, model.Query[Player]().WithoutGlobalScope("by_name"),
		`select `+players+`.* from `+players+` where (`+players+`."active" = ?)`,
		true)
	checkSQL(t, model.Query[Squad]().WithoutGlobalScope(reflect.TypeFor[OpenScope]()),
		`select `+squads+`.* from `+squads)
}

func TestRemovingAGlobalScopeTheModelDoesNotHaveChangesNothing(t *testing.T) {
	checkSQL(t, model.Query[Squad]().WithoutGlobalScope("missing").WithoutGlobalScope(CurrentScope{}),
		`select `+squads+`.* from `+squads+` where (`+squads+`."open" = ?)`,
		true)
}

// Laravel: testGlobalScopeCanBeRemovedAfterTheQueryIsExecuted. A Go builder
// doesn't change once it's built, so the scope is removed from a copy.
func TestAGlobalScopeCanBeRemovedAfterTheQueryIsRead(t *testing.T) {
	query := model.Query[Player]()
	scoped := `select ` + players + `.* from ` + players + ` where (` + players + `."active" = ?) order by ` + players + `."name" asc`
	checkSQL(t, query, scoped, true)

	checkSQL(t, query.WithoutGlobalScope(ActiveScope[Player]{}),
		`select `+players+`.* from `+players+` order by `+players+`."name" asc`)
	checkSQL(t, query, scoped, true)
}

// Laravel: testAllGlobalScopesCanBeRemoved.
func TestWithoutGlobalScopesRemovesEveryScope(t *testing.T) {
	checkSQL(t, model.Query[Player]().WithoutGlobalScopes(),
		`select `+players+`.* from `+players)
	checkSQL(t, model.Query[Player]().WithoutGlobalScopes("by_name", ActiveScope[Player]{}),
		`select `+players+`.* from `+players)
}

// Laravel: testAllGlobalScopesCanBeRemovedExceptSpecified.
func TestWithoutGlobalScopesExceptKeepsTheNamedScopes(t *testing.T) {
	checkSQL(t, model.Query[Player]().WithoutGlobalScopesExcept(ActiveScope[Player]{}),
		`select `+players+`.* from `+players+` where (`+players+`."active" = ?)`,
		true)
	checkSQL(t, model.Query[Player]().WithoutGlobalScopesExcept("by_name"),
		`select `+players+`.* from `+players+` order by `+players+`."name" asc`)
}

// Laravel: testGlobalScopesCanBeRegisteredViaArray and
// testGlobalScopesWithOrWhereConditionsAreNested.
func TestAnOrInAGlobalScopeStaysInParentheses(t *testing.T) {
	checkSQL(t, model.Query[ListedPlayer](),
		`select `+players+`.* from `+players+` where (`+players+`."email" = ? or `+players+`."email" = ?) and (`+players+`."active" = ?) order by `+players+`."name" asc`,
		"taylor@gmail.com", "someone@else.com", true)

	checkSQL(t, model.Query[ListedPlayer]().Where("name", "=", "val1").OrWhere("email", "=", "val2"),
		`select `+players+`.* from `+players+` where (`+players+`."name" = ? or `+players+`."email" = ?) and (`+players+`."email" = ? or `+players+`."email" = ?) and (`+players+`."active" = ?) order by `+players+`."name" asc`,
		"val1", "val2", "taylor@gmail.com", "someone@else.com", true)

	// A function added without a name is left out only with every scope.
	checkSQL(t, model.Query[ListedPlayer]().WithoutGlobalScopes("or_scope", ActiveScope[ListedPlayer]{}),
		`select `+players+`.* from `+players+` order by `+players+`."name" asc`)
	checkSQL(t, model.Query[ListedPlayer]().WithoutGlobalScopes(),
		`select `+players+`.* from `+players)
}

// Laravel: testRegularScopesWithOrWhereConditionsAreNested.
func TestALocalScopeWithAnOrStaysInParenthesesWithoutGlobalScopes(t *testing.T) {
	checkSQL(t, model.Query[Player]().WithoutGlobalScopes().Where("name", "=", "foo").OrWhere("email", "=", "bar").Scope(Player{}.IsApproved),
		`select `+players+`.* from `+players+` where (`+players+`."name" = ? or `+players+`."email" = ?) and (`+players+`."approved" = ? or `+players+`."should_approve" = ?)`,
		"foo", "bar", true, false)
}

// Laravel: testHasQueryWhereBothModelsHaveGlobalScopes. Laravel writes the
// condition as a correlated exists; this package writes it as an in.
func TestHasAppliesTheScopesOfBothModels(t *testing.T) {
	checkSQL(t, model.Query[Squad]().Has("players").Where("name", "=", "baz"),
		`select `+squads+`.* from `+squads+` where `+squads+`."id" in (select `+players+`."squad_id" from `+players+` where (`+players+`."active" = ?) and `+players+`."squad_id" is not null order by `+players+`."name" asc) and `+squads+`."name" = ? and (`+squads+`."open" = ?)`,
		true, "baz", true)
}

// Laravel: testRegularScopesThatRemoveGlobalScopes.
func TestALocalScopeCanRemoveAGlobalScope(t *testing.T) {
	checkSQL(t, model.Query[Player]().Where("name", "=", "foo").Scope(Player{}.IsApproved).Scope(Player{}.IsNotApproved),
		`select `+players+`.* from `+players+` where `+players+`."name" = ? and (`+players+`."approved" = ? or `+players+`."should_approve" = ?) and (`+players+`."approved" = ? or `+players+`."should_approve" = ?) order by `+players+`."name" asc`,
		"foo", true, false, false, true)
}

// Laravel: testRegularScopesThatRemoveGlobalScopesCalledInNestedWhereCondition.
func TestALocalScopeInAWhereGroupCanRemoveAGlobalScope(t *testing.T) {
	query := model.Query[Player]().Where("name", "=", "foo").WhereGroup(func(q *model.Builder[Player]) *model.Builder[Player] {
		return q.Scope(Player{}.IsApproved).OrWhereGroup(func(q *model.Builder[Player]) *model.Builder[Player] {
			return q.Scope(Player{}.IsNotApproved)
		})
	})
	checkSQL(t, query,
		`select `+players+`.* from `+players+` where `+players+`."name" = ? and ((`+players+`."approved" = ? or `+players+`."should_approve" = ?) or ((`+players+`."approved" = ? or `+players+`."should_approve" = ?))) order by `+players+`."name" asc`,
		"foo", true, false, false, true)
}

// Laravel: testRemovingGlobalScopeInNestedWhereCondition.
func TestRemovingAGlobalScopeInAWhereGroupAppliesToTheWholeQuery(t *testing.T) {
	query := model.Query[Player]().Where("name", "=", "foo").WhereGroup(func(q *model.Builder[Player]) *model.Builder[Player] {
		return q.Scope(Player{}.IsApproved).WithoutGlobalScope(ActiveScope[Player]{})
	})
	checkSQL(t, query,
		`select `+players+`.* from `+players+` where `+players+`."name" = ? and ((`+players+`."approved" = ? or `+players+`."should_approve" = ?)) order by `+players+`."name" asc`,
		"foo", true, false)
}

func TestWhereHasCanRemoveARelatedModelsGlobalScope(t *testing.T) {
	query := model.Query[Squad]().WhereHas("players", func(q *model.Builder[Player]) *model.Builder[Player] {
		return q.Where("name", "=", "x").WithoutGlobalScopes()
	})
	checkSQL(t, query,
		`select `+squads+`.* from `+squads+` where `+squads+`."id" in (select `+players+`."squad_id" from `+players+` where (`+players+`."name" = ?) and `+players+`."squad_id" is not null) and (`+squads+`."open" = ?)`,
		"x", true)
}

func TestEachSideOfAUnionKeepsItsOwnGlobalScopes(t *testing.T) {
	query := model.Query[Squad]().Union(model.Query[Squad]().WithoutGlobalScopes().Where("name", "=", "x"))
	checkSQL(t, query,
		`(select `+squads+`.* from `+squads+` where (`+squads+`."open" = ?)) union (select `+squads+`.* from `+squads+` where `+squads+`."name" = ?)`,
		true, "x")
}

type Recruit struct {
	ID            int64
	Active        bool
	Approved      bool
	ShouldApprove bool
}

func (Recruit) TableName() string { return "scopetest_players" }

type recruitScope struct{ column string }

func (s recruitScope) Apply(query *model.Builder[Recruit], recruit *Recruit) *model.Builder[Recruit] {
	if recruit == nil {
		panic("Apply was given no model")
	}

	return query.Where(s.column, "=", true)
}

// Laravel: HasGlobalScopes' addGlobalScope, hasGlobalScope, and
// getGlobalScope, and the builder's removedScopes.
func TestGlobalScopesAreKnownByTheirTypeOrName(t *testing.T) {
	if model.HasGlobalScope[Recruit](recruitScope{}) || model.HasGlobalScope[Recruit]("active") {
		t.Fatal("the model has global scopes before any is added")
	}

	model.AddGlobalScope[Recruit](recruitScope{"approved"})
	model.AddGlobalScopeAs("active", model.ScopeFunc[Recruit](func(query *model.Builder[Recruit]) *model.Builder[Recruit] {
		return query.Where("approved", "=", false)
	}))
	// A scope of the same type, or under the same name, replaces the first.
	model.AddGlobalScope[Recruit](recruitScope{"active"})
	model.AddGlobalScopeAs[Recruit]("active", recruitScope{"should_approve"})

	if !model.HasGlobalScope[Recruit](recruitScope{}) || !model.HasGlobalScope[Recruit]("active") || model.HasGlobalScope[Recruit]("other") {
		t.Error("HasGlobalScope doesn't report the scopes that were added")
	}
	checkSQL(t, model.Query[Recruit](),
		`select `+players+`.* from `+players+` where (`+players+`."active" = ?) and (`+players+`."should_approve" = ?)`,
		true, true)

	removed := model.Query[Recruit]().WithoutGlobalScope("active").WithoutGlobalScope(recruitScope{}).RemovedScopes()
	if diff := cmp.Diff([]any{"active", reflect.TypeFor[recruitScope]()}, removed, cmp.Comparer(func(a, b reflect.Type) bool { return a == b })); diff != "" {
		t.Errorf("RemovedScopes differs (-want +got):\n%s", diff)
	}
}

// league is the rows that scoped creates.
type league struct {
	open, closed   Squad
	ada, bob, cy   Player
	guide, retired Leaflet
}

// scoped creates the scope tests' tables with two squads, an open one with
// Ada (active) and Bob (inactive) and a closed one with Cy (active), and two
// memos, one on a current leaflet and one on a withdrawn leaflet.
func scoped(t *testing.T, conn *db.DB) (*db.DB, league) {
	t.Helper()
	conn = conn.WithMorphs(Leaflet{})
	ctx := conn.Context(t.Context())

	schema := conn.Schema()
	for _, table := range []struct {
		name   string
		define func(table *db.Blueprint)
	}{
		{"scopetest_squads", func(table *db.Blueprint) { table.ID(); table.String("name"); table.Boolean("open") }},
		{"scopetest_players", func(table *db.Blueprint) {
			table.ID()
			table.String("name")
			table.String("email")
			table.Boolean("active")
			table.Boolean("approved")
			table.Boolean("should_approve")
			table.ForeignID("squad_id").Nullable()
		}},
		{"scopetest_leaflets", func(table *db.Blueprint) { table.ID(); table.String("title"); table.Boolean("withdrawn") }},
		{"scopetest_memos", func(table *db.Blueprint) { table.ID(); table.String("body"); table.Morphs("attachable") }},
	} {
		if err := schema.DropIfExists(ctx, table.name); err != nil {
			t.Fatal(err)
		}
		if err := schema.Create(ctx, table.name, table.define); err != nil {
			t.Fatal(err)
		}
	}

	var l league
	l.open, l.closed = Squad{Name: "Open", Open: true}, Squad{Name: "Closed"}
	l.guide, l.retired = Leaflet{Title: "Guide"}, Leaflet{Title: "Retired", Withdrawn: true}
	for _, err := range []error{
		model.Create(ctx, &l.open), model.Create(ctx, &l.closed),
		model.Create(ctx, &l.guide), model.Create(ctx, &l.retired),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Cy sorts before Bob and Ada by ID, so a read in order of name shows
	// that the by_name scope ran.
	l.cy = Player{Name: "Cy", Email: "cy@example.com", Active: true, SquadID: &l.closed.ID}
	l.bob = Player{Name: "Bob", Email: "bob@example.com", SquadID: &l.open.ID}
	l.ada = Player{Name: "Ada", Email: "ada@example.com", Active: true, SquadID: &l.open.ID}
	memos := []Memo{
		{Body: "On the guide", AttachableType: "leaflet", AttachableID: l.guide.ID},
		{Body: "On the retired", AttachableType: "leaflet", AttachableID: l.retired.ID},
	}
	for _, err := range []error{
		model.Create(ctx, &l.cy), model.Create(ctx, &l.bob), model.Create(ctx, &l.ada),
		model.Create(ctx, &memos[0]), model.Create(ctx, &memos[1]),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	return conn, l
}

// inOrder returns the name of each model, in the order they were read.
func inOrder[M any](models []M, name func(M) string) []string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = name(m)
	}

	return out
}

func playerName(p Player) string { return p.Name }
func squadName(s Squad) string   { return s.Name }

func TestGlobalScopesApplyToEveryWayOfReadingAModel(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, l := scoped(t, conn)
		ctx := conn.Context(t.Context())
		want := []string{"Ada", "Cy"}

		got, err := model.Query[Player]().Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, inOrder(got, playerName)); diff != "" {
			t.Errorf("Get differs (-want +got):\n%s", diff)
		}

		first, err := model.Query[Player]().First(ctx)
		if err != nil || first.Name != "Ada" {
			t.Errorf("First is %q (%v), want Ada, the first by name", first.Name, err)
		}
		if n, err := model.Query[Player]().Count(ctx); err != nil || n != 2 {
			t.Errorf("Count is %d (%v), want 2", n, err)
		}
		if found, err := model.Query[Player]().Where("name", "=", "Bob").Exists(ctx); err != nil || found {
			t.Errorf("Exists found the inactive player: %v (%v)", found, err)
		}
		plucked, err := model.Query[Player]().Pluck[string](ctx, "name")
		if diff := cmp.Diff(want, plucked); err != nil || diff != "" {
			t.Errorf("Pluck differs (%v) (-want +got):\n%s", err, diff)
		}
		if highest, err := model.Query[Player]().Max[int64](ctx, "id"); err != nil || highest != l.ada.ID {
			t.Errorf("Max is %d (%v), want Ada's ID %d", highest, err, l.ada.ID)
		}

		page, err := model.Query[Player]().Paginate(ctx, pagination.Page{Number: 1, Size: 10})
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, inOrder(page.Items(), playerName)); diff != "" || page.Total() != 2 {
			t.Errorf("Paginate has a total of %d and differs (-want +got):\n%s", page.Total(), diff)
		}

		var chunked []string
		for players, err := range model.Query[Player]().ChunkByID(ctx, 1) {
			if err != nil {
				t.Fatal(err)
			}
			chunked = append(chunked, inOrder(players, playerName)...)
		}
		if diff := cmp.Diff([]string{"Cy", "Ada"}, chunked); diff != "" {
			t.Errorf("ChunkByID differs (-want +got):\n%s", diff)
		}

		var streamed []string
		for player, err := range model.Query[Player]().Cursor(ctx) {
			if err != nil {
				t.Fatal(err)
			}
			streamed = append(streamed, player.Name)
		}
		if diff := cmp.Diff(want, streamed); diff != "" {
			t.Errorf("Cursor differs (-want +got):\n%s", diff)
		}

		if _, err := model.Find[Player](ctx, l.bob.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("Find of the inactive player returned %v, want not found", err)
		}
		everyone, err := model.Query[Player]().WithoutGlobalScope(ActiveScope[Player]{}).Get(ctx)
		if diff := cmp.Diff([]string{"Ada", "Bob", "Cy"}, inOrder(everyone, playerName)); err != nil || diff != "" {
			t.Errorf("without the active scope differs (%v) (-want +got):\n%s", err, diff)
		}
		unordered, err := model.Query[Player]().WithoutGlobalScopes().OrderBy("id").Get(ctx)
		if diff := cmp.Diff([]string{"Cy", "Bob", "Ada"}, inOrder(unordered, playerName)); err != nil || diff != "" {
			t.Errorf("without global scopes differs (%v) (-want +got):\n%s", err, diff)
		}
	})
}

func TestQueryUpdatesAndDeletesKeepToTheRowsGlobalScopesAllow(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, _ = scoped(t, conn)
		ctx := conn.Context(t.Context())

		// Player's by_name scope orders the rows, which an update or a
		// delete of every match has no use for.
		if n, err := model.Query[Player]().Update(ctx, db.Values{"approved": true}); err != nil || n != 2 {
			t.Fatalf("Update changed %d players (%v), want the two active ones", n, err)
		}
		if n, err := model.Query[Player]().WithoutGlobalScopes().Where("approved", "=", true).Count(ctx); err != nil || n != 2 {
			t.Errorf("%d players are approved (%v), want the two active ones", n, err)
		}
		if n, err := model.Query[Player]().Increment(ctx, "squad_id", 0); err != nil || n != 2 {
			t.Errorf("Increment changed %d players (%v), want the two active ones", n, err)
		}
		if n, err := model.Query[Player]().Delete(ctx); err != nil || n != 2 {
			t.Fatalf("Delete removed %d players (%v), want the two active ones", n, err)
		}
		if left, err := model.Query[Player]().WithoutGlobalScopes().Pluck[string](ctx, "name"); err != nil || len(left) != 1 || left[0] != "Bob" {
			t.Errorf("after Delete the players are %v (%v), want Bob", left, err)
		}

		if n, err := model.Query[Squad]().Update(ctx, db.Values{"name": "Renamed"}); err != nil || n != 1 {
			t.Fatalf("Update changed %d rows (%v), want the open squad only", n, err)
		}
		all, err := model.Query[Squad]().WithoutGlobalScopes().OrderBy("id").Get(ctx)
		if diff := cmp.Diff([]string{"Renamed", "Closed"}, inOrder(all, squadName)); err != nil || diff != "" {
			t.Errorf("after Update the squads differ (%v) (-want +got):\n%s", err, diff)
		}

		if n, err := model.Query[Squad]().Delete(ctx); err != nil || n != 1 {
			t.Fatalf("Delete removed %d rows (%v), want the open squad only", n, err)
		}
		left, err := model.Query[Squad]().WithoutGlobalScopes().Get(ctx)
		if diff := cmp.Diff([]string{"Closed"}, inOrder(left, squadName)); err != nil || diff != "" {
			t.Errorf("after Delete the squads differ (%v) (-want +got):\n%s", err, diff)
		}
		if n, err := model.Query[Squad]().WithoutGlobalScopes().Delete(ctx); err != nil || n != 1 {
			t.Errorf("Delete without global scopes removed %d rows (%v), want the closed squad", n, err)
		}
	})
}

func TestRelationshipsApplyTheRelatedModelsGlobalScopes(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, l := scoped(t, conn)
		ctx := conn.Context(t.Context())

		squad, err := model.Query[Squad]().With("players").WithCount("players").First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Ada"}, inOrder(squad.Players, playerName)); diff != "" || squad.PlayersCount != 1 {
			t.Errorf("the open squad counts %d players and loads (-want +got):\n%s", squad.PlayersCount, diff)
		}

		everyone := func(q *model.Builder[Player]) *model.Builder[Player] {
			return q.WithoutGlobalScope(ActiveScope[Player]{})
		}
		squad, err = model.Query[Squad]().WithQuery("players", everyone).WithCountQuery("players", everyone).First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff([]string{"Ada", "Bob"}, inOrder(squad.Players, playerName)); diff != "" || squad.PlayersCount != 2 {
			t.Errorf("without the active scope the open squad counts %d players and loads (-want +got):\n%s", squad.PlayersCount, diff)
		}

		related, err := model.Related[Player](&l.open, "players").Get(ctx)
		if diff := cmp.Diff([]string{"Ada"}, inOrder(related, playerName)); err != nil || diff != "" {
			t.Errorf("Related differs (%v) (-want +got):\n%s", err, diff)
		}
		// Laravel: testLazyLoading, a scope left out of a relationship's
		// own query.
		related, err = model.Related[Player](&l.open, "players").WithoutGlobalScopes().OrderBy("name").Get(ctx)
		if diff := cmp.Diff([]string{"Ada", "Bob"}, inOrder(related, playerName)); err != nil || diff != "" {
			t.Errorf("Related without global scopes differs (%v) (-want +got):\n%s", err, diff)
		}

		// Cy's squad is closed, so its scope hides it from the load, and
		// from the players that have a squad.
		cy, err := model.Query[Player]().With("squad").Where("name", "=", "Cy").First(ctx)
		if err != nil || cy.Squad != nil {
			t.Errorf("Cy's closed squad loaded as %v (%v), want nil", cy.Squad, err)
		}
		with, err := model.Query[Player]().Has("squad").Get(ctx)
		if diff := cmp.Diff([]string{"Ada"}, inOrder(with, playerName)); err != nil || diff != "" {
			t.Errorf("Has differs (%v) (-want +got):\n%s", err, diff)
		}

		for name, query := range map[string]*model.Builder[Squad]{
			"Has":           model.Query[Squad]().WithoutGlobalScopes().Has("players"),
			"WhereRelation": model.Query[Squad]().WithoutGlobalScopes().WhereRelation("players", "name", "<>", "Nobody"),
			"HasCount":      model.Query[Squad]().WithoutGlobalScopes().HasCount("players", "=", 1),
			"OrderByCount":  model.Query[Squad]().WithoutGlobalScopes().OrderByCount("players").OrderBy("id"),
		} {
			squads, err := query.OrderBy("id").Get(ctx)
			if diff := cmp.Diff([]string{"Open", "Closed"}, inOrder(squads, squadName)); err != nil || diff != "" {
				t.Errorf("%s differs (%v) (-want +got):\n%s", name, err, diff)
			}
		}
		two, err := model.Query[Squad]().WithoutGlobalScopes().WhereHasCount("players", "=", 2, everyone).Get(ctx)
		if diff := cmp.Diff([]string{"Open"}, inOrder(two, squadName)); err != nil || diff != "" {
			t.Errorf("WhereHasCount without the active scope differs (%v) (-want +got):\n%s", err, diff)
		}
	})
}

// Laravel: testWithGlobalScopes, testWithoutGlobalScope, and
// testWithoutGlobalScopes of EloquentMorphToGlobalScopesTest.
func TestMorphToLoadsApplyTheParentsGlobalScopes(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, _ = scoped(t, conn)
		ctx := conn.Context(t.Context())

		memos, err := model.Query[Memo]().With("attachable").OrderBy("id").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if memos[0].Attachable == nil || memos[1].Attachable != nil {
			t.Errorf("the memos load %v and %v, want the current leaflet and nil", memos[0].Attachable, memos[1].Attachable)
		}

		for name, clauses := range map[string]func(q *model.Builder[Leaflet]) *model.Builder[Leaflet]{
			"one scope":   func(q *model.Builder[Leaflet]) *model.Builder[Leaflet] { return q.WithoutGlobalScopes(CurrentScope{}) },
			"every scope": func(q *model.Builder[Leaflet]) *model.Builder[Leaflet] { return q.WithoutGlobalScopes() },
		} {
			memos, err := model.Query[Memo]().WithQuery("attachable", clauses).OrderBy("id").Get(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if memos[0].Attachable == nil || memos[1].Attachable == nil {
				t.Errorf("without %s the memos load %v and %v, want both leaflets", name, memos[0].Attachable, memos[1].Attachable)
			}
		}

		attached, err := model.Query[Memo]().Has("attachable").Pluck[string](ctx, "body")
		if diff := cmp.Diff([]string{"On the guide"}, attached); err != nil || diff != "" {
			t.Errorf("Has differs (%v) (-want +got):\n%s", err, diff)
		}
		all, err := model.Query[Memo]().WhereHas("attachable", func(q *model.Builder[Leaflet]) *model.Builder[Leaflet] {
			return q.WithoutGlobalScopes()
		}).OrderBy("id").Pluck[string](ctx, "body")
		if diff := cmp.Diff([]string{"On the guide", "On the retired"}, all); err != nil || diff != "" {
			t.Errorf("WhereHas without global scopes differs (%v) (-want +got):\n%s", err, diff)
		}

		if _, err := model.FindMorph[Attachable](ctx, "leaflet", memos[1].AttachableID); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("FindMorph of the withdrawn leaflet returned %v, want not found", err)
		}
	})
}

func TestAModelYouHoldIsWrittenAndRefreshedWithoutItsGlobalScopes(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, l := scoped(t, conn)
		ctx := conn.Context(t.Context())
		bob := l.bob

		fresh, err := model.Fresh(ctx, &bob)
		if err != nil || fresh.Name != "Bob" {
			t.Fatalf("Fresh of the inactive player is %q (%v), want Bob", fresh.Name, err)
		}
		if err := model.Update(ctx, &bob, db.Values{"email": "robert@example.com"}); err != nil {
			t.Fatalf("Update of the inactive player: %v", err)
		}
		bob.Name = "Robert"
		if err := model.Save(ctx, &bob); err != nil {
			t.Fatalf("Save of the inactive player: %v", err)
		}
		if err := model.Refresh(ctx, &bob); err != nil || bob.Name != "Robert" || bob.Email != "robert@example.com" {
			t.Fatalf("Refresh of the inactive player is %q %q (%v)", bob.Name, bob.Email, err)
		}
		if err := model.Delete(ctx, &bob); err != nil {
			t.Fatalf("Delete of the inactive player: %v", err)
		}
		if n, err := model.Query[Player]().WithoutGlobalScopes().Count(ctx); err != nil || n != 2 {
			t.Errorf("%d players are left (%v), want 2", n, err)
		}
	})
}

func TestUniqueAndExistsRulesReadRowsThatGlobalScopesHide(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, l := scoped(t, conn)
		ctx := conn.Context(t.Context())

		taken := validation.Field{Path: "email", Value: "bob@example.com", Present: true}
		if err := model.Unique[Player]("email").Validate(ctx, taken); err == nil {
			t.Error("Unique passed the inactive player's email, which the column already holds")
		}
		held := validation.Field{Path: "player_id", Value: l.bob.ID, Present: true}
		if err := model.Exists[Player]().Validate(ctx, held); err != nil {
			t.Errorf("Exists failed the inactive player's ID: %v", err)
		}
	})
}

type ScopeMisnamed struct{ ID int64 }

func (ScopeMisnamed) ScopedBy() string { return "active" }

type ScopeBorrowed struct{ ID int64 }

func (ScopeBorrowed) ScopedBy() []any { return []any{OpenScope{}} }

type ScopeMisbooted struct{ ID int64 }

func (ScopeMisbooted) Booted() error { return nil }

type ScopeNil struct{ ID int64 }

func (ScopeNil) Booted() { model.AddGlobalScope[ScopeNil](nil) }

type ScopeEmpty struct{ ID int64 }

func (ScopeEmpty) Booted() {
	model.AddGlobalScopeAs("empty", model.ScopeFunc[ScopeEmpty](func(*model.Builder[ScopeEmpty]) *model.Builder[ScopeEmpty] { return nil }))
}

func TestGlobalScopeMistakesPanic(t *testing.T) {
	ctx := db.Unavailable(nil).Context(t.Context())
	for name, test := range map[string]struct {
		run  func()
		want string
	}{
		"a ScopedBy method of another signature": {
			func() { _, _, _ = model.Query[ScopeMisnamed]().ToSQL(ctx) },
			"model: ScopeMisnamed's ScopedBy method is func() string, but global scopes are returned by func (ScopeMisnamed) ScopedBy() []model.Scope[ScopeMisnamed], so it would never run",
		},
		"a scope of another model": {
			func() { _, _, _ = model.Query[ScopeBorrowed]().ToSQL(ctx) },
			"model: ScopeBorrowed's ScopedBy returns a scope that isn't a model.Scope[ScopeBorrowed]: {}",
		},
		"a Booted method of another signature": {
			func() { _, _, _ = model.Query[ScopeMisbooted]().ToSQL(ctx) },
			"model: ScopeMisbooted's Booted method is func(*model_test.ScopeMisbooted) error, but a model is booted by func (ScopeMisbooted) Booted(), so it would never run",
		},
		"a nil scope": {
			func() { _, _, _ = model.Query[ScopeNil]().ToSQL(ctx) },
			"model: AddGlobalScope[ScopeNil] was given a nil scope",
		},
		"a scope that returns no query": {
			func() { _, _, _ = model.Query[ScopeEmpty]().ToSQL(ctx) },
			"model: ScopeEmpty's global scope model.ScopeFunc[go.laravel.com/model_test.ScopeEmpty] returned a nil query from Apply: return the query it was given, with its clauses",
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got := fmt.Sprint(recover()); got != test.want {
					t.Errorf("the panic is\n\t%s\nwant\n\t%s", got, test.want)
				}
			}()
			test.run()
		})
	}
}
