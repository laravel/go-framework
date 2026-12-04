package laravel

import (
	"context"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/str"
)

// notificationsDir is where make:notification writes notifications, relative
// to the application's base path.
const notificationsDir = "notifications"

type makeNotificationCommand struct{ app *App }

func (*makeNotificationCommand) Name() string        { return "make:notification" }
func (*makeNotificationCommand) Description() string { return "Create a notification" }

func (*makeNotificationCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The notification's type, such as InvoicePaid or WelcomeMessage",
		Required:    true,
	}}
}

func (m *makeNotificationCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeNotification(c, c.Args[0])
}

// makeNotification writes a notification to the notifications directory and
// adds it to the All list in notifications/notifications.go.
func (a *App) makeNotification(c *console.Console, name string) error {
	typeName, file, err := parseNotificationName(name)
	if err != nil {
		return err
	}

	dir := filepath.Join(a.Config().App.BasePath, notificationsDir)
	display := func(file string) string { return filepath.ToSlash(filepath.Join(notificationsDir, file)) }

	list, err := addToAll(filepath.Join(dir, "notifications.go"), display("notifications.go"), typeName+"{},", notificationsFile)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file+".go"), notificationStub(list.pkg, typeName))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a notification already exists in `%s`", display(file+".go"))
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(list.path, list.contents, 0o644); err != nil {
		return err
	}

	c.Success("Notification created at `" + display(file+".go") + "`.")
	if list.created {
		c.Info("Send notifications with `notification.Send` or `notification.Queue`.")
	}

	return nil
}

// parseNotificationName reads make:notification's NAME as the notification's
// type name and its file name without .go.
func parseNotificationName(name string) (typeName, file string, err error) {
	typeName = strings.TrimSpace(name)
	typeName = str.UpperFirst(typeName)
	if strings.ContainsAny(typeName, "-_ ") {
		typeName = str.Studly(typeName)
	}
	if !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(typeName) || token.IsKeyword(typeName) {
		return "", "", fmt.Errorf("notification name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	file = str.Snake(typeName)
	if strings.HasSuffix(file, "_test") {
		return "", "", fmt.Errorf("notification name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	return typeName, file, nil
}

// notificationsFile is a new notifications.go, with %s for its first entry.
const notificationsFile = `// Package notifications holds the application's notifications.
package notifications

// All are the application's notification types.
var All = []any{
	%s
}
`

// notificationStub returns a new notification's source.
func notificationStub(pkg, typeName string) []byte {
	source := fmt.Sprintf(`package %s

import (
	"go.laravel.com/mail"
	"go.laravel.com/notification"
)

// %[2]s represents a notification that can be sent to users.
type %[2]s struct {
	// Add fields for the notification data
}

// Messages returns the channel messages for the given recipient.
func (n %[2]s) Messages(user any) (notification.Messages, error) {
	return notification.Messages{
		Mail: mail.Message{
			Subject: "Notification Subject",
			// Configure the email message
		},
		// Add other channels like SMS, Slack, etc.
	}, nil
}
`, pkg, typeName)

	formatted, err := format.Source([]byte(source))
	if err != nil {
		panic("laravel: the notification stub doesn't parse: " + err.Error())
	}

	return formatted
}
