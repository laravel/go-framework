package console

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"

	"go.laravel.com/internal/terminal"
)

// An Option changes a prompt: its default, or the answers it accepts.
type Option func(*prompt)

// Default is the answer a prompt takes when someone presses Enter, or when
// nobody can answer, as with -n. It's of the type of the prompt's answers: a
// string for [Console.Ask] and [Console.Choice], and the type of the items'
// values for [Select].
func Default(answer any) Option {
	return func(p *prompt) { p.answer, p.hasAnswer = answer, true }
}

// Defaults are the choices that [Console.MultiChoice] and [MultiSelect]
// pick when someone presses Enter, or when nobody can answer, as with -n.
// Defaults() with no choices picks none.
func Defaults(choices ...any) Option {
	return func(p *prompt) {
		p.values = append(p.values, choices...)
		p.hasValues = true
	}
}

// Required rejects an empty answer, and a [Console.MultiChoice] without a
// choice picked.
func Required() Option {
	return func(p *prompt) { p.required = true }
}

// Placeholder shows text in the empty answer on a terminal, such as an
// example of what to type. Unlike [Default], it isn't an answer.
func Placeholder(text string) Option {
	return func(p *prompt) { p.placeholder = text }
}

// Hint shows text with the question, such as what the answer is for: under
// it on a terminal, and before it elsewhere.
func Hint(text string) Option {
	return func(p *prompt) { p.hint = text }
}

// Searchable lets the person filter a menu's choices by typing on a
// terminal, for [Console.Choice] and [Console.MultiChoice] with many
// choices. Elsewhere, the answer is a choice or its number, as always.
func Searchable() Option {
	return func(p *prompt) { p.searchable = true }
}

// Validate checks each answer, or each choice picked from a menu. An
// error's message is shown, and the question is asked again. The check takes
// the type of the prompt's answers, as [Default] does.
func Validate[T any](check func(answer T) error) Option {
	return func(p *prompt) { p.validators = append(p.validators, check) }
}

// Suggest offers suggestions as the person types: the ones that start
// with what they've typed, ignoring case. Tab takes the highlighted
// suggestion, and the arrow keys move between them. Suggestions don't
// restrict the answer, so add [Validate] when it must be one of them.
func Suggest(suggestions ...string) Option {
	return SuggestFunc(func(input string) []string {
		var matches []string
		for _, suggestion := range suggestions {
			if strings.HasPrefix(strings.ToLower(suggestion), strings.ToLower(input)) {
				matches = append(matches, suggestion)
			}
		}

		return matches
	})
}

// SuggestFunc offers the suggestions that suggest returns for what the
// person has typed so far, as [Suggest] does. It runs on every key, so keep
// it fast.
func SuggestFunc(suggest func(input string) []string) Option {
	return func(p *prompt) { p.suggest = suggest }
}

// Multiline accepts an answer of several lines. On a terminal, Enter starts
// a new line, then Escape shows the answer and Enter submits it. Elsewhere,
// the answer ends at an empty line.
func Multiline() Option {
	return func(p *prompt) { p.multiline = true }
}

// prompt is one question and the answers it accepts.
type prompt struct {
	question string
	// suffix follows the question, such as [y/N].
	suffix string
	// answer is what Default gives, values what Defaults gives, which may
	// be none, and validators the functions that Validate gives. Each is of
	// the type of the prompt's answers.
	answer     any
	hasAnswer  bool
	values     []any
	hasValues  bool
	validators []any
	// fallback and checks are the default and the checks of a prompt
	// whose answer is its text.
	fallback *string
	checks   []func(answer string) error
	required bool
	// hint shows under the question, and placeholder in the empty answer.
	hint, placeholder string
	searchable        bool
	// parse turns an answer into its value, such as yes for y. Nil keeps
	// the answer as it is.
	parse func(answer string) (string, error)
	// secret hides what's typed.
	secret bool
	// suggest returns the suggestions for what's typed so far, or is nil.
	suggest func(input string) []string
	// multiline accepts an answer of several lines.
	multiline bool
}

// notAccepted is the message shown for an answer that a prompt doesn't
// accept, before it asks again.
type notAccepted string

func (n notAccepted) Error() string { return string(n) }

