package mail

import (
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// Address represents an email address and an optional display name.
type Address struct {
	// Name is the optional display name, such as "Taylor Otwell".
	Name string
	// Email is the email address, such as "taylor@laravel.com".
	Email string
}

// Addr returns an [Address] for email with an optional display name. Because
// [Address] implements [Recipient], Addr works anywhere a recipient or address
// is accepted:
//
//	err := mail.To(mail.Addr("ops@example.com")).Send(r, msg)
//	err := mail.To(mail.Addr("taylor@laravel.com", "Taylor Otwell")).Send(r, msg)
func Addr(email string, name ...string) Address {
	var display string
	if len(name) > 0 {
		display = name[0]
	}

	return Address{Name: display, Email: email}
}

// MailAddress returns a so [Address] implements [Recipient].
func (a Address) MailAddress() Address {
	return a
}

// String formats a for email headers, such as
// `"Taylor Otwell" <taylor@laravel.com>`, or returns Email when Name is empty.
func (a Address) String() string {
	if a.Name == "" {
		return a.Email
	}
	address := a.Email
	if parsed, err := mail.ParseAddress(a.Email); err == nil {
		// net/mail quotes a local part such as "first last" itself, so it
		// takes the address without its quotes.
		address = parsed.Address
	}

	return (&mail.Address{Name: a.Name, Address: address}).String()
}

// ascii returns the address with an international domain in its ASCII
// form, as in user@xn--bcher-kva.de, which providers and MIME headers
// accept.
func (a Address) ascii() Address {
	local, domain, ok := strings.Cut(a.Email, "@")
	if ascii, err := idna.Lookup.ToASCII(domain); ok && err == nil {
		a.Email = local + "@" + ascii
	}

	return a
}

func (a Address) check(role string) error {
	parsed, err := mail.ParseAddress(a.Email)
	// A quoted local part, as in "first last"@example.com, parses without
	// its quotes, and net/mail writes them back.
	if err != nil || parsed.Address != a.Email && (&mail.Address{Address: parsed.Address}).String() != "<"+a.Email+">" {
		return fmt.Errorf("mail: the %s address %q isn't a valid email address", role, a.Email)
	}

	return checkLine(a.Name, "the "+role+" name")
}

// Recipient represents a value that can receive email, such as a user model.
// Implement MailAddress on your model to pass it directly to [To]:
//
//	func (u User) MailAddress() mail.Address {
//		return mail.Address{Name: u.Name, Email: u.Email}
//	}
type Recipient interface {
	MailAddress() Address
}

// Message describes an email's headers, body, and attachments. A [Mailable]'s
// Build method returns a Message, and Message itself implements [Mailable] for
// one-off emails:
//
//	err := mail.To(mail.Address{Email: "ops@example.com"}).Send(ctx, mail.Message{
//		Subject: "Import finished",
//		Text:    "The nightly import finished.",
//	})
type Message struct {
	// From overrides the default sender configured by MAIL_FROM_ADDRESS and
	// MAIL_FROM_NAME.
	From Address
	// ReplyTo lists optional Reply-To addresses.
	ReplyTo []Address
	// To lists primary recipients added alongside any set on the [Mailer].
	To []Address
	// CC lists carbon-copy recipients added alongside any set on the [Mailer].
	CC []Address
	// BCC lists blind carbon-copy recipients added alongside any set on the
	// [Mailer].
	BCC []Address
	// Subject is the email subject line.
	Subject string
	// View names the HTML template under resources/views (such as
	// "mails.order-shipped"). Unless Text or TextView is set, Laravel
	// generates a plain-text alternative from the rendered view.
	View string
	// Data is passed to View and TextView during template rendering.
	Data any
	// HTML provides pre-rendered HTML sent as-is when View is empty. Unless
	// Text or TextView is set, Laravel generates a plain-text alternative from
	// it.
	HTML string
	// TextView names a plain-text .txt template rendered with text/template,
	// such as "mails.order-shipped" for resources/views/mails/order-shipped.txt.
	TextView string
	// Text provides the plain-text body directly. When Text is set without
	// View or HTML, the email is sent as plain text only.
	Text string
	// Attachments lists files attached to the email.
	Attachments []Attachment
	// Inline maps content IDs to inline image attachments referenced from HTML
	// as <img src="cid:logo">.
	Inline map[string]Attachment
	// Headers sets custom RFC 5322 headers such as List-Unsubscribe. Reserved
	// headers such as From, To, Subject, and Date cannot be set here.
	Headers map[string]string
	// Tags sets key-value metadata passed to providers that support tagging,
	// such as Resend and Amazon SES.
	Tags map[string]string
	// Options passes provider-specific options such as resend.Template.
	// Transports that do not recognize an option ignore it.
	Options []TransportOption
}

// Build returns m so [Message] implements [Mailable].
func (m Message) Build() Message {
	return m
}

// reservedHeaders are the headers that rendering or the transport sets from
// the email's own fields.
var reservedHeaders = []string{
	"bcc", "cc", "content-transfer-encoding", "content-type", "date", "from",
	"message-id", "mime-version", "reply-to", "sender", "subject", "to",
}

// check rejects an email that a transport couldn't send safely: an invalid
// address, a header broken onto another line, or attachments over the limit.
func (e *Email) check() error {
	if err := e.From.check("sender"); err != nil {
		return err
	}
	for _, address := range e.ReplyTo {
		if err := address.check("reply-to"); err != nil {
			return err
		}
	}
	for _, address := range slices.Concat(e.To, e.CC, e.BCC) {
		if err := address.check("recipient"); err != nil {
			return err
		}
	}
	if err := checkLine(e.Subject, "the subject"); err != nil {
		return err
	}

	for _, name := range slices.Sorted(maps.Keys(e.Headers)) {
		if name == "" || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r > '~' || r == ':' }) {
			return fmt.Errorf("mail: the header name %q must be printable ASCII without spaces or colons", name)
		}
		if slices.Contains(reservedHeaders, strings.ToLower(name)) {
			return fmt.Errorf("mail: the %s header comes from the message's own fields, so it can't be set as a header", name)
		}
		if err := checkLine(e.Headers[name], "the "+name+" header"); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(e.Tags)) {
		if err := checkToken(name, "a tag name"); err != nil {
			return err
		}
		if err := checkToken(e.Tags[name], "the "+name+" tag's value"); err != nil {
			return err
		}
	}

	var held int64
	for _, attachment := range e.Attachments {
		if err := attachment.check(); err != nil {
			return err
		}
		held += int64(len(attachment.data))
		if held > AttachmentLimit {
			return tooLarge(attachment.Name())
		}
	}

	return nil
}

// checkLine rejects text that would break a header onto another line.
func checkLine(value, what string) error {
	if strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) {
		return fmt.Errorf("mail: %s %q can't contain line breaks or control characters", what, value)
	}

	return nil
}

// checkToken accepts only the characters that both Resend and SES allow in
// tag names and values.
func checkToken(value, what string) error {
	valid := value != "" && len(value) <= 256 && !strings.ContainsFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
	if !valid {
		return fmt.Errorf("mail: %s %q must be 1 to 256 ASCII letters, digits, _, or -", what, value)
	}

	return nil
}
