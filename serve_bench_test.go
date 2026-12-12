package laravel_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"testing"

	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

// BenchmarkServe drives the whole stack (kernel, router, middleware, binding,
// validation, rendering) through one app with a case per request shape, from
// a bare plaintext GET to a 100 KB validated body and a multipart upload,
// including the failures each shape can produce. Run one tier or case with,
// for example, -bench 'Serve/heavy' or -bench 'Serve/medium/json-validate-invalid'.
func BenchmarkServe(b *testing.B) {
	app, _ := newBenchApp(b, 0, registerServeBenchRoutes)

	for _, c := range serveBenchCases(b) {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			serveBench(b, app, c.status, func() *http.Request {
				var body io.Reader
				if c.body != nil {
					body = bytes.NewReader(c.body)
				}
				req := httptest.NewRequest(c.method, c.target, body)
				req.Header.Set("Accept", "application/json")
				if c.contentType != "" {
					req.Header.Set("Content-Type", c.contentType)
				}

				return req
			})
		})
	}
}

type serveBenchCase struct {
	name        string
	method      string
	target      string
	contentType string
	body        []byte
	status      int
}

func serveBenchCases(tb testing.TB) []serveBenchCase {
	const jsonType = "application/json"
	const formType = "application/x-www-form-urlencoded"
	flatJSON := []byte(`{"name":"Taylor Otwell","email":"taylor@laravel.com","count":38}`)
	flatForm := url.Values{"name": {"Taylor Otwell"}, "email": {"taylor@laravel.com"}, "count": {"38"}}.Encode()
	upload4, upload4Type := benchMultipart(tb, benchPNG(4))
	upload20, upload20Type := benchMultipart(tb, benchPNG(20))
	upload100, upload100Type := benchMultipart(tb, benchPNG(100))
	textUpload, textUploadType := benchMultipart(tb, []byte(strings.Repeat("not an image ", 64)))

	return []serveBenchCase{
		// simple: no body, routing and rendering only.
		{"simple/text-ok", http.MethodGet, "/api/plaintext", "", nil, http.StatusOK},
		{"simple/json-ok", http.MethodGet, "/api/json", "", nil, http.StatusOK},
		{"simple/html-ok", http.MethodGet, "/api/html", "", nil, http.StatusOK},
		{"simple/no-content", http.MethodDelete, "/api/items/7", "", nil, http.StatusNoContent},
		{"simple/redirect", http.MethodGet, "/api/redirect", "", nil, http.StatusFound},
		{"simple/param-ok", http.MethodGet, "/api/items/42", "", nil, http.StatusOK},
		{"simple/param-constraint-miss", http.MethodGet, "/api/items/abc", "", nil, http.StatusNotFound},
		{"simple/query-ok", http.MethodGet, "/api/query?q=go&page=2&per_page=20", "", nil, http.StatusOK},
		{"simple/query-missing-required", http.MethodGet, "/api/query?page=2", "", nil, http.StatusBadRequest},
		{"simple/not-found", http.MethodGet, "/api/missing", "", nil, http.StatusNotFound},
		{"simple/method-not-allowed", http.MethodPut, "/api/plaintext", "", nil, http.StatusMethodNotAllowed},

		// medium: a small flat body bound and validated, and handler failures.
		{"medium/json-validate-ok", http.MethodPost, "/api/flat", jsonType, flatJSON, http.StatusCreated},
		{"medium/json-validate-invalid", http.MethodPost, "/api/flat", jsonType, []byte(`{"name":"A","email":"nope","count":0}`), http.StatusUnprocessableEntity},
		{"medium/json-wrong-type", http.MethodPost, "/api/flat", jsonType, []byte(`{"name":"Taylor","email":"taylor@laravel.com","count":"many"}`), http.StatusUnprocessableEntity},
		{"medium/json-malformed", http.MethodPost, "/api/flat", jsonType, []byte(`{"name":"Taylor",`), http.StatusBadRequest},
		{"medium/form-validate-ok", http.MethodPost, "/api/flat", formType, []byte(flatForm), http.StatusCreated},
		{"medium/form-validate-invalid", http.MethodPost, "/api/flat", formType, []byte("name=A&email=nope&count=0"), http.StatusUnprocessableEntity},
		// A body of a type the framework doesn't read is ignored, so the
		// required fields are missing.
		{"medium/unknown-content-type", http.MethodPost, "/api/flat", "text/plain", flatJSON, http.StatusUnprocessableEntity},
		{"medium/handler-error", http.MethodGet, "/api/fail", "", nil, http.StatusInternalServerError},
		{"medium/handler-panic", http.MethodGet, "/api/panic", "", nil, http.StatusInternalServerError},

		// heavy: nested lists, large bodies and responses, and uploads.
		{"heavy/json-nested10-ok", http.MethodPost, "/api/nested", jsonType, benchNestedBody(10, true), http.StatusOK},
		{"heavy/json-nested10-invalid", http.MethodPost, "/api/nested", jsonType, benchNestedBody(10, false), http.StatusUnprocessableEntity},
		{"heavy/json-nested100-ok", http.MethodPost, "/api/nested", jsonType, benchNestedBody(100, true), http.StatusOK},
		{"heavy/json-response-20kb", http.MethodGet, "/api/records/20", "", nil, http.StatusOK},
		{"heavy/json-response-50kb", http.MethodGet, "/api/records/50", "", nil, http.StatusOK},
		{"heavy/json-response-100kb", http.MethodGet, "/api/records/100", "", nil, http.StatusOK},
		{"heavy/json-request-20kb-ok", http.MethodPost, "/api/records", jsonType, benchRecordsBody(20, true), http.StatusOK},
		{"heavy/json-request-50kb-ok", http.MethodPost, "/api/records", jsonType, benchRecordsBody(50, true), http.StatusOK},
		{"heavy/json-request-100kb-ok", http.MethodPost, "/api/records", jsonType, benchRecordsBody(100, true), http.StatusOK},
		{"heavy/json-request-100kb-invalid", http.MethodPost, "/api/records", jsonType, benchRecordsBody(100, false), http.StatusUnprocessableEntity},
		{"heavy/json-request-20kb-bind-only", http.MethodPost, "/api/records/bind", jsonType, benchRecordsBody(20, true), http.StatusOK},
		{"heavy/json-request-100kb-bind-only", http.MethodPost, "/api/records/bind", jsonType, benchRecordsBody(100, true), http.StatusOK},
		{"heavy/json-request-100kb-too-many-fields", http.MethodPost, "/api/records/default-limits", jsonType, benchRecordsBody(100, true), http.StatusRequestEntityTooLarge},
		{"heavy/json-body-too-large", http.MethodPost, "/api/limited", jsonType, benchNestedBody(10, true), http.StatusRequestEntityTooLarge},
		{"heavy/multipart-upload-4kb-ok", http.MethodPost, "/api/uploads", upload4Type, upload4, http.StatusOK},
		{"heavy/multipart-upload-20kb-ok", http.MethodPost, "/api/uploads", upload20Type, upload20, http.StatusOK},
		{"heavy/multipart-upload-100kb-ok", http.MethodPost, "/api/uploads", upload100Type, upload100, http.StatusOK},
		{"heavy/multipart-upload-invalid", http.MethodPost, "/api/uploads", textUploadType, textUpload, http.StatusUnprocessableEntity},
	}
}

