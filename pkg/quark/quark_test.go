package quark

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCookieStoreParsingMergingAndCallbacks(t *testing.T) {
	store := NewCookieStore(`Cookie: a=1; b=2; a=3; $Path=/; junk; =x`)
	if got, want := store.Header(), "a=3; b=2"; got != want {
		t.Fatalf("Header() = %q, want %q", got, want)
	}
	if got := NewCookieStore(`"x=1; y=2"`).Header(); got != "x=1; y=2" {
		t.Fatalf("quoted cookie header parse = %q", got)
	}
	if store.HasAuthCookie() {
		t.Fatal("store without auth cookies reports HasAuthCookie")
	}
	changes := 0
	store.SetOnChange(func() { changes++ })
	if store.MergeHeader("a=3; b=2") {
		t.Fatal("merging identical values reported a change")
	}
	if changes != 0 {
		t.Fatalf("unchanged merge fired callback %d times", changes)
	}
	if !store.MergeHeader("a=4") || changes != 1 {
		t.Fatalf("changed merge: changes=%d", changes)
	}
	if got := store.Header(); got != "a=4; b=2" {
		t.Fatalf("order not preserved after update: %q", got)
	}
	if !store.MergeHeader("d=1; __puus=token") || !store.HasAuthCookie() {
		t.Fatal("auth cookie not detected")
	}

	resp := &http.Response{Header: http.Header{}}
	resp.Header.Add("Set-Cookie", "c=5; Path=/; HttpOnly")
	resp.Header.Add("Set-Cookie", "b=; Max-Age=0; Path=/")
	resp.Header.Add("Set-Cookie", "d=6; Expires=Mon, 02 Jan 2006 15:04:05 GMT")
	resp.Header.Add("Set-Cookie", "e=7; Max-Age=-1")
	before := changes
	if !store.UpdateFromResponse(resp) {
		t.Fatal("response cookie update reported no change")
	}
	if changes != before+1 {
		t.Fatalf("response update fired callback %d times, want 1", changes-before)
	}
	if got, want := store.Header(), "a=4; __puus=token; c=5"; got != want {
		t.Fatalf("after Set-Cookie merge Header() = %q, want %q", got, want)
	}
	if store.Get("b") != "" || store.Get("d") != "" || store.Get("e") != "" {
		t.Fatal("cleared/expired cookies were not removed")
	}
	if store.UpdateFromResponse(nil) {
		t.Fatal("nil response reported a change")
	}
	if names := store.Names(); len(names) != 3 || names[0] != "a" || names[1] != "__puus" || names[2] != "c" {
		t.Fatalf("Names() = %v", names)
	}
}

