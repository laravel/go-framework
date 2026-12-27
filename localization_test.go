package laravel_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/lang"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/notification"
	"go.laravel.com/numeric"
	"go.laravel.com/pagination"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/view"
	"go.laravel.com/web"
	"go.laravel.com/workflow"
	"go.laravel.com/workflowtest"
)

const spanish = `{
	"Dashboard": "Tablero",
	"Welcome back, :name!": "¡Bienvenido de nuevo, :name!",
	":name is here.": ":Name está aquí.",
	"Previous": "Anterior",
	"email address": "correo electrónico",
	"delivery method": "método de entrega",
	"shipping address": "dirección de envío",
	"The :attribute field must be a valid email address.": "El campo :attribute debe ser un correo válido.",
	"The :attribute field and :other must be different.": "Los campos :attribute y :other deben ser diferentes.",
	"The :attribute field must be an integer.": "El campo :attribute debe ser un número entero.",
	"The :attribute field must be a slug.": "El campo :attribute debe ser un slug.",
	"Please choose a :attribute.": "Elige un :attribute.",
	"(and :count more errors)": {"one": "(y :count error más)", "other": "(y :count errores más)"},
	"These credentials do not match our records.": "Estas credenciales no coinciden.",
	"Reset your password": "Restablece tu contraseña",
	"Order #:id has shipped": "El pedido #:id ha sido enviado"
}`

// translated returns the options of an application with translation files.
func translated(files map[string]string) laravel.Options {
	fsys := fstest.MapFS{}
	for name, contents := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(contents)}
	}

	return laravel.Options{Translations: fsys}
}

