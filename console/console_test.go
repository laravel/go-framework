package console_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"go.laravel.com/console"
)

// answering returns a console whose prompts read input, and its two
// streams.
func answering(input string) (c *console.Console, stdout, stderr *bytes.Buffer) {
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	c = console.New(strings.NewReader(input), stdout, stderr)

	return c, stdout, stderr
}

func TestAskAsksAgainUntilTheAnswerIsAccepted(t *testing.T) {
	c, _, stderr := answering("\nnot-an-email\n  taylor@laravel.com  \n")
	email, err := c.Ask(t.Context(), "Email?", console.Required(), console.Validate(func(answer string) error {
		if !strings.Contains(answer, "@") {
			return errors.New("Enter an email address.")
		}

		return nil
	}))

	if err != nil || email != "taylor@laravel.com" {
		t.Errorf("Ask returned %q, %v", email, err)
	}
	// Piped input isn't echoed, so the warning follows the question.
	want := "Email?   An answer is required.\nEmail?   Enter an email address.\nEmail? \n"
	if !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("Ask printed %q, want it to start with %q", stderr.String(), want)
	}
}

func TestPromptsTakeTheirDefault(t *testing.T) {
	c, _, _ := answering("\n\n\n")
	queue, err := c.Ask(t.Context(), "Which queue?", console.Default("high"))
	if err != nil || queue != "high" {
		t.Errorf("Ask returned %q, %v, want the default", queue, err)
	}
	confirmed, err := c.Confirm(t.Context(), "Continue?", true)
	if err != nil || !confirmed {
		t.Errorf("Confirm returned %t, %v, want the default", confirmed, err)
	}
	env, err := c.Choice(t.Context(), "Which environment?", []string{"production", "staging"}, console.Default("staging"))
	if err != nil || env != "staging" {
		t.Errorf("Choice returned %q, %v, want the default", env, err)
	}
}

func TestAskChecksADefaultAcceptedWithEnter(t *testing.T) {
	email := console.Validate(func(answer string) error {
		if !strings.Contains(answer, "@") {
			return errors.New("Enter an email address.")
		}

		return nil
	})

	c, _, stderr := answering("\ntaylor@laravel.com\n")
	answer, err := c.Ask(t.Context(), "Email?", console.Default("taylor"), email)
	if err != nil || answer != "taylor@laravel.com" {
		t.Errorf("Ask returned %q, %v, want it to ask again after rejecting its default", answer, err)
	}
	if want := "Email? [taylor]   Enter an email address.\nEmail? [taylor] \n"; !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("Ask printed %q, want it to start with %q", stderr.String(), want)
	}

	c, _, _ = answering("\ntaylor@laravel.com\n")
	if answer, err := c.Secret(t.Context(), "Email?", console.Default("taylor"), email); err != nil || answer != "taylor@laravel.com" {
		t.Errorf("Secret returned %q, %v, want it to ask again after rejecting its default", answer, err)
	}

	c, _, _ = answering("\n")
	if answer, err := c.Ask(t.Context(), "Email?", console.Default("taylor@laravel.com"), email); err != nil || answer != "taylor@laravel.com" {
		t.Errorf("Ask returned %q, %v, want a default that passes its checks", answer, err)
	}

	c, _, _ = answering("\n")
	if answer, err := c.Ask(t.Context(), "Email?", console.Default("taylor"), email); err == nil || !strings.Contains(err.Error(), "Enter an email address.") {
		t.Errorf("Ask returned %q, %v, want an error once nobody is left to correct its default", answer, err)
	}

	c, _, _ = answering("\nlaravel\n")
	if answer, err := c.Ask(t.Context(), "Name?", console.Default(""), console.Required()); err != nil || answer != "laravel" {
		t.Errorf("Ask returned %q, %v, want it to ask again for an empty default it requires", answer, err)
	}

	c, _, _ = answering("\nlaravel\n")
	if answer, err := c.Ask(t.Context(), "Name?", console.Default("   "), console.Required()); err != nil || answer != "laravel" {
		t.Errorf("Ask returned %q, %v, want it to ask again for a blank default it requires", answer, err)
	}
}

