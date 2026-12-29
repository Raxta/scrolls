package main

import (
	"archive/zip"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"scrolls/internal/managed"
	"scrolls/internal/release"
)

func signTestRelease(t *testing.T, dir string) {
	signTestTag(t, dir, "v1.2.3")
}

func signTestTag(t *testing.T, dir, tag string) {
	t.Helper()
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCROLLS_TEST_PUBLIC", base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()))
	m := release.Manifest{Schema: 1, Tag: tag, Channel: "stable", Revision: strings.Repeat("a", 40), ReadMin: 1, ReadMax: 1, WriteFormat: 1}
	for _, platform := range []string{"windows-amd64", "linux-amd64", "darwin-arm64"} {
		system, arch, _ := strings.Cut(platform, "-")
		a := release.Archive{OS: system, Arch: arch, Name: "scrolls-" + m.Tag + "-" + platform + ".zip", Size: 1, SHA256: strings.Repeat("0", 64)}
		if system == runtime.GOOS && arch == runtime.GOARCH {
			f, err := os.Create(filepath.Join(dir, a.Name))
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.New()
			w := zip.NewWriter(io.MultiWriter(f, h))
			bin := "scrolls"
			if system == "windows" {
				bin += ".exe"
			}
			for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md", bin} {
				entry, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := entry.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			a.Size, a.SHA256 = info.Size(), fmt.Sprintf("%x", h.Sum(nil))
		}
		m.Archives = append(m.Archives, a)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	sig, err := key.Sign(nil, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"SHA256SUMS": []byte(m.Checksums()), "manifest.json": data, "manifest.json.sig": sig} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnverifiedReleaseCannotInstall(t *testing.T) {
	exe := testRelease(t)
	root, err := managed.RootDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LICENSE", "manifest.json.sig", "manifest.json", "scrolls-v1.2.3-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip"} {
		path := filepath.Join(filepath.Dir(exe), name)
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		checkCommand(t, exec.CommandContext(t.Context(), exe, "install"), 1, "failed")
		if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("installation created for changed %s", name)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
}