func expect[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTextIsTranslatedIntoTheLocaleThenItsLanguageThenTheFallback(t *testing.T) {
	client := laraveltest.New(t, translated(map[string]string{
		"es.json":      spanish,
		"pt_BR.json":   `{"Dashboard": "Painel"}`,
		"fr.json":      `{"Settings": "Paramètres", "Dashboard": "Tableau de bord"}`,
		"zh.json":      `{"Dashboard": "仪表板"}`,
		"zh_Hant.json": `{"Dashboard": "儀表板"}`,
	}), laraveltest.Env(map[string]string{"APP_FALLBACK_LOCALE": "fr"}))
	ctx := client.Context()

	expect(t, lang.Locale(ctx), "en")
	expect(t, lang.Get(ctx, "Welcome back, :name!", "name", "Taylor"), "Welcome back, Taylor!")
	expect(t, lang.Get(ctx, "Settings"), "Paramètres")

	for _, tc := range []struct{ locale, text, want string }{
		{"es", "Welcome back, :name!", "¡Bienvenido de nuevo, abigail!"},
		{"es", "Settings", "Paramètres"},
		{"es", "Not translated anywhere", "Not translated anywhere"},
		{"es_MX", ":name is here.", "Abigail está aquí."},
		{"pt-br", "Dashboard", "Painel"},
		{"zh_Hant_TW", "Dashboard", "儀表板"},
		{"zh_TW", "Dashboard", "儀表板"},
		{"zh_CN", "Dashboard", "仪表板"},
	} {
		localized := lang.WithLocale(ctx, tc.locale)
		expect(t, lang.Locale(localized), tc.locale)
		expect(t, lang.Get(localized, tc.text, "name", "abigail"), tc.want)
	}

	expect(t, lang.Locale(ctx), "en")
	expect(t, lang.Locale(lang.WithLocale(lang.WithLocale(ctx, "es"), "")), "es")
}

func TestPlaceholdersAreFilledInOnceAndFollowTheirCase(t *testing.T) {
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	expect(t, lang.Get(ctx, ":Name, :name, :NAME: :missing :name_full", "name", "taylor"), "Taylor, taylor, TAYLOR: :missing :name_full")
	expect(t, lang.Get(ctx, ":a and :b", "a", ":b", "b", "élan"), ":b and élan")
	expect(t, lang.Get(ctx, ":B at 10:30, a ratio of 2:", "b", "élan"), "Élan at 10:30, a ratio of 2:")
	expect(t, lang.Get(ctx, ":total of :limit", "total", 12000000.5, "limit", 7), "12000000.5 of 7")
	expect(t, lang.Get(ctx, "Welcome back, :Name!", "name", new("sam")), "Welcome back, Sam!")
	expect(t, lang.Get(ctx, "Notes: :notes", "notes", (*string)(nil)), "Notes: ")
}

func TestMisplacedPairsPanicWithTheFix(t *testing.T) {
	ctx := laraveltest.New(t, laravel.Options{}).Context()

	for _, tc := range []struct {
		want string
		call func()
	}{
		{"lang.Get: give the placeholders as names and values in pairs", func() { lang.Get(ctx, "Hi, :name", "name") }},
		{"lang.Choice: give the placeholders as names and values in pairs", func() { lang.Choice(ctx, 1, "a", "b", 5, "name") }},
		{"lang.Get needs the application's context", func() { lang.Get(t.Context(), "Hi") }},
	} {
		func() {
			defer func() {
				if message, _ := recover().(string); !strings.HasPrefix(message, tc.want) {
					t.Errorf("the panic was %q, want it to start with %q", message, tc.want)
				}
			}()
			tc.call()
		}()
	}
}

func TestACountChoosesThePluralForm(t *testing.T) {
	ctx := laraveltest.New(t, translated(map[string]string{
		"cs.json": `{
			":count comments": {
				"=0": "Žádné komentáře",
				"one": ":count komentář",
				"few": ":count komentáře",
				"other": ":count komentářů"
			},
			":name left :count comments": ":name: :count"
		}`,
		"es.json": `{":count comments": {"one": ":count comentario", "many": ":count de comentarios", "other": ":count comentarios"}}`,
		"fr.json": `{":count items": {"one": ":count article", "other": ":count articles"}}`,
	}), laraveltest.Env(map[string]string{"APP_FALLBACK_LOCALE": "fr"})).Context()
	comments := func(locale string, count int64) string {
		return lang.Choice(lang.WithLocale(ctx, locale), count, ":count comment", ":count comments")
	}

	expect(t, comments("en", 0), "0 comments")
	expect(t, comments("en", 1), "1 comment")
	expect(t, comments("cs", 0), "Žádné komentáře")
	expect(t, comments("cs", 1), "1 komentář")
	expect(t, comments("cs", 3), "3 komentáře")
	expect(t, comments("cs", 5), "5 komentářů")
	expect(t, comments("es", 2), "2 comentarios")
	expect(t, comments("es", 1000000), "1000000 de comentarios")

	czech := lang.WithLocale(ctx, "cs")
	expect(t, lang.Choice(czech, 1.5, ":count comment", ":count comments"), "1.5 komentářů")
	expect(t, lang.Choice(czech, numeric.MustParse("3.0"), ":count comment", ":count comments"), "3.0 komentářů")
	expect(t, lang.Choice(czech, 1204, ":name left :count comment", ":name left :count comments", "name", "Taylor", "count", "1,204"), "Taylor: 1,204")

	// French counts 0 as singular, and a French fallback does in English too.
	expect(t, lang.Choice(ctx, 0, ":count item", ":count items"), "0 article")
}

func TestAnEmptyTranslationCountsAsMissing(t *testing.T) {
	options := translated(map[string]string{"es.json": `{
		"Settings": "",
		"Greetings": "",
		"Dashboard": "Tablero",
		":count items": {"one": "", "other": ""},
		":count files": {"one": "", "other": ":count archivos"}
	}`})
	options.Packages = []laravel.Package{greeter{`{"Greetings": "Saludos", "Dashboard": "Panel"}`}}
	ctx := lang.WithLocale(laraveltest.New(t, options).Context(), "es")

	expect(t, lang.Get(ctx, "Settings"), "Settings")
	expect(t, lang.Get(ctx, "Greetings"), "Saludos")
	expect(t, lang.Get(ctx, "Dashboard"), "Tablero")
	expect(t, lang.Choice(ctx, 1, ":count item", ":count items"), "1 item")
	expect(t, lang.Choice(ctx, 1, ":count file", ":count files"), "1 archivos")
}

// greeter is a package with a Spanish translation file.
type greeter struct{ spanish string }

func (g greeter) Register(app *laravel.Registrar) error {
	app.Translations(fstest.MapFS{"es.json": {Data: []byte(g.spanish)}})

	return nil
}

func TestAnInvalidTranslationStopsTheApplication(t *testing.T) {
	for contents, want := range map[string]string{
		`["Tablero"]`:                "es.json",
		`{"Dashboard": ["Tablero"]}`: `es.json aren't valid: the translation of "Dashboard" must be a string or an object of plural forms`,
		`{":count items": {"single": "1", "other": "2"}}`: `the unknown plural form "single"`,
		`{":count items": {"one": "1"}}`:                  `no form named other`,
		`{":count items": {"other": 1}}`:                  `a plural form "other" that isn't a string`,
	} {
		inPackage := laravel.Options{Packages: []laravel.Package{greeter{contents}}}
		for _, options := range []laravel.Options{translated(map[string]string{"es.json": contents}), inPackage} {
			options.Config = laraveltest.Config()
			if _, err := laravel.New(options); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("New with %s: err = %v, want it to contain %q", contents, err, want)
			}
		}
	}

	options := translated(map[string]string{"lang/es.json": spanish})
	options.Config = laraveltest.Config()
	if _, err := laravel.New(options); err == nil || !strings.Contains(err.Error(), "fs.Sub") {
		t.Errorf("New with the files in a subdirectory: err = %v, want it to suggest fs.Sub", err)
	}
}

