package quark

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"
)

// Opt-in smoke check. No user session is loaded, no browser is opened,
// and the short-lived authorization URL is never printed.
func TestOAuthAuthorizationPageLive(t *testing.T) {
	if os.Getenv("QUARKDAV_TEST_OAUTH_PAGE") != "1" {
		t.Skip("set QUARKDAV_TEST_OAUTH_PAGE=1 to request an unsigned-in OAuth page")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	temp := t.TempDir()
	for _, key := range []string{"APPDATA", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(key, temp)
	}
	c := NewOAuthClient(Options{})
	defer c.Close()
	stop := errors.New("page received")
	_, err := c.LoginWithOAuth(ctx, OAuthHooks{OnURL: func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil || u.Query().Get("scope") == "" {
			t.Fatal("invalid OAuth page")
		}
		t.Logf("received authorization page from %s", u.Hostname())
		return stop
	}})
	if !errors.Is(err, stop) {
		t.Fatalf("request OAuth page: %v", err)
	}
}
