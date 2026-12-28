package laravel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/storage"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

func storageApp(t *testing.T, change ...func(cfg *config.Config)) *laraveltest.Client {
	t.Helper()

	cfg := laraveltest.Config()
	for _, change := range change {
		change(cfg)
	}

	return laraveltest.New(t, laravel.Options{
		Config: cfg,
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Post("/avatar", func(r *web.Request) *web.Response {
					var form struct {
						Avatar *web.Upload `json:"avatar"`
					}
					if err := r.BindInto(&form); err != nil {
						return web.Fail(err)
					}
					path, err := form.Avatar.Store(r, storage.Use("public"), "avatars")
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(path)
				})
				route.Post("/avatar/{user}", func(r *web.Request) *web.Response {
					var form struct {
						Avatar *web.Upload `json:"avatar"`
					}
					if err := r.BindInto(&form); err != nil {
						return web.Fail(err)
					}
					avatar := form.Avatar
					path, err := avatar.StoreAs(r, storage.From(r).Disk("public"), "avatars/", r.PathValue("user")+"."+avatar.Extension())
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(path)
				})
				route.Get("/invoice", func(r *web.Request) *web.Response {
					return web.DiskDownload(storage.From(r), "invoices/1.pdf", "Invoice.pdf")
				})
				route.Get("/invoice/temporary", func(r *web.Request) *web.Response {
					link, err := storage.TemporaryURL(r, "invoices/1.pdf", time.Minute)
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(link)
				})
				route.Get("/upload-url", func(r *web.Request) *web.Response {
					upload, err := storage.TemporaryUploadURL(r, "incoming/video.mp4", time.Minute)
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(upload.Method + " " + upload.URL)
				})
			},
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/storage/taken", text("the route"))
			},
		},
	}, laraveltest.FakeDisk("local", "public"))
}

var png = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")

func TestUploadsAreStoredOnDisks(t *testing.T) {
	client := storageApp(t)

	stored := client.Upload("/api/avatar", nil, webtest.File{Field: "avatar", Name: "me.gif", Content: png}).AssertOK().Body
	if !strings.HasPrefix(stored, "avatars/") || !strings.HasSuffix(stored, ".png") || len(stored) != len("avatars/")+40+len(".png") {
		t.Fatalf("Store returned %q, want avatars/ and 40 random characters with the extension of the file's bytes", stored)
	}
	client.Disk("public").AssertContents(stored, string(png))

	client.Upload("/api/avatar/7", nil, webtest.File{Field: "avatar", Name: "me.png", Content: png}).AssertOK().AssertSee("avatars/7.png")
	client.Disk("public").AssertExists("avatars/7.png")
	client.Disk("local").AssertMissing("avatars/7.png")

	link, err := client.Disk("public").URL(context.Background(), "avatars/7.png")
	if err != nil || link != "http://localhost/storage/avatars/7.png" {
		t.Errorf("URL = %q, %v", link, err)
	}
	client.Get("/storage/avatars/7.png").AssertOK().
		AssertHeader("Content-Type", "image/png").
		AssertHeader("X-Content-Type-Options", "nosniff").
		AssertHeaderMissing("Cache-Control")
}