func localize(r *web.Request, next web.Next) *web.Response {
	return next(r.WithContext(lang.WithLocale(r, r.PreferredLocale())))
}

func TestThePreferredLocaleIsTheBestMatchAmongTheApplicationsLanguages(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish, "pt_BR.json": `{}`, "zh.json": `{}`, "zh_Hant.json": `{}`})
	options.Packages = []laravel.Package{italian{}}
	options.Middleware = func(m *laravel.Middleware, _ *config.Config) { m.Global.Append(web.MiddlewareFunc(localize)) }
	options.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Get("/locale", func(r *web.Request) *web.Response { return web.Text(lang.Locale(r)) })
	}
	client := laraveltest.New(t, options)

	for header, want := range map[string]string{
		"fr, es-MX;q=0.8":        "es",
		"es;q=0.3, pt;q=0.8":     "pt_BR",
		"pt-BR":                  "pt_BR",
		"zh-Hant-TW":             "zh_Hant",
		"es;q=0, en;q=0.5":       "en",
		"it, zh;q=0.5":           "zh",
		"*, es;q=0.5":            "en",
		"de":                     "en",
		"":                       "en",
		"es-419;q=0.1, x;q=oops": "es",
	} {
		expect(t, client.WithHeader("Accept-Language", header).Get("/locale").AssertOK().Body, want)
	}
}

func TestThePreferredLocaleIsInTheScriptThatTheVisitorsRegionReads(t *testing.T) {
	for _, tc := range []struct{ files, header, want string }{
		{"zh_Hans zh_Hant", "zh-TW,zh;q=0.9", "zh_Hant"},
		{"zh_Hans zh_Hant", "zh-HK", "zh_Hant"},
		{"zh_Hans zh_Hant", "zh-CN", "zh_Hans"},
		{"zh zh_Hant", "zh-TW", "zh_Hant"},
		{"zh_CN zh_TW", "zh-HK", "zh_TW"},
		{"zh_CN zh_TW", "zh-SG", "zh_CN"},
		{"es es_AR", "es-MX", "es"},
	} {
		files := map[string]string{}
		for locale := range strings.FieldsSeq(tc.files) {
			files[locale+".json"] = `{}`
		}
		options := translated(files)
		options.Routes.Web = func(route *routing.Router, _ *config.Config) {
			route.Get("/locale", func(r *web.Request) *web.Response { return web.Text(r.PreferredLocale()) })
		}
		client := laraveltest.New(t, options)

		if got := client.WithHeader("Accept-Language", tc.header).Get("/locale").AssertOK().Body; got != tc.want {
			t.Errorf("%s with %s: got %q, want %q", tc.header, tc.files, got, tc.want)
		}
	}
}

// italian is a package that speaks a language the application doesn't.
type italian struct{}

func (italian) Register(app *laravel.Registrar) error {
	app.Translations(fstest.MapFS{"it.json": {Data: []byte(`{"Dashboard": "Pannello"}`)}})

	return nil
}

type storeParcel struct {
	Email    string `json:"email"`
	Size     string `json:"size"`
	Delivery string `json:"delivery"`
	Address  string `json:"address"`
	Handle   string `json:"handle"`
}