// An answerer answers prompts in place of a person, as laraveltest's
// scripted answers do.
type answerer interface {
	Answer(question string) (string, error)
}

// Ask asks a question and returns the answer, without the spaces around
// it:
//
//	name, err := c.Ask(ctx, "What is the user's name?", console.Required())
//
// When nobody can answer, Ask returns the [Default], or an error when the
// prompt has none. When ctx ends first, such as on Ctrl+C, Ask returns
// ctx's error.
func (c *Console) Ask(ctx context.Context, question string, options ...Option) (string, error) {
	p, err := newTextPrompt(question, options)
	if err != nil {
		return "", err
	}
	if p.fallback != nil && *p.fallback != "" {
		p.suffix = "[" + *p.fallback + "]"
	}

	return c.ask(ctx, p)
}

// Secret asks for an answer that isn't shown as it's typed, such as a
// password.
func (c *Console) Secret(ctx context.Context, question string, options ...Option) (string, error) {
	p, err := newTextPrompt(question, options)
	if err != nil {
		return "", err
	}
	p.secret = true

	return c.ask(ctx, p)
}

// Confirm asks a yes or no question and returns the answer. An empty
// answer, or nobody to answer, is fallback.
func (c *Console) Confirm(ctx context.Context, question string, fallback bool) (bool, error) {
	p := newPrompt(question, nil)
	p.suffix, p.fallback = "[y/N]", new("no")
	if fallback {
		p.suffix, p.fallback = "[Y/n]", new("yes")
	}
	p.parse = func(answer string) (string, error) {
		switch strings.ToLower(answer) {
		case "y", "yes":
			return "yes", nil
		case "n", "no":
			return "no", nil
		}

		return "", notAccepted("Answer yes or no.")
	}

	answer, err := c.ask(ctx, p)

	return answer == "yes", err
}

// Choice asks for one of the choices and returns it. On a terminal, the
// choices are a menu to pick from with the arrow keys. Elsewhere, the
// answer is a choice or its number in the list. To show a label that
// differs from the value returned, or a hint beside each choice, use
// [Select].
func (c *Console) Choice(ctx context.Context, question string, choices []string, options ...Option) (string, error) {
	return Select(ctx, c, question, stringItems(choices), options...)
}

// MultiChoice asks for any number of the choices and returns those picked,
// in the order of choices. On a terminal, the choices are a menu where the
// space bar picks each one and Enter submits. Elsewhere, the answer is the
// choices or their numbers, separated by commas:
//
//	roles, err := c.MultiChoice(ctx, "Which roles?", []string{"admin", "editor", "viewer"}, console.Defaults("editor"))
//
// [Defaults] picks choices to start from, and [Required] rejects an answer
// that picks none. [Validate] checks each choice picked. For labels and
// hints, use [MultiSelect].
func (c *Console) MultiChoice(ctx context.Context, question string, choices []string, options ...Option) ([]string, error) {
	return MultiSelect(ctx, c, question, stringItems(choices), options...)
}

// An Item is one choice of a [Select] or [MultiSelect] menu: the value the
// prompt returns, the label it shows, and a hint shown dimmed beside the
// label. An empty Label shows the value.
type Item[T comparable] struct {
	Value T
	Label string
	Hint  string
}

func (i Item[T]) label() string {
	if i.Label == "" {
		return fmt.Sprint(i.Value)
	}

	return i.Label
}

func stringItems(choices []string) []Item[string] {
	items := make([]Item[string], len(choices))
	for i, choice := range choices {
		items[i] = Item[string]{Value: choice}
	}

	return items
}

