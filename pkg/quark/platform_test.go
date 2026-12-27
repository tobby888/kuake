package quark

import (
	"net/url"
	"runtime"
	"strings"
	"testing"
)

func TestDesktopProfilesSelectIndependentProtocols(t *testing.T) {
	windows := newDesktopProfile(PlatformWindows)
	if windows.userAgent != DefaultUserAgent || windows.drivePR != "ucpro" || windows.driveFR != "pc" {
		t.Fatalf("legacy profile changed: %+v", windows)
	}
	q := url.Values{}
	windows.applyDriveDefaults(q)
	if got, want := q.Encode(), "fr=pc&pr=ucpro&uc_param_str="; got != want {
		t.Fatalf("legacy drive defaults = %q, want %q", got, want)
	}
	if windows.qrClientID != "532" || windows.qrURL != "https://su.quark.cn/4_eMHBJ" || !windows.qrLegacy {
		t.Fatalf("legacy QR profile changed: %+v", windows)
	}

	mac := newDesktopProfile(PlatformDarwin)
	if mac.userAgent != DefaultMacUserAgent {
		t.Fatalf("darwin User-Agent = %q", mac.userAgent)
	}
	for _, marker := range []string{
		"Macintosh; Intel Mac OS X 10_15_7", "Chrome/130.0.0.0",
		"QuarkPC/7.7.5.841", "QuarkCloudDrivePC/7.7.5.841",
		"quark-cloud-drive/2.5.40",
	} {
		if !strings.Contains(mac.userAgent, marker) {
			t.Errorf("darwin User-Agent missing %q: %s", marker, mac.userAgent)
		}
	}
	if strings.Contains(mac.userAgent, "Channel/") || strings.HasSuffix(mac.userAgent, "pckk_other_ch") {
		t.Errorf("darwin API User-Agent must match the captured renderer without Channel suffix: %s", mac.userAgent)
	}
	q = url.Values{"pdir_fid": {"0"}, "fr": {"override"}}
	mac.applyDriveDefaults(q)
	want := map[string]string{
		"pdir_fid": "0", "pr": "qk_clouddrive", "fr": "override", "sys": "darwin",
		"ve": "7.7.5.841", "uc_param_str": macOSUCorParamString, "device_model": mac.deviceName,
	}
	if mac.deviceName == "" {
		t.Fatal("darwin device_model fallback is empty")
	}
	for key, value := range want {
		if got := q.Get(key); got != value {
			t.Errorf("darwin query %s = %q, want %q", key, got, value)
		}
	}
	if mac.qrClientID != "640" || mac.qrURL != "https://su.quark.cn/1_uNQL3" || mac.qrPlatform != "mac" || mac.qrLegacy {
		t.Fatalf("darwin QR profile = %+v", mac)
	}
	if mac.accountFR != "mac" || mac.accountPlatform != "mac" {
		t.Fatalf("darwin account profile = %+v", mac)
	}

	winNative := newDesktopProfile(PlatformWindowsDesktop)
	if winNative.userAgent != DefaultWindowsDesktopUserAgent {
		t.Fatalf("Windows desktop User-Agent = %q", winNative.userAgent)
	}
	for _, marker := range []string{
		"Windows NT 10.0; Win64; x64", "Chrome/144.0.0.0",
		"QuarkPC/7.7.5.1119", "quark-cloud-drive/2.5.40",
	} {
		if !strings.Contains(winNative.userAgent, marker) {
			t.Errorf("Windows desktop User-Agent missing %q: %s", marker, winNative.userAgent)
		}
	}
	if strings.Contains(winNative.userAgent, "Channel/") || winNative.qrLegacy || winNative.qrPlatform != "win" {
		t.Fatalf("Windows desktop profile identity = %+v", winNative)
	}
	q = url.Values{"pdir_fid": {"0"}}
	winNative.applyDriveDefaults(q)
	for key, want := range map[string]string{
		"pdir_fid": "0", "pr": "ucpro", "fr": "win", "sys": "win32", "ve": "7.7.5.1119",
		"uc_param_str": macOSUCorParamString, "device_model": winNative.deviceName,
	} {
		if got := q.Get(key); got != want {
			t.Errorf("Windows desktop query %s = %q, want %q", key, got, want)
		}
	}
	if winNative.deviceName == "" {
		t.Fatal("Windows desktop device_model fallback is empty")
	}
	if winNative.qrClientID != "533" || winNative.qrURL != "https://su.quark.cn/8_iWD15" ||
		winNative.accountFR != "win" || winNative.accountPlatform != "win" ||
		winNative.rendererPlatform != "windows" || !winNative.rendererHeaders || !winNative.axiosEncoding {
		t.Fatalf("Windows desktop QR/account profile = %+v", winNative)
	}
}

func TestNewClientResolvesPlatformDefaultsAndOverrides(t *testing.T) {
	auto := NewClient(nil, Options{})
	wantUA := DefaultUserAgent
	wantQR := legacyQRClientID
	switch runtime.GOOS {
	case "darwin":
		wantUA = DefaultMacUserAgent
		wantQR = desktopQRClientID
	case "windows":
		wantUA = DefaultWindowsDesktopUserAgent
		wantQR = windowsDesktopQRClientID
	}
	if auto.opts.UserAgent != wantUA || auto.profile.qrClientID != wantQR {
		t.Fatalf("auto profile: UA=%q QR client=%q", auto.opts.UserAgent, auto.profile.qrClientID)
	}

	// Explicit selection must work independently of the host OS, and caller
	// overrides must win over the profile's defaults.
	mac := NewClient(nil, Options{
		Platform: PlatformDarwin, UserAgent: "custom-UA", DeviceModel: "TestMac,1",
	})
	if mac.opts.UserAgent != "custom-UA" || mac.profile.driveFR != "mac" || mac.profile.deviceName != "TestMac,1" {
		t.Fatalf("explicit overrides not applied: opts=%+v profile=%+v", mac.opts, mac.profile)
	}
	q := url.Values{"device_model": {"caller-model"}}
	mac.profile.applyDriveDefaults(q)
	if q.Get("device_model") != "caller-model" {
		t.Fatalf("explicit per-request device_model overwritten: %q", q.Get("device_model"))
	}
	legacy := NewClient(nil, Options{Platform: PlatformWindows})
	if legacy.opts.UserAgent != DefaultUserAgent || legacy.profile.driveFR != "pc" || legacy.profile.qrLegacy != true {
		t.Fatalf("explicit legacy profile = %+v", legacy.profile)
	}
	windows := NewClient(nil, Options{Platform: PlatformWindowsDesktop, UserAgent: "custom-Win-UA", DeviceModel: "TestPC,1"})
	if windows.opts.UserAgent != "custom-Win-UA" || windows.profile.driveFR != "win" ||
		windows.profile.driveSys != "win32" || windows.profile.deviceName != "TestPC,1" {
		t.Fatalf("explicit Windows desktop profile = %+v", windows.profile)
	}
}