func TestNonInteractivePromptsCheckTheirDefaults(t *testing.T) {
	c := console.New(nil, &bytes.Buffer{}, &bytes.Buffer{})
	email := console.Validate(func(answer string) error {
		if !strings.Contains(answer, "@") {
			return errors.New("Enter an email address.")
		}

		return nil
	})
	noProduction := console.Validate(func(env environment) error {
		if env == production {
			return errors.New("Use staging for this.")
		}

		return nil
	})

	if answer, err := c.Ask(t.Context(), "Email?", console.Default("taylor@laravel.com"), console.Required(), email); err != nil || answer != "taylor@laravel.com" {
		t.Errorf("Ask returned %q, %v, want a valid default", answer, err)
	}
	if answer, err := c.Ask(t.Context(), "Email?", console.Default("taylor"), email); err == nil || !strings.Contains(err.Error(), "Enter an email address.") {
		t.Errorf("Ask returned %q, %v, want an error for an invalid default", answer, err)
	}
	if answer, err := c.Ask(t.Context(), "Name?", console.Default("   "), console.Required()); err == nil || !strings.Contains(err.Error(), "An answer is required.") {
		t.Errorf("Ask returned %q, %v, want an error for a blank required default", answer, err)
	}
	if answer, err := c.Secret(t.Context(), "Email?", console.Default("taylor"), email); err == nil || !strings.Contains(err.Error(), "Enter an email address.") {
		t.Errorf("Secret returned %q, %v, want an error for an invalid default", answer, err)
	}
	if env, err := c.Select(t.Context(), "Which environment?", environments, console.Default(staging), noProduction); err != nil || env != staging {
		t.Errorf("Select returned %v, %v, want a valid default", env, err)
	}
	if env, err := c.Select(t.Context(), "Which environment?", environments, console.Default(production), noProduction); err == nil || !strings.Contains(err.Error(), "Use staging for this.") {
		t.Errorf("Select returned %v, %v, want an error for an invalid default", env, err)
	}
	if picked, err := c.MultiSelect(t.Context(), "Where?", environments, console.Defaults(production), noProduction); err == nil || !strings.Contains(err.Error(), "Use staging for this.") {
		t.Errorf("MultiSelect returned %v, %v, want an error for an invalid default", picked, err)
	}
	if picked, err := c.MultiSelect(t.Context(), "Where?", environments, console.Defaults(), console.Required()); err == nil || !strings.Contains(err.Error(), "Choose at least one option.") {
		t.Errorf("MultiSelect returned %v, %v, want an error for empty required defaults", picked, err)
	}
}

func TestChoiceTakesANameOrANumber(t *testing.T) {
	c, _, stderr := answering("3\n2\nstaging\n")
	choices := []string{"production", "staging"}

	first, err := c.Choice(t.Context(), "Which environment?", choices)
	if err != nil || first != "staging" {
		t.Errorf("Choice returned %q, %v, want staging after one answer out of range", first, err)
	}
	second, err := c.Choice(t.Context(), "Which environment?", choices)
	if err != nil || second != "staging" {
		t.Errorf("Choice returned %q, %v, want staging by name", second, err)
	}
	if !strings.HasPrefix(stderr.String(), "  1) production\n  2) staging\nWhich environment?   Choose one") {
		t.Errorf("Choice printed %q", stderr.String())
	}
}

type environment int

const (
	production environment = iota + 1
	staging
)

var environments = []console.Item[environment]{
	{Value: production, Label: "Production", Hint: "Live customer traffic"},
	{Value: staging, Label: "Staging", Hint: "Testing environment"},
}

func TestSelectReturnsTheValueOfTheItemPicked(t *testing.T) {
	c, _, stderr := answering("staging\n1\nStaging\n\n")
	noProduction := console.Validate(func(env environment) error {
		if env == production {
			return errors.New("Use staging for this.")
		}

		return nil
	})

	env, err := c.Select(t.Context(), "Which environment?", environments, noProduction)
	if err != nil || env != staging {
		t.Errorf("Select returned %v, %v; want staging by its label, after a rejected value and a rejected pick", env, err)
	}
	env, err = c.Select(t.Context(), "Which environment?", environments, console.Default(production))
	if err != nil || env != production {
		t.Errorf("Select returned %v, %v; want the default", env, err)
	}
	want := "  1) Production  Live customer traffic\n  2) Staging  Testing environment\n" +
		"Which environment?   Choose one of the options, by its name or its number.\n" +
		"Which environment?   Use staging for this.\n"
	if !strings.HasPrefix(stderr.String(), want) || !strings.Contains(stderr.String(), "Which environment? [Production]") {
		t.Errorf("Select printed %q, want it to start with %q and show the default's label", stderr.String(), want)
	}
}

func TestMultiSelectReturnsTheValuesPickedInTheItemsOrder(t *testing.T) {
	c, _, _ := answering("Staging, 1\n\n")
	both, err := c.MultiSelect(t.Context(), "Where?", environments)
	if err != nil || !slices.Equal(both, []environment{production, staging}) {
		t.Errorf("MultiSelect returned %v, %v; want both, in the items' order", both, err)
	}
	picked, err := c.MultiSelect(t.Context(), "Where?", environments, console.Defaults(staging))
	if err != nil || !slices.Equal(picked, []environment{staging}) {
		t.Errorf("MultiSelect returned %v, %v; want the default", picked, err)
	}
}

