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
	// PlatformAuto uses the macOS desktop profile on darwin and the original
	// Windows/ web profile everywhere else.
	PlatformAuto PlatformProfile = ""
	// PlatformWindows selects the original Windows/ web protocol.
	PlatformWindows PlatformProfile = "windows"
	// PlatformDarwin selects the native macOS desktop protocol. It is also
	// useful in tests on other hosts; DeviceModel overrides hardware detection.
	PlatformDarwin PlatformProfile = "darwin"

	// macOSDesktopVersion is the QuarkCloudDrive build installed at
	// /Applications/QuarkCloudDrive.app during the protocol inspection.
	macOSDesktopVersion = "7.7.5.841"
	// macOSUCorParamString is the full public-parameter set sent by the
	// official macOS renderer. Unlike the legacy profile, it is not empty.
	macOSUCorParamString = "dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt"
	// macOSChromeVersion is the Chromium version observed in the official
	// macOS client (7.7.5.841). It intentionally differs from the historical
	// Windows Chrome/144 User-Agent.
	macOSChromeVersion = "130.0.0.0"
	// desktopQRScanURL is the current Cloud Drive desktop scan landing page.
	// The legacy web flow used https://su.quark.cn/4_eMHBJ instead.
	desktopQRScanURL  = "https://su.quark.cn/1_uNQL3"
	desktopQRClientID = "640"
	legacyQRScanURL   = "https://su.quark.cn/4_eMHBJ"
	legacyQRClientID  = "532"
	qrVersion         = "1.2"
	qrBizString       = "S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0"
)

// DefaultWindowsUserAgent is an explicit name for the original Windows
// default. DefaultUserAgent is kept as its backward-compatible alias.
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
	// the official macOS renderer (client hints, Fetch Metadata, no
	// Origin/Referer). The historical Windows profile keeps its old headers.
	rendererHeaders bool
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
	useMac := false
	switch selection {
	case PlatformDarwin:
		useMac = true
	case PlatformWindows:
		useMac = false
	default:
		useMac = runtime.GOOS == "darwin"
	}
	if !useMac {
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
	return desktopProfile{
		userAgent:       DefaultMacUserAgent,
		drivePR:         "qk_clouddrive",
		driveFR:         "mac",
		driveSys:        "darwin",
		clientVer:       macOSDesktopVersion,
		ucParams:        macOSUCorParamString,
		deviceName:      macDeviceModel(),
		rendererHeaders: true,
		axiosEncoding:   true,
		accountFR:       "mac",
		accountPlatform: "mac",
		qrClientID:      desktopQRClientID,
		qrURL:           desktopQRScanURL,
		qrPlatform:      "mac",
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
