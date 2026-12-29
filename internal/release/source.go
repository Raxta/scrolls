package release

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	repository = "https://api.github.com/repos/Raxta/scrolls"
	assets     = "https://github.com/Raxta/scrolls/releases/download/"
)

// Source uses the official repository and the embedded release key by default.
// Tests can supply an isolated transport and an ephemeral trust anchor.
type Source struct {
	Transport http.RoundTripper
	Key       func(tag string) (*mldsa.PublicKey, error)
}

func (s Source) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid release URL")
	}
	req.Header.Set("User-Agent", "Scrolls")
	client := http.Client{
		Timeout:   2 * time.Minute,
		Transport: s.Transport,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			// GitHub serves release downloads through a signed CDN redirect.
			if len(via) != 1 || !strings.HasPrefix(url, assets) || next.URL.Scheme != "https" ||
				next.URL.Host != "release-assets.githubusercontent.com" || next.URL.User != nil {
				return errors.New("unexpected release redirect")
			}
			return nil
		},
	}
	if client.Transport == nil {
		client.Transport = &http.Transport{DisableKeepAlives: true}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Transport diagnostics may include the temporary download URL.
		return nil, errors.New("cannot reach the official release source")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0") {
		return nil, errors.New("GitHub rate limit reached. Retry later")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub release request failed (HTTP %d)", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("release response exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit || (resp.ContentLength >= 0 && resp.ContentLength != int64(len(data))) {
		return nil, errors.New("incomplete or oversized release response")
	}
	return data, nil
}

// CompareTags orders canonical Scrolls tags. Decimal components have no
// leading zeros, so comparing lengths first avoids machine integer limits.
func CompareTags(a, b string) (int, error) {
	if !tagPattern.MatchString(a) || !tagPattern.MatchString(b) {
		return 0, errors.New("invalid release version")
	}
	parts := func(tag string) []string {
		return strings.Split(strings.Replace(tag[1:], "-rc.", ".", 1), ".")
	}
	x, y := parts(a), parts(b)
	for i := range min(len(x), len(y)) {
		if len(x[i]) != len(y[i]) {
			return cmp.Compare(len(x[i]), len(y[i])), nil
		}
		if x[i] != y[i] {
			return strings.Compare(x[i], y[i]), nil
		}
	}
	// A release without an rc component follows every rc of that base.
	return cmp.Compare(len(y), len(x)), nil
}

func (s Source) newestTag(ctx context.Context, channel string) (string, error) {
	if channel != "stable" && channel != "rc" {
		return "", errors.New("expected stable or rc channel")
	}
	const pageSize = 100
	var newest string
	for page := 1; ; page++ {
		data, err := s.get(ctx, fmt.Sprintf("%s/releases?per_page=%d&page=%d", repository, pageSize, page), 16<<20)
		if err != nil {
			return "", err
		}
		var releases []struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		if json.Unmarshal(data, &releases) != nil || releases == nil || len(releases) > pageSize {
			return "", errors.New("invalid GitHub release list")
		}
		for _, r := range releases {
			if r.Draft || !tagPattern.MatchString(r.Tag) {
				continue
			}
			if r.Prerelease != strings.Contains(r.Tag, "-rc.") || (channel == "stable" && r.Prerelease) {
				continue
			}
			if newest == "" {
				newest = r.Tag
			} else if order, _ := CompareTags(r.Tag, newest); order > 0 {
				newest = r.Tag
			}
		}
		if len(releases) < pageSize {
			return newest, nil
		}
	}
}

// Latest authenticates release metadata only. An empty tag means no eligible release.
func (s Source) Latest(ctx context.Context, channel string) (Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tag, err := s.newestTag(ctx, channel)
	if err != nil || tag == "" {
		return Manifest{}, err
	}
	trusted := s.Key
	if trusted == nil {
		trusted = TrustedKey
	}
	key, err := trusted(tag)
	if err != nil {
		return Manifest{}, err
	}
	// A release's target_commitish may be a moving branch. Resolve the tag itself.
	data, err := s.get(ctx, repository+"/commits/tags/"+tag, 16<<20)
	if err != nil {
		return Manifest{}, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if json.Unmarshal(data, &commit) != nil || !revisionPattern.MatchString(commit.SHA) {
		return Manifest{}, errors.New("cannot resolve release tag")
	}
	base := assets + tag + "/"
	data, err = s.get(ctx, base+"manifest.json", MaxManifestSize)
	if err != nil {
		return Manifest{}, err
	}
	sig, err := s.get(ctx, base+"manifest.json.sig", mldsa.MLDSA65SignatureSize)
	if err != nil {
		return Manifest{}, err
	}
	m, err := VerifyManifest(key, data, sig, tag, commit.SHA)
	if err != nil {
		return Manifest{}, err
	}
	sums, err := s.get(ctx, base+"SHA256SUMS", MaxManifestSize)
	if err != nil {
		return Manifest{}, err
	}
	if string(sums) != m.Checksums() {
		return Manifest{}, errors.New("checksum list differs from the signed manifest")
	}
	return m, nil
}

// Download opens only the selected platform from a previously verified manifest.
func (s Source) Download(ctx context.Context, m Manifest, platform string) (*zip.Reader, error) {
	a, err := m.Archive(platform)
	if err != nil {
		return nil, err
	}
	if a.Size <= 0 || a.Size > maxArchive {
		return nil, errors.New("invalid archive size")
	}
	data, err := s.get(ctx, assets+m.Tag+"/"+a.Name, a.Size)
	if err != nil {
		return nil, err
	}
	return a.open(data)
}