func TestPrivateFilesNeedATemporaryURL(t *testing.T) {
	client := storageApp(t)
	client.Disk("local").Put(context.Background(), "invoices/1.pdf", []byte("%PDF-1.7"))
	client.Disk("public").Put(context.Background(), "private/local/invoices/1.pdf", []byte("public"))

	for _, path := range []string{
		"/storage/private/local/invoices/1.pdf",
		"/storage/%70rivate/local/invoices/1.pdf",
		"/storage/private%2Flocal/invoices/1.pdf",
		"/storage/./private/local/invoices/1.pdf",
		"/storage/%2E/private/local/invoices/1.pdf",
	} {
		client.Get(path).AssertNotFound()
	}

	link := client.Get("/api/invoice/temporary").AssertOK().Body
	if !strings.HasPrefix(link, "http://example.com/storage/private/local/invoices/1.pdf?expires=") {
		t.Fatalf("TemporaryURL = %s", link)
	}
	client.Get(link).AssertOK().AssertSee("%PDF-1.7").AssertHeader("Cache-Control", "private, no-store")
	client.Head(link).AssertOK()

	client.Get(strings.Replace(link, "1.pdf", "2.pdf", 1)).AssertNotFound()
	client.Get(strings.Replace(link, "operation=download", "operation=upload", 1)).AssertNotFound()
	client.Do(httptest.NewRequest(http.MethodPut, link, strings.NewReader("replaced"))).AssertNotFound()
	client.Disk("local").AssertContents("invoices/1.pdf", "%PDF-1.7")

	client.Disk("local").Put(context.Background(), "invoices/March 2026, final.pdf", []byte("%PDF-1.7 March"))
	link, err := client.Disk("local").TemporaryURL(context.Background(), "invoices/March 2026, final.pdf", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	client.Get(link).AssertOK().AssertSee("%PDF-1.7 March")
}

func TestParentMountCannotIssueURLsForANestedDisk(t *testing.T) {
	ctx := storageApp(t).Context()
	public := storage.Use("public")
	if _, err := public.TemporaryURL(ctx, "private/local/invoices/1.pdf", time.Minute); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("TemporaryURL beneath the local mount = %v, want errors.ErrUnsupported", err)
	}
	if _, err := public.TemporaryUploadURL(ctx, "private/local/invoices/1.pdf", time.Minute); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("TemporaryUploadURL beneath the local mount = %v, want errors.ErrUnsupported", err)
	}
	for _, path := range []string{"private/local/invoices/1.pdf", "private/local"} {
		if _, err := public.URL(ctx, path); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("URL(%q) = %v, want errors.ErrUnsupported", path, err)
		}
	}
	if link, err := public.URL(ctx, "private/local-other/1.pdf"); err != nil || link != "http://localhost/storage/private/local-other/1.pdf" {
		t.Errorf("URL beside the local mount = %q, %v", link, err)
	}
}