func (f *storeParcel) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Email, rule.Required, rule.Email).Label("email address"),
		rule.Field(&f.Size, rule.Required.Message("Please choose a :attribute.")),
		rule.Field(&f.Delivery).Label("delivery method"),
		rule.Field(&f.Address, rule.Different(&f.Delivery)).Label("shipping address"),
		rule.Field(&f.Handle, rule.Func(func(_ context.Context, field validation.Field) error {
			return field.Fail("The :attribute field must be a slug.")
		})),
	)
}

func TestValidationMessagesAndLabelsAreTranslated(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish})
	options.Middleware = func(m *laravel.Middleware, _ *config.Config) { m.Global.Append(web.MiddlewareFunc(localize)) }
	options.Routes.API = func(route *routing.Router, _ *config.Config) {
		route.Post("/parcels", func(r *web.Request) *web.Response {
			if _, err := r.Validate[storeParcel](); err != nil {
				return web.Fail(err)
			}
			return web.NoContent()
		})
		route.Post("/bind", func(r *web.Request) *web.Response {
			if _, err := r.Bind[struct {
				Weight int `json:"weight"`
			}](); err != nil {
				return web.Fail(err)
			}
			return web.NoContent()
		})
	}
	client := laraveltest.New(t, options)
	input := map[string]any{"email": "taylor", "delivery": "ship", "address": "ship", "handle": "Not a slug"}

	client.WithHeader("Accept-Language", "es-MX").PostJSON("/api/parcels", input).AssertStatus(422).AssertJSON(map[string]any{
		"message": "El campo correo electrónico debe ser un correo válido. (y 3 errores más)",
		"errors": map[string]any{
			"email":   []string{"El campo correo electrónico debe ser un correo válido."},
			"size":    []string{"Elige un size."},
			"address": []string{"Los campos dirección de envío y método de entrega deben ser diferentes."},
			"handle":  []string{"El campo handle debe ser un slug."},
		},
	})
	client.WithHeader("Accept-Language", "es").PostJSON("/api/bind", map[string]any{"weight": "heavy"}).
		AssertJSONPath("message", "El campo weight debe ser un número entero.")
	client.PostJSON("/api/parcels", input).
		AssertJSONPath("message", "The email address field must be a valid email address. (and 3 more errors)")
}

func TestViewsTranslateTextAndEscapeTheReplacements(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish})
	options.Views = fstest.MapFS{
		"welcome.html": {Data: []byte(`<html lang="{{htmlLang}}"><h1>{{__ "Welcome back, :name!" "name" .Name}}</h1>{{transChoice .Count ":count item" ":count items"}}`)},
		"broken.html":  {Data: []byte(`{{transChoice "3" "a" "b"}}`)},
	}
	ctx := lang.WithLocale(laraveltest.New(t, options).Context(), "es_MX")

	html, err := view.Render(ctx, "welcome", map[string]any{"Name": "<b>Taylor</b>", "Count": 1})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, string(html), `<html lang="es-MX"><h1>¡Bienvenido de nuevo, &lt;b&gt;Taylor&lt;/b&gt;!</h1>1 item`)
	if _, err := view.Render(ctx, "broken", nil); err == nil || !strings.Contains(err.Error(), "the count must be a number, not string") {
		t.Errorf("a view that counts by a string: err = %v", err)
	}
}

func TestPageLinksAreInTheRequestsLanguage(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish})
	options.Middleware = func(m *laravel.Middleware, _ *config.Config) { m.Global.Append(web.MiddlewareFunc(localize)) }
	options.Views = fstest.MapFS{"simple.html": {Data: []byte(`{{template "pagination::simple" .}}`)}}
	options.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Get("/users", func(r *web.Request) *web.Response {
			return web.JSON(pagination.New([]int{3, 4}, 6, r.Page(2)).Map(func(n int) int { return n }))
		})
		route.Get("/simple", func(r *web.Request) *web.Response {
			return web.View("simple", pagination.NewSimple([]int{3, 4, 5}, r.Page(2)))
		})
	}
	client := laraveltest.New(t, options).WithHeader("Accept-Language", "es")

	client.Get("/users?page=2").AssertJSONPath("links.0.label", "&laquo; Anterior").AssertJSONPath("links.4.label", "Next &raquo;")
	client.Get("/simple?page=2").AssertSee("« Anterior").AssertSee("Next »")
}

