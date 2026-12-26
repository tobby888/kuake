package dav_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kuake/quarkdav/internal/dav"
)

func TestValidateListen(t *testing.T) {
	for _, addr := range []string{"localhost:8080", "127.0.0.1:0", "127.0.0.2:1234", "[::1]:1", "[::ffff:127.0.0.1]:1234"} {
		if err := dav.ValidateListen(addr, "", "", dav.DownloadRelay); err != nil {
			t.Errorf("%s: unexpected local relay error: %v", addr, err)
		}
		if err := dav.ValidateListen(addr, "viewer", "pass", dav.DownloadRedirect); err == nil {
			t.Errorf("%s: accepted local redirect", addr)
		}
	}
	for _, addr := range []string{"10.0.0.1:8000", "172.31.255.254:8080", "192.168.1.1:65535", "[fd42::1]:8080"} {
		for _, mode := range []dav.DownloadMode{dav.DownloadRelay, dav.DownloadRedirect} {
			if err := dav.ValidateListen(addr, "viewer", "pass", mode); err != nil {
				t.Errorf("%s: unexpected authenticated %s error: %v", addr, mode, err)
			}
			for _, creds := range [][2]string{{"", ""}, {"", "pass"}, {"viewer", ""}, {"viewer", " "}, {"a:b", "pass"}} {
				if err := dav.ValidateListen(addr, creds[0], creds[1], mode); err == nil {
					t.Errorf("%s: accepted invalid credentials in %s mode", addr, mode)
				}
			}
		}
	}
	for _, addr := range []string{
		"", ":8080", "0.0.0.0:8080", "[::]:8080", "*:8080", "8.8.8.8:8080", "172.32.0.1:8080",
		"[2001:db8::1]:8080", "[::ffff:8.8.8.8]:8080", "localhost.example:8080", "lan.test:8080",
		"localhost:http", "127.0.0.1:-1", "localhost:65536", "localhost:", "localhost",
	} {
		if err := dav.ValidateListen(addr, "viewer", "pass", dav.DownloadRelay); err == nil {
			t.Errorf("accepted forbidden or invalid listener %q", addr)
		}
	}
	if dav.ValidateListen("127.0.0.1:8080", "viewer", "", dav.DownloadRelay) == nil {
		t.Error("accepted incomplete local credentials")
	}
}

func TestPeerGuardPrecedesAuthAndIgnoresForwardingHeaders(t *testing.T) {
	e := newEnv(t, true, true)
	check := func(peer, forwarded string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", forwarded)
		r.Header.Set("X-Real-IP", forwarded)
		w := httptest.NewRecorder()
		e.handler.ServeHTTP(w, r)
		if w.Code != want || (want == http.StatusForbidden && w.Header().Get("WWW-Authenticate") != "") {
			t.Errorf("peer %q got %d and %v, want %d", peer, w.Code, w.Header(), want)
		}
	}
	for _, peer := range []string{"8.8.8.8:8443", "[2001:db8::1]:9000", "[::ffff:8.8.8.8]:80", "", "not-an-ip:44"} {
		check(peer, "127.0.0.1", http.StatusForbidden)
	}
	for _, peer := range []string{"127.0.0.1:80", "[::1]:1", "[::ffff:192.168.0.3]:2", "172.17.0.5:404", "[fd10::1]:443"} {
		check(peer, "8.8.8.8", http.StatusUnauthorized)
	}
}