func TestTemporaryURLSignsDownloadHeaders(t *testing.T) {
	client := storageApp(t)
	ctx := client.Context()
	client.Disk("local").Put(ctx, "report", []byte("%PDF"))
	link, err := storage.TemporaryURL(ctx, "report", time.Minute, storage.DownloadAs("Q1 & Q2.pdf"), storage.ContentType("application/pdf"))
	if err != nil {
		t.Fatal(err)
	}
	client.Get(link).AssertOK().AssertHeader("Content-Type", "application/pdf").
		AssertHeader("Content-Disposition", `attachment; filename="Q1 & Q2.pdf"`).
		AssertHeader("Cache-Control", "private, no-store")
	client.Get(strings.Replace(link, "Q1", "Q3", 1)).AssertNotFound()

	client.Disk("public").Put(ctx, "report", []byte("%PDF"))
	client.Get("/storage/report?response-content-disposition=attachment&response-content-type=text/html").AssertOK().
		AssertHeader("Content-Disposition", `inline; filename="report"`).AssertHeader("Content-Type", "application/octet-stream")
	preview, err := storage.Use("public").TemporaryURL(ctx, "report", time.Minute, storage.InlineAs("Résumé.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	client.Head(preview).AssertOK().AssertHeader("Content-Disposition", `inline; filename="R_sum_.pdf"; filename*=UTF-8''R%C3%A9sum%C3%A9.pdf`)
}

func TestTemporaryURLsRejectInvalidContentTypeHeaders(t *testing.T) {
	ctx := storageApp(t).Context()
	for _, value := range []string{"", " text/plain", "text/plain\r\nX-Test: 1"} {
		if _, err := storage.TemporaryURL(ctx, "report", time.Minute, storage.ContentType(value)); err == nil {
			t.Errorf("TemporaryURL accepted Content-Type %q", value)
		}
		if _, err := storage.TemporaryUploadURLWithType(ctx, "report", time.Minute, value); err == nil {
			t.Errorf("TemporaryUploadURLWithType accepted Content-Type %q", value)
		}
	}
}

func TestTemporaryUploadURLRequiresTheSignedContentType(t *testing.T) {
	client := storageApp(t)
	ctx := client.Context()
	upload, err := storage.TemporaryUploadURLWithType(ctx, "video", time.Minute, "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	if got := upload.Header.Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("signed Content-Type = %q, want video/mp4", got)
	}
	for _, values := range [][]string{nil, {"text/plain"}, {"video/mp4", "text/plain"}} {
		req := httptest.NewRequest(http.MethodPut, upload.URL, strings.NewReader("wrong"))
		req.Header["Content-Type"] = values
		client.Do(req).AssertForbidden()
	}
	client.Disk("local").AssertMissing("video")
	req := httptest.NewRequest(upload.Method, upload.URL, strings.NewReader("bytes"))
	req.Header = upload.Header
	client.Do(req).AssertNoContent()
	client.Disk("local").AssertContents("video", "bytes")
}

func TestTemporaryURLsExpire(t *testing.T) {
	client := storageApp(t)
	link, err := client.Disk("local").TemporaryURL(context.Background(), "invoices/1.pdf", -time.Second)
	if err != nil {
		t.Fatal(err)
	}
	client.Disk("local").Put(context.Background(), "invoices/1.pdf", []byte("%PDF"))

	client.Get(link).AssertNotFound()
}

func TestBrowsersUploadToTemporaryUploadURLs(t *testing.T) {
	client := storageApp(t)

	method, link, _ := strings.Cut(client.Get("/api/upload-url").AssertOK().Body, " ")
	if method != http.MethodPut {
		t.Fatalf("method = %s", method)
	}

	// The body is held to the uploads limit, not the smaller limit on
	// other bodies.
	video := strings.Repeat("v", 3<<20)
	client.Do(httptest.NewRequest(http.MethodPut, link, strings.NewReader(video))).AssertNoContent()
	client.Disk("local").AssertContents("incoming/video.mp4", video)

	// The body is stored as sent whatever its content type, even one
	// that other routes parse as input, such as curl's default form type.
	for _, kind := range []string{"application/x-www-form-urlencoded", "application/json", "multipart/form-data"} {
		upload := httptest.NewRequest(http.MethodPut, link, strings.NewReader(string(png)+"%zz"+video))
		upload.Header.Set("Content-Type", kind)
		client.Do(upload).AssertNoContent()
		client.Disk("local").AssertContents("incoming/video.mp4", string(png)+"%zz"+video)
	}

	client.Do(httptest.NewRequest(http.MethodPut, link, strings.NewReader(video))).AssertNoContent()
	client.Do(httptest.NewRequest(http.MethodPut, link, strings.NewReader(strings.Repeat("v", 17<<20)))).AssertStatus(http.StatusRequestEntityTooLarge)
	client.Do(httptest.NewRequest(http.MethodPut, "/storage/private/local/incoming/video.mp4", strings.NewReader("x"))).AssertNotFound()
	client.Disk("local").AssertContents("incoming/video.mp4", video)
}

func TestDownloadsFromDisks(t *testing.T) {
	client := storageApp(t)

	client.Get("/api/invoice").AssertNotFound()

	client.Disk("local").Put(context.Background(), "invoices/1.pdf", []byte("%PDF-1.7 invoice"))
	client.Get("/api/invoice").AssertOK().
		AssertHeader("Content-Disposition", `attachment; filename="Invoice.pdf"`).
		AssertHeader("Content-Type", "application/pdf").
		AssertHeader("Content-Security-Policy", "sandbox; default-src 'none'").
		AssertSee("%PDF-1.7 invoice")

	request := httptest.NewRequest(http.MethodGet, "/api/invoice", nil)
	request.Header.Set("Range", "bytes=9-15")
	res := client.Do(request).AssertStatus(http.StatusPartialContent)
	if res.Body != "invoice" {
		t.Errorf("range body = %q", res.Body)
	}
}

func TestRoutesWinOverMounts(t *testing.T) {
	client := storageApp(t)
	client.Disk("public").Put(context.Background(), "taken", []byte("the file"))

	client.Get("/storage/taken").AssertOK().AssertSee("the route")
	client.Post("/storage/taken", nil).AssertStatus(http.StatusMethodNotAllowed)
}

func TestParameterizedRoutesCanOverlapDiskMounts(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Routes: laravel.Routes{Bare: func(route *routing.Router, _ *config.Config) {
			route.Get("/{locale}/about", text("about page"))
			route.Get("/{year}/archive", text("archive page")).Where("year", routing.Number)
			route.Get("/{path...}", text("other page"))
			route.Post("/{team}/{member}", text("member"))
			route.Put("/{team}/members", text("members"))
		}},
	}, laraveltest.FakeDisk("public"))
	client.Disk("public").Put(client.Context(), "archive", []byte("the file"))
	client.Disk("public").Put(client.Context(), "logo.png", png)

	client.Get("/storage/about").AssertOK().AssertSee("about page")
	client.Put("/storage/members", nil).AssertOK().AssertSee("members")
	client.Get("/storage/archive").AssertOK().AssertSee("the file")
	client.Get("/storage/logo.png").AssertOK().AssertHeader("Content-Type", "image/png")
	client.Delete("/storage/logo.png").AssertMethodNotAllowed().AssertHeader("Allow", "GET, HEAD, POST, PUT")
}

