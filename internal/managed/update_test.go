package managed

import (
	"archive/zip"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestUpdatePlatform(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPlatform(path, runtime.GOOS+"-"+runtime.GOARCH); err != nil {
		t.Fatal(err)
	}
	if err := checkPlatform(path, runtime.GOOS+"-other"); err == nil {
		t.Fatal("accepted a build for a different architecture")
	}
}

func TestUpdateInsufficientSpace(t *testing.T) {
	u := Update{versions: t.TempDir()}
	reader := &zip.Reader{File: []*zip.File{
		{FileHeader: zip.FileHeader{UncompressedSize64: 10}},
		{FileHeader: zip.FileHeader{UncompressedSize64: 1}},
	}}
	if _, err := u.stage(t.Context(), reader, 10); err == nil || !strings.Contains(err.Error(), "space") {
		t.Fatalf("expected insufficient space, got %v", err)
	}
	if entries, err := os.ReadDir(u.versions); err != nil || len(entries) != 0 {
		t.Fatal("staging started without space")
	}
}