// benchFlat is a small body of scalar fields.
type benchFlat struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Count int    `json:"count"`
}

func (f *benchFlat) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Min(2), rule.Max(100)),
		rule.Field(&f.Email, rule.Required, rule.Email, rule.Max(255)),
		rule.Field(&f.Count, rule.Required, rule.Between(1, 120)),
	)
}

type benchQuery struct {
	Q       string `json:"q"`
	Page    int    `json:"page"`
	PerPage int    `json:"per_page"`
}

func (q *benchQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Q, rule.Required, rule.Max(100)),
		rule.Field(&q.Page, rule.Min(1)),
		rule.Field(&q.PerPage, rule.Between(1, 100)),
	)
}

// benchNested is a body holding a list of structs, each with its own rules.
type benchNested struct {
	Email string            `json:"email"`
	Items []benchNestedItem `json:"items"`
}

func (n *benchNested) Rules() validation.Rules {
	return validation.For(n,
		rule.Field(&n.Email, rule.Required, rule.Email, rule.Max(255)),
		rule.Field(&n.Items, rule.Required, rule.Min(1), rule.Max(200)),
	)
}

type benchNestedItem struct {
	Code   string  `json:"code"`
	Count  int     `json:"count"`
	Amount float64 `json:"amount"`
}

func (i *benchNestedItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.Code, rule.Required, rule.AlphaDash, rule.Max(32)),
		rule.Field(&i.Count, rule.Required, rule.Between(1, 99)),
		rule.Field(&i.Amount, rule.Required, rule.Min(0)),
	)
}

// benchNestedBody returns a nested body with n items, each failing every rule
// unless valid.
func benchNestedBody(n int, valid bool) []byte {
	item, email := `{"code":"CODE-1234","count":3,"amount":19.99}`, "taylor@laravel.com"
	if !valid {
		item, email = `{"code":"bad code!","count":0,"amount":-1}`, "taylor"
	}

	return []byte(`{"email":"` + email + `","items":[` + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + `]}`)
}

// benchRecord is one entry of a list sized in KiB, with a nested list of its
// own.
type benchRecord struct {
	ID     int      `json:"id"`
	Name   string   `json:"name"`
	Text   string   `json:"text"`
	Amount float64  `json:"amount"`
	Active bool     `json:"active"`
	Tags   []string `json:"tags"`
}

func (r *benchRecord) Rules() validation.Rules {
	return validation.For(r,
		rule.Field(&r.ID, rule.Required, rule.Min(1)),
		rule.Field(&r.Name, rule.Required, rule.Max(200)),
		rule.Field(&r.Text, rule.Max(1000)),
		rule.Field(&r.Amount, rule.Min(0)),
		rule.Field(&r.Tags, rule.Max(10), rule.Each(rule.Required, rule.AlphaDash, rule.Max(32))),
	)
}