func TestPathsBeneathAFileOnAMountedDiskAreNotFound(t *testing.T) {
	client := storageApp(t)
	client.Disk("public").Put(context.Background(), "avatars/7.png", png)

	client.Get("/storage/avatars/7.png").AssertOK()
	client.Get("/storage/avatars/7.png/thumbnail").AssertNotFound()
}

func TestInvalidDisksStopTheApplication(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Filesystems.Default = "s3"

	_, err := laravel.New(laravel.Options{Config: cfg})

	if err == nil || !strings.Contains(err.Error(), `FILESYSTEM_DISK is set to "s3", which isn't a disk`) {
		t.Errorf("New = %v", err)
	}
}

// A faked S3 disk needs no credentials, and its URLs still work.
func TestFakeS3Disks(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Filesystems.Disks["s3"] = config.S3Disk{Bucket: "acme"}

	client := laraveltest.New(t, laravel.Options{Config: cfg}, laraveltest.FakeDisk("s3"))
	disk := client.Disk("s3")
	disk.Put(context.Background(), "exports/orders.csv", []byte("id\n1\n"))

	link, err := disk.URL(context.Background(), "exports/orders.csv")
	if err != nil || link != "http://localhost/s3/exports/orders.csv" {
		t.Errorf("URL = %q, %v", link, err)
	}
	client.Get("/s3/exports/orders.csv").AssertOK().AssertSee("id\n1\n")
	disk.AssertContents("exports/orders.csv", "id\n1\n")
}

// Without names, FakeDisk fakes the default disk.
func TestFakeDiskWithoutNamesFakesTheDefaultDisk(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Filesystems.Disks["s3"] = config.S3Disk{Bucket: "acme"}
	cfg.Filesystems.Default = "s3"

	client := laraveltest.New(t, laravel.Options{Config: cfg}, laraveltest.FakeDisk())
	if err := client.Disk("s3").Put(context.Background(), "exports/orders.csv", []byte("id\n1\n")); err != nil {
		t.Fatalf("putting a file on the faked default disk: %v", err)
	}
	client.Get("/s3/exports/orders.csv").AssertOK().AssertSee("id\n1\n")
}

type archiveReport struct{}

func (archiveReport) Handle(ctx context.Context) error {
	return storage.Put(ctx, "reports/job.csv", []byte("from the job"))
}