// noteLocale notes the language it runs in.
type noteLocale struct {
	Key string `json:"key"`
}

func (j noteLocale) Handle(ctx context.Context) error {
	note(j.Key, lang.Locale(ctx)+": "+lang.Get(ctx, "Dashboard"))

	return nil
}

func TestQueuedJobsRunInTheLocaleTheyWereDispatchedIn(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		useQueueTables(t, cfg, conn)
		options := queueOptions(cfg)
		options.Jobs = append(slices.Clip(options.Jobs), noteLocale{})
		options.Translations = translated(map[string]string{"es.json": spanish}).Translations
		client := laraveltest.New(t, options)
		key := noteKey(t)

		ctx := lang.WithLocale(client.Context(), "es")
		if _, err := queue.NewChain(noteLocale{Key: key}, noteLocale{Key: key}).Dispatch(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := queue.Delay(0).Dispatch(client.Context(), noteLocale{Key: key}); err != nil {
			t.Fatal(err)
		}
		client.Command("queue:work --stop-when-empty").AssertSuccessful()

		got := noted(key)
		slices.Sort(got)
		expect(t, strings.Join(got, ", "), "en: Dashboard, es: Tablero, es: Tablero")
	})
}

func TestBackgroundWorkKeepsTheRequestsLocale(t *testing.T) {
	key := noteKey(t)
	options := translated(map[string]string{"es.json": spanish})
	options.Middleware = func(m *laravel.Middleware, _ *config.Config) { m.Global.Append(web.MiddlewareFunc(localize)) }
	options.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Get("/", func(r *web.Request) *web.Response {
			r.Background(noteLocale{Key: key}.Handle)
			return web.NoContent()
		})
	}

	laraveltest.New(t, options).WithHeader("Accept-Language", "es").Get("/")
	expect(t, strings.Join(noted(key), ", "), "es: Tablero")
}

type localeFlow struct{}

func (localeFlow) Handle(run *workflow.Run) (string, error) {
	if err := run.Sleep(24 * time.Hour); err != nil {
		return "", err
	}

	return run.Step("greet", func(ctx context.Context) (string, error) { return lang.Get(ctx, "Dashboard"), nil })
}

func TestAWorkflowRunsInTheLocaleItWasStartedIn(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish})
	options.Workflows = []any{localeFlow{}}
	client := laraveltest.New(t, options)

	starter := &contextHolder{lang.WithLocale(client.Context(), "es")}
	run := workflowtest.Start(starter, localeFlow{}).AssertSleeping()

	client.Travel(25 * time.Hour)
	starter.ctx = client.Context()
	run.Advance().AssertCompletedWith("Tablero")
}

// contextHolder drives a workflow under a context the test can replace.
type contextHolder struct{ ctx context.Context }

func (h *contextHolder) Context() context.Context { return h.ctx }

type orderSent struct{ ID int }

func (m orderSent) Build(ctx context.Context) mail.Message {
	return mail.Message{Subject: lang.Get(ctx, "Order #:id has shipped", "id", m.ID), View: "shipped"}
}

// reader prefers a language. Its method is on the pointer, as a model's may be.
type reader struct{ Email, Locale string }

func (r reader) MailAddress() mail.Address { return mail.Address{Email: r.Email} }
func (r reader) ChatRoom() string          { return r.Email }
func (r *reader) PreferredLocale() string  { return r.Locale }

