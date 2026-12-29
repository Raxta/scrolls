// Build two signed local releases and a native verifier per platform.
// Run from the repository root after building web/dist. No Git input.
package main

import (
	"archive/zip"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"scrolls/internal/release"
)

var platforms = []string{"windows-amd64", "linux-amd64", "darwin-arm64"}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func write(path string, data []byte) {
	check(os.WriteFile(path, data, 0600))
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	check(err)
	return append(b, '\n')
}

func build(overlay, platform, dir, name, pkg, flags string) string {
	system, arch, _ := strings.Cut(platform, "-")
	if system == "windows" {
		name += ".exe"
	}
	file := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-overlay", overlay, "-ldflags", "-s -w "+flags, "-o", file, pkg)
	cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=0")
	cmd.Stderr = os.Stderr
	check(cmd.Run())
	return file
}

func archive(path string, files map[string]string, names []string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	check(err)
	w := zip.NewWriter(f)
	for _, name := range names {
		src := files[name]
		if src == "" {
			src = name
		}
		d, err := os.ReadFile(src)
		check(err)
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0644)
		if name == "scrolls" || name == "check" || strings.HasSuffix(name, ".exe") {
			h.SetMode(0755)
		}
		entry, err := w.CreateHeader(h)
		check(err)
		_, err = entry.Write(d)
		check(err)
	}
	check(w.Close())
	check(f.Close())
}

func main() {
	if len(os.Args) != 2 {
		panic("usage: go run ./internal/acceptance/build NEW_OUTPUT_DIRECTORY")
	}
	output := os.Args[1]
	check(os.MkdirAll(filepath.Dir(output), 0700))
	check(os.Mkdir(output, 0700))
	work, err := os.MkdirTemp("", "scrolls-kit-")
	check(err)
	defer os.RemoveAll(work)
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	check(err)
	der, err := x509.MarshalPKIXPublicKey(key.PublicKey())
	check(err)
	trust := filepath.Join(work, "trust.json")
	write(trust, encode(map[string][]byte{"current": der}))
	overlay := filepath.Join(work, "overlay.json")
	write(overlay, encode(map[string]any{"Replace": map[string]string{
		"internal/release/trust.json": trust,
		"cmd/scrolls/acceptance.go":   "internal/acceptance/testdata/offline.go",
	}}))

	files := map[string]map[string]string{}
	names := map[string][]string{}
	for _, p := range platforms {
		files[p] = map[string]string{}
	}
	for i, tag := range []string{"v1.2.3", "v1.2.4"} {
		revision := strings.Repeat([]string{"a", "b"}[i], 40)
		dir := filepath.Join(work, tag)
		check(os.Mkdir(dir, 0700))
		m := release.Manifest{Schema: 1, Tag: tag, Revision: revision, Channel: "stable", ReadMin: 1, ReadMax: 1, WriteFormat: 1}
		for _, p := range platforms {
			fmt.Println("Building", tag, p)
			exe := build(overlay, p, dir, "scrolls", "./cmd/scrolls", "-X main.version="+tag+" -X main.revision="+revision)
			bin := filepath.Base(exe)
			system, arch, _ := strings.Cut(p, "-")
			a := release.Archive{OS: system, Arch: arch, Name: "scrolls-" + tag + "-" + p + ".zip"}
			path := filepath.Join(dir, a.Name)
			archive(path, map[string]string{bin: exe}, []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md", bin})
			raw, err := os.ReadFile(path)
			check(err)
			a.Size, a.SHA256 = int64(len(raw)), fmt.Sprintf("%x", sha256.Sum256(raw))
			m.Archives = append(m.Archives, a)
		}
		data := encode(m)
		sig, err := key.Sign(nil, data, nil)
		check(err)
		write(filepath.Join(dir, "manifest.json"), data)
		write(filepath.Join(dir, "manifest.json.sig"), sig)
		write(filepath.Join(dir, "SHA256SUMS"), []byte(m.Checksums()))
		for i, p := range platforms {
			_, err := release.VerifyDownload(key.PublicKey(), tag, revision, p, dir)
			check(err)
			for _, name := range []string{"manifest.json", "manifest.json.sig", "SHA256SUMS", m.Archives[i].Name} {
				files[p][tag+"/"+name] = filepath.Join(dir, name)
				names[p] = append(names[p], tag+"/"+name)
			}
			fmt.Println(tag, p, m.Archives[i].SHA256)
		}
	}
	for _, p := range platforms {
		exe := build(overlay, p, work, "check", "./internal/acceptance", "")
		name := filepath.Base(exe)
		files[p][name] = exe
		files[p]["README.txt"] = "internal/acceptance/README.txt"
		path := filepath.Join(output, "acceptance-"+p+".zip")
		archive(path, files[p], append(names[p], name, "README.txt"))
		fmt.Println(path)
	}
}
