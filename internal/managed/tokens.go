package managed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
)

type tokenPair struct {
	Schema  int    `json:"schema"`
	Harness string `json:"harness_token"`
	Agent   string `json:"agent_token"`
}

func checkedPair(h, a string) (tokenPair, error) {
	if !validHeaderToken(h) || !validHeaderToken(a) {
		return tokenPair{}, errors.New("MCP tokens must be valid UTF-8 and usable in HTTP headers")
	}
	h, a = strings.TrimSpace(h), strings.TrimSpace(a)
	if h == "" || a == "" || h == a {
		return tokenPair{}, errors.New("provide two different, nonempty MCP tokens")
	}
	return tokenPair{Schema: 1, Harness: h, Agent: a}, nil
}

func validHeaderToken(token string) bool {
	// net/http rejects ASCII control bytes except horizontal tab. Check
	// before trimming so invalid bytes cannot disappear at either end.
	for i := 0; i < len(token); i++ {
		if b := token[i]; b == 0x7f || (b < 0x20 && b != '\t') {
			return false
		}
	}
	return utf8.ValidString(token)
}

// PromptToken never falls back to echoed or redirected input.
func PromptToken(role string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("hidden token input requires a terminal")
	}
	fmt.Fprintf(os.Stderr, "%s MCP token (hidden): ", role)
	data, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	defer clear(data)
	if err != nil {
		return "", errors.New("hidden token input failed")
	}
	return string(data), nil
}

func (c Current) tokens(replace bool, lookup config.LookupEnvFunc, prompt func(string) (string, error)) (tokenPair, error) {
	if !replace && lookup != nil {
		h, hasH := lookup(config.EnvHarnessToken)
		a, hasA := lookup(config.EnvAgentToken)
		if hasH || hasA {
			if !hasH || !hasA {
				return tokenPair{}, errors.New("set both MCP token variables or clear both")
			}
			return checkedPair(h, a)
		}
	}

	dir := filepath.Join(c.Root, "config")
	if err := ensurePrivateDir(dir, false); err != nil {
		return tokenPair{}, err
	}
	path := filepath.Join(dir, "tokens.json")
	var saved tokenPair
	err := readRecord(path, &saved)
	exists := err == nil
	if exists {
		if saved.Schema != 1 {
			return tokenPair{}, errors.New("unknown token file schema")
		}
		if !replace {
			return checkedPair(saved.Harness, saved.Agent)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		// A JSON decoding error can include part of the input.
		return tokenPair{}, errors.New("cannot read private tokens.json. Check file permissions and contents")
	}

	if prompt == nil {
		return tokenPair{}, errors.New("set both MCP token variables or start from a terminal")
	}
	lock, err := datalock.Acquire(c.Profile.DataDir)
	if err != nil {
		return tokenPair{}, err
	}
	defer lock.Close()
	h, err := prompt("Harness")
	if err != nil {
		return tokenPair{}, errors.New("hidden Harness token input failed. Use a terminal")
	}
	a, err := prompt("Agent")
	if err != nil {
		return tokenPair{}, errors.New("hidden Agent token input failed. Use a terminal")
	}
	pair, err := checkedPair(h, a)
	if err != nil {
		return tokenPair{}, err
	}
	if err := ensurePrivateDir(dir, false); err != nil {
		return tokenPair{}, err
	}
	if exists {
		data, err := json.Marshal(pair)
		if err != nil {
			return tokenPair{}, errors.New("cannot encode private tokens")
		}
		if err := publishWith(path, bytes.NewReader(data), 0o600, "", os.Rename); err != nil {
			return tokenPair{}, err
		}
	} else if err := writeRecord(path, pair); err != nil {
		return tokenPair{}, err
	}
	return pair, nil
}
