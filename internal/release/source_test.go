package release

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestCompareTags(t *testing.T) {
	tags := []string{"v0.0.0", "v0.0.1-rc.2", "v0.0.1-rc.10", "v0.0.1", "v0.0.10", "v0.1.0", "v0.10.0", "v2.0.0", "v10.0.0", "v100000000000000000000.0.0"}
	for i, a := range tags {
		for j, b := range tags {
			order, err := CompareTags(a, b)
			if err != nil || (order < 0) != (i < j) || (order == 0) != (i == j) {
				t.Fatalf("compare %q %q: %d, %v", a, b, order, err)
			}
		}
	}
	for _, invalid := range []string{"dev", "1.0.0", "v1.00.1", "v1.2.3-rc.0", "v1.2.3-rc.01"} {
		if _, err := CompareTags(invalid, tags[0]); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(code int, data string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data))}
}

func TestSelectRelease(t *testing.T) {
	s := Source{Transport: transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.RawQuery {
		case "per_page=100&page=1":
			return response(200, "["+strings.Repeat(`{"tag_name":"v1.2.0"},`, 99)+`{"tag_name":"v9.0.0","draft":true}]`), nil
		case "per_page=100&page=2":
			return response(200, `[{"tag_name":"v1.11.0-rc.10","prerelease":true},{"tag_name":"v1.10.0"},{"tag_name":"v1.11.0-rc.2","prerelease":true},{"tag_name":"v9.2.0-rc.1"},{"tag_name":"dev"}]`), nil
		}
		t.Fatal("unexpected release list query")
		return nil, nil
	})}
	for channel, want := range map[string]string{"stable": "v1.10.0", "rc": "v1.11.0-rc.10"} {
		if got, err := s.newestTag(t.Context(), channel); err != nil || got != want {
			t.Errorf("%s: got %q, %v", channel, got, err)
		}
	}
}

func TestUpdateSourceFailure(t *testing.T) {
	for _, code := range []int{0, 200, 302, 403, 429, 500} {
		s := Source{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "api.github.com" {
				t.Fatal("followed unexpected redirect")
			}
			if code == 0 {
				return nil, fmt.Errorf("offline: private details")
			}
			resp := response(code, "private details")
			resp.Header.Set("Location", "https://example.com/private")
			resp.Header.Set("X-RateLimit-Remaining", "0")
			return resp, nil
		})}
		_, err := s.Latest(t.Context(), "stable")
		if err == nil || strings.Contains(err.Error(), "private") ||
			((code == 403 || code == 429) && !strings.Contains(err.Error(), "rate limit")) {
			t.Fatalf("status %d: %v", code, err)
		}
	}
}

func TestArchiveInventory(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{{"../LICENSE", 0600}, {"/LICENSE", 0600}, {"LICENSE", os.ModeSymlink | 0600}, {"scrolls", 0600}} {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		for i, name := range []string{tc.name, "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md", "scrolls"} {
			h := &zip.FileHeader{Name: name}
			if i == 0 {
				h.SetMode(tc.mode)
			}
			f, err := w.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(f, name); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		a := Archive{OS: "linux", Size: int64(b.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))}
		if _, err := a.open(b.Bytes()); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
}
