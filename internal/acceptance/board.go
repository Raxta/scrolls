package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"time"
)

func chromeArgs(system, profile, page string) []string {
	args := []string{"--headless", "--disable-background-networking", "--disable-extensions",
		"--no-first-run", "--no-default-browser-check", "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--user-data-dir=" + profile}
	if system == "darwin" {
		// As in Playwright, keep the test profile out of the login keychain.
		args = append(args, "--use-mock-keychain")
	}
	return append(args, "--dump-dom", page)
}

// Only fixed diagnostics belong in result.txt. Process errors may contain
// local paths, and Chrome's own stderr can include profile information.
func chromeFailure(ctx context.Context, err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "Chrome timed out"
	case errors.Is(err, exec.ErrWaitDelay):
		return "Chrome output did not close"
	case errors.As(err, &exit):
		if exit.ExitCode() == -1 {
			return "Chrome terminated by a signal"
		}
		return "Chrome exited with a nonzero status"
	default:
		return "Chrome could not run"
	}
}

type boardPage struct {
	server                      *httptest.Server
	url                         string
	opened, accepted, confirmed atomic.Bool
	ready                       chan struct{}
}

// A new loopback origin and callback path prevent a previous tab from
// satisfying a later check. Only relay GET requests to the fixture.
func newBoardPage(addr, phase string, headless bool) *boardPage {
	p := &boardPage{ready: make(chan struct{})}
	path := "/check/" + rand.Text()
	proxy := httputil.NewSingleHostReverseProxy(must(url.Parse("http://" + addr)))
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	mux := http.NewServeMux()
	mux.Handle("GET /", proxy)
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		p.opened.Store(true)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		hold := ""
		if headless {
			hold = `<img hidden alt="" src="` + path + `/wait">`
		}
		fmt.Fprintf(w, boardHTML, html.EscapeString(phase), hold)
	})
	// Chrome dumps the DOM at page load. Hold that event until the
	// browser reports the rendered card, even with outstanding SSE.
	if headless {
		mux.HandleFunc("GET "+path+"/wait", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-p.ready:
			case <-time.After(15 * time.Second):
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("POST "+path, p.receive)
	// Give the browser time to receive the validation response and
	// finish updating the page before closing the loopback server.
	mux.HandleFunc("POST "+path+"/confirmed", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+r.Host || !p.accepted.Load() || !p.confirmed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		close(p.ready)
	})
	p.server = httptest.NewServer(mux)
	p.url = p.server.URL + path
	return p
}

func (p *boardPage) receive(w http.ResponseWriter, r *http.Request) {
	var text []string
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || !p.opened.Load() || r.Header.Get("Origin") != "http://"+r.Host ||
		json.Unmarshal(body, &text) != nil || !slices.Contains(text, "EX-001") ||
		!slices.Contains(text, "Check restoration") || !slices.Contains(text, "sam") ||
		!p.accepted.CompareAndSwap(false, true) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *boardPage) close() {
	p.server.CloseClientConnections()
	p.server.Close()
}

// Keep the local fallback URL on stderr. The report contains no URLs,
// temporary paths or browser output.
func (p *boardPage) safari(ctx context.Context, phase string) {
	fmt.Fprintln(os.Stderr, phase, "— if Safari does not open, open this URL locally:", p.url)
	launch, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := exec.CommandContext(launch, "/usr/bin/open", "-a", "Safari", p.url).Run()
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Safari launch failed. Open the URL above in Safari.")
	}
	select {
	case <-p.ready:
		return
	case <-ctx.Done():
		if !p.opened.Load() {
			boardFailure(phase, "Safari did not open the local check page")
		}
		boardFailure(phase, "Safari did not confirm the rendered ticket before timeout")
	}
}

func boardFailure(phase, reason string) {
	fmt.Print(phase, " — ", reason, " ... ")
	panic(reason)
}

func (t trial) board(phase string) {
	chrome := os.Getenv("SCROLLS_BROWSER")
	safari := runtime.GOOS == "darwin" && chrome == ""
	timeout := 30 * time.Second
	if safari {
		timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(t.ctx, timeout)
	defer cancel()
	page := newBoardPage(t.addr, phase, !safari)
	defer page.close()
	if safari {
		page.safari(ctx, phase)
		return
	}
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
		if runtime.GOOS == "windows" {
			chrome = filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe")
		}
	}
	require(filepath.IsAbs(chrome), "set SCROLLS_BROWSER to an absolute Chrome path")
	profile := must(os.MkdirTemp(t.work, "chrome-"))
	cmd := exec.CommandContext(ctx, chrome, chromeArgs(runtime.GOOS, profile, page.url)...)
	cmd.WaitDelay = 5 * time.Second
	data, err := cmd.Output()
	if err != nil {
		boardFailure(phase, chromeFailure(ctx, err))
	}
	if !page.confirmed.Load() || !bytes.Contains(data, []byte("<title>Ready</title>")) {
		boardFailure(phase, "Chrome did not render the expected board card")
	}
}

const boardHTML = `<!doctype html>
<meta charset="utf-8"><title>Scrolls board check</title>
<style>body{font:17px system-ui;margin:28px}iframe{border:0;width:96vw;height:76vh}</style>
<h1>Scrolls · %s</h1><p id="state">Checking the board. Please keep this tab open.</p>
<iframe id="board" title="Scrolls" src="/tickets?project=accept&amp;view=kanban"></iframe>
%s<script>
const frame = document.querySelector('#board')
const state = document.querySelector('#state')
const stop = message => {
  clearInterval(timer)
  clearTimeout(limit)
  frame.remove()
  state.textContent = message
}
const limit = setTimeout(() => stop('Ticket not found. Return to Terminal.'), 35000)
const timer = setInterval(async () => {
  const link = frame.contentDocument?.querySelector('article [data-ticket-focus="accept:ticket:EX-001"]')
  const card = link?.closest('article')
  if (!card || !card.getClientRects().length) return
  const text = [...card.querySelectorAll('a, div, span')]
    .filter(node => !node.children.length && node.getClientRects().length)
    .map(node => node.innerText.trim())
  if (!['EX-001', 'Check restoration', 'sam'].every(field => text.includes(field))) return
  stop('Confirming the result. Please keep this tab open.')
  try {
    const response = await fetch(location.pathname, { method: 'POST', body: JSON.stringify(text) })
    if (!response.ok) throw Error()
    document.title = 'Ready'
    if (!navigator.sendBeacon(location.pathname + '/confirmed')) throw Error()
    state.textContent = 'The board displayed EX-001, Check restoration, assigned to sam. You can close this tab.'
  } catch {
    state.textContent = 'Could not confirm the result. Return to Terminal.'
  }
}, 100)
</script>`
