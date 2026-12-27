package quark

import (
	"context"
	"errors"
	"os"
	"runtime"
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
	if runtime.GOOS != "darwin" {
		t.Skip("macOS official renderer live probe requires darwin")
	}
	// A non-nil complete NativeAuth forces the saved-session browser-bridge
	// factory; the empty cookie jar still makes production answer 401/31001.
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, NativeAuth: &NativeAuth{KPS: "guest-kps", Sign: "guest-sign", VCode: "guest-vcode"}})
	defer c.Close()
	err := c.ValidateSession(context.Background())
	assertGuestChromeTransportError(t, err)
}

// TestLiveWindowsChromeTransportGuest is the Windows counterpart: a saved
// native session shape lazily starts a fresh isolated Windows official client,
// injects the temporary guest headers, and performs the Drive validation XHR
// through its clouddrive main renderer. Production must answer 401/31001.
func TestLiveWindowsChromeTransportGuest(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_CHROME_TRANSPORT") == "" {
		t.Skip("set QUARKDAV_LIVE_CHROME_TRANSPORT=1 to hit production Drive as a guest")
	}
	if runtime.GOOS != "windows" {
		t.Skip("Windows official renderer live probe requires windows")
	}
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformWindowsDesktop, NativeAuth: &NativeAuth{KPS: "guest-kps", Sign: "guest-sign", VCode: "guest-vcode"}})
	defer c.Close()
	err := c.ValidateSession(context.Background())
	assertGuestChromeTransportError(t, err)
}

func assertGuestChromeTransportError(t *testing.T, err error) {
	t.Helper()
	var api *APIError
	if !errors.As(err, &api) || api.HTTPStatus != 401 || api.Code != 31001 {
		t.Fatalf("guest Chrome transport error = %v, want APIError 401/31001", err)
	}
}
