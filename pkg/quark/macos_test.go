package quark_test

import (
	"context"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

// TestMacOSDesktopLoginProfile drives the complete mock login with the native
// macOS identity: QR landing page/client id/platform, native UA, public API
// parameters, cookie flush and session validation.
func TestMacOSDesktopLoginProfile(t *testing.T) {
	s := testquark.New(t)
	client, store := newMockClient(t, s, time.Minute, func(o *quark.Options) {
		o.Platform = quark.PlatformDarwin
		o.DeviceModel = "MacBook Air"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var qrRaw string
	acc, err := client.LoginWithQR(ctx, quark.LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode: func(raw string) error {
			qrRaw = raw
			return nil
		},
	})
	if err != nil {
		t.Fatalf("macOS profile LoginWithQR: %v", err)
	}
	if acc.Nickname != "测试用户" || !store.HasAuthCookie() {
		t.Fatalf("macOS profile login result: account=%+v cookies=%v", acc, store.Names())
	}

	u, err := url.Parse(qrRaw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "su.quark.cn" || u.Path != "/1_uNQL3" {
		t.Fatalf("macOS QR URL shape = %s", u.Redacted())
	}
	q := u.Query()
	if q.Get("client_id") != "640" || q.Get("platform") != "mac" {
		t.Fatalf("macOS QR identity missing: client_id=%q platform=%q", q.Get("client_id"), q.Get("platform"))
	}
	if _, ok := q["uc_param_str"]; !ok || q.Get("uc_param_str") != "" {
		t.Fatalf("macOS QR uc_param_str = %v", q["uc_param_str"])
	}
	if token := q.Get("token"); len(token) != len("qr-token-1") {
		t.Fatalf("macOS QR token length = %d", len(token))
	}
	if tid := q.Get("tid"); len(tid) != 16 || strings.Contains(tid, "-") {
		t.Fatalf("macOS QR tid = %q, want 16 hex characters", tid)
	}
	if q.Get("ssb") != "" || q.Get("uc_biz_str") != "S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0" {
		t.Fatalf("macOS QR legacy marker / uc_biz_str mismatch: ssb=%q biz=%q", q.Get("ssb"), q.Get("uc_biz_str"))
	}

	requests := s.Requests()
	count := func(method, path string) int {
		n := 0
		for _, req := range requests {
			if req.Method == method && req.Path == path {
				n++
			}
		}
		return n
	}
	for _, path := range []string{
		"/cas/ajax/getTokenForQrcodeLogin", "/cas/ajax/getServiceTicketByQrcodeToken",
		"/account/info", "/account/user_login_method_info", "/1/clouddrive/auth/pc/flush",
		"/1/clouddrive/file/sort",
	} {
		if count("GET", path) == 0 {
			t.Errorf("macOS login did not call %s; requests=%v", path, requestPaths(requests))
		}
	}

	for _, req := range requests {
		switch req.Path {
		case "/cas/ajax/getTokenForQrcodeLogin", "/cas/ajax/getServiceTicketByQrcodeToken":
			if req.Query.Get("client_id") != "640" || req.Query.Get("v") != "1.2" {
				t.Errorf("%s legacy QR parameters: %v", req.Path, req.Query)
			}
			if req.UserAgent != quark.DefaultMacUserAgent {
				t.Errorf("%s User-Agent = %q", req.Path, req.UserAgent)
			}
		case "/account/info":
			if req.Query.Get("st") == "" && (req.Query.Get("fr") != "mac" || req.Query.Get("platform") != "mac") {
				t.Errorf("macOS AccountInfo query = %v", req.Query)
			}
		case "/account/user_login_method_info":
			if req.Query.Get("fr") != "mac" || req.Query.Get("platform") != "mac" {
				t.Errorf("macOS login-method query = %v", req.Query)
			}
		case "/1/clouddrive/auth/pc/flush", "/1/clouddrive/file/sort":
			for key, want := range map[string]string{
				"pr": "qk_clouddrive", "fr": "mac", "sys": "darwin", "ve": "7.7.5.841",
				"uc_param_str": "dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt",
				"device_model": "MacBook Air",
			} {
				if got := req.Query.Get(key); got != want {
					t.Errorf("%s query %s = %q, want %q", req.Path, key, got, want)
				}
			}
			if req.UserAgent != quark.DefaultMacUserAgent {
				t.Errorf("%s User-Agent = %q", req.Path, req.UserAgent)
			}
		}
	}
	if _, err := client.AccountInfo(ctx); err != nil {
		t.Fatalf("macOS profile AccountInfo: %v", err)
	}
}

func requestPaths(requests []testquark.ReceivedRequest) []string {
	out := make([]string, 0, len(requests))
	for _, req := range requests {
		out = append(out, req.Method+" "+req.Path)
	}
	return out
}

// TestAutoProfileUsesDarwinProtocolOnMac protects the user-facing default; the
// explicit table above remains runnable on every host.
func TestAutoProfileUsesDarwinProtocolOnMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("runtime auto-selection is only macOS on darwin")
	}
	s := testquark.New(t)
	// DeviceModel override is only for deterministic assertions; Platform is
	// deliberately left at its zero value so runtime.GOOS selects the profile.
	client, store := newMockClient(t, s, time.Minute, func(o *quark.Options) {
		o.DeviceModel = "MacBook Air"
	})
	loginClient(t, client)
	if !store.HasAuthCookie() {
		t.Fatal("auto-selected macOS profile did not store auth cookies")
	}
	found := false
	for _, req := range s.Requests() {
		if req.Path == "/1/clouddrive/file/sort" {
			found = true
			if req.Query.Get("fr") != "mac" || req.Query.Get("sys") != "darwin" || req.UserAgent != quark.DefaultMacUserAgent {
				t.Fatalf("runtime auto profile sent legacy request: UA=%q query=%v", req.UserAgent, req.Query)
			}
		}
	}
	if !found {
		t.Fatal("no Drive validation request recorded")
	}
}