// Select asks for one of the items and returns its value, as
// [Console.Choice] does, showing each item's label and hint:
//
//	env, err := console.Select(ctx, c, "Which environment?", []console.Item[Environment]{
//		{Value: Production, Label: "Production", Hint: "Live customer traffic"},
//		{Value: Staging, Label: "Staging", Hint: "Testing environment"},
//	}, console.Default(Staging))
//
// [Default] and [Validate] take an item's value. Off a terminal, and in a
// test's scripted answers, the answer is an item's label or its number.
func Select[T comparable](ctx context.Context, c *Console, question string, items []Item[T], options ...Option) (T, error) {
	var zero T
	p, menu, err := newMenu(question, items, options)
	if err != nil {
		return zero, err
	}
	at := -1
	if answer, ok, err := defaultOf[T](p); err != nil {
		return zero, err
	} else if ok {
		if at = menu.index(answer); at < 0 {
			return zero, fmt.Errorf("console: the default %v of the prompt %q isn't one of its choices", answer, question)
		}
	}

	if file, ok := c.Input.(*os.File); ok && c.marks.stderr {
		indexes, err := c.menu(ctx, file, p, menu.lines, false, max(at, 0), nil, menu.accept)
		if err != nil {
			return zero, err
		}

		return items[indexes[0]].Value, nil
	}
	if c.Input == nil {
		if at < 0 {
			return zero, fmt.Errorf("the prompt `%s` needs an answer, but nobody can give one: pass the value as an option, or give the prompt a default", question)
		}

		return items[at].Value, nil
	}

	picked := at
	p.parse = func(answer string) (string, error) {
		i := at
		if answer != "" || at < 0 {
			if i = menu.find(answer); i < 0 {
				return "", notAccepted("Choose one of the options, by its name or its number.")
			}
		}
		if err := menu.accept([]int{i}); err != nil {
			return "", err
		}
		picked = i

		return menu.lines[i].label, nil
	}
	if at >= 0 {
		p.suffix = "[" + menu.lines[at].label + "]"
	}
	c.listChoices(menu.lines)

	if _, err := c.ask(ctx, p); err != nil {
		return zero, err
	}

	return items[picked].Value, nil
}

// MultiSelect asks for any number of the items and returns the values of
// those picked, in the order of items, as [Console.MultiChoice] does,
// showing each item's label and hint. [Defaults] and [Validate] take items'
// values. Off a terminal, and in a test's scripted answers, the answer is
// the items' labels or numbers, separated by commas.
func MultiSelect[T comparable](ctx context.Context, c *Console, question string, items []Item[T], options ...Option) ([]T, error) {
	p, menu, err := newMenu(question, items, options)
	if err != nil {
		return nil, err
	}
	defaults := slices.Clone(p.values)
	if p.hasAnswer {
		defaults = append(defaults, p.answer)
	}
	picked := make([]bool, len(items))
	for _, value := range defaults {
		choice, ok := value.(T)
		if !ok {
			return nil, fmt.Errorf("console: the default %v of the prompt %q is a %T, but its answers are %v", value, question, value, reflect.TypeFor[T]())
		}
		i := menu.index(choice)
		if i < 0 {
			return nil, fmt.Errorf("console: the default %v of the prompt %q isn't one of its choices", choice, question)
		}
		picked[i] = true
	}
	var starting []int
	for i := range picked {
		if picked[i] {
			starting = append(starting, i)
		}
	}
	values := func(indexes []int) []T {
		result := make([]T, len(indexes))
		for i, index := range indexes {
			result[i] = items[index].Value
		}

		return result
	}

	if file, ok := c.Input.(*os.File); ok && c.marks.stderr {
		indexes, err := c.menu(ctx, file, p, menu.lines, true, 0, picked, menu.accept)
		if err != nil {
			return nil, err
		}

		return values(indexes), nil
	}
	if c.Input == nil {
		if !p.hasValues && !p.hasAnswer {
			return nil, fmt.Errorf("the prompt `%s` needs an answer, but nobody can give one: pass the value as an option, or give the prompt defaults", question)
		}

		return values(starting), nil
	}

	chosen := starting
	p.parse = func(answer string) (string, error) {
		named := slices.Clone(starting)
		if answer != "" {
			named = nil
			for part := range strings.SplitSeq(answer, ",") {
				if part = strings.TrimSpace(part); part == "" {
					continue
				}
				i := menu.find(part)
				if i < 0 {
					return "", notAccepted("Choose from the options, by their names or numbers, separated by commas.")
				}
				if !slices.Contains(named, i) {
					named = append(named, i)
				}
			}
			slices.Sort(named)
		}
		if err := menu.accept(named); err != nil {
			return "", err
		}
		chosen = named

		return answer, nil
	}
	if len(starting) > 0 {
		labels := make([]string, len(starting))
		for i, index := range starting {
			labels[i] = menu.lines[index].label
		}
		p.suffix = "[" + strings.Join(labels, ", ") + "]"
	}
	c.listChoices(menu.lines)

	if _, err := c.ask(ctx, p); err != nil {
		return nil, err
	}

	return values(chosen), nil
}