func TestAnEmailIsInTheLanguageItsRecipientsPrefer(t *testing.T) {
	options := translated(map[string]string{"es.json": spanish, "pt_BR.json": `{"Dashboard": "Painel", "Order #:id has shipped": "Pedido :id enviado"}`})
	options.Views = fstest.MapFS{"shipped.html": {Data: []byte(`{{template "mail::layout" .}}{{define "content"}}{{__ "Dashboard"}}{{end}}`)}}
	client := laraveltest.New(t, options)
	emails := mailtest.New(client)
	ctx := lang.WithLocale(client.Context(), "pt_BR")
	abigail, james := reader{"abigail@laravel.com", "es"}, reader{"james@laravel.com", "es"}
	taylor := reader{"taylor@laravel.com", ""}

	spanish, portuguese, english := "El pedido #7 ha sido enviado", "Pedido 7 enviado", "Order #7 has shipped"
	for _, tc := range []struct {
		name    string
		mailer  *mail.Mailer
		subject string
	}{
		{"a value", mail.To(abigail), spanish},
		{"a pointer", mail.To(&abigail), spanish},
		{"two who agree", mail.To(abigail).To(james).CC(taylor), spanish},
		{"two who don't", mail.To(abigail, taylor), portuguese},
		{"nobody's preference", mail.To(taylor), portuguese},
		{"an address", mail.To(mail.Addr("ops@laravel.com")), portuguese},
		{"a chosen locale", mail.To(abigail).Locale("en"), english},
		{"no chosen locale", mail.To(abigail).Locale(""), spanish},
	} {
		t.Run(tc.name, func(t *testing.T) {
			email, err := tc.mailer.Render(ctx, orderSent{7})
			if err != nil {
				t.Fatal(err)
			}
			expect(t, email.Subject, tc.subject)
		})
	}

	if err := mail.To(abigail).Queue(ctx, orderSent{7}); err != nil {
		t.Fatal(err)
	}
	if err := mail.To(taylor).Send(ctx, orderSent{8}); err != nil {
		t.Fatal(err)
	}
	emails.AssertQueued(func(_ orderSent, email mail.QueuedEmail) bool {
		return email.Subject == spanish && strings.Contains(email.HTML, `<html lang="es">`) && strings.Contains(email.HTML, "Tablero")
	})
	emails.AssertSent(func(_ orderSent, email *mail.Email) bool {
		return email.Subject == "Pedido 8 enviado" && strings.Contains(email.HTML, `<html lang="pt-BR">`) && strings.Contains(email.HTML, "Painel")
	})
	expect(t, lang.Locale(ctx), "pt_BR")
}

type welcomeBack struct{}

func (welcomeBack) Messages(ctx context.Context, r reader) (notification.Messages, error) {
	text := lang.Get(ctx, "Welcome back, :name!", "name", r.Email)

	return notification.Messages{Mail: mail.Message{Subject: text, Text: text}, Channels: []any{chatPost{Text: text}}}, nil
}

func TestEachRecipientReadsANotificationInItsLanguage(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		useQueueTables(t, cfg, conn)
		emails, key := &outbox{}, noteKey(t)
		options := queueOptions(cfg)
		options.Translations = translated(map[string]string{"es.json": spanish}).Translations
		options.Mailers = map[string]mail.Transport{"log": emails}
		options.NotificationChannels = []notification.Channel{
			notification.NewChannel("chat", chatter.ChatRoom, func(ctx context.Context, _ string, post chatPost) error {
				note(key, lang.Locale(ctx)+": "+post.Text)
				return nil
			}),
		}
		client := laraveltest.New(t, options)
		ctx := client.Context()
		readers := []reader{{"a", "es"}, {"b", ""}}
		for i := range readers {
			readers[i].Email += "@laravel.com"
		}

		if err := notification.Send(ctx, welcomeBack{}, readers...); err != nil {
			t.Fatal(err)
		}
		if err := notification.Queue(ctx, welcomeBack{}, readers...); err != nil {
			t.Fatal(err)
		}
		client.Command("queue:work --stop-when-empty").AssertSuccessful()
		if err := notification.Locale("fr").Send(ctx, welcomeBack{}, readers...); err != nil {
			t.Fatal(err)
		}

		es, en := "es: ¡Bienvenido de nuevo, a@laravel.com!", "en: Welcome back, b@laravel.com!"
		got := noted(key)
		slices.Sort(got[2:4])
		expect(t, strings.Join(got, "\n"), strings.Join([]string{
			es, en, en, es, "fr: Welcome back, a@laravel.com!", "fr: Welcome back, b@laravel.com!",
		}, "\n"))
		expect(t, emails.emails[0].Subject, "¡Bienvenido de nuevo, a@laravel.com!")
		expect(t, emails.emails[1].Subject, "Welcome back, b@laravel.com!")
	})
}