type benchRecords struct {
	Records []benchRecord `json:"records"`
}

func (r *benchRecords) Rules() validation.Rules {
	return validation.For(r, rule.Field(&r.Records, rule.Required, rule.Max(5000)))
}

// newBenchRecord returns the record at index i, failing several rules unless
// valid.
func newBenchRecord(i int, valid bool) benchRecord {
	record := benchRecord{
		ID:     i + 1,
		Name:   fmt.Sprintf("Record %d", i+1),
		Text:   "Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod.",
		Amount: float64(i) + 0.99,
		Active: i%3 != 0,
		Tags:   []string{"alpha", "beta", "gamma"},
	}
	if !valid {
		record.ID, record.Name, record.Amount, record.Tags = 0, "", -1, []string{"bad tag!"}
	}

	return record
}

// benchRecordsKB returns the shortest record list whose JSON is at least kb
// KiB.
func benchRecordsKB(kb int, valid bool) []benchRecord {
	var records []benchRecord
	for size := 0; size < kb<<10; {
		record := newBenchRecord(len(records), valid)
		raw, _ := json.Marshal(record)
		size += len(raw) + 1
		records = append(records, record)
	}

	return records
}

// benchRecordsBody returns a body of about kb KiB of records.
func benchRecordsBody(kb int, valid bool) []byte {
	raw, _ := json.Marshal(benchRecords{Records: benchRecordsKB(kb, valid)})

	return raw
}

type benchUpload struct {
	Title string      `json:"title"`
	File  *web.Upload `json:"file"`
}

func (u *benchUpload) Rules() validation.Rules {
	return validation.For(u,
		rule.Field(&u.Title, rule.Required, rule.Max(100)),
		rule.Field(&u.File, rule.Required, rule.Mimes("png"), rule.Max(512)),
	)
}

// benchPNG returns a 1x1 PNG padded to kb KiB.
func benchPNG(kb int) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"), make([]byte, kb<<10)...)
}

// benchMultipart returns a multipart form with a title and content as the
// file.png upload, and its content type.
func benchMultipart(tb testing.TB, content []byte) ([]byte, string) {
	tb.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("title", "Benchmark upload"); err != nil {
		tb.Fatal(err)
	}
	part, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="file.png"`},
		"Content-Type":        {"image/png"},
	})
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}

	return buf.Bytes(), w.FormDataContentType()
}

func registerServeBenchRoutes(route *routing.Router) {
	responses := map[string][]benchRecord{
		"20":  benchRecordsKB(20, true),
		"50":  benchRecordsKB(50, true),
		"100": benchRecordsKB(100, true),
	}

	route.Get("/plaintext", func(*web.Request) *web.Response { return web.Text("Hello, World!") })
	route.Get("/json", func(*web.Request) *web.Response {
		return web.JSON(map[string]string{"message": "Hello, World!"})
	})
	route.Get("/html", func(*web.Request) *web.Response {
		return web.HTML("<!DOCTYPE html><html><body><h1>Hello, World!</h1></body></html>")
	})
	route.Get("/redirect", func(*web.Request) *web.Response { return web.Redirect("/api/plaintext") })
	route.Get("/items/{id}", func(r *web.Request) *web.Response {
		return web.JSON(map[string]string{"id": r.PathValue("id")})
	}).Where("id", routing.Number)
	route.Delete("/items/{id}", func(*web.Request) *web.Response { return web.NoContent() })
	route.Get("/query", func(r *web.Request) *web.Response {
		q, err := r.Query[benchQuery]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	})
	route.Get("/fail", func(*web.Request) *web.Response { return web.Fail(errors.New("bench: failed")) })
	route.Get("/panic", func(*web.Request) *web.Response { panic("bench: panicked") })

	route.Post("/flat", func(r *web.Request) *web.Response {
		f, err := r.Validate[benchFlat]()
		if err != nil {
			return web.Fail(err)
		}
		return web.Created(f)
	})
	nested := func(r *web.Request) *web.Response {
		n, err := r.Validate[benchNested]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]int{"items": len(n.Items)})
	}
	route.Post("/nested", nested)
	route.Post("/limited", nested).Limits(web.Limits{Body: 256})

	route.Get("/records/{kb}", func(r *web.Request) *web.Response {
		records, ok := responses[r.PathValue("kb")]
		if !ok {
			return web.Abort(http.StatusNotFound)
		}
		return web.JSON(records)
	})
	records := func(r *web.Request) *web.Response {
		in, err := r.Validate[benchRecords]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]int{"records": len(in.Records)})
	}
	// A 100 KB list holds more fields than the default limit allows.
	wide := web.Limits{Fields: 20000}
	route.Post("/records", records).Limits(wide)
	route.Post("/records/default-limits", records)
	route.Post("/records/bind", func(r *web.Request) *web.Response {
		in, err := r.Bind[benchRecords]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]int{"records": len(in.Records)})
	}).Limits(wide)

	route.Post("/uploads", func(r *web.Request) *web.Response {
		u, err := r.Validate[benchUpload]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"title": u.Title, "size": u.File.Size})
	})
}
