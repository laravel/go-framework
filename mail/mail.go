// Package mail sends email. Each kind of email is a [Mailable], a type
// whose Build method returns the [Message] to send, with a view in
// resources/views as its body:
//
//	type OrderShipped struct {
//		Order models.Order
//	}
//
//	func (m OrderShipped) Build() mail.Message {
//		return mail.Message{
//			Subject: "Your order has shipped",
//			View:    "mails.order-shipped",
//			Data:    m.Order,
//		}
//	}
//
// A handler, job, or command sends it to its recipients through the
// application that its ctx carries:
//
//	err := mail.To(customer).Send(r, OrderShipped{Order: order})
//
// The mailer renders the view, generates a plain text version of it, and
// hands the [Email] to a [Transport], such as Resend's, Amazon SES's, an
// SMTP server's, or the log's.
package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"uuid"

	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/fake"
	"github.com/laravel/go-framework/internal/scope"
	"github.com/laravel/go-framework/internal/viewrequest"
)

// A Mailable is a kind of email, such as an order confirmation. Build
// returns the message to send. [Message] is a mailable too, for an email
// that needs no type of its own.
type Mailable interface {
	Build() Message
}

// A Transport delivers rendered email, such as through a provider's API.
// Send returns the provider's error, and the mailer returns it to the code
// that sent the email.
type Transport interface {
	Send(ctx context.Context, email *Email) error
}

// Options are what [New] builds a mailer from.
type Options struct {
	// Config is the application's configuration. Its Mail section names
	// the default mailer, the sender, and the failover mailer's mailers,
	// and the mail layout shows its application's name.
	Config *config.Config
	// Transports are the mailers by name, such as "resend" and "log".
	Transports map[string]Transport
	// Views renders the email's views. laravel.New sets it. Nil means a
	// message with a View fails to render.
	Views Views
	// ViewContext returns the context that mail views render with: ctx,
	// carrying the application with URLs rooted at APP_URL, even when the
	// email is sent from a request. laravel.New sets it. Nil means views
	// render with ctx as it is.
	ViewContext func(ctx context.Context) context.Context
	// Disks opens the storage disk with a name, for attachments made with
	// AttachDisk. Nil means such attachments fail.
	Disks func(name string) (fs.FS, error)
	// Queue pushes the email that [Mailer.Queue] renders to the queue.
	// laravel.New sets it. Nil means Queue fails.
	Queue QueueFunc
	// Logger receives a debug line for each email sent, and a warning
	// for each mailer that a failover mailer moves past. Nil means
	// [slog.Default].
	Logger *slog.Logger
}

// Views renders mail views by name, such as mails.order-shipped for
// resources/views/mails/order-shipped.html.
type Views interface {
	// Render renders the HTML view named name with data.
	Render(ctx context.Context, w io.Writer, name string, data any, fragments ...string) error
	// RenderText renders the text view named name, a .txt file, with data.
	RenderText(ctx context.Context, w io.Writer, name string, data any) error
}

// A Mailer sends email through one of the application's mailers, to the
// recipients that [Mailer.To], [Mailer.CC], and [Mailer.BCC] add. [To] and
// [Use] start one, which sends through the application that the ctx of
// its Send, Queue, or Render carries. Each method returns a new mailer and
// leaves the one it's called on as it was, so one mailer can be shared
// freely.
type Mailer struct {
	// app is nil in a mailer that [To] or [Use] started, until a ctx gives
	// it the application's.
	app *app
	// name is the mailer to send through, or "" for the default.
	name string

	to, cc, bcc []Address
	placement   placement
}

// app is what every mailer of an application shares.
type app struct {
	transports map[string]Transport
	fake       fake.Slot[Transport]
	from       Address
	config     *config.Config
	views      Views
	viewCtx    func(ctx context.Context) context.Context
	disks      func(name string) (fs.FS, error)
	queue      QueueFunc
	logger     *slog.Logger
}

