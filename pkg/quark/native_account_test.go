package quark

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeWSGSignVectors(t *testing.T) {
	tests := []struct {
		number uint16
		input  string
		want   string
	}{
		{0x35e8, "abc", "35e82f379f962dcbccc565d47a1382bdc5e6ab821b88"},
		{0x35e9, "abc", "35e9250900be52049a1644703a09ece36582a34b3d37"},
		{0x3714, "abc", "3714eed8f4b35d8a46e40612417d2407554a13ee23ba"},
		{0x3714, "quarkdav-dynamic-probe-v1", "3714084345340cd3587426f95eddfc4eedf1a4c8b4c5"},
		{0x3777, "abc", "37776246808275cc4c2ee2411722ec70750ea80cb583"},
		{0xffff, "abc", "ffff88d1b7496c6c0142d4280e12c87f10ba4f2d99ee"},
	}
	for _, tc := range tests {
		got, err := nativeWSGSign(tc.number, []byte(tc.input))
		if err != nil {
			t.Fatalf("sign(%#x,%q): %v", tc.number, tc.input, err)
		}
		if got != tc.want {
			t.Errorf("sign(%#x,%q)=%s want %s", tc.number, tc.input, got, tc.want)
		}
	}
	if _, err := nativeWSGSign(0x1234, []byte("abc")); err == nil {
		t.Fatal("unsupported key number accepted")
	}
}

func TestNativeWSGEncryptVectors(t *testing.T) {
	tests := []struct {
		plain string
		want  string
	}{
		{"", "NxSridj2T67Hm37Gg4shXa//"},
		{"A", "NxQHpredPr/yG+DpL9osGIXR"},
		{"abc", "NxQiqwJwEZe28G5SzW5kaUlv"},
		{"0123456789abcdef", "NxQfK0WWuzo2Ehkq7AP56fSvH/uuwaeDPhS+s7TC2wwh1A=="},
		{"0123456789abcdefg", "NxQfK0WWuzo2Ehkq7AP56fSv4EywvAjYd9ayHRot9wms6A=="},
		{"0123456789abcdef0123456789abcdef", "NxQfK0WWuzo2Ehkq7AP56fSvEhrLANYOSfCIgw8WBGZt6I+C3vMQh2T6uBE4Dit8U3U="},
	}
	for _, tc := range tests {
		got, err := nativeWSGEncryptBase64(0x3714, []byte(tc.plain))
		if err != nil {
			t.Fatalf("encrypt(%q): %v", tc.plain, err)
		}
		if got != tc.want {
			t.Errorf("encrypt(%q)=%s want %s", tc.plain, got, tc.want)
		}
		num, plain, err := nativeWSGDecryptBase64(got)
		if err != nil || num != 0x3714 || string(plain) != tc.plain {
			t.Errorf("roundtrip(%q): num=%#x plain=%q err=%v", tc.plain, num, plain, err)
		}
	}
	// The other key table entries use distinct seeds/prefixes.
	for _, number := range []uint16{0x35e8, 0x35e9, 0x3777, 0xffff} {
		enc, err := nativeWSGEncryptBase64(number, []byte("roundtrip"))
		if err != nil {
			t.Fatalf("encrypt key %#x: %v", number, err)
		}
		gotNum, gotPlain, err := nativeWSGDecryptBase64(enc)
		if err != nil || gotNum != number || string(gotPlain) != "roundtrip" {
			t.Errorf("key %#x roundtrip: num=%#x plain=%q err=%v", number, gotNum, gotPlain, err)
		}
	}
	if _, _, err := nativeWSGDecryptBase64("not-base64"); err == nil {
		t.Fatal("invalid base64 accepted")
	}
}