func TestFileItemHelpers(t *testing.T) {
	if got := CleanFileName("a&amp;b&lt;c&gt;.txt"); got != "a&b<c>.txt" {
		t.Fatalf("CleanFileName unescape = %q", got)
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a\x00b"} {
		if got := CleanFileName(bad); got != "" {
			t.Fatalf("CleanFileName(%q) = %q, want empty", bad, got)
		}
	}
	if err := ValidateName("ok name.txt"); err != nil {
		t.Fatalf("ValidateName(valid) = %v", err)
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b", "a\nb"} {
		if err := ValidateName(bad); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("ValidateName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f := FileItem{}
	if !f.ModTime().IsZero() {
		t.Fatal("zero FileItem has non-zero ModTime")
	}
	f.UpdatedAt = base.Unix()
	if !f.ModTime().Equal(base) {
		t.Fatalf("seconds ModTime = %v", f.ModTime())
	}
	f.LUpdatedAt = base.UnixMilli()
	if !f.ModTime().Equal(base) {
		t.Fatalf("milliseconds ModTime = %v (priority LUpdatedAt)", f.ModTime())
	}
	f.CreatedAt = base.UnixMicro()
	if !f.ModTime().Equal(base) {
		t.Fatalf("microseconds ModTime = %v", f.ModTime())
	}

	fileFlag := true
	if (FileItem{File: &fileFlag}).IsDir() {
		t.Fatal("file=true reported as directory")
	}
	dirFlag := false
	if !(FileItem{File: &dirFlag}).IsDir() || !(FileItem{Dir: true}).IsDir() {
		t.Fatal("directory signals not recognized")
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		err  *APIError
		want error
	}{
		{&APIError{Code: 31001}, ErrAuthExpired},
		{&APIError{Code: 31004}, ErrAuthExpired},
		{&APIError{HTTPStatus: http.StatusUnauthorized}, ErrAuthExpired},
		{&APIError{Code: 14013}, ErrNotFound},
		{&APIError{Code: 21001}, ErrNotFound},
		{&APIError{HTTPStatus: http.StatusNotFound}, ErrNotFound},
		{&APIError{Code: 23008}, ErrConflict},
		{&APIError{Code: 14012}, ErrInvalidName},
		{&APIError{Code: 32003}, ErrQuotaExceeded},
		{&APIError{Code: 32004}, ErrTooLarge},
		{&APIError{Code: 429}, ErrRateLimited},
		{&APIError{HTTPStatus: http.StatusTooManyRequests}, ErrRateLimited},
	}
	for i, tc := range cases {
		if !errors.Is(tc.err, tc.want) {
			t.Errorf("case %d: errors.Is(%v, %v) = false", i, tc.err, tc.want)
		}
	}
	wrapped := errors.Join(errors.New("outer"), &APIError{HTTPStatus: 404, Endpoint: "/x", Message: "gone"})
	var ae *APIError
	if !errors.As(wrapped, &ae) || ae.Endpoint != "/x" || !errors.Is(wrapped, ErrNotFound) {
		t.Fatal("errors.As/Is through Join failed")
	}
	if got := apiError("/x", 418, envelope{Message: "  line1\n line2  "}).Message; got != "line1 line2" {
		t.Fatalf("apiError message = %q", got)
	}
	if got := trimForError(strings.Repeat("x", 20), 5); got != "xxxxx..." {
		t.Fatalf("trimForError = %q", got)
	}
	if (&APIError{HTTPStatus: 503}).Temporary() != true {
		t.Fatal("503 should be temporary")
	}
}

func TestOSSCanonicalStringsAndURLs(t *testing.T) {
	const date = "Mon, 02 Jan 2006 15:04:05 GMT"
	part := buildPartAuthMeta("application/octet-stream", date, "bkt", "dir/a b&c.txt", "up-1", 2)
	wantPart := "PUT\n\napplication/octet-stream\n" + date + "\nx-oss-date:" + date + "\nx-oss-user-agent:" + ossUserAgent + "\n/bkt/dir/a b&c.txt?partNumber=2&uploadId=up-1"
	if part != wantPart {
		t.Fatalf("part auth meta mismatch\n got: %q\nwant: %q", part, wantPart)
	}
	withCB := buildCommitAuthMeta("md5b64", date, "Y2I=", "bkt", "key", "up-1")
	wantCB := "POST\nmd5b64\napplication/xml\n" + date + "\nx-oss-callback:Y2I=\nx-oss-date:" + date + "\nx-oss-user-agent:" + ossUserAgent + "\n/bkt/key?uploadId=up-1"
	if withCB != wantCB {
		t.Fatalf("commit auth meta with callback mismatch\n got: %q\nwant: %q", withCB, wantCB)
	}
	noCB := buildCommitAuthMeta("md5b64", date, "", "bkt", "key", "up-1")
	wantNoCB := "POST\nmd5b64\napplication/xml\n" + date + "\nx-oss-date:" + date + "\nx-oss-user-agent:" + ossUserAgent + "\n/bkt/key?uploadId=up-1"
	if noCB != wantNoCB {
		t.Fatalf("commit auth meta without callback mismatch\n got: %q\nwant: %q", noCB, wantNoCB)
	}

	c := &Client{opts: Options{AllowInsecure: true}}
	q := url.Values{"partNumber": {"2"}, "uploadId": {"up-1"}}
	got, err := c.buildOSSURL("https://oss.example.com", "bkt", "dir/a b&c.txt", q)
	if err != nil {
		t.Fatal(err)
	}
	wantVirtual := "https://bkt.oss.example.com/dir/" + url.PathEscape("a b&c.txt") + "?partNumber=2&uploadId=up-1"
	if got != wantVirtual {
		t.Fatalf("virtual-host OSS URL = %q, want %q", got, wantVirtual)
	}
	got, err = c.buildOSSURL("http://127.0.0.1:9999", "bkt", "dir/a b&c.txt", q)
	if err != nil {
		t.Fatal(err)
	}
	wantLocal := "http://127.0.0.1:9999/bkt/dir/" + url.PathEscape("a b&c.txt") + "?partNumber=2&uploadId=up-1"
	if got != wantLocal {
		t.Fatalf("path-style OSS URL = %q, want %q", got, wantLocal)
	}
	got, err = c.buildOSSURL("http://127.0.0.1:9999/oss", "bkt", "key", nil)
	if err != nil || got != "http://127.0.0.1:9999/oss/key" {
		t.Fatalf("base-path OSS URL = %q, err=%v", got, err)
	}
	if got, err := c.buildOSSURL("oss.example.com", "bkt", "key", nil); err != nil || got != "https://bkt.oss.example.com/key" {
		t.Fatalf("scheme-less OSS URL = %q, err=%v", got, err)
	}
}

func TestURLSecurityHelpers(t *testing.T) {
	for host, want := range map[string]bool{
		"quark.cn": true, "drive-pc.quark.cn": true, "pan.quark.cn.": true,
		"uc.cn": true, "some.uc.cn": true,
		"evilquark.cn": false, "quark.cn.evil.test": false, "aliyuncs.com": false, "127.0.0.1": false, "": false,
	} {
		if got := hostMayReceiveCookies(host); got != want {
			t.Errorf("hostMayReceiveCookies(%q) = %v, want %v", host, got, want)
		}
	}
	prod := &Client{opts: Options{}}
	if _, err := prod.validateDataURL("http://cdn.example.com/x"); err == nil {
		t.Fatal("production client accepted http data URL")
	}
	for _, bad := range []string{"ftp://cdn.example.com/x", "https://user:pass@cdn.example.com/x", "https:///nohost", "file:///etc/passwd", ""} {
		if _, err := prod.validateDataURL(bad); err == nil {
			t.Errorf("validateDataURL(%q) accepted bad URL", bad)
		}
	}
	if _, err := prod.validateDataURL("https://cdn.example.com/x"); err != nil {
		t.Fatalf("https URL rejected: %v", err)
	}
	testClient := &Client{opts: Options{AllowInsecure: true}}
	if _, err := testClient.validateDataURL("http://127.0.0.1:8080/x"); err != nil {
		t.Fatalf("loopback http rejected in test mode: %v", err)
	}
	if _, err := testClient.validateDataURL("ftp://127.0.0.1/x"); err == nil {
		t.Fatal("ftp URL accepted in test mode")
	}

	if s, total, ok := parseContentRangeStart("bytes 10-19/100"); !ok || s != 10 || total != 100 {
		t.Fatalf("parseContentRangeStart = %d,%d,%v", s, total, ok)
	}
	if s, total, ok := parseContentRangeStart("BYTES 0-0/*"); !ok || s != 0 || total != -1 {
		t.Fatalf("parseContentRangeStart wildcard = %d,%d,%v", s, total, ok)
	}
	if _, _, ok := parseContentRangeStart("items 0-1/2"); ok {
		t.Fatal("non-bytes Content-Range accepted")
	}
}

func TestUUIDv4(t *testing.T) {
	id, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		t.Fatalf("bad UUID layout: %q", id)
	}
	if id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		t.Fatalf("not UUIDv4: %q", id)
	}
	other, _ := newUUIDv4()
	if id == other {
		t.Fatal("two UUIDs were identical")
	}
}

