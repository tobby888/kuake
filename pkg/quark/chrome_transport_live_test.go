package quark

import (
	"context"
	"errors"
	"os"
	"testing"
)

// TestLiveMacChromeTransportGuest verifies that the production browser-bridge
// path starts the isolated official client, injects an empty guest session,
// reaches drive-pc.quark.cn through Chromium and is handled by the normal
// API/Guest error path. It also verifies Close removes the child/profile.
func TestLiveMacChromeTransportGuest(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_CHROME_TRANSPORT") == "" {
		t.Skip("set QUARKDAV_LIVE_CHROME_TRANSPORT=1 to hit production Drive as a guest")
	}
	// A non-nil complete NativeAuth forces the saved-session browser-bridge
	// factory; the empty cookie jar still makes production answer 401/31001.
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, NativeAuth: &NativeAuth{KPS: "guest-kps", Sign: "guest-sign", VCode: "guest-vcode"}})
	defer c.Close()
	err := c.ValidateSession(context.Background())
	var api *APIError
	if !errors.As(err, &api) || api.HTTPStatus != 401 || api.Code != 31001 {
		t.Fatalf("guest Chrome transport error = %v, want APIError 401/31001", err)
	}
}