// These two captured request vectors are deterministic guest QR exchanges
// from the official client. They validate the byte-for-byte serializer,
// signature ordering, salt, key schedule and HTTP payload representation.
func TestNativeAccountPayloadMatchesCapturedOfficialVectors(t *testing.T) {
	device := nativeAccountDevice{
		Machine: "WIN-PC34KDJHV3M",
		UTDID:   "aTkixwAAACkDAFxj4dFM9OBX",
		UMID:    "P1gAHrGLiatIh-entx-eiCtDLAE21XM07znqyO9eSY0oO4aumZcHaQuz2NyRlWjp5AO9NyTdnLs0_fXOP0ELmRct",
		Version: "7.7.5.1119",
	}
	const tokenRequestID = "3eb4649e-1258-4be3-a48e-80bf611e1e6c"
	const tokenCipher = "NxQsviiHWAHzcKSGYiiMxPY/UCAzpZL15uzMosWv/rMT5IQThq6eCGn/3FCVG4H1Gn0DqLS3hzl+NBPispMkVETDgLlK/3bYp+Nw52+VWBFciGl+PkWBsJoNNXwk1ElWiizVzRKxesBPFiMmHZk4yOd67rw7R1YrO6RnTW675s5HI5zpv4dwv6q4tRpya04EJmcvbM0RtZSx9sHa5US8zLv8FTcL2C0cuI+AtjF8OGUeZsb4xZumT+9N63+x2OvAy9MAGLwT/P/WWclgHX7eTSx66iZqWMGHYTurvJnmuYSL57RqlYEvkrMqi43uOcIvaGU1pMZ3lzlIlTLzVFHyI/dxPCFJO92tS5Q2iy6T2WB2UZML5zorchDxzxw1xT1xZEdFd9+aahwaO1DtlVOz+phha1PMJl7DhJoQwr5iJ8AM0AT7H56L7bYxcZyTXCkA0jGLkU2lhl4GcRMdAe6Fxxf1mPLDY8wJAaSNwJeVHExzO1IQwOsZ/cXL5XvCCo2x+tO+9tkC1PPPRICd69Wgct3KHrtFxWzZtWQWTSJ24krxtxOI1nxpajNM0Ek7raAb8SramOG7/l+ZSyMIJChuwdBF24t+W0Ypkz6tz+bo/HOLSOY1gKAG41ohEoCLo/vCDqvFc3lxn/DEcQ7tphWrrZUq"
	payload, fields, err := nativeBuildAccountPayload("cas.getTokenForQrcodeLogin", device.clientInfo(), "", tokenRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if fields["sign"] != "3714993157ff0273657bf4dcd33a086e3d76f865cc16" {
		t.Errorf("token sign=%s", fields["sign"])
	}
	if payload != tokenCipher {
		t.Errorf("token encrypted payload mismatch\n got %s\nwant %s", payload, tokenCipher)
	}

	// Poll request uses a fresh request_id and includes token between request_id and v.
	const pollRequestID = "e09a69f0-96c7-4911-8082-9602df8856ba"
	const pollToken = "sta3463339fzad57xy1mpbzp5v9fi4wr"
	const pollCipher = "NxQsviiHWAHzcKSGYiiMxPY/UCAzpZL15uzMosWv/rMT5IQThq6eCGn/3FCVG4H1Gn0DqLS3hzl+NBPispMkVETDgLlK/3bYp+Nw52+VWBFciGl+PkWBsJoNNXwk1ElWiizVzRKxesBPFiMmHZk4yOd67rw7R1YrO6RnTW675s5HI5zpv4dwv6q4tRpya04EJmcvbM0RtZSx9sHa5US8zLv8FTcL2C0cuI+AtjF8OGUeZsb4xZumT+9N63+x2OvAy9MAGLwT/P/WWclgHX7eTSx66iZqWMGHYTurvJnmuYSL57RqlYEvkrMqi43uOcIvaGU1pMZ3lzlIlTLzVFHyI/dxPCFJO92tS5Q2iy6T2WB2UZML5zorchDxzxw1xT1xZEdFd9+aahwaO1DtlVOz+phha1PMJl7DhJoQwr5iJ8AM0AT7H56L7bYxcZyTXCkA0jGLkU2lhl4GcRMdAe6Fxxf1cvdkdt5zig5AWLPLs5Gfr4uuIwuWbeLyf1bkhSc8yUqR9k4eVkUCMtNK0Tt3Bg07yRyzcARu54eIh05kiHG3tHN4OldXFp5jj3kf86czm+gKKdXwKxHvbjeKCZYdTVBDCwmZOmVStTxD0pSTMTFIm8scuAMFvYgeEsjcM2aYU9gpWlKWswDdCjuarrpdJhwti/Qn0p0BLboKFKLPsQNGG9Z489Z8qw95npvf/zNZSZwnPl/vj0OIMsjmr1mbuLwu"
	payload, fields, err = nativeBuildAccountPayload("cas.getServiceTicketByQrcodeToken", device.clientInfo(), pollToken, pollRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if fields["sign"] != "37140b956eca20b894da164afee69afb6d010a8e03a3" {
		t.Errorf("poll sign=%s", fields["sign"])
	}
	if payload != pollCipher {
		t.Errorf("poll encrypted payload mismatch")
	}
}

func TestNativeWSGDecryptsCapturedOfficialResponses(t *testing.T) {
	successCipher := "NxSYtBqlt78ijEGVQL3daIkS0uUWuQgfqYtpBaWSTxuItrFl5emkRJE+nfNUYlfUvy82RFoLz/mMNTeFlxvyWKTJfrkuC1b2KUBJ7rHEnxgoOX3vk8zTc2e7zhszb25TWl0="
	num, plain, err := nativeWSGDecryptBase64(successCipher)
	if err != nil || num != 0x3714 {
		t.Fatalf("decrypt success: num=%#x err=%v", num, err)
	}
	var got map[string]any
	if err := json.Unmarshal(plain, &got); err != nil {
		t.Fatal(err)
	}
	if got["status"].(float64) != 20000 || got["message"] != "Success" || got["data"].(map[string]any)["token"] != "sta3463339fzad57xy1mpbzp5v9fi4wr" {
		t.Fatalf("unexpected decrypted success response: %s", plain)
	}

	waitCipher := "NxRM8tqzVI8gjatMUxX5QKglV/QqfDv7AATpJ3db1zKiCqcrTX1NWTdOgXNb300Zp+HtBg0DEoVRFVIu/wLjVW1F"
	_, plain, err = nativeWSGDecryptBase64(waitCipher)
	if err != nil {
		t.Fatal(err)
	}
	var wait nativeAccountResponse
	if err := json.Unmarshal(plain, &wait); err != nil {
		t.Fatal(err)
	}
	if wait.Status != nativeAccountStatusWaiting || wait.Message != "Login Status Not Found" {
		t.Fatalf("unexpected decrypted waiting response: %s", plain)
	}
}

func TestNativePercentEncodingBitmap(t *testing.T) {
	raw := "!()*,-./0123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz~"
	got := nativePercentEncodeValue(raw)
	if got != raw {
		t.Fatalf("raw-safe characters changed: %q", got)
	}
	in := "a b`c%'/[]:@?&=汉字"
	// Apostrophe, percent, brackets, @, ?, & and = are encoded; '/', ':' and
	// the punctuation in nativeRawSafe remain literal.
	want := "a%20b%60c%25%27/%5B%5D:%40%3F%26%3D%E6%B1%89%E5%AD%97"
	got = nativePercentEncodeValue(in)
	if got != want {
		t.Errorf("percent encoding=%q want %q", got, want)
	}
}

func TestNativeDefaultNickname(t *testing.T) {
	for uid, want := range map[string]string{
		"100265960134": "夸父0134",
		"12345":        "夸父2345",
		"1234":         "夸父1234",
		"a":            "夸父a",
		"1234567890":   "夸父7890",
	} {
		if got := nativeDefaultNickname(uid); got != want {
			t.Errorf("nativeDefaultNickname(%q)=%q want %q", uid, got, want)
		}
	}
}

func TestNativeRendererParamsUsePersistedDeviceIdentity(t *testing.T) {
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UTDID: "persisted-utdid-1234567890", UMID: "persisted-umid-abcdef", Machine: "TEST-PC",
	}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	if c.nativeDevice.UTDID != auth.UTDID || c.nativeDevice.UMID != auth.UMID || c.nativeDevice.Machine != auth.Machine {
		t.Fatalf("persisted device identity not restored: %+v", c.nativeDevice)
	}
	q := url.Values{}
	c.applyNativeRendererParams(q)
	for key, want := range map[string]string{
		"bi": "999", "ch": "pcquark@sem_pinzhuanbingsempckk", "la": "zh-CN", "nt": "99", "nw": "0", "pf": "5001",
		"mt": auth.UMID,
	} {
		if got := q.Get(key); got != want {
			t.Errorf("renderer param %s=%q want %q", key, got, want)
		}
	}
	num, plain, err := nativeWSGDecryptBase64(q.Get("ut"))
	if err != nil || num != nativeWSGNumber || string(plain) != auth.UTDID {
		t.Fatalf("ut decrypt: num=%#x plain=%q err=%v", num, plain, err)
	}
	// Legacy profile must not gain desktop-interceptor fields.
	legacy := NewClient(nil, Options{Platform: PlatformWindows})
	lq := url.Values{}
	legacy.applyNativeRendererParams(lq)
	if len(lq) != 0 {
		t.Fatalf("legacy profile got native renderer params: %v", lq)
	}
}

func TestRefreshNativeCookiesRenewsKuusAndUus(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UID: "10001", ServiceTicket: "native-ST-123", MemberType: "SUPER_VIP",
	}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	c.store.MergeHeader("__kuus=old; __uus=old")
	c.refreshNativeCookies(now)

	num, plain, err := nativeWSGDecryptBase64(c.store.Get("__kuus"))
	if err != nil || num != nativeWSGNumber || string(plain) != "ucid=10001&st=native-ST-123&time=1798335555" {
		t.Fatalf("refreshed __kuus num=%#x plain=%q err=%v", num, plain, err)
	}
	num, plain, err = nativeWSGDecryptBase64(c.store.Get("__uus"))
	if err != nil || num != nativeWSGNumber || string(plain) != "ucid=10001&time=1798335555123&cdmt=SUPER_VIP&ve=7.7.5.1119&sv=release" {
		t.Fatalf("refreshed __uus num=%#x plain=%q err=%v", num, plain, err)
	}
	firstKuus, firstUus := c.store.Get("__kuus"), c.store.Get("__uus")
	// The official main process runs loopCheckUUS every 30 seconds. Inside
	// that window an ordinary API request keeps the cached value and does not
	// trigger another session-file write.
	c.refreshNativeCookies(now.Add(29 * time.Second))
	if c.store.Get("__kuus") != firstKuus || c.store.Get("__uus") != firstUus {
		t.Fatal("fresh native cookies were rewritten before the 30s official loop")
	}
	now = now.Add(30 * time.Second)
	c.refreshNativeCookies(now)
	if c.store.Get("__kuus") == firstKuus || c.store.Get("__uus") == firstUus {
		t.Fatal("native cookies were not refreshed at the 30s official loop")
	}
	_, plain, _ = nativeWSGDecryptBase64(c.store.Get("__kuus"))
	if !strings.Contains(string(plain), "time="+strconv.FormatInt(now.Unix(), 10)) {
		t.Fatalf("renewed __kuus plaintext=%q", plain)
	}
	_, plain, _ = nativeWSGDecryptBase64(c.store.Get("__uus"))
	if !strings.Contains(string(plain), "time="+strconv.FormatInt(now.UnixMilli(), 10)+"&") {
		t.Fatalf("renewed __uus plaintext=%q", plain)
	}
}

