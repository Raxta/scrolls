package main

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"scrolls/internal/managed"
	"scrolls/internal/release"
)

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdate(t *testing.T) {
	ctx := t.Context()
	exe := testRelease(t)
	command := func(code int, want string, args ...string) {
		t.Helper()
		checkCommand(t, exec.CommandContext(ctx, exe, args...), code, want)
	}
	command(0, "Usage:", "update", "--help")
	command(1, "brew upgrade scrolls", "update")
	command(2, "invalid update", "update", "extra")
	command(2, "invalid update", "update", "--check", "--channel", "dev")
	command(1, "brew upgrade scrolls", "update", "--check")
	command(0, "Installed", "install", "--listen", "127.0.0.1:0")
	command(0, "running", "start")
	defer command(0, "stopped", "stop")
	current, lock, err := managed.LockInstallation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	before, err := current.Inspect(ctx)
	if err != nil || before.State != "running" {
		t.Fatal("test server is not running")
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var manifest release.Manifest
	if err := json.Unmarshal(read("manifest.json"), &manifest); err != nil {
		t.Fatal(err)
	}
	archive, err := manifest.Archive(current.Installation.Platform)
	if err != nil {
		t.Fatal(err)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	tag, revision := "", manifest.Revision
	const api = "https://api.github.com/repos/Raxta/scrolls/"
	const assets = "https://github.com/Raxta/scrolls/releases/download/"
	const cdn = "https://release-assets.githubusercontent.com/test"
	var packages int
	var interrupt bool
	source := release.Source{Key: func(got string) (*mldsa.PublicKey, error) {
		if got != tag {
			t.Fatalf("trusted key requested for %s", got)
		}
		return key.PublicKey(), nil
	}}
	source.Transport = updateTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Body != nil || r.UserAgent() != "Scrolls" {
			t.Fatal("unexpected request")
		}
		for name, values := range r.Header {
			if name != "User-Agent" && !(name == "Referer" && strings.HasPrefix(values[0], assets)) {
				t.Fatal("unexpected request header")
			}
		}
		m := manifest
		m.Tag, m.Revision = tag, revision
		m.Archives = append([]release.Archive(nil), m.Archives...)
		for i := range m.Archives {
			m.Archives[i].Name = strings.Replace(m.Archives[i].Name, manifest.Tag, tag, 1)
		}
		base := assets + tag + "/"
		var data []byte
		switch r.URL.String() {
		case api + "releases?per_page=100&page=1":
			data = []byte("[]")
			if tag != "" {
				data = fmt.Appendf(nil, `[{"tag_name":%q}]`, tag)
			}
		case api + "commits/tags/" + tag:
			data = fmt.Appendf(nil, `{"sha":%q}`, revision)
		case base + "manifest.json", base + "manifest.json.sig":
			data, err = json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, '\n')
			if strings.HasSuffix(r.URL.Path, ".sig") {
				data, err = key.Sign(nil, data, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
		case base + "SHA256SUMS":
			data = []byte(m.Checksums())
		case base + strings.Replace(archive.Name, manifest.Tag, tag, 1):
			packages++
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {cdn}}, Body: http.NoBody}, nil
		case cdn:
			if interrupt {
				return &http.Response{StatusCode: 200, ContentLength: archive.Size, Body: http.NoBody}, nil
			}
			data = read(archive.Name)
		default:
			t.Fatal("unexpected destination, query or platform")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
	})
	check := func(code int, expected string) {
		t.Helper()
		var out bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&out, nil))
		if got := runUpdate(ctx, []string{"--check"}, logger, &out, source); got != code ||
			!strings.Contains(out.String(), expected) || packages != 0 {
			t.Fatalf("check returned %d and requested %d packages: %s", got, packages, out.String())
		}
	}
	check(0, "Available: none")
	tag = "v1.2.2"
	check(0, "installed version is newer")
	tag = manifest.Tag
	check(0, "up to date")
	revision = strings.Repeat("b", 40)
	check(1, "different revision")
	tag = "v1.2.10"
	check(0, "Installed: v1.2.3\nAvailable: v1.2.10\nChannel: stable\nResult: update available")
	u, err := current.CheckUpdate(ctx, source, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Prepare(ctx); err == nil || !strings.Contains(err.Error(), "--version") {
		t.Fatalf("expected refusal of mislabeled executable: %v", err)
	}

	// Reuse the real v1.2.3 binary as a valid candidate for an older selection.
	older := current
	older.Installation.Tag = "v1.2.2"
	tag, revision = manifest.Tag, manifest.Revision
	u, err = older.CheckUpdate(ctx, source, "stable")
	if err != nil {
		t.Fatal(err)
	}
	interrupt = true
	if _, err := u.Prepare(ctx); err == nil {
		t.Fatal("accepted interrupted download")
	}
	interrupt = false
	prepared, err := u.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.FileHashes) != 5 || prepared.FileHashes[filepath.Base(exe)] != current.Installation.BinarySHA256 ||
		prepared.Manifest.Tag != manifest.Tag || packages != 3 {
		t.Error("unexpected prepared release")
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(current.Root, "versions")); err != nil || len(entries) != 1 {
		t.Error("staging files left behind")
	}
	if after, err := managed.Load(); err != nil || !reflect.DeepEqual(after, current) {
		t.Error("installed files or configuration changed")
	}
	if after, err := current.Inspect(ctx); err != nil || after.State != "running" || after.InstanceID != before.InstanceID || after.PID != before.PID {
		t.Fatal("update affected the running instance")
	}
}