func TestDisksAreReachedFromAJobAndATestsContext(t *testing.T) {
	options := laravel.Options{Config: laraveltest.Config(), Jobs: []any{archiveReport{}}}
	client := laraveltest.New(t, options, laraveltest.FakeDisk("local", "public"))
	ctx := client.Context()

	client.Attempt(archiveReport{}).AssertSucceeded()
	if err := storage.Use("public").Put(ctx, "avatars/1.png", png); err != nil {
		t.Fatal(err)
	}
	if err := storage.CopyToDisk(ctx, "reports/job.csv", storage.Use("public"), "reports/copy.csv"); err != nil {
		t.Fatal(err)
	}

	client.Disk("local").AssertContents("reports/job.csv", "from the job")
	client.Disk("local").AssertMissing("avatars/1.png")
	client.Disk("public").AssertContents("avatars/1.png", string(png))
	client.Disk("public").AssertContents("reports/copy.csv", "from the job")
	link, err := storage.Use("public").URL(ctx, "avatars/1.png")
	if err != nil || link != "http://localhost/storage/avatars/1.png" {
		t.Errorf("URL outside a request = %q, %v, want the file at APP_URL", link, err)
	}
	reportPath, err := storage.Path(ctx, "reports/job.csv")
	if err != nil {
		t.Fatalf("storage.Path: %v", err)
	}
	if contents, err := os.ReadFile(reportPath); err != nil || string(contents) != "from the job" {
		t.Errorf("ReadFile(%q) = %q, %v, want %q", reportPath, contents, err, "from the job")
	}
	avatarPath, err := storage.Use("public").Path(ctx, "avatars/1.png")
	if err != nil {
		t.Fatalf("storage.Use(public).Path: %v", err)
	}
	if contents, err := os.ReadFile(avatarPath); err != nil || string(contents) != string(png) {
		t.Errorf("ReadFile(%q) = %q, %v, want png bytes", avatarPath, contents, err)
	}
}

// A faked Laravel Cloud bucket keeps its bucket's visibility: a private
// bucket's files have only temporary URLs.
func TestFakeCloudBuckets(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.Filesystems.Disks["private"] = config.CloudDisk{Bucket: "fls-private"}
	cfg.Filesystems.Disks["avatars"] = config.CloudDisk{Bucket: "fls-public", URL: "https://fls-public.laravel.cloud"}

	client := laraveltest.New(t, laravel.Options{Config: cfg}, laraveltest.FakeDisk("private", "avatars"))
	ctx := client.Context()
	private, avatars := client.Disk("private"), client.Disk("avatars")
	must(t, private.Put(ctx, "invoices/1.pdf", []byte("%PDF")))
	must(t, avatars.Put(ctx, "1.png", []byte("png")))

	if _, err := private.URL(ctx, "invoices/1.pdf"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("URL on a faked private bucket = %v, want errors.ErrUnsupported", err)
	}
	client.Get("/private/invoices/1.pdf").AssertNotFound()
	link, err := private.TemporaryURL(ctx, "invoices/1.pdf", time.Minute)
	must(t, err)
	client.Get(link).AssertOK().AssertSee("%PDF")

	if link, err := avatars.URL(ctx, "1.png"); err != nil || link != "http://localhost/avatars/1.png" {
		t.Errorf("URL on a faked public bucket = %q, %v", link, err)
	}
	client.Get("/avatars/1.png").AssertOK().AssertSee("png")
}

type testMemDriver struct {
	bucket     string
	mu         sync.Mutex
	files      map[string][]byte
	rangeCalls int
}

func newTestMemDriver(bucket string) *testMemDriver {
	return &testMemDriver{bucket: bucket, files: map[string][]byte{}}
}