func TestSearchQueriesAndPicksFromPipedInput(t *testing.T) {
	directory := []console.Item[int]{
		{Value: 1, Label: "Taylor Otwell", Hint: "taylor@laravel.com"},
		{Value: 2, Label: "Jess Archer", Hint: "jess@laravel.com"},
		{Value: 3, Label: "Taylor Swift", Hint: "swift@example.com"},
	}
	lookup := func(_ context.Context, query string) ([]console.Item[int], error) {
		var matches []console.Item[int]
		for _, item := range directory {
			if strings.Contains(strings.ToLower(item.Label), strings.ToLower(query)) {
				matches = append(matches, item)
			}
		}

		return matches, nil
	}

	// Empty results re-prompt; picking an invalid/rejected choice retries; empty pick searches again.
	c, _, stderr := answering("zzz\ntay\n9\n1\n\njess\nJess Archer\n")
	id, err := c.Search(t.Context(), "Which user?", lookup,
		console.Hint("Search by name."),
		console.Validate(func(id int) error {
			if id == 1 {
				return errors.New("That user is protected.")
			}

			return nil
		}),
	)
	if err != nil || id != 2 {
		t.Fatalf("Search returned %d, %v; want 2", id, err)
	}
	out := stderr.String()
	for _, want := range []string{
		"  Search by name.\n",
		"  No results.\n",
		"  1) Taylor Otwell  taylor@laravel.com\n",
		"  Choose one of the options, by its name or its number.\n",
		"  That user is protected.\n",
		"  1) Jess Archer  jess@laravel.com\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Search printed %q, want %q", out, want)
		}
	}
}

func TestSearchRejectsInvalidOptionsAndErrors(t *testing.T) {
	noop := func(context.Context, string) ([]console.Item[int], error) { return nil, nil }
	c := console.New(nil, &bytes.Buffer{}, &bytes.Buffer{})

	if _, err := c.Search[int](t.Context(), "Which user?", nil); err == nil || !strings.Contains(err.Error(), "requires a search function") {
		t.Errorf("Search with nil callback returned %v", err)
	}
	if _, err := c.Search(t.Context(), "Which user?", noop, console.Default(1)); err == nil || !strings.Contains(err.Error(), "doesn't accept a default") {
		t.Errorf("Search with Default returned %v", err)
	}
	if _, err := c.Search(t.Context(), "Which user?", noop, console.Defaults(1)); err == nil || !strings.Contains(err.Error(), "doesn't accept a default") {
		t.Errorf("Search with Defaults returned %v", err)
	}
	if _, err := c.Search(t.Context(), "Which user?", noop, console.Validate(func(string) error { return nil })); err == nil || !strings.Contains(err.Error(), "validates its answers as string, but they're int") {
		t.Errorf("Search with wrong Validate type returned %v", err)
	}
	if _, err := c.Search(t.Context(), "Which user?", noop); err == nil || !strings.Contains(err.Error(), "nobody can give one") || strings.Contains(err.Error(), "give the prompt") {
		t.Errorf("Search without input returned %v", err)
	}

	dbErr := errors.New("database unavailable")
	piped, _, _ := answering("tay\n")
	if _, err := piped.Search(t.Context(), "Which user?", func(context.Context, string) ([]console.Item[int], error) {
		return nil, dbErr
	}); !errors.Is(err, dbErr) {
		t.Errorf("Search returned %v, want %v", err, dbErr)
	}

	eof, _, _ := answering("")
	if _, err := eof.Search(t.Context(), "Which user?", noop); err == nil || !strings.Contains(err.Error(), "no results") {
		t.Errorf("Search on empty EOF returned %v", err)
	}
}

func TestAnOptionOfTheWrongTypeIsAnError(t *testing.T) {
	c := console.New(nil, &bytes.Buffer{}, &bytes.Buffer{})
	if _, err := c.Choice(t.Context(), "Which environment?", []string{"production", "staging"}, console.Default(staging)); err == nil || !strings.Contains(err.Error(), "is a console_test.environment, but its answers are string") {
		t.Errorf("Choice returned %v, want an error naming both types", err)
	}
	validate := console.Validate(func(n int) error { return nil })
	if _, err := c.Ask(t.Context(), "How many?", console.Default("3"), validate); err == nil || !strings.Contains(err.Error(), "validates its answers as int, but they're string") {
		t.Errorf("Ask returned %v, want an error naming both types", err)
	}
}

func TestPromptsWithoutAnyoneToAnswer(t *testing.T) {
	c := console.New(nil, &bytes.Buffer{}, &bytes.Buffer{})

	if confirmed, err := c.Confirm(t.Context(), "Delete everything?", false); err != nil || confirmed {
		t.Errorf("Confirm returned %t, %v, want its default", confirmed, err)
	}
	if _, err := c.Ask(t.Context(), "What is the user's name?"); err == nil || !strings.Contains(err.Error(), "nobody can give one") {
		t.Errorf("Ask without a default returned %v, want an error", err)
	}
}

func TestAPromptStopsWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	c := console.New(blocking{}, &bytes.Buffer{}, &bytes.Buffer{})
	if _, err := c.Ask(ctx, "Name?"); !errors.Is(err, context.Canceled) {
		t.Errorf("Ask returned %v, want the context's error", err)
	}
}

// blocking is input that nobody ever types.
type blocking struct{}

func (blocking) Read([]byte) (int, error) { select {} }

func TestQuietShowsOnlyErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := console.New(nil, &stdout, &stderr)
	c.Verbosity = console.Quiet

	c.Line("result")
	c.Table([]string{"Name"}, [][]string{{"Taylor"}})
	c.Info("info")
	c.Verbose("detail")
	c.Error("failed")

	if stdout.String() != "" || stderr.String() != "failed\n" {
		t.Errorf("a quiet console printed %q and %q", stdout.String(), stderr.String())
	}
}

func TestATableHasABorder(t *testing.T) {
	var stdout bytes.Buffer
	c := console.New(nil, &stdout, &bytes.Buffer{})

	c.Table([]string{"Name", "Email"}, [][]string{{"Taylor", "taylor@laravel.com"}})

	want := "┌────────┬────────────────────┐\n" +
		"│ Name   ┆ Email              │\n" +
		"╞════════╪════════════════════╡\n" +
		"│ Taylor ┆ taylor@laravel.com │\n" +
		"└────────┴────────────────────┘\n"
	if stdout.String() != want {
		t.Errorf("Table printed:\n%s\nwant:\n%s", stdout.String(), want)
	}
}

func TestFormattedMessages(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := console.New(nil, &stdout, &stderr)
	c.Verbosity = console.Verbose

	c.Linef("%d users", 3)
	c.Infof("Importing %s.", "users.csv")
	c.Successf("Imported %d users.", 3)
	c.Stepf("Step %d", 2)
	c.Warnf("Skipped %q.", "bad row")
	c.Errorf("row %d failed", 7)
	c.Verbosef("read %d bytes", 120)

	if want := "3 users\n"; stdout.String() != want {
		t.Errorf("the output was %q, want %q", stdout.String(), want)
	}
	if want := "Importing users.csv.\nImported 3 users.\nStep 2\nSkipped \"bad row\".\nrow 7 failed\nread 120 bytes\n"; stderr.String() != want {
		t.Errorf("the messages were %q, want %q", stderr.String(), want)
	}
}

func TestAMultilineAnswerFromAPipeEndsAtAnEmptyLine(t *testing.T) {
	c, _, _ := answering("A blog\nfor cats\n\nnext answer\n")

	description, err := c.Ask(t.Context(), "Describe your project", console.Multiline())
	if err != nil || description != "A blog\nfor cats" {
		t.Errorf("Ask returned %q, %v", description, err)
	}
	if next, err := c.Ask(t.Context(), "Next?"); err != nil || next != "next answer" {
		t.Errorf("the next Ask returned %q, %v", next, err)
	}
}

func TestProgressOffATerminalShowsOnlyItsLastMessage(t *testing.T) {
	c, stdout, stderr := answering("")
	bar := c.Progress(3, "Deleting drafts...")
	bar.Advance(3)
	bar.Finish("Drafts deleted.")
	bar.Fail("Ended twice.")

	users, err := c.Spin("Loading users...", func() ([]string, error) { return []string{"Taylor"}, nil })
	if err != nil || len(users) != 1 {
		t.Errorf("Spin returned %v, %v", users, err)
	}

	if want := "Drafts deleted.\nLoading users...\n"; stderr.String() != want || stdout.Len() != 0 {
		t.Errorf("progress printed %q to stdout and %q to stderr, want %q", stdout, stderr, want)
	}
}

func TestQuietProgressShowsOnlyAFailure(t *testing.T) {
	c, _, stderr := answering("")
	c.Verbosity = console.Quiet

	c.Progress(1, "Importing...").Finish("Imported.")
	c.Spinner("Syncing...").Fail("Couldn't sync.")

	if want := "Couldn't sync.\n"; stderr.String() != want {
		t.Errorf("quiet progress printed %q, want %q", stderr, want)
	}
}

func TestCtrlCStopsAPromptOfACommandThatTrapsIt(t *testing.T) {
	waiting, _ := io.Pipe()
	c := console.New(waiting, &bytes.Buffer{}, &bytes.Buffer{})
	signals := make(chan os.Signal, 2)
	c.Signals = signals
	signals <- syscall.SIGHUP
	signals <- os.Interrupt

	_, err := c.Ask(t.Context(), "Name?")

	if exit, ok := errors.AsType[*console.ExitError](err); !ok || exit.Code != 130 {
		t.Errorf("Ask returned %v, want it to stop with status 130", err)
	}
}