// A choices is a menu's items and the checks that each pick must pass.
type choices[T comparable] struct {
	items    []Item[T]
	lines    []item
	required bool
	checks   []func(T) error
}

// newMenu returns a menu's prompt and its choices. The prompt's own default
// and checks stay unset, since the menu checks the values picked.
func newMenu[T comparable](question string, items []Item[T], options []Option) (*prompt, *choices[T], error) {
	p := newPrompt(question, options)
	checks, err := checksOf[T](p)
	if err != nil {
		return nil, nil, err
	}
	menu := &choices[T]{items: items, required: p.required, checks: checks}
	for _, choice := range items {
		menu.lines = append(menu.lines, item{label: choice.label(), hint: choice.Hint})
	}
	p.required = false

	return p, menu, nil
}

// index returns the index of the item whose value is value, or -1.
func (m *choices[T]) index(value T) int {
	return slices.IndexFunc(m.items, func(choice Item[T]) bool { return choice.Value == value })
}

// find returns the index of the item an answer names, by its label or its
// number in the list, or -1.
func (m *choices[T]) find(answer string) int {
	if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(m.items) {
		return n - 1
	}

	return slices.IndexFunc(m.lines, func(line item) bool { return line.label == answer })
}

// accept returns the message to show when the items picked aren't
// accepted.
func (m *choices[T]) accept(indexes []int) error {
	if m.required && len(indexes) == 0 {
		return notAccepted("Choose at least one option.")
	}
	for _, index := range indexes {
		for _, check := range m.checks {
			if err := check(m.items[index].Value); err != nil {
				return err
			}
		}
	}

	return nil
}

// listChoices numbers the items on standard error, for a person to answer
// by number off a terminal.
func (c *Console) listChoices(lines []item) {
	if _, scripted := c.Input.(answerer); c.Input == nil || scripted {
		return
	}
	for i, line := range lines {
		hint := ""
		if line.hint != "" {
			hint = "  " + terminal.Muted.Paint(line.hint, c.colors.stderr)
		}
		fmt.Fprintf(c.stderr, "  %s %s%s\n", terminal.Muted.Paint(strconv.Itoa(i+1)+")", c.colors.stderr), line.label, hint)
	}
}

func newPrompt(question string, options []Option) *prompt {
	p := &prompt{question: question}
	for _, option := range options {
		option(p)
	}

	return p
}

// newTextPrompt returns a prompt whose answer is its text, with its
// default and checks as strings.
func newTextPrompt(question string, options []Option) (*prompt, error) {
	p := newPrompt(question, options)
	answer, ok, err := defaultOf[string](p)
	if ok {
		p.fallback = &answer
	}
	if err == nil {
		p.checks, err = checksOf[string](p)
	}

	return p, err
}

// defaultOf returns the prompt's Default as a T, and whether it has one.
func defaultOf[T any](p *prompt) (T, bool, error) {
	answer, ok := p.answer.(T)
	if p.hasAnswer && !ok {
		return answer, false, fmt.Errorf("console: the default %v of the prompt %q is a %T, but its answers are %v", p.answer, p.question, p.answer, reflect.TypeFor[T]())
	}

	return answer, p.hasAnswer, nil
}

// checksOf returns the prompt's Validate checks, which take a T.
func checksOf[T any](p *prompt) ([]func(T) error, error) {
	checks := make([]func(T) error, len(p.validators))
	for i, validator := range p.validators {
		check, ok := validator.(func(T) error)
		if !ok {
			return nil, fmt.Errorf("console: the prompt %q validates its answers as %v, but they're %v", p.question, reflect.TypeOf(validator).In(0), reflect.TypeFor[T]())
		}
		checks[i] = check
	}

	return checks, nil
}

// check returns an answer's value, or the message to show when the prompt
// doesn't accept it.
func (p *prompt) check(answer string) (string, error) {
	if answer == "" && p.fallback != nil {
		return *p.fallback, nil
	}
	if answer == "" && p.required {
		return "", notAccepted("An answer is required.")
	}
	if p.parse != nil {
		value, err := p.parse(answer)
		if err != nil {
			return "", err
		}
		answer = value
	}
	for _, check := range p.checks {
		if err := check(answer); err != nil {
			return "", err
		}
	}

	return answer, nil
}