func (d *testMemDriver) Open(_ context.Context, path string) (io.ReadCloser, storage.Metadata, error) {
	d.mu.Lock()
	data, ok := d.files[path]
	d.mu.Unlock()
	if !ok {
		return nil, storage.Metadata{}, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	copied := slices.Clone(data)

	return io.NopCloser(bytes.NewReader(copied)), storage.Metadata{
		Size:         int64(len(copied)),
		ContentType:  "text/plain; charset=utf-8",
		LastModified: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
	}, nil
}

func (d *testMemDriver) Write(_ context.Context, path string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.files[path] = data
	d.mu.Unlock()

	return nil
}

func (d *testMemDriver) Stat(_ context.Context, path string) (storage.Metadata, error) {
	d.mu.Lock()
	data, ok := d.files[path]
	d.mu.Unlock()
	if !ok {
		return storage.Metadata{}, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}

	return storage.Metadata{Size: int64(len(data)), ContentType: "text/plain; charset=utf-8"}, nil
}

func (d *testMemDriver) Delete(_ context.Context, path string) error {
	d.mu.Lock()
	delete(d.files, path)
	d.mu.Unlock()

	return nil
}

func (d *testMemDriver) List(_ context.Context, _ string, _ storage.EntryKind, _ bool) iter.Seq2[string, error] {
	return func(func(string, error) bool) {}
}

func (d *testMemDriver) DeleteDirectory(_ context.Context, path string) error {
	d.mu.Lock()
	for k := range d.files {
		if strings.HasPrefix(k, path+"/") {
			delete(d.files, k)
		}
	}
	d.mu.Unlock()

	return nil
}

func (d *testMemDriver) URL(_ context.Context, path string) (string, error) {
	return fmt.Sprintf("https://cdn.example.com/%s/%s", d.bucket, path), nil
}

type testRangeMemDriver struct {
	*testMemDriver
}

func (d *testRangeMemDriver) OpenRange(_ context.Context, path string, start, end int64) (io.ReadCloser, error) {
	d.mu.Lock()
	d.rangeCalls++
	data, ok := d.files[path]
	d.mu.Unlock()
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	stop := min(end+1, int64(len(data)))

	return io.NopCloser(bytes.NewReader(slices.Clone(data[start:stop]))), nil
}

type customStoragePackage struct {
	driver string
	tag    string
}

func (p customStoragePackage) Register(app *laravel.Registrar) error {
	app.StorageDriver(p.driver, func(settings any) (storage.Driver, error) {
		bucket, _ := settings.(string)
		return newTestMemDriver(p.tag + "-" + bucket), nil
	})

	return nil
}

func TestCustomStorageDriverInApplicationAndHTTPDownloads(t *testing.T) {
	plain := newTestMemDriver("plain")
	ranged := &testRangeMemDriver{testMemDriver: newTestMemDriver("ranged")}

	client := laraveltest.New(t, laravel.Options{
		Configure: func(cfg *config.Config, env *config.Env) {
			cfg.Filesystems.Default = "plain"
			cfg.Filesystems.Disks["plain"] = config.CustomDisk{Driver: "mem", Settings: "plain"}
			cfg.Filesystems.Disks["ranged"] = config.CustomDisk{Driver: "mem", Settings: "ranged"}
		},
		Register: func(app *laravel.Registrar) error {
			app.StorageDriver("mem", func(settings any) (storage.Driver, error) {
				switch settings {
				case "plain":
					return plain, nil
				case "ranged":
					return ranged, nil
				default:
					return newTestMemDriver(fmt.Sprint(settings)), nil
				}
			})

			return nil
		},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Get("/download/{disk}/{name}", func(r *web.Request) *web.Response {
					return web.DiskDownload(storage.Use(r.PathValue("disk")), r.PathValue("name"), "Report.txt")
				})
				route.Post("/upload", func(r *web.Request) *web.Response {
					var form struct {
						Avatar *web.Upload `json:"avatar"`
					}
					if err := r.BindInto(&form); err != nil {
						return web.Fail(err)
					}
					path, err := form.Avatar.Store(r, storage.From(r), "avatars")
					if err != nil {
						return web.Fail(err)
					}

					return web.Text(path)
				})
			},
		},
	})

	ctx := client.Context()
	must(t, storage.Put(ctx, "report.txt", []byte("0123456789abcdef")))
	must(t, storage.Use("ranged").Put(ctx, "report.txt", []byte("0123456789abcdef")))

	// Full download, HEAD, 206 Partial Content, 416, and 404 on plain custom driver.
	client.Get("/api/download/plain/report.txt").AssertOK().
		AssertHeader("Content-Disposition", `attachment; filename="Report.txt"`).
		AssertSee("0123456789abcdef")
	client.Head("/api/download/plain/report.txt").AssertOK().
		AssertHeader("Content-Length", "16")
	client.WithHeader("Range", "bytes=10-15").Get("/api/download/plain/report.txt").
		AssertStatus(http.StatusPartialContent).
		AssertHeader("Content-Range", "bytes 10-15/16").
		AssertSee("abcdef")
	client.WithHeader("Range", "bytes=100-110").Get("/api/download/plain/report.txt").
		AssertStatus(http.StatusRequestedRangeNotSatisfiable)
	client.Get("/api/download/plain/missing.txt").AssertNotFound()

	// Range request on RangeReader driver invokes OpenRange.
	client.WithHeader("Range", "bytes=6-9").Get("/api/download/ranged/report.txt").
		AssertStatus(http.StatusPartialContent).
		AssertHeader("Content-Range", "bytes 6-9/16").
		AssertSee("6789")
	if ranged.rangeCalls != 1 {
		t.Fatalf("rangeCalls = %d, want 1", ranged.rangeCalls)
	}

	// File uploads work on custom disks.
	stored := client.Upload("/api/upload", nil, webtest.File{Field: "avatar", Name: "me.png", Content: png}).AssertOK().Body
	client.Disk("plain").AssertContents(stored, string(png))

	// On-demand storage.Build works with registered custom drivers.
	built, err := storage.Build(ctx, config.CustomDisk{Driver: "mem", Settings: "adhoc"})
	must(t, err)
	if link, err := built.URL(ctx, "a.txt"); err != nil || link != "https://cdn.example.com/adhoc/a.txt" {
		t.Fatalf("built.URL = %q, %v", link, err)
	}
}

