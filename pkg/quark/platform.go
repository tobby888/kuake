package quark

import (
	"context"
	"encoding/json"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// PlatformProfile selects the desktop protocol spoken by a Client.
//
// The original Windows/ web profile remains the default outside macOS. The
// darwin profile follows the native macOS Cloud Drive client and must not be
// mixed with the legacy Windows profile: the login QR, User-Agent and common
// request parameters all identify the same desktop platform.
type PlatformProfile string

const (
	// PlatformAuto uses the macOS desktop profile on darwin, the Windows
	// 7.7.5.1119 desktop profile on windows, and the original legacy profile
	// everywhere else.
	PlatformAuto PlatformProfile = ""
	// PlatformWindows selects the original Windows/web protocol. It is kept
	// for legacy sessions, diagnostics, and protocol regression tests.
	PlatformWindows PlatformProfile = "windows"
	// PlatformWindowsDesktop selects the current Windows desktop Cloud Drive
	// protocol observed from the installed official 7.7.5.1119 client: renderer
	// UA/hints, ucpro/win/win32 parameters and the 8_iWD15 / client_id=533 QR.
	PlatformWindowsDesktop PlatformProfile = "windows-desktop"
	// PlatformDarwin selects the native macOS desktop protocol. It is also
	// useful in tests on other hosts; DeviceModel overrides hardware detection.
	PlatformDarwin PlatformProfile = "darwin"

	// macOSDesktopVersion is the QuarkCloudDrive build installed at
	// /Applications/QuarkCloudDrive.app during the protocol inspection.
	macOSDesktopVersion = "7.7.5.841"
	// macOSUCorParamString is the full public-parameter set sent by both the
	// official macOS and Windows desktop renderers. The name is kept for
	// compatibility with the original macOS adaptation tests.
	macOSUCorParamString = "dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt"
	// macOSChromeVersion is the Chromium version observed in the official
	// macOS client (7.7.5.841). It intentionally differs from the historical
	// Windows Chrome/144 User-Agent.
	macOSChromeVersion = "130.0.0.0"
	// Windows desktop constants captured from the official Windows
	// 7.7.5.1119 main renderer in an isolated profile.
	windowsDesktopVersion = "7.7.5.1119"
	windowsChromeVersion  = "144.0.0.0"
	// desktopQRScanURL is the current Cloud Drive desktop scan landing page.
	// The legacy web flow used https://su.quark.cn/4_eMHBJ instead.
	desktopQRScanURL  = "https://su.quark.cn/1_uNQL3"
	desktopQRClientID = "640"
	// The installed Windows 7.7.5.1119 main renderer keeps LoginConfig's
	// non-CloudDrive branch: scanUrl 8_iWD15, client_id 533, platform=win.
	windowsDesktopQRScanURL  = "https://su.quark.cn/8_iWD15"
	windowsDesktopQRClientID = "533"
	legacyQRScanURL          = "https://su.quark.cn/4_eMHBJ"
	legacyQRClientID         = "532"
	qrVersion                = "1.2"
	qrBizString              = "S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0"
)

// DefaultWindowsUserAgent is an alias for the historical legacy Windows UA
// (DefaultUserAgent). The current Windows desktop default is
// DefaultWindowsDesktopUserAgent; PlatformWindows explicitly pins the legacy
// identity.
const DefaultWindowsUserAgent = DefaultUserAgent

// DefaultMacUserAgent is the exact User-Agent observed on the wire for
// first-party XHR/API requests from the official macOS Cloud Drive renderer.
// It carries QuarkPC, QuarkCloudDrivePC and quark-cloud-drive/2.5.40 and has
// NO Channel/pckk_other_ch suffix. main.js generateUserAgentForFusionWindow()
// can append Channel for separate fusion windows and session UA overrides,
// but the verified clouddrive renderer API request (both its own axios call
// and a probe XHR) used this unsuffixed value. Window User-Agent overrides
// were not present on the requests captured through CDP
// Network.requestWillBeSentExtraInfo. Options.UserAgent can override it.
const DefaultMacUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + macOSChromeVersion + " Safari/537.36 QuarkPC/" + macOSDesktopVersion + " QuarkCloudDrivePC/" + macOSDesktopVersion + " quark-cloud-drive/2.5.40"

// DefaultWindowsDesktopUserAgent is the exact renderer UA captured from the
// installed Windows 7.7.5.1119 official client's clouddrive main target. It
// uses Chrome/144.0.0.0 and no Channel suffix. DefaultUserAgent remains the
// historical Channel/pckk_other_ch value used by the explicit legacy profile
// and download compatibility tests.
const DefaultWindowsDesktopUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + windowsChromeVersion + " Safari/537.36 QuarkPC/" + windowsDesktopVersion + " quark-cloud-drive/2.5.40"

// Chromium client-hint and Fetch Metadata values observed on the official
// macOS renderer's first-party API requests through CDP. They are not optional
// decorations: together with the unsuffixed UA and the absence of
// Origin/Referer, they make the Go request match the renderer's browser
// envelope that passed the service's safe filter.
const (
	macSecCHUA         = `"Not?A_Brand";v="99", "Chromium";v="130"`
	macSecCHUAMobile   = "?0"
	macSecCHUAPlatform = `"macOS"`
	macAcceptLanguage  = "zh-CN,zh;q=0.9"
	macSecFetchSite    = "same-site"
	macSecFetchMode    = "cors"
	macSecFetchDest    = "empty"
	// Windows official 7.7.5.1119 (Chromium 144) captured values. The header
	// names and Fetch Metadata values are shared with macOS; the client hint
	// brand/version and platform differ.
	winSecCHUA         = `"Not(A:Brand";v="8", "Chromium";v="144"`
	winSecCHUAMobile   = "?0"
	winSecCHUAPlatform = `"Windows"`
	// Chromium's desktop XHR also sends its HTTP/2 priority and full
	// Accept-Encoding. CDP requestWillBeSentExtraInfo captured both; they
	// were the last two header differences between Go and the accepted
	// official renderer request.
	macAcceptEncoding = "gzip, deflate, br, zstd"
	macPriority       = "u=1, i"
)

// desktopProfile is the resolved, immutable protocol identity of a Client.
// The legacy fields deliberately reproduce the old requests byte-for-byte.
type desktopProfile struct {
	userAgent  string
	drivePR    string
	driveFR    string
	driveSys   string
	clientVer  string
	ucParams   string
	deviceName string
	// rendererHeaders selects the browser envelope captured on the wire from
	// the official desktop renderer (client hints, Fetch Metadata, no
	// Origin/Referer). The historical Windows profile keeps its old headers.
	rendererHeaders bool
	// rendererPlatform distinguishes the macOS Chromium 130 envelope from the
	// Windows Chromium 144 envelope ("darwin" or "windows").
	rendererPlatform string
	// axiosEncoding serializes query values the way the renderer's axios
	// default paramsSerializer does (raw ':', ',', '$', '[', ']').
	axiosEncoding bool

	accountFR       string
	accountPlatform string

	qrClientID string
	qrURL      string
	qrPlatform string
	qrLegacy   bool
}

func newDesktopProfile(selection PlatformProfile) desktopProfile {
	switch selection {
	case PlatformDarwin:
		return darwinDesktopProfile()
	case PlatformWindows:
		return legacyWindowsDesktopProfile()
	case PlatformWindowsDesktop:
		return windowsDesktopProfile()
	default:
		switch runtime.GOOS {
		case "darwin":
			return darwinDesktopProfile()
		case "windows":
			return windowsDesktopProfile()
		default:
			return legacyWindowsDesktopProfile()
		}
	}
}

func legacyWindowsDesktopProfile() desktopProfile {
	return desktopProfile{
		userAgent:       DefaultUserAgent,
		drivePR:         "ucpro",
		driveFR:         "pc",
		accountFR:       "pc",
		accountPlatform: "pc",
		qrClientID:      legacyQRClientID,
		qrURL:           legacyQRScanURL,
		qrLegacy:        true,
	}
}

func darwinDesktopProfile() desktopProfile {
	return desktopProfile{
		userAgent:        DefaultMacUserAgent,
		drivePR:          "qk_clouddrive",
		driveFR:          "mac",
		driveSys:         "darwin",
		clientVer:        macOSDesktopVersion,
		ucParams:         macOSUCorParamString,
		deviceName:       macDeviceModel(),
		rendererHeaders:  true,
		rendererPlatform: "darwin",
		axiosEncoding:    true,
		accountFR:        "mac",
		accountPlatform:  "mac",
		qrClientID:       desktopQRClientID,
		qrURL:            desktopQRScanURL,
		qrPlatform:       "mac",
	}
}

func windowsDesktopProfile() desktopProfile {
	return desktopProfile{
		userAgent:        DefaultWindowsDesktopUserAgent,
		drivePR:          "ucpro",
		driveFR:          "win",
		driveSys:         "win32",
		clientVer:        windowsDesktopVersion,
		ucParams:         macOSUCorParamString,
		deviceName:       windowsDeviceModel(),
		rendererHeaders:  true,
		rendererPlatform: "windows",
		axiosEncoding:    true,
		accountFR:        "win",
		accountPlatform:  "win",
		qrClientID:       windowsDesktopQRClientID,
		qrURL:            windowsDesktopQRScanURL,
		qrPlatform:       "win",
	}
}

// applyDriveDefaults fills only parameters the caller did not explicitly set.
// Explicit per-operation query values therefore continue to take precedence.
func (p desktopProfile) applyDriveDefaults(q url.Values) {
	if !q.Has("pr") {
		q.Set("pr", p.drivePR)
	}
	if !q.Has("fr") {
		q.Set("fr", p.driveFR)
	}
	if !q.Has("uc_param_str") {
		// The legacy profile sends the key with an empty value.
		q.Set("uc_param_str", p.ucParams)
	}
	if p.driveSys == "" {
		return
	}
	if !q.Has("sys") {
		q.Set("sys", p.driveSys)
	}
	if !q.Has("ve") {
		q.Set("ve", p.clientVer)
	}
	if p.deviceName != "" && !q.Has("device_model") {
		q.Set("device_model", p.deviceName)
	}
}

var (
	macModelOnce sync.Once
	macModelName string
)

// macDeviceModel returns the Mac's marketing model (for example "MacBook Air"),
// which is what the official renderer reports as device_model. Native lookup
// is cached. Failure falls back to the official renderer's generic "Mac"
// fallback rather than sending a fake hardware identifier.
func macDeviceModel() string {
	macModelOnce.Do(func() {
		macModelName = "Mac"
		if runtime.GOOS != "darwin" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "/usr/sbin/system_profiler", "SPHardwareDataType", "-json").Output()
		if err != nil {
			return
		}
		var report struct {
			Hardware []struct {
				MachineName string `json:"machine_name"`
			} `json:"SPHardwareDataType"`
		}
		if json.Unmarshal(out, &report) != nil || len(report.Hardware) == 0 {
			return
		}
		name := strings.Join(strings.Fields(report.Hardware[0].MachineName), " ")
		if name == "" {
			return
		}
		if len([]rune(name)) > 20 {
			name = string([]rune(name)[:20]) + "..."
		}
		macModelName = name
	})
	return macModelName
}