// ask asks until the answer is one the prompt accepts.
func (c *Console) ask(ctx context.Context, p *prompt) (string, error) {
	switch input := c.Input.(type) {
	case nil:
		if p.fallback == nil {
			return "", fmt.Errorf("the prompt `%s` needs an answer, but nobody can give one: pass the value as an option, or give the prompt a default", p.question)
		}

		return *p.fallback, nil
	case answerer:
		answer, err := input.Answer(p.question)
		if err != nil {
			return "", err
		}
		value, err := p.check(strings.TrimSpace(answer))
		if err != nil {
			return "", fmt.Errorf("the answer %q to `%s` isn't accepted: %w", answer, p.question, err)
		}

		return value, nil
	}

	if file, ok := c.Input.(*os.File); ok && c.marks.stderr && (p.suggest != nil || p.multiline || p.placeholder != "" || p.hint != "") && !p.secret {
		return c.edit(ctx, file, p)
	}

	if p.hint != "" {
		io.WriteString(c.stderr, terminal.Muted.Paint("  "+p.hint, c.colors.stderr)+"\n")
	}
	question := p.question
	if p.suffix != "" {
		question += " " + terminal.Muted.Paint(p.suffix, c.colors.stderr)
	}
	if c.marks.stderr {
		question = terminal.Accent.Paint("›", c.colors.stderr) + " " + question
	}

	for {
		io.WriteString(c.stderr, question+" ")
		line, err := c.readLine(ctx, p.secret)
		for p.multiline && err == nil && strings.TrimSpace(line) != "" {
			var next string
			if next, err = c.readLine(ctx, false); strings.TrimSpace(next) != "" {
				line += next
			} else {
				break
			}
		}
		switch {
		case ctx.Err() != nil:
			io.WriteString(c.stderr, "\n")
			return "", ctx.Err()
		case err != nil && !errors.Is(err, io.EOF):
			return "", err
		}
		if p.secret || errors.Is(err, io.EOF) {
			// The terminal didn't echo the Enter key.
			io.WriteString(c.stderr, "\n")
		}

		value, invalid := p.check(strings.TrimSpace(line))
		if invalid == nil {
			io.WriteString(c.stderr, "\n")
			return value, nil
		}
		if err != nil {
			return "", fmt.Errorf("the prompt `%s` needs an answer: %w", p.question, invalid)
		}
		io.WriteString(c.stderr, terminal.Warning.Paint("  "+invalid.Error(), c.colors.stderr)+"\n")
	}
}

// readLine reads a line of Input, or returns early when ctx ends or the
// command's trapped Ctrl+C or SIGTERM arrives. The read then stays blocked,
// so the command should return. Other trapped signals that arrive while it
// waits are dropped. A secret line isn't shown as it's typed on a terminal.
func (c *Console) readLine(ctx context.Context, secret bool) (string, error) {
	type read struct {
		line string
		err  error
	}
	lines := make(chan read, 1)

	file, isFile := c.Input.(*os.File)
	if secret && isFile && term.IsTerminal(int(file.Fd())) {
		fd := int(file.Fd())
		state, err := term.GetState(fd)
		if err != nil {
			return "", err
		}
		// ReadPassword turns echo back on when it returns, which it
		// doesn't when ctx ends first.
		defer func() {
			if ctx.Err() != nil {
				term.Restore(fd, state)
			}
		}()
		go func() {
			line, err := term.ReadPassword(fd)
			lines <- read{string(line), err}
		}()
	} else {
		if c.lines == nil {
			c.lines = bufio.NewReader(c.Input)
		}
		go func() {
			line, err := c.lines.ReadString('\n')
			lines <- read{line, err}
		}()
	}

	for {
		select {
		case r := <-lines:
			return r.line, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		case sig := <-c.Signals:
			// A command that traps Ctrl+C still stops at a prompt, as it
			// does in a menu, since its context never ends.
			if sig == os.Interrupt || sig == syscall.SIGTERM {
				io.WriteString(c.stderr, "\n")
				return "", interrupted
			}
		}
	}
}
