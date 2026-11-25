package console_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"go.laravel.com/console"
)

func TestMarkupWithoutColorsShowsTheText(t *testing.T) {
	var stdout bytes.Buffer
	c := console.New(nil, &stdout, &bytes.Buffer{})

	c.Markup("<fg=black;bg=cyan> Notice </> <fg=emerald-400;options=bold>Ready</>")
	c.Markup(`<fg=nope>kept</> <fg=red;fg=blue>twice</> </> \<b> a\\b <unclosed`)
	c.Markup("<fg=sky-400>Hello, " + console.Escape("<fg=red>Taylor</>\x1b[31m\a") + ".</>")

	want := " Notice  Ready\n" +
		"<fg=nope>kept</> <fg=red;fg=blue>twice</> </> <b> a\\b <unclosed\n" +
		"Hello, <fg=red>Taylor</>.\n"
	if stdout.String() != want {
		t.Errorf("Markup printed %q, want %q", stdout.String(), want)
	}
}

func TestVerbosityLevelsShowTheirDetail(t *testing.T) {
	for _, test := range []struct {
		level console.Verbosity
		want  string
	}{
		{console.Normal, ""},
		{console.Verbose, "v\n"},
		{console.VeryVerbose, "v\nvv 2\n"},
		{console.Debug, "v\nvv 2\ndebug 3\n"},
	} {
		var stdout bytes.Buffer
		c := console.New(nil, &stdout, &bytes.Buffer{})
		c.Verbosity = test.level

		c.Verbose("v")
		c.VeryVerbosef("vv %d", 2)
		c.Debugf("debug %d", 3)

		if stdout.String() != test.want {
			t.Errorf("at level %d the details were %q, want %q", test.level, stdout.String(), test.want)
		}
	}
}

func TestNoteAndNewLine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := console.New(nil, &stdout, &stderr)

	c.Line("Import complete.")
	c.NewLine()
	c.Line("Next steps...")
	c.Note("Next steps", "Review your configuration.")

	if want := "Import complete.\n\nNext steps...\nNext steps\nReview your configuration.\n"; stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("printed %q and %q, want %q", stdout.String(), stderr.String(), want)
	}
}

func TestMultiChoiceTakesNamesOrNumbers(t *testing.T) {
	c, _, stderr := answering("admin, 9\n3, admin\n\n")
	roles := []string{"admin", "editor", "viewer"}

	picked, err := c.MultiChoice(t.Context(), "Which roles?", roles)
	if err != nil || strings.Join(picked, ",") != "admin,viewer" {
		t.Errorf("MultiChoice returned %q, %v, want admin and viewer in the choices' order", picked, err)
	}
	picked, err = c.MultiChoice(t.Context(), "Which roles?", roles, console.Defaults("viewer", "editor"))
	if err != nil || strings.Join(picked, ",") != "editor,viewer" {
		t.Errorf("MultiChoice returned %q, %v, want its defaults", picked, err)
	}
	if !strings.Contains(stderr.String(), "Which roles?   Choose from the options") ||
		!strings.Contains(stderr.String(), "Which roles? [editor, viewer]") {
		t.Errorf("MultiChoice printed %q", stderr.String())
	}
}

func TestMultiChoiceChecksWhatsPicked(t *testing.T) {
	c, _, _ := answering("\neditor\n")
	picked, err := c.MultiChoice(t.Context(), "Which roles?", []string{"admin", "editor"}, console.Required(), console.Validate(func(role string) error {
		if role == "admin" {
			return errors.New("Only the owner may grant admin.")
		}
		return nil
	}))
	if err != nil || strings.Join(picked, ",") != "editor" {
		t.Errorf("MultiChoice returned %q, %v", picked, err)
	}

	nobody := console.New(nil, &bytes.Buffer{}, &bytes.Buffer{})
	if picked, err := nobody.MultiChoice(t.Context(), "Which roles?", []string{"admin"}, console.Defaults()); err != nil || len(picked) != 0 {
		t.Errorf("MultiChoice with no one to answer returned %q, %v, want its empty defaults", picked, err)
	}
	if _, err := nobody.MultiChoice(t.Context(), "Which roles?", []string{"admin"}); err == nil {
		t.Error("MultiChoice without defaults and no one to answer succeeded")
	}
	if _, err := nobody.MultiChoice(t.Context(), "Which roles?", []string{"admin"}, console.Defaults("owner")); err == nil {
		t.Error("MultiChoice accepted a default that isn't a choice")
	}
}

func TestAHintShowsWithTheQuestion(t *testing.T) {
	c, _, stderr := answering("taylor\n")
	if _, err := c.Ask(t.Context(), "Username?", console.Hint("Letters only."), console.Placeholder("taylor")); err != nil {
		t.Fatal(err)
	}
	if want := "  Letters only.\nUsername? \n"; stderr.String() != want {
		t.Errorf("Ask printed %q, want %q", stderr.String(), want)
	}
}

func TestProgressEachRunsEachItemAndStopsAtAnError(t *testing.T) {
	c, stdout, stderr := answering("")
	var seen []string
	err := console.ProgressEach(c, "Importing users...", []string{"Taylor", "Abigail"}, func(name string, bar *console.Progress) error {
		bar.Message("Importing " + name + "...")
		seen = append(seen, name)
		return nil
	})
	if err != nil || strings.Join(seen, ",") != "Taylor,Abigail" {
		t.Errorf("ProgressEach saw %q and returned %v", seen, err)
	}

	broken := errors.New("the row is broken")
	err = console.ProgressEach(c, "Importing users...", []int{1, 2, 3}, func(n int, bar *console.Progress) error {
		bar.Message("Importing row " + string(rune('0'+n)) + "...")
		if n == 2 {
			return broken
		}
		return nil
	})
	if !errors.Is(err, broken) {
		t.Errorf("ProgressEach returned %v, want the work's error", err)
	}
	err = console.ProgressEach(c, "Waiting...", []int{1}, func(int, *console.Progress) error { return context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("ProgressEach returned %v, want the context's error", err)
	}

	// A finished run's message is output; a failed or cancelled one's is
	// a problem, on standard error.
	if stdout.String() != "Importing users...\n" || stderr.String() != "Importing row 2...\nWaiting...\n" {
		t.Errorf("ProgressEach printed %q and %q", stdout.String(), stderr.String())
	}
}

func TestAProgressGroupOffATerminalShowsEachEnd(t *testing.T) {
	c, stdout, stderr := answering("")
	group := c.ProgressGroup("Preparing...")
	assets := group.Spinner("Building assets...")
	records := group.Progress(2, "Importing records...")
	records.Advance(2)
	records.Finish("Records imported.")
	assets.Cancel("Assets skipped.")
	group.Finish("Ready.")
	group.Spinner("Too late.").Finish("Not shown.")

	if stdout.String() != "Records imported.\n" || stderr.String() != "Assets skipped.\nReady.\n" {
		t.Errorf("the group printed %q and %q", stdout.String(), stderr.String())
	}
}
