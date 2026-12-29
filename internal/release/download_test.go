package release

import (
	"archive/zip"
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseCheck(t *testing.T) {
	const tag = "v1.2.3-rc.1"
	revision := strings.Repeat("a", 40)
	private, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	other, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md", "scrolls"} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	content := buf.Bytes()
	for _, tc := range []string{
		"valid", "wrong platform", "wrong revision", "wrong tag", "wrong key", "missing signature",
		"bad signature", "replaced manifest", "duplicate key", "wrong channel", "duplicate platform",
		"path outside bundle", "incompatible schema", "invalid range", "missing platform", "bad checksums",
		"damaged ZIP", "truncated ZIP", "long ZIP",
	} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name string, data []byte) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			m := Manifest{Schema: 1, Tag: tag, Channel: "rc", Revision: revision, ReadMin: 1, ReadMax: 1, WriteFormat: 1}
			for _, target := range []string{"windows-amd64", "linux-amd64", "darwin-arm64"} {
				system, arch, _ := strings.Cut(target, "-")
				m.Archives = append(m.Archives, Archive{OS: system, Arch: arch, Name: "scrolls-" + tag + "-" + target + ".zip", Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content))})
			}
			name := m.Archives[1].Name
			args := []string{tag, revision, "linux-amd64"}
			archive := bytes.Clone(content)
			signingKey := private
			switch tc {
			case "wrong platform":
				args[2] = "windows-amd64"
			case "wrong revision":
				args[1] = strings.Repeat("b", 40)
			case "wrong tag":
				args[0] = "v1.2.3"
			case "wrong key":
				signingKey = other
			case "wrong channel":
				m.Channel = "stable"
			case "duplicate platform":
				m.Archives[2] = m.Archives[1]
			case "path outside bundle":
				m.Archives[1].Name = "../" + name
			case "incompatible schema":
				m.Schema = 2
			case "invalid range":
				m.ReadMin = 2
			case "missing platform":
				m.Archives = m.Archives[:2]
			case "damaged ZIP":
				archive[0] ^= 1
			case "truncated ZIP":
				archive = archive[:len(archive)-1]
			case "long ZIP":
				archive = append(archive, 0)
			}
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, '\n')
			if tc == "duplicate key" {
				data = bytes.Replace(data, []byte("{"), []byte("{\"schema\":1,"), 1)
			}
			sig, err := signingKey.Sign(nil, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "replaced manifest" {
				data = bytes.Replace(data, []byte("\"read_max\":1"), []byte("\"read_max\":2"), 1)
			}
			if tc == "bad signature" {
				sig[0] ^= 1
			}
			if tc != "missing signature" {
				write("manifest.json.sig", sig)
			}
			sums := m.Checksums()
			if tc == "bad checksums" {
				sums += "extra\n"
			}
			write("SHA256SUMS", []byte(sums))
			write("manifest.json", data)
			write(name, archive)
			before, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			files, err := VerifyDownload(private.PublicKey(), args[0], args[1], args[2], dir)
			if (err == nil) != (tc == "valid") || (err == nil && len(files) != 5) {
				t.Fatalf("unexpected result: %v", err)
			}
			after, err := os.ReadDir(dir)
			if err != nil || len(after) != len(before) {
				t.Fatal("verification changed the download directory")
			}
		})
	}
}
