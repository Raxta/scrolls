package e2e

import (
	"os"
	"testing"
)

func TestI18nBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.navigation(t)
	runBrowserScript(t, s, "i18n.mjs", func(string) {})
}
