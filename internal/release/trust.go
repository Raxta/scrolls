package release

import (
	"crypto/mldsa"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"errors"
)

// An unprovisioned checkout can build and run portable development servers.
// Release packaging and installation require an independently reviewed key.
//
//go:embed trust.json
var trust string

func TrustedKey(tag string) (*mldsa.PublicKey, error) {
	return keyForTag(trust, tag)
}

func keyForTag(config, tag string) (*mldsa.PublicKey, error) {
	var keys struct {
		Current    []byte `json:"current"`
		Previous   []byte `json:"previous"`
		Transition string `json:"transition"`
	}
	if json.Unmarshal([]byte(config), &keys) != nil || !tagPattern.MatchString(tag) {
		return nil, errors.New("invalid release tag or trust configuration")
	}
	current, err := publicKey(keys.Current)
	if err != nil {
		return nil, err
	}
	if keys.Transition != "" || keys.Previous != nil {
		previous, err := publicKey(keys.Previous)
		if err != nil || !tagPattern.MatchString(keys.Transition) || current.Equal(previous) {
			return nil, errors.New("invalid release key transition")
		}
		// Only this bridge release is signed by the previous key. The
		// installed copy already trusts the new key for every later tag.
		if tag == keys.Transition {
			return previous, nil
		}
	}
	return current, nil
}

func publicKey(der []byte) (*mldsa.PublicKey, error) {
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(*mldsa.PublicKey)
	if err != nil || !ok || key.Parameters() != mldsa.MLDSA65() {
		return nil, errors.New("missing or invalid ML-DSA-65 release public key")
	}
	return key, nil
}
