package managed

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := makePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	check := func(path string) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkAccess(path, info, true); err != nil {
			t.Fatal(err)
		}
		// Even when the default owner happens to be the user, distinguish
		// explicit protection at creation from inheriting the directory ACL.
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Errorf("%q lacks an explicit protected DACL: %v", path, err)
		}
	}

	record := filepath.Join(dir, "record.json")
	if err := writeRecord(record, "initial"); err != nil {
		t.Fatal(err)
	}
	check(record)

	c := Current{Root: dir}
	for range 2 {
		f, err := c.openLog()
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString("log")
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	check(c.LogPath())
	if b, err := os.ReadFile(c.LogPath()); err != nil || string(b) != "loglog" {
		t.Fatalf("log append failed: %q, %v", b, err)
	}

	if err := makePrivateDir(filepath.Join(dir, "docs")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	entry, err := archive.Create("docs/first-run.ru.md")
	if err != nil {
		t.Fatal(err)
	}
	_, err = entry.Write([]byte("guide"))
	if err := errors.Join(err, archive.Close()); err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := extract(t.Context(), root, reader.File[0]); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(dir, reader.File[0].Name))
	if _, err := extract(t.Context(), root, reader.File[0]); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected exclusive creation, got %v", err)
	}
	reader.File[0].Name = "../outside.md"
	if _, err := extract(t.Context(), root, reader.File[0]); err == nil {
		t.Fatal("accepted an archive entry outside the extraction root")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), "outside.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected path outside extraction root: %v", err)
	}
}