// The old implementation decrypted the stored cookie and trusted its embedded
// timestamp. A cookie issued ten seconds ago therefore looked fresh and was not
// renewed when a new client started, unlike the official queryAll path which
// always calls getUus() and refreshes KUUS during cold boot. Cache expiry is
// intermittent precisely because this depends on how recently the previous
// process happened to rotate the cookies.
func TestNativeCookieRefreshStartsFreshLikeOfficialQueryAll(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	old := now.Add(-10 * time.Second)
	oldKuus, err := nativeWSGEncryptBase64(nativeWSGNumber,
		[]byte(fmt.Sprintf("ucid=10001&st=native-ST-123&time=%d", old.Unix())))
	if err != nil {
		t.Fatal(err)
	}
	oldUus, err := nativeWSGEncryptBase64(nativeWSGNumber,
		[]byte(fmt.Sprintf("ucid=10001&time=%d&cdmt=SUPER_VIP&ve=%s&sv=release", old.UnixMilli(), nativeAccountVersionStr)))
	if err != nil {
		t.Fatal(err)
	}
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UID: "10001", ServiceTicket: "native-ST-123", MemberType: "SUPER_VIP",
	}
	store := NewCookieStore("__kuus=" + oldKuus + "; __uus=" + oldUus)
	c := NewClient(store, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	c.refreshNativeCookies(now)
	_, plain, err := nativeWSGDecryptBase64(c.store.Get("__kuus"))
	if err != nil || string(plain) != "ucid=10001&st=native-ST-123&time=1798335555" {
		t.Fatalf("cold-start __kuus plain=%q err=%v", plain, err)
	}
	_, plain, err = nativeWSGDecryptBase64(c.store.Get("__uus"))
	if err != nil || string(plain) != "ucid=10001&time=1798335555123&cdmt=SUPER_VIP&ve=7.7.5.1119&sv=release" {
		t.Fatalf("cold-start __uus plain=%q err=%v", plain, err)
	}
}

