package mediatype_test

import (
	"mime"
	"testing"

	"go.laravel.com/internal/mediatype"
)

func TestCommonTypesDontDependOnTheOperatingSystem(t *testing.T) {
	// Windows' registry often maps these extensions to types of its own.
	for ext, osType := range map[string]string{
		".csv": "application/vnd.ms-excel",
		".zip": "application/x-zip-compressed",
	} {
		if err := mime.AddExtensionType(ext, osType); err != nil {
			t.Fatal(err)
		}
	}

	for ext, want := range map[string]string{
		".csv": "text/csv; charset=utf-8",
		".CSV": "text/csv; charset=utf-8",
		".zip": "application/zip",
		".pdf": "application/pdf",
	} {
		if got := mediatype.ByExtension(ext); got != want {
			t.Errorf("ByExtension(%q) = %q, want %q", ext, got, want)
		}
	}
}

func TestOtherTypesComeFromTheOperatingSystem(t *testing.T) {
	if err := mime.AddExtensionType(".laravel", "application/x-laravel"); err != nil {
		t.Fatal(err)
	}

	if got := mediatype.ByExtension(".laravel"); got != "application/x-laravel" {
		t.Errorf("ByExtension(.laravel) = %q, want application/x-laravel", got)
	}
	if got := mediatype.ByExtension(".unknown-extension"); got != "" {
		t.Errorf("ByExtension(.unknown-extension) = %q, want none", got)
	}
}
