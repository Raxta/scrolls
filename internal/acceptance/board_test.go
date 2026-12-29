package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestBoardRejectsInvalidCallbacks(t *testing.T) {
	fixture := httptest.NewServer(http.NotFoundHandler())
	defer fixture.Close()
	page := newBoardPage(must(url.Parse(fixture.URL)).Host, "Before update", false)
	defer page.close()
	const card = `["EX-001","Check restoration","sam"]`
	post := func(target, origin, body string) {
		t.Helper()
		req := must(http.NewRequest("POST", target, strings.NewReader(body)))
		req.Header.Set("Origin", origin)
		resp := must(http.DefaultClient.Do(req))
		resp.Body.Close()
		if resp.StatusCode < 400 || page.accepted.Load() {
			t.Fatal("invalid callback accepted")
		}
	}
	post(page.url, page.server.URL, card)
	resp := must(http.Get(page.url))
	resp.Body.Close()
	if resp.StatusCode != 200 || !page.opened.Load() {
		t.Fatal("missing check page")
	}
	post(page.url+"-stale", page.server.URL, card)
	post(page.url+"/confirmed", page.server.URL, "")
	post(page.url, "http://127.0.0.1:1", card)
	post(page.url, page.server.URL, "PASS")
	for _, field := range []string{"EX-001", "Check restoration", "sam"} {
		post(page.url, page.server.URL, strings.Replace(card, field, field+"x", 1))
	}
	select {
	case <-page.ready:
		t.Fatal("board reported ready without a matching card")
	default:
	}
}