// The official KuusManager.update() and updateUUS() regenerate immediately
// when the account, ticket, or member type changes. A timestamp-only check can
// keep a cookie belonging to the previous identity until it ages out.
func TestNativeCookieRefreshRotatesOnIdentityChange(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UID: "10001", ServiceTicket: "ST-ONE", MemberType: "NORMAL",
	}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	c.refreshNativeCookies(now)
	firstKuus := c.store.Get("__kuus")

	// Same wall-clock instant: only the service ticket changed.
	c.nativeAuth.ServiceTicket = "ST-TWO"
	c.refreshNativeCookies(now)
	_, plain, err := nativeWSGDecryptBase64(c.store.Get("__kuus"))
	if err != nil || !strings.Contains(string(plain), "&st=ST-TWO&") {
		t.Fatalf("identity change did not rotate __kuus: plain=%q err=%v", plain, err)
	}
	if c.store.Get("__kuus") == firstKuus {
		t.Fatal("identity change kept a cookie from the previous ticket")
	}
	secondUus := c.store.Get("__uus")

	// The official loop passes member_type into getUus(), so a membership
	// change must also replace __uus even before 30 seconds have elapsed.
	c.nativeAuth.MemberType = "SUPER_VIP"
	c.refreshNativeCookies(now)
	_, plain, err = nativeWSGDecryptBase64(c.store.Get("__uus"))
	if err != nil || !strings.Contains(string(plain), "&cdmt=SUPER_VIP&") {
		t.Fatalf("member change did not rotate __uus: plain=%q err=%v", plain, err)
	}
	if c.store.Get("__uus") == secondUus {
		t.Fatal("member change kept the old __uus")
	}
}

// Prebuffer opens up to four CDN ranges at once. They must share one
// compare-generate-write cycle, like the single-threaded official main
// process, instead of each rotating the cookie and persisting separately.
func TestNativeCookieRefreshSerializesConcurrentWorkers(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UID: "10001", ServiceTicket: "native-ST-123", MemberType: "SUPER_VIP",
	}
	store := NewCookieStore("__kuus=old; __uus=old")
	c := NewClient(store, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	var changes atomic.Int32
	store.SetOnChange(func() { changes.Add(1) })

	const workers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			<-start
			c.refreshNativeCookies(now)
		}()
	}
	close(start)
	wg.Wait()

	if got := changes.Load(); got != 1 {
		t.Fatalf("concurrent refresh persisted %d times, want one serialized rotation", got)
	}
	kuus := store.Get("__kuus")
	if kuus == "old" || store.Get("__uus") == "old" {
		t.Fatalf("concurrent refresh left stale cookies: kuus=%q uus=%q", kuus, store.Get("__uus"))
	}
	_, plain, err := nativeWSGDecryptBase64(kuus)
	if err != nil || !strings.Contains(string(plain), "time=1798335555") {
		t.Fatalf("serialized __kuus plain=%q err=%v", plain, err)
	}
}

// syncCloudDriveAuthCookies() re-checks the browser jar and restores the
// main-process values if something replaced them. Our next request does the
// same, so another Set-Cookie cannot leave the manager and transmitted cookie
// permanently out of sync.
func TestNativeCookieRefreshRestoresReplacedCookie(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	auth := &NativeAuth{
		KPS: "k", Sign: "s", VCode: "v", Independent: true,
		UID: "10001", ServiceTicket: "native-ST-123", MemberType: "SUPER_VIP",
	}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	c.refreshNativeCookies(now)
	want := c.store.Get("__kuus")

	other, err := nativeWSGEncryptBase64(nativeWSGNumber,
		[]byte(fmt.Sprintf("ucid=10001&st=native-ST-123&time=%d", now.Add(5*time.Second).Unix())))
	if err != nil {
		t.Fatal(err)
	}
	c.store.MergeHeader("__kuus=" + other)
	c.refreshNativeCookies(now.Add(6 * time.Second))
	if got := c.store.Get("__kuus"); got != want {
		t.Fatal("replaced native __kuus was not restored to the manager value")
	}
	c.forceRefreshNativeCookies(now.Add(6 * time.Second))
	if got := c.store.Get("__kuus"); got == want {
		t.Fatal("forced refresh did not rotate native __kuus")
	}
}

