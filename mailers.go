package laravel

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"

	"go.laravel.com/config"
	"go.laravel.com/mail"
	"go.laravel.com/mail/resend"
	"go.laravel.com/mail/ses"
	"go.laravel.com/queue"
	"go.laravel.com/storage"
)

// newMailer returns the application's mailer, with Laravel's mailers and
// those of its packages, and its own in Options.Mailers.
func newMailer(cfg *config.Config, logger *slog.Logger, disks *storage.Disk, app *App, packages map[string]mail.Transport, views mail.Views, options Options) (*mail.Mailer, error) {
	transports := map[string]mail.Transport{
		"log":    mail.LogTransport{Logger: logger},
		"resend": &resend.Transport{Key: cfg.Mail.Resend.Key},
		"ses":    ses.New(cfg.Mail.SES),
	}
	maps.Copy(transports, packages)
	maps.Copy(transports, options.Mailers)

	return mail.New(mail.Options{
		Config:      cfg,
		Transports:  transports,
		Views:       views,
		ViewContext: app.Context,
		// Disk panics for a name that isn't a disk, which an attachment's
		// disk name may be.
		Disks: func(name string) (fs.FS, error) {
			if _, ok := cfg.Filesystems.Disks[name]; !ok || disks == nil {
				return nil, fmt.Errorf("there's no disk named %s in config.Filesystems.Disks", name)
			}
			return disks.Disk(name), nil
		},
		Queue:  app.queueEmail,
		Logger: logger,
	})
}

// queueEmail dispatches a job that sends the email, encrypted with the
// application key.
func (a *App) queueEmail(ctx context.Context, email mail.QueuedEmail, encoded []byte) error {
	sealed, err := a.seal(encoded)
	if err != nil {
		return err
	}

	job := deliverMail{
		Mailer:   email.Mailer,
		Mailable: email.MailableName,
		Email:    sealed,
		Options:  &queue.Options{Tries: email.Tries, Backoff: email.Backoff},
	}

	return a.dispatchDelivery(ctx, email.Connection, email.Queue, email.Delay, job)
}

// deliverMail is the job that sends a queued email through a mailer.
// Mailable names the mailable's type in the clear, so a failed job shows
// which email it was, while the email itself stays encrypted. Options are the
// email's tries and backoff, or nil in a job queued before emails had their
// own.
type deliverMail struct {
	Mailer   string         `json:"mailer"`
	Mailable string         `json:"mailable,omitzero"`
	Email    string         `json:"email"`
	Options  *queue.Options `json:"options,omitzero"`
}

func (deliverMail) JobName() string { return "laravel.mail.deliver" }

func (j deliverMail) JobOptions() queue.Options {
	if j.Options == nil {
		return deliveryOptions
	}

	return *j.Options
}

func (j deliverMail) Handle(ctx context.Context) error {
	data, err := openDelivery(ctx, j.Email)
	if err != nil {
		return err
	}
	var email mail.Email
	if err := json.Unmarshal(data, &email); err != nil {
		return queue.Fail(err)
	}

	return settle(mail.Use(j.Mailer).SendEmail(ctx, &email))
}