func TestDownloadReaderSeekErrors(t *testing.T) {
	c := NewClient(nil, Options{})
	r, err := c.OpenReader(nil, "fid", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative seek accepted")
	}
	if _, err := r.Seek(0, 99); err == nil {
		t.Fatal("invalid whence accepted")
	}
	if pos, err := r.Seek(-2, io.SeekEnd); err != nil || pos != 8 {
		t.Fatalf("SeekEnd = %d, %v", pos, err)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close = %v, want os.ErrClosed", err)
	}
}

func TestOfficialDesktopDownloadSemantics(t *testing.T) {
	// Official 7.7.5.1119 renderer: generateUserAgentForFusionQuantumWindow()
	// appends this marker to the native UA. Without it the real download API
	// rejects multi-GiB files with code 23018.
	for _, want := range []string{"QuarkPC/7.7.5.1119", "quark-cloud-drive/2.5.40 Channel/pckk_other_ch"} {
		if !strings.Contains(DefaultUserAgent, want) {
			t.Fatalf("DefaultUserAgent %q missing official marker %q", DefaultUserAgent, want)
		}
	}

	now := time.Unix(1_800_000_000, 0)
	sec := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	cases := []struct {
		name string
		url  string
		want bool
	}{
		{"auth_key well before expiry", "https://dl.example/x?auth_key=" + sec(time.Hour) + "&sig=aa", false},
		{"auth_key exactly 30min before", "https://dl.example/x?auth_key=" + sec(1800*time.Second), true},
		{"auth_key 30min+1s before", "https://dl.example/x?auth_key=" + sec(1801*time.Second), false},
		{"auth_key leading digits", "https://dl.example/x?auth_key=" + sec(1700*time.Second) + "suffix", true},
		{"Expires fallback", "https://dl.example/x?auth_key=opaque&Expires=" + sec(1700*time.Second), true},
		{"opaque fields never proactive", "https://dl.example/x?auth_key=opaque&sig=aa", false},
		{"already expired", "https://dl.example/x?Expires=" + sec(-time.Minute), true},
	}
	for _, tc := range cases {
		if got := downloadURLExpiring(tc.url, now); got != tc.want {
			t.Errorf("%s: downloadURLExpiring = %v, want %v", tc.name, got, tc.want)
		}
	}

	ae := apiError("/1/clouddrive/file/download", http.StatusBadRequest, envelope{Status: 400, Code: 23018, Message: "download file size limit[fid]"})
	if !errors.Is(ae, ErrDownloadUnsupported) || ae.Tip != "文件不支持下载" {
		t.Fatalf("23018 mapping: tip=%q err=%v", ae.Tip, ae)
	}
	if !strings.Contains(ae.Error(), "文件不支持下载") || !strings.Contains(ae.Error(), "code=23018") {
		t.Fatalf("APIError.Error() should contain tip and code: %q", ae.Error())
	}
	for code, tip := range map[int]string{38001: "文件不支持下载", 41060: "版权文件不支持下载", 25004: "文件总大小超限"} {
		e := apiError("/1/clouddrive/file/download", http.StatusBadRequest, envelope{Code: code})
		if !errors.Is(e, ErrDownloadUnsupported) || e.Tip != tip {
			t.Errorf("code %d: tip=%q unsupported=%v", code, e.Tip, errors.Is(e, ErrDownloadUnsupported))
		}
	}
	if errors.Is(&APIError{Code: 23005}, ErrDownloadUnsupported) {
		t.Fatal("transient code 23005 must not be reported as unsupported")
	}
}