// A session exported by the official desktop client only stores the opaque
// kps_wg header plus __kuus/__uus; it has no Independent flag or plain
// uid/service_ticket. NewClient must recover those from kps_wg so the short
// lived cookies keep being refreshed, otherwise the download CDN rejects the
// stale __kuus with 403 [auth expired] and video prebuffering fails.
func TestOfficialExportedSessionRecoversSecretsAndRefreshesCookies(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	kuus, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte("ucid=10001&st=native-ST-123&time=1798333000"))
	if err != nil {
		t.Fatal(err)
	}
	uus, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte("ucid=10001&time=1798333000000&cdmt=SUPER_VIP&ve=7.7.5.1119&sv=release"))
	if err != nil {
		t.Fatal(err)
	}
	kps, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte("token=native-ST-123&uid=10001&nickname=tester"))
	if err != nil {
		t.Fatal(err)
	}
	auth := &NativeAuth{KPS: kps, Sign: "s", VCode: "v"} // no Independent/UID/Ticket/MemberType
	store := NewCookieStore("__kuus=" + kuus + "; __uus=" + uus)
	c := NewClient(store, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	if !c.nativeAuth.Independent {
		// Must stay false: this is an official-client export, not an
		// in-process independent login.
	}
	if c.nativeAuth.UID != "10001" || c.nativeAuth.ServiceTicket != "native-ST-123" || c.nativeAuth.MemberType != "SUPER_VIP" {
		t.Fatalf("recovered secrets uid=%q ticket=%q member=%q", c.nativeAuth.UID, c.nativeAuth.ServiceTicket, c.nativeAuth.MemberType)
	}
	// Stale __kuus must be renewed, and only with the sealed ticket.
	c.refreshNativeCookies(now)
	num, plain, err := nativeWSGDecryptBase64(c.store.Get("__kuus"))
	if err != nil || num != nativeWSGNumber || string(plain) != "ucid=10001&st=native-ST-123&time=1798335555" {
		t.Fatalf("refreshed __kuus num=%#x plain=%q err=%v", num, plain, err)
	}
	// The download CDN must only receive the fresh __kuus, never __uus.
	req, _ := http.NewRequest(http.MethodGet, "https://dl-pc-sz.pds.quark.cn/object", nil)
	c.dataHeaders(req, true)
	if got := req.Header.Get("Cookie"); got != "__kuus="+c.store.Get("__kuus") {
		t.Fatalf("CDN Cookie=%q, want only __kuus", got)
	}
	if req.Header.Get("X-U-KPS-WG") == "" {
		t.Fatal("native CDN request lost X-U-KPS-WG")
	}
}

func TestRecoverNativeAuthSecretsReplacesStalePlainFields(t *testing.T) {
	now := time.UnixMilli(1798335555123)
	kps, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte("token=ST-NEW&uid=20002&nickname=tester"))
	if err != nil {
		t.Fatal(err)
	}
	uus, err := nativeWSGEncryptBase64(nativeWSGNumber,
		[]byte(fmt.Sprintf("ucid=20002&time=%d&cdmt=EXP_SVIP&ve=%s&sv=release", now.UnixMilli(), nativeAccountVersionStr)))
	if err != nil {
		t.Fatal(err)
	}
	auth := &NativeAuth{
		KPS: kps, Sign: "s", VCode: "v",
		UID: "10001", ServiceTicket: "ST-OLD", MemberType: "NORMAL",
	}
	c := NewClient(NewCookieStore("__uus="+uus), Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	if c.nativeAuth.UID != "20002" || c.nativeAuth.ServiceTicket != "ST-NEW" || c.nativeAuth.MemberType != "EXP_SVIP" {
		t.Fatalf("stale plain fields survived recovery: uid=%q ticket=%q member=%q",
			c.nativeAuth.UID, c.nativeAuth.ServiceTicket, c.nativeAuth.MemberType)
	}
}

func TestNativeSessionWithUnknownKPSKeepsLegacyCookies(t *testing.T) {
	// A legacy web session has no native auth at all and must still send its
	// full cookie jar to the CDN.
	legacy := NewClient(NewCookieStore("__puus=p; __pus=q"), Options{Platform: PlatformWindows})
	req, _ := http.NewRequest(http.MethodGet, "https://dl-pc-sz.pds.quark.cn/object", nil)
	legacy.dataHeaders(req, true)
	if got := req.Header.Get("Cookie"); got != "__puus=p; __pus=q" {
		t.Fatalf("legacy CDN Cookie=%q", got)
	}
	// Native auth with a malformed kps_wg must not panic or invent secrets,
	// and a stale cookie simply stays unrefreshed.
	c := NewClient(NewCookieStore("__kuus=stale; __uus=stale"), Options{Platform: PlatformWindowsDesktop, NativeAuth: &NativeAuth{KPS: "not-wsg", Sign: "s", VCode: "v"}})
	if c.nativeAuth.UID != "" || c.nativeAuth.ServiceTicket != "" {
		t.Fatalf("malformed KPS invented secrets: %+v", c.nativeAuth)
	}
	c.refreshNativeCookies(time.Now())
	if got := c.store.Get("__kuus"); got != "stale" {
		t.Fatalf("unexpected refresh with unknown secrets: %q", got)
	}
}

func TestOldWindowsNativeSessionNeverUsesOfficialBridge(t *testing.T) {
	// Saved sessions from before the Independent marker are still native
	// Windows sessions. Startup must use the direct Go transport, not spawn an
	// Electron bridge and stall behind its timeout.
	old := &NativeAuth{KPS: "k", Sign: "s", VCode: "v"}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: old})
	tr, ok := c.apiClient.Transport.(*firstPartyChromeTransport)
	if !ok {
		t.Fatalf("transport=%T", c.apiClient.Transport)
	}
	if tr.bridgeModeEnabled() {
		t.Fatal("old Windows native session enabled official Electron bridge")
	}
}