func TestCustomStorageDriverOverridesAndFaking(t *testing.T) {
	// Options.Register overrides a package's StorageDriver, and Options.StorageDrivers overrides both.
	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{customStoragePackage{driver: "gcs", tag: "pkg"}},
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Filesystems.Disks["gcs"] = config.CustomDisk{Driver: "gcs", Settings: "media"}
		},
		Register: func(app *laravel.Registrar) error {
			app.StorageDriver("gcs", func(settings any) (storage.Driver, error) {
				return newTestMemDriver("app-" + settings.(string)), nil
			})

			return nil
		},
		StorageDrivers: map[string]storage.DriverFactory{
			"gcs": func(settings any) (storage.Driver, error) {
				return newTestMemDriver("opt-" + settings.(string)), nil
			},
		},
	})
	if link, err := storage.Use("gcs").URL(client.Context(), "logo.png"); err != nil || link != "https://cdn.example.com/opt-media/logo.png" {
		t.Fatalf("URL = %q, %v", link, err)
	}

	// laraveltest.FakeDisk replaces a CustomDisk without invoking its driver factory.
	factoryCalled := false
	faked := laraveltest.New(t, laravel.Options{
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Filesystems.Disks["gcs"] = config.CustomDisk{Driver: "gcs", Settings: "media"}
		},
		Register: func(app *laravel.Registrar) error {
			app.StorageDriver("gcs", func(any) (storage.Driver, error) {
				factoryCalled = true
				return nil, errors.New("should not be called when faked")
			})

			return nil
		},
	}, laraveltest.FakeDisk("gcs"))
	if factoryCalled {
		t.Fatal("FakeDisk still invoked custom driver factory")
	}
	must(t, faked.Disk("gcs").Put(faked.Context(), "hello.txt", []byte("world")))
	faked.Disk("gcs").AssertContents("hello.txt", "world")
	if link, err := faked.Disk("gcs").URL(faked.Context(), "hello.txt"); err != nil || link != "http://localhost/gcs/hello.txt" {
		t.Fatalf("faked custom disk URL = %q, %v", link, err)
	}
	faked.Get("/gcs/hello.txt").AssertOK().AssertSee("world")
}