func TestTranslationsAreReadAgainInDebugMode(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "lang", "es.json")
	write(t, file, `{"Dashboard": "Tablero"}`)
	options := translated(map[string]string{"es.json": `{"Dashboard": "Embedded"}`})
	options.Configure = func(cfg *config.Config, _ *config.Env) { cfg.App.BasePath = dir }
	embedded := lang.WithLocale(laraveltest.New(t, options, laraveltest.Env(map[string]string{"APP_DEBUG": "false"})).Context(), "es")
	debug := lang.WithLocale(laraveltest.New(t, options, laraveltest.Env(map[string]string{"APP_DEBUG": "true"})).Context(), "es")

	expect(t, lang.Get(embedded, "Dashboard"), "Embedded")
	expect(t, lang.Get(debug, "Dashboard"), "Tablero")
	write(t, file, `{"Dashboard": "Panel de control"}`)
	expect(t, lang.Get(debug, "Dashboard"), "Panel de control")
	write(t, file, `{"Dashboard": "Half an ed`)
	expect(t, lang.Get(debug, "Dashboard"), "Panel de control")
	expect(t, lang.Get(embedded, "Dashboard"), "Embedded")
}

func publishClient(t *testing.T, dir string) *laraveltest.Client {
	cfg := laraveltest.Config()
	cfg.App.BasePath, cfg.App.Key = dir, crypt.GenerateKey(cfg.App.Cipher)

	return laraveltest.New(t, laravel.Options{Config: cfg})
}

func TestLangPublishAddsTheMissingMessagesAndKeepsTheTranslations(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "lang", "pt_BR.json")
	write(t, file, `{
		"Zebra": "Zebra",
		"Next": "Próximo <b>",
		"apple": "maçã",
		":count items": {"other": ":count itens", "one": ":count item", "=0": "Nada"}
	}`)
	client := publishClient(t, dir)

	client.Command("lang:publish pt-br").AssertSuccessful().
		AssertErrorOutputContains("messages added to `lang/pt_BR.json`.").
		AssertErrorOutputContains("Register your translations with `Translations: lang.Files` in `bootstrap/app.go`.")

	contents, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var lines map[string]any
	if err := json.Unmarshal(contents, &lines); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]any{"Next": "Próximo <b>", "Previous": "", "The :attribute field is required.": ""} {
		if lines[text] != want {
			t.Errorf("the translation of %q is %v, want %q", text, lines[text], want)
		}
	}
	for _, want := range []string{
		"\n    \":count items\": {\n        \"=0\": \"Nada\",\n        \"one\": \":count item\",\n        \"other\": \":count itens\"\n    },\n",
		"\n    \"(and :count more errors)\": {\n        \"one\": \"\",\n        \"many\": \"\",\n        \"other\": \"\"\n    },\n",
		"\n    \"apple\": \"maçã\",\n    \"If the button",
	} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("the file lacks %q:\n%s", want, contents)
		}
	}
	source, err := os.ReadFile(filepath.Join(dir, "lang", "lang.go"))
	if err != nil || !strings.Contains(string(source), "//go:embed *.json\nvar Files embed.FS") {
		t.Errorf("lang.go = %q (%v)", source, err)
	}

	write(t, filepath.Join(dir, "lang", "lang.go"), "package lang // mine\n")
	client.Command("lang:publish pt_BR").AssertSuccessful().AssertErrorOutputContains("No messages to add to `lang/pt_BR.json`.")
	again, _ := os.ReadFile(file)
	expect(t, string(again), string(contents))
	kept, _ := os.ReadFile(filepath.Join(dir, "lang", "lang.go"))
	expect(t, string(kept), "package lang // mine\n")

	// The published file loads, and its empty translations fall back.
	options := laravel.Options{Translations: os.DirFS(filepath.Join(dir, "lang"))}
	ctx := lang.WithLocale(laraveltest.New(t, options).Context(), "pt_BR")
	expect(t, lang.Get(ctx, "Previous"), "Previous")
	expect(t, lang.Choice(ctx, 2, "(and :count more error)", "(and :count more errors)"), "(and 2 more errors)")
}

func TestLangPublishCreatesAFileOnlyForALanguageCode(t *testing.T) {
	dir := t.TempDir()
	client := publishClient(t, dir)

	for _, name := range []string{"spanish", "../es"} {
		client.Command("lang:publish " + name).AssertFailed().
			AssertErrorOutputContains("`" + name + "` isn't a language code, such as `es` or `pt_BR`")
	}
	if _, err := os.Stat(filepath.Join(dir, "lang")); err == nil {
		t.Error("a rejected language created the lang directory")
	}

	client.Command("lang:publish es").AssertSuccessful()
	if _, err := os.Stat(filepath.Join(dir, "lang", "es.json")); err != nil {
		t.Error(err)
	}
}