func TestNativeDeviceAdoptsRegisteredUTDID(t *testing.T) {
	known := "REGISTERED-UTDID-1234567"
	if len(known) != 24 {
		t.Fatalf("bad test fixture length %d", len(known))
	}
	t.Setenv("QUARKDAV_NATIVE_UTDID", known)
	if got := discoverNativeUTDID(); got != known {
		t.Fatalf("discoverNativeUTDID=%q", got)
	}
	randomOld := "qre" + strings.Repeat("x", 21)
	auth := &NativeAuth{KPS: "k", Sign: "s", VCode: "v", UTDID: randomOld, UMID: "keep-umid", Machine: "PC", Independent: true}
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	if c.nativeDevice.UTDID != known || c.nativeAuth.UTDID != known {
		t.Fatalf("old random device identity not migrated: device=%q auth=%q", c.nativeDevice.UTDID, c.nativeAuth.UTDID)
	}
	if auth.UTDID != known {
		t.Fatalf("caller-owned NativeAuth not updated for persistence: %q", auth.UTDID)
	}
	if c.nativeDevice.UMID != "keep-umid" {
		t.Fatalf("UMID should come from persisted session: %q", c.nativeDevice.UMID)
	}
}

func TestNativeDownloadSendsOnlyKuusToCDN(t *testing.T) {
	auth := &NativeAuth{KPS: "k", Sign: "s", VCode: "v", Independent: true}
	c := NewClient(NewCookieStore("__kuus=native-kuus; __uus=native-uus; ctoken=web-ctoken; __pus=legacy"), Options{Platform: PlatformWindowsDesktop, NativeAuth: auth})
	req, _ := http.NewRequest(http.MethodGet, "https://dl-pc-sz.pds.quark.cn/object", nil)
	c.dataHeaders(req, true)
	if got := req.Header.Get("Cookie"); got != "__kuus=native-kuus" {
		t.Fatalf("native CDN Cookie=%q, want only __kuus", got)
	}
	if req.Header.Get("X-U-KPS-WG") == "" || req.Header.Get("Cache-Control") != downloadNoStoreCacheControl {
		t.Fatalf("native CDN headers missing auth/cache-control")
	}
	legacy := NewClient(NewCookieStore("__pus=legacy-pus; __puus=legacy-puus"), Options{Platform: PlatformWindows})
	lreq, _ := http.NewRequest(http.MethodGet, "https://dl-pc-sz.pds.quark.cn/object", nil)
	legacy.dataHeaders(lreq, true)
	if got := lreq.Header.Get("Cookie"); got != "__pus=legacy-pus; __puus=legacy-puus" {
		t.Fatalf("legacy CDN Cookie=%q", got)
	}
}

func nativeTestServer(t *testing.T, handler func(method, clientInfo, token string) nativeAccountResponse) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != nativeAccountPath || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("Content-Type=%q", ct)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		num, plain, err := nativeWSGDecryptBase64(string(raw))
		if err != nil || num != nativeWSGNumber {
			t.Errorf("server decrypt: num=%#x err=%v", num, err)
			http.Error(w, "bad cipher", 400)
			return
		}
		values := map[string]string{}
		for _, part := range strings.Split(string(plain), "&") {
			kv := strings.SplitN(part, "=", 2)
			if len(kv) == 2 {
				values[kv[0]] = kv[1]
			}
		}
		fields := map[string]string{
			"client_id": values["client_id"], "client_info": values["client_info"],
			"method": values["method"], "request_id": values["request_id"], "v": values["v"],
		}
		if tok := values["token"]; tok != "" {
			fields["token"] = tok
		}
		// Recompute the HMAC over raw (undoing percent encoding) values.
		rawClientInfo := strings.ReplaceAll(values["client_info"], "%60", "`")
		fields["client_info"] = rawClientInfo
		gotSign, err := nativeWSGSign(nativeWSGNumber, []byte(nativeSignPreimage(fields)))
		if err != nil || gotSign != values["sign"] {
			t.Errorf("bad request signature got=%s want=%s err=%v", values["sign"], gotSign, err)
		}
		resp := handler(values["method"], rawClientInfo, values["token"])
		plainResp, _ := json.Marshal(resp)
		cipher, err := nativeWSGEncryptBase64(nativeWSGNumber, plainResp)
		if err != nil {
			t.Errorf("encrypt response: %v", err)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, cipher)
	}))
}

func TestStartAndPollNativeQR(t *testing.T) {
	var calls []string
	const token = "guest-token-0123456789abcdef"
	pollCount := 0
	srv := nativeTestServer(t, func(method, clientInfo, tokenIn string) nativeAccountResponse {
		calls = append(calls, method)
		if !strings.Contains(clientInfo, "machine:") || !strings.Contains(clientInfo, "`utdid:") || strings.Contains(clientInfo, "`utdid:`") {
			t.Errorf("unexpected client_info %q", clientInfo)
		}
		switch method {
		case "cas.getTokenForQrcodeLogin":
			return nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"token":"` + token + `"}`)}
		case "cas.getServiceTicketByQrcodeToken":
			if tokenIn != token {
				t.Errorf("poll token=%q", tokenIn)
			}
			pollCount++
			switch pollCount {
			case 1, 2:
				return nativeAccountResponse{Status: 55401, Message: "Login Status Not Found"}
			case 3:
				return nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"service_ticket":"ST-from-native-flow"}`)}
			}
		}
		return nativeAccountResponse{Status: 1, Message: "unexpected"}
	})
	defer srv.Close()
	c := NewClient(nil, Options{NativeAccountBaseURL: srv.URL, Transport: srv.Client().Transport, Platform: PlatformWindowsDesktop})
	qr, err := c.StartNativeQRLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if qr.token != token || len(qr.traceID) != 16 || !strings.Contains(qr.URL, "token="+token) || !strings.Contains(qr.URL, "tid="+qr.traceID) || !strings.Contains(qr.URL, "client_id=533") {
		t.Fatalf("unexpected QRLogin: %+v", qr)
	}
	for i, want := range []QRStatus{QRWaiting, QRWaiting, QRConfirmed} {
		poll, err := c.PollNativeQRLogin(context.Background(), qr)
		if err != nil {
			t.Fatalf("poll %d: %v", i+1, err)
		}
		if poll.Status != want {
			t.Errorf("poll %d status=%s want %s (%s)", i+1, poll.Status, want, poll.Message)
		}
		if want == QRConfirmed && poll.ticket != "ST-from-native-flow" {
			t.Errorf("ticket=%q", poll.ticket)
		}
	}
	if len(calls) != 4 {
		t.Errorf("server methods=%v", calls)
	}
}

