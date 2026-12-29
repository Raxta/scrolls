package release

import (
	"crypto/mldsa"
	"crypto/x509"
	"encoding/json"
	"testing"
)

func TestTransition(t *testing.T) {
	der := func(params mldsa.Parameters) (*mldsa.PublicKey, []byte) {
		sk, err := mldsa.GenerateKey(params)
		if err != nil {
			t.Fatal(err)
		}
		data, err := x509.MarshalPKIXPublicKey(sk.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		return sk.PublicKey(), data
	}
	next, nextDER := der(mldsa.MLDSA65())
	old, oldDER := der(mldsa.MLDSA65())
	_, wrongDER := der(mldsa.MLDSA44())
	ring := func(current, previous []byte, tag string) string {
		data, err := json.Marshal(map[string]any{"current": current, "previous": previous, "transition": tag})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, bad := range []string{"{}", ring(wrongDER, nil, ""), ring(nextDER, nil, "v1.0.0"), ring(nextDER, oldDER, ""), ring(nextDER, nextDER, "v1.0.0")} {
		if _, err := keyForTag(bad, "v1.0.0"); err == nil {
			t.Fatal("accepted invalid trust configuration")
		}
	}
	for tag, want := range map[string]*mldsa.PublicKey{"v1.0.0": old, "v1.0.0-rc.1": next, "v1.0.1": next} {
		key, err := keyForTag(ring(nextDER, oldDER, "v1.0.0"), tag)
		if err != nil || !want.Equal(key) {
			t.Fatalf("wrong key on %s: %v", tag, err)
		}
	}
}
