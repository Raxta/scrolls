// Package release authenticates Scrolls release metadata before any ZIP is opened.
package release

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const MaxManifestSize = 16 << 10

type Manifest struct {
	Schema      int       `json:"schema"`
	Tag         string    `json:"tag"`
	Channel     string    `json:"channel"`
	Revision    string    `json:"revision"`
	ReadMin     int       `json:"read_min"`
	ReadMax     int       `json:"read_max"`
	WriteFormat int       `json:"write_format"`
	Archives    []Archive `json:"archives"`
}

type Archive struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var tagPattern = regexp.MustCompile("^v(0|[1-9][0-9]*)[.](0|[1-9][0-9]*)[.](0|[1-9][0-9]*)(-rc[.][1-9][0-9]*)?$")
var revisionPattern = regexp.MustCompile("^[0-9a-f]{40}$")
var digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")

// VerifyManifest authenticates the exact bytes, including the final LF.
func VerifyManifest(key *mldsa.PublicKey, data, sig []byte, tag, revision string) (Manifest, error) {
	if key == nil || key.Parameters() != mldsa.MLDSA65() || len(data) > MaxManifestSize ||
		mldsa.Verify(key, data, sig, nil) != nil {
		return Manifest{}, errors.New("invalid release manifest or signature")
	}

	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, err
	}
	// The packager emits a single encoding. Reject duplicate, unknown and
	// case-insensitive field names that different parsers may interpret differently.
	expected, err := json.Marshal(m)
	if err != nil || !bytes.Equal(data, append(expected, '\n')) || m.Schema != 1 {
		return Manifest{}, errors.New("unsupported release manifest encoding or schema")
	}
	channel := "stable"
	if strings.Contains(tag, "-rc.") {
		channel = "rc"
	}
	if !tagPattern.MatchString(tag) || !revisionPattern.MatchString(revision) ||
		m.Tag != tag || m.Revision != revision || m.Channel != channel {
		return Manifest{}, errors.New("unexpected release tag, revision or channel")
	}
	if m.ReadMin <= 0 || m.WriteFormat < m.ReadMin || m.WriteFormat > m.ReadMax {
		return Manifest{}, errors.New("invalid data compatibility range")
	}
	platforms := [...]string{"windows-amd64", "linux-amd64", "darwin-arm64"}
	if len(m.Archives) != len(platforms) {
		return Manifest{}, errors.New("incomplete platform set")
	}
	for i, platform := range platforms {
		a := m.Archives[i]
		system, arch, _ := strings.Cut(platform, "-")
		if a.OS != system || a.Arch != arch || a.Name != "scrolls-"+tag+"-"+platform+".zip" ||
			a.Size <= 0 || !digestPattern.MatchString(a.SHA256) {
			return Manifest{}, fmt.Errorf("invalid archive metadata for %s", platform)
		}
	}
	return m, nil
}

// Archive selects exactly one platform from a verified manifest.
func (m Manifest) Archive(platform string) (Archive, error) {
	for _, a := range m.Archives {
		if a.OS+"-"+a.Arch == platform {
			return a, nil
		}
	}
	return Archive{}, errors.New("unsupported release platform")
}

func (m Manifest) Checksums() string {
	var sums strings.Builder
	for _, a := range m.Archives {
		fmt.Fprintf(&sums, "%s  %s\n", a.SHA256, a.Name)
	}
	return sums.String()
}

// Verify checks the bytes of the selected ZIP without executing or extracting it.
func (a Archive) Verify(name string, r io.Reader) error {
	if name != a.Name {
		return errors.New("unexpected archive name")
	}
	h := sha256.New()
	if _, err := io.CopyN(h, r, a.Size); err != nil {
		return fmt.Errorf("incomplete archive: %w", err)
	}
	if n, err := io.CopyN(io.Discard, r, 1); n != 0 || err != io.EOF {
		return errors.New("unexpected archive length")
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return errors.New("archive checksum mismatch")
	}
	return nil
}