func TestPollNativeQRExpiredAndInvalid(t *testing.T) {
	srv := nativeTestServer(t, func(method, _, token string) nativeAccountResponse {
		if token == "expired" {
			return nativeAccountResponse{Status: 55402, Message: "Token Not Found"}
		}
		return nativeAccountResponse{Status: 52003, Message: "forbidden"}
	})
	defer srv.Close()
	c := NewClient(nil, Options{NativeAccountBaseURL: srv.URL, Transport: srv.Client().Transport})
	qr := &QRLogin{token: "expired", native: true}
	poll, err := c.PollNativeQRLogin(context.Background(), qr)
	if err != nil || poll.Status != QRExpired || poll.statusCode != 55402 {
		t.Fatalf("expired poll=%+v err=%v", poll, err)
	}
	qr.token = "forbidden"
	poll, err = c.PollNativeQRLogin(context.Background(), qr)
	if err != nil || poll.Status != QRFailed || poll.statusCode != 52003 {
		t.Fatalf("forbidden poll=%+v err=%v", poll, err)
	}
	if _, err := c.PollNativeQRLogin(context.Background(), &QRLogin{token: "x"}); err == nil {
		t.Fatal("non-native QRLogin accepted by native poll")
	}
}

func TestPollNativeQRRejectsEmptyTicket(t *testing.T) {
	srv := nativeTestServer(t, func(method, _, _ string) nativeAccountResponse {
		return nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"uid":"1"}`)}
	})
	defer srv.Close()
	c := NewClient(nil, Options{NativeAccountBaseURL: srv.URL, Transport: srv.Client().Transport})
	_, err := c.PollNativeQRLogin(context.Background(), &QRLogin{token: "x", native: true})
	if err == nil {
		t.Fatal("expected missing service_ticket error")
	}
}

func TestLoginWithNativeQRCompleteMockFlow(t *testing.T) {
	polls := 0
	basicCalls := 0
	profileCalls := 0
	memberCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/wsg_access", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, plain, err := nativeWSGDecryptBase64(string(raw))
		if err != nil {
			t.Errorf("decrypt request: %v", err)
			http.Error(w, "bad request", 400)
			return
		}
		text := string(plain)
		var resp nativeAccountResponse
		switch {
		case strings.Contains(text, "method=cas.getTokenForQrcodeLogin"):
			resp = nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"token":"0123456789abcdef0123456789abcdef"}`)}
		case strings.Contains(text, "method=cas.getServiceTicketByQrcodeToken"):
			polls++
			if polls == 1 {
				resp = nativeAccountResponse{Status: 55401, Message: "Login Status Not Found"}
			} else {
				resp = nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"service_ticket":"native-ST-123","uid_string":"10001"}`)}
			}
		case strings.Contains(text, "method=cas.getUserBasicInfoByServiceTicket"):
			basicCalls++
			if !strings.Contains(text, "service_ticket=native-ST-123") {
				t.Errorf("basic info request missing service_ticket: %q", text)
			}
			// The real 7.7.5.1119 response often omits nickname and echoes no
			// service_ticket; the native manager falls back to 夸父+uid[-4:].
			resp = nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"uid_string":"10001","uid":10001}`)}
		case strings.Contains(text, "method=account.getProfileByServiceTicket"):
			profileCalls++
			if !strings.Contains(text, "service_ticket=native-ST-123") {
				t.Errorf("profile request missing service_ticket: %q", text)
			}
			resp = nativeAccountResponse{Status: 20000, Message: "Success", Data: json.RawMessage(`{"register_time":1700000000000,"is_realname":true,"nickname":""}`)}
		default:
			t.Errorf("unexpected account method in %q", text)
			resp = nativeAccountResponse{Status: 1, Message: "unexpected"}
		}
		body, _ := json.Marshal(resp)
		cipher, _ := nativeWSGEncryptBase64(nativeWSGNumber, body)
		_, _ = io.WriteString(w, cipher)
	})
	mux.HandleFunc("/1/clouddrive/member", func(w http.ResponseWriter, r *http.Request) {
		memberCalls++
		if r.Method != http.MethodGet || r.URL.Query().Get("fetch_identity") != "true" || r.URL.Query().Get("_ch") != "home" {
			t.Errorf("unexpected member request method=%s query=%v", r.Method, r.URL.Query())
		}
		for key, want := range map[string]string{
			"bi": "999", "ch": "pcquark@sem_pinzhuanbingsempckk", "la": "zh-CN", "nt": "99", "nw": "0", "pf": "5001",
		} {
			if got := r.URL.Query().Get(key); got != want {
				t.Errorf("member renderer param %s=%q want %q", key, got, want)
			}
		}
		if r.URL.Query().Get("mt") == "" || r.URL.Query().Get("ut") == "" {
			t.Errorf("member request missing dynamic device params mt/ut")
		}
		if r.Header.Get("X-U-KPS-WG") == "" || r.Header.Get("X-U-SIGN-WG") == "" || r.Header.Get("X-U-VCODE") == "" {
			t.Errorf("member request missing native auth headers")
		}
		if !strings.Contains(r.Header.Get("Cookie"), "__kuus=") {
			t.Errorf("member request missing preliminary __kuus cookie")
		}
		_, _ = io.WriteString(w, `{"status":200,"code":0,"message":"OK","data":{"member_type":"SVIP","fetch_subscribe":true}}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	store := NewCookieStore("")
	c := NewClient(store, Options{
		DriveBaseURL: srv.URL, AuthBaseURL: srv.URL, PanBaseURL: srv.URL,
		NativeAccountBaseURL: srv.URL, AllowInsecure: true,
		Transport: srv.Client().Transport, Platform: PlatformWindowsDesktop,
	})
	var statuses []QRStatus
	qrCount := 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	account, err := c.LoginWithNativeQR(ctx, LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode: func(raw string) error {
			qrCount++
			if !strings.HasPrefix(raw, "https://su.quark.cn/8_iWD15?") || !strings.Contains(raw, "token=0123456789abcdef0123456789abcdef") {
				t.Errorf("QR URL=%q", raw)
			}
			return nil
		},
		OnStatus: func(status QRStatus, _ string) { statuses = append(statuses, status) },
	})
	if err != nil {
		t.Fatalf("LoginWithNativeQR: %v", err)
	}
	if account.Nickname != "夸父0001" || account.UserID != "10001" {
		t.Fatalf("account=%+v", account)
	}
	if qrCount != 1 || polls != 2 || basicCalls != 1 || profileCalls != 1 || memberCalls != 1 {
		t.Fatalf("qr=%d polls=%d basic=%d profile=%d member=%d", qrCount, polls, basicCalls, profileCalls, memberCalls)
	}
	if len(statuses) == 0 || statuses[0] != QRWaiting || statuses[len(statuses)-1] != QRConfirmed {
		t.Fatalf("statuses=%v", statuses)
	}
	if !account.NativeAuth.Complete() || !store.HasAuthCookie() {
		t.Fatalf("derived auth incomplete: %+v cookies=%v", account.NativeAuth, store.Names())
	}
	if account.NativeAuth.UTDID != c.nativeDevice.UTDID || account.NativeAuth.UMID != c.nativeDevice.UMID || account.NativeAuth.Machine == "" {
		t.Fatalf("native login did not persist device identity: %+v", account.NativeAuth)
	}
	if account.NativeAuth.UID != "10001" || account.NativeAuth.ServiceTicket != "native-ST-123" || account.NativeAuth.MemberType != "SVIP" {
		t.Fatalf("native login did not persist refresh fields: %+v", account.NativeAuth)
	}
	// Verify the derived kps_wg and sign_wg use the recovered native plaintexts.
	_, kps, err := nativeWSGDecryptBase64(account.NativeAuth.KPS)
	if err != nil || string(kps) != "token=native-ST-123&uid=10001&nickname=夸父0001" {
		t.Fatalf("kps_wg plaintext=%q err=%v", kps, err)
	}
	_, uus, err := nativeWSGDecryptBase64(store.Get("__uus"))
	if err != nil {
		t.Fatalf("derive __uus: %v", err)
	}
	if !strings.HasPrefix(string(uus), "ucid=10001&time=") || !strings.Contains(string(uus), "&cdmt=SVIP&ve=7.7.5.1119&sv=release") {
		t.Fatalf("__uus plaintext=%q", uus)
	}
	_, kuus, err := nativeWSGDecryptBase64(store.Get("__kuus"))
	if err != nil {
		t.Fatalf("derive __kuus: %v", err)
	}
	if !strings.HasPrefix(string(kuus), "ucid=10001&st=native-ST-123&time=") {
		t.Fatalf("__kuus plaintext=%q", kuus)
	}
	if err := c.ValidateNativeSession(context.Background()); err != nil {
		t.Fatalf("ValidateNativeSession on independently derived session: %v", err)
	}
	if memberCalls != 2 {
		t.Fatalf("ValidateNativeSession did not hit member endpoint: calls=%d", memberCalls)
	}
}

// TestLiveNativeQRTokenAndPoll exercises the independent implementation
// against the real account gateway. It uses only a fresh guest QR token,
// never a user account credential, and prints no token value.
func TestLiveNativeQRTokenAndPoll(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_NATIVE_ACCOUNT") != "1" {
		t.Skip("set QUARKDAV_LIVE_NATIVE_ACCOUNT=1 to run the live guest probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c := NewClient(nil, Options{Platform: PlatformWindowsDesktop})
	qr, err := c.StartNativeQRLogin(ctx)
	if err != nil {
		t.Fatalf("StartNativeQRLogin: %v", err)
	}
	if len(qr.token) != 32 || len(qr.traceID) != 16 || !strings.HasPrefix(qr.URL, "https://su.quark.cn/8_iWD15?") {
		t.Fatalf("unexpected native QR shape: token_len=%d trace_len=%d url_prefix=%q", len(qr.token), len(qr.traceID), qr.URL[:min(len(qr.URL), 48)])
	}
	poll, err := c.PollNativeQRLogin(ctx, qr)
	if err != nil {
		t.Fatalf("PollNativeQRLogin: %v", err)
	}
	if poll.Status != QRWaiting {
		t.Fatalf("fresh live QR status=%s code=%d message=%q, want waiting", poll.Status, poll.statusCode, poll.Message)
	}
	t.Logf("live native token ok: token_len=%d trace_len=%d; first poll status=%s", len(qr.token), len(qr.traceID), poll.Status)
}