// Fake makes transport send every email, in place of every mailer, from
// now on, once the mailer has rendered it. A transport that is a
// [QueueRecorder] records queued email in place of queueing it. It reports
// false, and changes nothing, when the mailer has a fake already.
// mailtest.New calls it.
func (m *Mailer) Fake(transport Transport) bool {
	return m.app.fake.Set(transport)
}

// transport returns the transport that sends m's email: the fake, or the
// mailer m names.
func (m *Mailer) transport() Transport {
	if fake, ok := m.app.fake.Get(); ok {
		return fake
	}

	return m.app.transports[m.name]
}

// New returns a mailer that sends through the default mailer that
// config.Mail.Mailer names. It fails when no transport has that name, or
// when the failover mailer names a mailer that doesn't exist.
func New(options Options) (*Mailer, error) {
	cfg := options.Config
	if cfg == nil {
		cfg = config.Default()
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	transports := maps.Clone(options.Transports)
	if transports == nil {
		transports = map[string]Transport{}
	}

	var errs []error
	order := cfg.Mail.Failover
	if _, ok := transports["failover"]; !ok && len(order) == 0 && hasAll(transports, defaultFailover) {
		order = defaultFailover
	}
	if len(order) > 0 {
		failover := failover{logger: logger}
		for _, name := range order {
			transport, ok := transports[name]
			if !ok || name == "failover" {
				errs = append(errs, fmt.Errorf("mail: the failover mailer names %q, which isn't a mailer: use one of %s", name, names(transports)))
				continue
			}
			failover.mailers = append(failover.mailers, named{name, transport})
		}
		transports["failover"] = failover
	}
	if _, ok := transports[cfg.Mail.Mailer]; !ok {
		errs = append(errs, fmt.Errorf("laravel: MAIL_MAILER is set to %q, which isn't a mailer: use one of %s", cfg.Mail.Mailer, names(transports)))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return &Mailer{
		app: &app{
			transports: transports,
			from:       Address{Name: cfg.Mail.FromName, Email: cfg.Mail.FromAddress},
			config:     cfg,
			views:      options.Views,
			viewCtx:    options.ViewContext,
			disks:      options.Disks,
			queue:      options.Queue,
			logger:     logger,
		},
		name: cfg.Mail.Mailer,
	}, nil
}

// defaultFailover is the order the failover mailer tries when
// config.Mail.Failover is empty: Resend, then Amazon SES.
var defaultFailover = []string{"resend", "ses"}

func hasAll(transports map[string]Transport, names []string) bool {
	for _, name := range names {
		if _, ok := transports[name]; !ok {
			return false
		}
	}

	return true
}

func names(transports map[string]Transport) string {
	return strings.Join(slices.Sorted(maps.Keys(transports)), ", ")
}

// To returns a mailer that sends to recipients, such as a user whose type
// has a MailAddress method, through the application's default mailer:
//
//	err := mail.To(customer).Send(ctx, mails.OrderShipped{Order: order})
func To(recipients ...Recipient) *Mailer {
	return new(Mailer).To(recipients...)
}

// Use returns a mailer that sends through the application's mailer named
// name, such as "ses", in place of the default:
//
//	err := mail.Use("ses").To(customer).Send(ctx, mails.OrderShipped{Order: order})
func Use(name string) *Mailer {
	return new(Mailer).Use(name)
}

// Send sends a mailable that names its own recipients, in its message's
// To, CC, or BCC, through the application's default mailer, as
// [Mailer.Send] does:
//
//	err := mail.Send(ctx, mails.InvoicePaid{User: user, Number: 42})
func Send(ctx context.Context, mailable Mailable) error {
	return new(Mailer).bind(ctx, "mail.Send").Send(ctx, mailable)
}

// Queue queues a mailable that names its own recipients, through the
// application's default mailer, as [Mailer.Queue] does.
func Queue(ctx context.Context, mailable Mailable) error {
	return new(Mailer).bind(ctx, "mail.Queue").Queue(ctx, mailable)
}

// Render returns the email that sending the mailable would hand the
// transport, as [Mailer.Render] does, through the application that ctx
// carries, such as to preview a mail view in the browser.
func Render(ctx context.Context, mailable Mailable) (*Email, error) {
	return new(Mailer).bind(ctx, "mail.Render").Render(ctx, mailable)
}

// Use returns a mailer that sends through the mailer named name, in place
// of the default. Sending panics when the application has no mailer named
// name, since a misspelled name is a mistake in the program.
func (m *Mailer) Use(name string) *Mailer {
	c := m.clone()
	c.name = name
	if c.app != nil {
		c.checkName()
	}

	return c
}

// bind returns m with the mailers of the application that ctx carries,
// when m has none yet. function names the exported function that needed
// them, for the panic when ctx carries no application.
func (m *Mailer) bind(ctx context.Context, function string) *Mailer {
	if m.app != nil {
		return m
	}
	application := scope.Get[interface{ Mailer() *Mailer }](ctx, function).Mailer()
	c := m.clone()
	c.app = application.app
	if c.name == "" {
		c.name = application.name
	}
	c.checkName()

	return c
}

func (m *Mailer) checkName() {
	if _, ok := m.app.transports[m.name]; !ok {
		panic(fmt.Sprintf("mail: there's no mailer named %q: use one of %s", m.name, names(m.app.transports)))
	}
}

// To returns a mailer that also sends to recipients, such as a user whose
// type has a MailAddress method.
func (m *Mailer) To(recipients ...Recipient) *Mailer {
	c := m.clone()
	c.to = appendAddresses(c.to, recipients)

	return c
}

// CC returns a mailer that also sends a carbon copy to recipients.
func (m *Mailer) CC(recipients ...Recipient) *Mailer {
	c := m.clone()
	c.cc = appendAddresses(c.cc, recipients)

	return c
}

// BCC returns a mailer that also sends a blind carbon copy to recipients.
func (m *Mailer) BCC(recipients ...Recipient) *Mailer {
	c := m.clone()
	c.bcc = appendAddresses(c.bcc, recipients)

	return c
}

func (m *Mailer) clone() *Mailer {
	c := *m
	c.to, c.cc, c.bcc = slices.Clip(c.to), slices.Clip(c.cc), slices.Clip(c.bcc)

	return &c
}

func appendAddresses(addresses []Address, recipients []Recipient) []Address {
	for _, recipient := range recipients {
		addresses = append(addresses, recipient.MailAddress())
	}

	return addresses
}

// Send renders the mailable and sends it, and returns once the mailer's
// transport has accepted it. A view that fails to render, an invalid
// address, or an email without recipients fails before anything reaches
// the transport.
//
// The caller waits for the provider. To answer the visitor first, use
// [Mailer.Queue], which a worker sends.
func (m *Mailer) Send(ctx context.Context, mailable Mailable) error {
	m = m.bind(ctx, "mail.Mailer.Send")
	email, err := m.Render(ctx, mailable)
	if err != nil {
		return err
	}

	return m.SendEmail(ctx, email)
}

// Render returns the email that Send would hand the transport, without
// sending it, such as to preview a mail view in the browser or to check a
// mailable in a test. The email's recipients are the mailer's and the
// message's own.
func (m *Mailer) Render(ctx context.Context, mailable Mailable) (email *Email, err error) {
	m = m.bind(ctx, "mail.Mailer.Render")
	id, name := uuid.NewV7().String(), fmt.Sprintf("%T", mailable)
	ctx, span := startRender(ctx, id, name)
	defer func() { endSpan(span, err) }()

	message := mailable.Build()
	email = &Email{
		ID:           id,
		Mailable:     mailable,
		MailableName: name,
		From:         message.From,
		ReplyTo:      slices.Clone(message.ReplyTo),
		To:           slices.Concat(message.To, m.to),
		CC:           slices.Concat(message.CC, m.cc),
		BCC:          slices.Concat(message.BCC, m.bcc),
		Subject:      message.Subject,
		Text:         message.Text,
		Attachments:  slices.Clone(message.Attachments),
		Headers:      message.Headers,
		Tags:         message.Tags,
		Options:      message.Options,
	}
	if email.From == (Address{}) {
		email.From = m.app.from
	}
	for _, id := range slices.Sorted(maps.Keys(message.Inline)) {
		image := message.Inline[id]
		image.contentID = id
		email.Attachments = append(email.Attachments, image)
	}
	if err := m.open(email); err != nil {
		return nil, err
	}
	if err := email.check(); err != nil {
		return nil, err
	}
	email.From = email.From.ascii()
	for _, list := range [][]Address{email.ReplyTo, email.To, email.CC, email.BCC} {
		for i := range list {
			list[i] = list[i].ascii()
		}
	}

	email.HTML = message.HTML
	if message.View != "" {
		html, err := m.render(ctx, message, false)
		if err != nil {
			return nil, err
		}
		email.HTML = html
	}
	switch {
	case email.Text == "" && message.TextView != "":
		text, err := m.render(ctx, message, true)
		if err != nil {
			return nil, err
		}
		email.Text = strings.TrimSpace(text)
	case email.Text == "" && message.View != "":
		marked, err := m.render(ctx, message, true)
		if err != nil {
			return nil, err
		}
		email.Text = textFromHTML(marked)
	case email.Text == "" && email.HTML != "":
		email.Text = textFromHTML(email.HTML)
	}

	return email, nil
}

// render renders the message's views: its HTML view, or for the text body,
// its text view, or else its HTML view's markup for the text version.
func (m *Mailer) render(ctx context.Context, message Message, text bool) (string, error) {
	if m.app.views == nil {
		return "", errors.New("mail: the mailer has no views, so it can't render the email's view: set mail.Options.Views")
	}
	if m.app.viewCtx != nil {
		ctx = m.app.viewCtx(ctx)
	}
	// A mail view renders for no request, even when the caller has one.
	ctx = viewrequest.With(ctx, nil)

	var body bytes.Buffer
	var err error
	switch {
	case text && message.TextView != "":
		err = m.app.views.RenderText(ctx, &body, message.TextView, message.Data)
	case text:
		err = m.app.views.Render(context.WithValue(ctx, textKey{}, true), &body, message.View, message.Data)
	default:
		err = m.app.views.Render(ctx, &body, message.View, message.Data)
	}
	if err != nil {
		return "", fmt.Errorf("mail: the email's view failed to render: %w", err)
	}

	return body.String(), nil
}

// SendEmail sends an email that [Mailer.Render] returned, through m's
// mailer. A notification renders its email for every recipient first and
// then sends each, so that one view that fails sends nothing. It fails
// when the email has no recipients.
func (m *Mailer) SendEmail(ctx context.Context, email *Email) error {
	m = m.bind(ctx, "mail.Mailer.SendEmail")
	if len(email.To)+len(email.CC)+len(email.BCC) == 0 {
		return errors.New("mail: the email has no recipients: add them with To, or in the message")
	}
	// An email decoded from JSON, such as a queued one, comes without its
	// open disks and base path.
	bound := *email
	bound.Attachments = slices.Clone(email.Attachments)
	if err := m.open(&bound); err != nil {
		return err
	}
	email = &bound

	transport := m.transport()
	ctx, span := startSend(ctx, m.name, transport, email)
	err := transport.Send(ctx, email)
	endSpan(span, err)
	if err != nil {
		return fmt.Errorf("mail: the %s mailer didn't send the email: %w", m.name, err)
	}
	m.app.logger.DebugContext(ctx, "mail sent", "mailer", m.name, "id", email.ID, "mailable", email.MailableName)

	return nil
}

// open readies the email's attachments to read.
func (m *Mailer) open(email *Email) error {
	for i, attachment := range email.Attachments {
		bound, err := attachment.bind(m.app.config.App.BasePath, m.app.disks)
		if err != nil {
			return err
		}
		email.Attachments[i] = bound
	}

	return nil
}

type textKey struct{}

// IsText reports whether a mail view is rendering for the email's plain
// text version. Every view renders twice, once for the HTML body and once
// as markup that becomes the text body, so a view may leave out what has
// no place in text with isText:
//
//	{{if not isText}}<img src="{{.HeroURL}}" alt="">{{end}}
func IsText(ctx context.Context) bool {
	text, _ := ctx.Value(textKey{}).(bool)

	return text
}
