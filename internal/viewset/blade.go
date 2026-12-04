package viewset

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"go.laravel.com/internal/bladec"
)

// bladeError names the file of a Blade view's mistake.
func bladeError(path string, err error) error {
	var e *bladec.Error
	if errors.As(err, &e) {
		return fmt.Errorf("view: %s:%d: %s", path, e.Line, e.Message)
	}

	return fmt.Errorf("view: %s: %w", path, err)
}

// A lineError is a template error whose location names a Blade file and
// its line, in place of the compiled source's.
type lineError struct {
	message string
	err     error
}

func (e *lineError) Error() string { return e.message }

func (e *lineError) Unwrap() error { return e.err }

// locations match the start of the template package's errors: the name the
// tree was parsed with, the line, and for an execution error the column.
var locations = regexp.MustCompile(`^template: (.*?):(\d+):(?:(\d+):)? `)

// mapLines rewrites err's location in the Blade view named name.
func mapLines(err error, name, path string, lines []int) error {
	match := locations.FindStringSubmatchIndex(err.Error())
	if match == nil {
		return err
	}
	message := err.Error()
	if message[match[2]:match[3]] != name {
		return err
	}
	line, _ := strconv.Atoi(message[match[4]:match[5]])
	if line >= 1 && line <= len(lines) {
		line = lines[line-1]
	}

	return &lineError{message: fmt.Sprintf("template: %s:%d: %s", path, line, message[match[1]:]), err: err}
}

// explain rewrites a render error's location when it's in a Blade view.
func (c *compiled) explain(err error) error {
	if err == nil {
		return nil
	}
	match := locations.FindStringSubmatch(err.Error())
	if match == nil {
		return err
	}
	f, ok := c.blade[match[1]]
	if !ok {
		return err
	}

	return mapLines(err, f.name, f.path, f.lines)
}
