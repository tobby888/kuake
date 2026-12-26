package dav_test

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

type env struct {
	mock     *testquark.Server
	client   *quark.Client
	fs       *dav.FileSystem
	handler  http.Handler
	ts       *httptest.Server
	username string
	password string
}

func newEnv(t *testing.T, readOnly, withAuth bool) *env {
	t.Helper()
	s := testquark.New(t)
	store := quark.NewCookieStore("")
	client := quark.NewClient(store, quark.Options{
		DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL,
		AllowInsecure: true, CacheTTL: time.Minute,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := client.LoginWithQR(ctx, quark.LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode:     func(string) error { return nil },
	}); err != nil {
		t.Fatalf("mock login: %v", err)
	}
	fs, err := dav.NewFileSystem(client, dav.Options{ReadOnly: readOnly, TempDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewFileSystem: %v", err)
	}
	e := &env{mock: s, client: client, fs: fs}
	opts := dav.ServerOptions{Logger: log.New(io.Discard, "", 0)}
	if withAuth {
		e.username, e.password = "alice", "secret"
		opts.Username, opts.Password = e.username, e.password
	}
	e.handler = dav.NewHandler(fs, opts)
	e.ts = httptest.NewServer(e.handler)
	t.Cleanup(e.ts.Close)
	return e
}

func (e *env) url(p string) string {
	base, _ := url.Parse(e.ts.URL)
	base.Path = p
	base.RawQuery = ""
	return base.String()
}

func (e *env) req(t *testing.T, method, p string, body io.Reader, auth bool) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, e.url(p), body)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, p, err)
	}
	if auth {
		req.SetBasicAuth(e.username, e.password)
	}
	return req
}

func (e *env) do(t *testing.T, req *http.Request) (*http.Response, []byte) {
	t.Helper()
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, body
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/><D:getetag/></D:prop></D:propfind>`

type msProp struct {
	ResourceType struct {
		Collection *struct{} `xml:"collection"`
	} `xml:"resourcetype"`
	Length int64  `xml:"getcontentlength"`
	ETag   string `xml:"getetag"`
}

type msPropstat struct {
	Prop   msProp `xml:"prop"`
	Status string `xml:"status"`
}

type msResponse struct {
	Href     string       `xml:"href"`
	Propstat []msPropstat `xml:"propstat"`
}

type multistatus struct {
	Responses []msResponse `xml:"response"`
}

func parseMultistatus(t *testing.T, body []byte) multistatus {
	t.Helper()
	var ms multistatus
	if err := xml.Unmarshal(body, &ms); err != nil {
		t.Fatalf("decode multistatus XML: %v\n%s", err, body)
	}
	return ms
}

func (r msResponse) collection() bool {
	for _, ps := range r.Propstat {
		if ps.Prop.ResourceType.Collection != nil {
			return true
		}
	}
	return false
}

func (r msResponse) length() int64 {
	var n int64
	for _, ps := range r.Propstat {
		if ps.Prop.Length > n {
			n = ps.Prop.Length
		}
	}
	return n
}

func (r msResponse) etag() string {
	for _, ps := range r.Propstat {
		if ps.Prop.ETag != "" {
			return ps.Prop.ETag
		}
	}
	return ""
}

func hrefPath(t *testing.T, href string) string {
	t.Helper()
	u, err := url.Parse(href)
	if err != nil {
		t.Fatalf("parse href %q: %v", href, err)
	}
	p, err := url.PathUnescape(u.Path)
	if err != nil {
		t.Fatalf("unescape href %q: %v", href, err)
	}
	if p == "" || p == "/" {
		return "/"
	}
	return strings.TrimSuffix(p, "/")
}

func (e *env) propfind(t *testing.T, p, depth string, auth bool) (*http.Response, multistatus) {
	t.Helper()
	req := e.req(t, "PROPFIND", p, strings.NewReader(propfindBody), auth)
	req.Header.Set("Depth", depth)
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	resp, body := e.do(t, req)
	var ms multistatus
	if resp.StatusCode == http.StatusMultiStatus {
		ms = parseMultistatus(t, body)
	}
	return resp, ms
}

func TestBasicAuthPROPFINDGetHeadRange(t *testing.T) {
	e := newEnv(t, false, true)
	docs := e.mock.CreateFolder("0", "docs")
	e.mock.CreateFile(docs, "a&b.txt", []byte("hello"))
	e.mock.CreateFile("0", "root.txt", []byte("0123456789"))
	e.client.InvalidateCache()

	resp, _ := e.propfind(t, "/", "1", false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PROPFIND = %d, want 401", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("missing Basic challenge: %q", resp.Header.Get("WWW-Authenticate"))
	}
	wrong := e.req(t, "PROPFIND", "/", strings.NewReader(propfindBody), false)
	wrong.SetBasicAuth("alice", "wrong-password")
	wrong.Header.Set("Depth", "1")
	if resp, _ := e.do(t, wrong); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong-password PROPFIND = %d, want 401", resp.StatusCode)
	}

	resp, ms := e.propfind(t, "/", "1", true)
	if resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("PROPFIND / = %d, want 207", resp.StatusCode)
	}
	if len(ms.Responses) != 3 {
		t.Fatalf("PROPFIND / depth 1 returned %d responses, want 3: %+v", len(ms.Responses), ms.Responses)
	}
	byPath := map[string]msResponse{}
	for _, r := range ms.Responses {
		byPath[hrefPath(t, r.Href)] = r
	}
	root, ok := byPath["/"]
	if !ok || !root.collection() {
		t.Fatalf("root response missing or not a collection: %+v", byPath)
	}
	if d, ok := byPath["/docs"]; !ok || !d.collection() {
		t.Fatalf("docs response missing or not a collection: %+v", byPath)
	}
	if f, ok := byPath["/root.txt"]; !ok || f.collection() || f.length() != 10 {
		t.Fatalf("root.txt response unexpected: ok=%v %+v", ok, f)
	}

	resp, ms = e.propfind(t, "/docs/a&b.txt", "0", true)
	if resp.StatusCode != http.StatusMultiStatus || len(ms.Responses) != 1 {
		t.Fatalf("PROPFIND file = %d responses=%d", resp.StatusCode, len(ms.Responses))
	}
	if got := hrefPath(t, ms.Responses[0].Href); got != "/docs/a&b.txt" {
		t.Fatalf("file href = %q", got)
	}
	if ms.Responses[0].collection() || ms.Responses[0].length() != 5 {
		t.Fatalf("file props unexpected: %+v", ms.Responses[0])
	}
	if ms.Responses[0].etag() == "" {
		t.Fatal("file PROPFIND did not expose an ETag from MD5")
	}
	if resp, _ := e.propfind(t, "/does-not-exist", "0", true); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("PROPFIND missing = %d, want 404", resp.StatusCode)
	}

	resp, body := e.do(t, e.req(t, "GET", "/docs/a&b.txt", nil, true))
	if resp.StatusCode != http.StatusOK || string(body) != "hello" {
		t.Fatalf("GET = %d %q", resp.StatusCode, body)
	}
	resp, body = e.do(t, e.req(t, "HEAD", "/root.txt", nil, true))
	if resp.StatusCode != http.StatusOK || resp.ContentLength != 10 || len(body) != 0 {
		t.Fatalf("HEAD = %d len=%d body=%d", resp.StatusCode, resp.ContentLength, len(body))
	}
	rangeReq := e.req(t, "GET", "/root.txt", nil, true)
	rangeReq.Header.Set("Range", "bytes=2-5")
	resp, body = e.do(t, rangeReq)
	if resp.StatusCode != http.StatusPartialContent || string(body) != "2345" || resp.Header.Get("Content-Range") != "bytes 2-5/10" {
		t.Fatalf("Range GET = %d %q Content-Range=%q", resp.StatusCode, body, resp.Header.Get("Content-Range"))
	}
	suffixReq := e.req(t, "GET", "/root.txt", nil, true)
	suffixReq.Header.Set("Range", "bytes=-3")
	resp, body = e.do(t, suffixReq)
	if resp.StatusCode != http.StatusPartialContent || string(body) != "789" {
		t.Fatalf("suffix Range GET = %d %q", resp.StatusCode, body)
	}
	resp, _ = e.do(t, e.req(t, "OPTIONS", "/", nil, true))
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("DAV"), "1") || !strings.Contains(resp.Header.Get("DAV"), "2") {
		t.Fatalf("OPTIONS = %d DAV=%q", resp.StatusCode, resp.Header.Get("DAV"))
	}
}

func rootNames(e *env) []string {
	var names []string
	for _, n := range e.mock.Snapshot() {
		names = append(names, n.FileName)
	}
	return names
}

func TestWritePutOverwriteEmptyAndFailures(t *testing.T) {
	e := newEnv(t, false, false)

	if resp, body := e.do(t, e.req(t, "MKCOL", "/dir1", nil, false)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL = %d %s", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, e.req(t, "MKCOL", "/dir1", nil, false)); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("duplicate MKCOL = %d, want 405", resp.StatusCode)
	}
	if resp, _ := e.do(t, e.req(t, "MKCOL", "/missing-parent/child", nil, false)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("MKCOL missing parent = %d, want 409", resp.StatusCode)
	}

	beforePre := e.mock.PreCount()
	resp, body := e.do(t, e.req(t, "PUT", "/dir1/hello.txt", strings.NewReader("hello world"), false))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT new = %d %s", resp.StatusCode, body)
	}
	if e.mock.PreCount() != beforePre+1 {
		t.Fatalf("PUT new pre calls = %d, want 1", e.mock.PreCount()-beforePre)
	}
	if n, ok := e.mock.FindByPath("/dir1/hello.txt"); !ok || string(n.Data) != "hello world" {
		t.Fatalf("PUT new node = %+v ok=%v", n, ok)
	}
	resp, body = e.do(t, e.req(t, "GET", "/dir1/hello.txt", nil, false))
	if resp.StatusCode != http.StatusOK || string(body) != "hello world" {
		t.Fatalf("GET after PUT = %d %q", resp.StatusCode, body)
	}

	// Overwrite via hidden backup rename: one pre call, exactly one final entry,
	// no backup left behind, and GET sees the new bytes.
	beforePre = e.mock.PreCount()
	resp, body = e.do(t, e.req(t, "PUT", "/dir1/hello.txt", strings.NewReader("replacement content, longer than before"), false))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT overwrite = %d %s", resp.StatusCode, body)
	}
	if e.mock.PreCount() != beforePre+1 {
		t.Fatalf("PUT overwrite pre calls = %d, want 1", e.mock.PreCount()-beforePre)
	}
	dir1, _ := e.mock.FindByPath("/dir1")
	children := e.mock.Children(dir1.FID)
	if len(children) != 1 || children[0].FileName != "hello.txt" || string(children[0].Data) != "replacement content, longer than before" {
		t.Fatalf("children after overwrite = %+v", children)
	}
	for _, name := range rootNames(e) {
		if strings.HasPrefix(name, ".quarkdav-") {
			t.Fatalf("backup/staging entry leaked after overwrite: %q", name)
		}
	}
	resp, body = e.do(t, e.req(t, "GET", "/dir1/hello.txt", nil, false))
	if resp.StatusCode != http.StatusOK || string(body) != "replacement content, longer than before" {
		t.Fatalf("GET after overwrite = %d %q", resp.StatusCode, body)
	}

	// Empty PUT.
	resp, body = e.do(t, e.req(t, "PUT", "/dir1/empty.bin", nil, false))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT empty = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dir1/empty.bin"); !ok || n.Size != 0 || len(n.Data) != 0 {
		t.Fatalf("empty PUT node = %+v ok=%v", n, ok)
	}

	// Upstream OSS failure while overwriting: x/net/webdav's 405 is rewritten
	// to 502, and the original file/name is restored from the backup.
	e.mock.CreateFile("0", "keep.txt", []byte("original-keep"))
	e.client.InvalidateCache()
	e.mock.SetFailUploadName("keep.txt")
	resp, body = e.do(t, e.req(t, "PUT", "/keep.txt", strings.NewReader("new content that will fail upstream"), false))
	e.mock.SetFailUploadName("")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("failed overwrite PUT = %d %s, want 502", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/keep.txt"); !ok || string(n.Data) != "original-keep" {
		t.Fatalf("original file not restored after failed overwrite: ok=%v data=%q", ok, n.Data)
	}
	for _, name := range rootNames(e) {
		if strings.HasPrefix(name, ".quarkdav-") {
			t.Fatalf("backup entry leaked after failed overwrite: %q", name)
		}
	}

	// Failure while creating a new file publishes nothing.
	e.mock.SetFailUploadName("badnew.txt")
	resp, body = e.do(t, e.req(t, "PUT", "/badnew.txt", strings.NewReader("never published"), false))
	e.mock.SetFailUploadName("")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("failed new PUT = %d %s, want 502", resp.StatusCode, body)
	}
	if _, ok := e.mock.FindByPath("/badnew.txt"); ok {
		t.Fatal("failed new PUT left a remote entry")
	}
	if resp, _ := e.do(t, e.req(t, "GET", "/badnew.txt", nil, false)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET failed new file = %d, want 404", resp.StatusCode)
	}
}

func TestTruncatedPutNeverPublishes(t *testing.T) {
	e := newEnv(t, false, false)
	e.mock.CreateFile("0", "partial.txt", []byte("original-partial"))
	e.client.InvalidateCache()
	beforePre := e.mock.PreCount()

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPut, e.url("/partial.txt"), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 4096 // more than the writer will deliver before failing
	go func() {
		_, _ = pw.Write([]byte("only a prefix"))
		_ = pw.CloseWithError(errors.New("simulated client abort"))
	}()
	if resp, err := e.ts.Client().Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("truncated PUT unexpectedly returned HTTP %d", resp.StatusCode)
	}

	// Give the server handler time to run io.Copy, Stat, Close and return.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, body := e.do(t, e.req(t, "GET", "/partial.txt", nil, false))
		if resp.StatusCode == http.StatusOK && string(body) == "original-partial" && e.mock.PreCount() == beforePre {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("original changed or upload started after truncated PUT: status=%d body=%q preDelta=%d", resp.StatusCode, body, e.mock.PreCount()-beforePre)
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if e.mock.PreCount() != beforePre {
		t.Fatalf("truncated PUT reached upload/pre %d time(s)", e.mock.PreCount()-beforePre)
	}
	for _, name := range rootNames(e) {
		if strings.HasPrefix(name, ".quarkdav-") {
			t.Fatalf("backup entry leaked after truncated PUT: %q", name)
		}
	}
}

func TestMoveCopyDeleteAndLock(t *testing.T) {
	e := newEnv(t, false, false)
	src := e.mock.CreateFolder("0", "src")
	dst := e.mock.CreateFolder("0", "dst")
	e.mock.CreateFile(src, "a.txt", []byte("A"))
	e.mock.CreateFile(src, "b.txt", []byte("B"))
	e.mock.CreateFile(dst, "existing.txt", []byte("E"))
	e.client.InvalidateCache()

	move := func(srcPath, dstPath, overwrite string) (*http.Response, []byte) {
		req := e.req(t, "MOVE", srcPath, nil, false)
		req.Header.Set("Destination", e.url(dstPath))
		if overwrite != "" {
			req.Header.Set("Overwrite", overwrite)
		}
		return e.do(t, req)
	}
	// Same-folder rename.
	if resp, body := move("/src/a.txt", "/src/renamed.txt", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("MOVE rename = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/src/renamed.txt"); !ok || string(n.Data) != "A" {
		t.Fatalf("renamed file = %+v ok=%v", n, ok)
	}
	if _, ok := e.mock.FindByPath("/src/a.txt"); ok {
		t.Fatal("old name still exists after MOVE")
	}
	// Cross-folder move that also changes the basename.
	if resp, body := move("/src/renamed.txt", "/dst/moved.txt", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("MOVE cross+rename = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dst/moved.txt"); !ok || string(n.Data) != "A" {
		t.Fatalf("moved file = %+v ok=%v", n, ok)
	}
	for _, name := range rootNames(e) {
		if strings.HasPrefix(name, ".quarkdav-mv-") {
			t.Fatalf("move staging entry leaked: %q", name)
		}
	}
	// Cross-folder move with the same basename.
	e.mock.CreateFile(src, "same.txt", []byte("SAME"))
	e.client.InvalidateCache()
	if resp, body := move("/src/same.txt", "/dst/same.txt", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("MOVE same basename = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dst/same.txt"); !ok || string(n.Data) != "SAME" {
		t.Fatalf("moved same.txt = %+v ok=%v", n, ok)
	}

	// Overwrite=F must fail without touching either side.
	e.mock.CreateFile(src, "over.txt", []byte("NEW"))
	e.mock.CreateFile(dst, "over.txt", []byte("OLD"))
	e.client.InvalidateCache()
	if resp, body := move("/src/over.txt", "/dst/over.txt", "F"); resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("MOVE Overwrite:F = %d %s, want 412", resp.StatusCode, body)
	}
	if n, _ := e.mock.FindByPath("/src/over.txt"); string(n.Data) != "NEW" {
		t.Fatal("source changed after rejected MOVE")
	}
	if n, _ := e.mock.FindByPath("/dst/over.txt"); string(n.Data) != "OLD" {
		t.Fatal("destination changed after rejected MOVE")
	}
	// Overwrite=T replaces the destination.
	if resp, body := move("/src/over.txt", "/dst/over.txt", "T"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("MOVE Overwrite:T = %d %s, want 204", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dst/over.txt"); !ok || string(n.Data) != "NEW" {
		t.Fatalf("overwritten destination = %+v ok=%v", n, ok)
	}
	if _, ok := e.mock.FindByPath("/src/over.txt"); ok {
		t.Fatal("source still exists after overwrite MOVE")
	}

	// COPY file, COPY overwrite, and recursive COPY of a folder.
	copyReq := func(srcPath, dstPath, overwrite string) (*http.Response, []byte) {
		req := e.req(t, "COPY", srcPath, nil, false)
		req.Header.Set("Destination", e.url(dstPath))
		if overwrite != "" {
			req.Header.Set("Overwrite", overwrite)
		}
		return e.do(t, req)
	}
	if resp, body := copyReq("/dst/moved.txt", "/dst/copied.txt", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("COPY file = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dst/copied.txt"); !ok || string(n.Data) != "A" {
		t.Fatalf("copied file = %+v ok=%v", n, ok)
	}
	if n, ok := e.mock.FindByPath("/dst/moved.txt"); !ok || string(n.Data) != "A" {
		t.Fatalf("COPY modified source: %+v ok=%v", n, ok)
	}
	if resp, body := copyReq("/dst/moved.txt", "/dst/copied.txt", "T"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("COPY overwrite = %d %s, want 204", resp.StatusCode, body)
	}
	sub := e.mock.CreateFolder(src, "sub")
	e.mock.CreateFile(sub, "n.txt", []byte("N"))
	e.client.InvalidateCache()
	if resp, body := copyReq("/src", "/src-copy", ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("COPY folder = %d %s", resp.StatusCode, body)
	}
	for p, want := range map[string]string{"/src-copy/b.txt": "B", "/src-copy/sub/n.txt": "N"} {
		if n, ok := e.mock.FindByPath(p); !ok || string(n.Data) != want {
			t.Fatalf("copied folder entry %s = %+v ok=%v, want %q", p, n, ok, want)
		}
	}
	if _, ok := e.mock.FindByPath("/src-copy/same.txt"); ok {
		t.Fatal("COPY folder included same.txt even though it had been moved out of /src earlier")
	}
	if _, ok := e.mock.FindByPath("/src/b.txt"); !ok {
		t.Fatal("COPY folder removed source content")
	}

	// DELETE file, folder (recursive), and missing.
	if resp, body := e.do(t, e.req(t, "DELETE", "/dst/over.txt", nil, false)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE file = %d %s", resp.StatusCode, body)
	}
	if _, ok := e.mock.FindByPath("/dst/over.txt"); ok {
		t.Fatal("deleted file still exists")
	}
	if resp, body := e.do(t, e.req(t, "DELETE", "/src-copy", nil, false)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE folder = %d %s", resp.StatusCode, body)
	}
	for _, p := range []string{"/src-copy/b.txt", "/src-copy/sub/n.txt"} {
		if _, ok := e.mock.FindByPath(p); ok {
			t.Fatalf("deleted folder child still exists: %s", p)
		}
	}
	if resp, _ := e.do(t, e.req(t, "DELETE", "/never-existed", nil, false)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE missing = %d, want 404", resp.StatusCode)
	}

	// LOCK a not-yet-existing resource: x/net/webdav creates an empty file for
	// the lock-null resource, then enforces the lock on PUT.
	lockBody := `<?xml version="1.0" encoding="utf-8"?><D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype><D:owner><D:href>quarkdav-test</D:href></D:owner></D:lockinfo>`
	lockReq := e.req(t, "LOCK", "/dst/lock.txt", strings.NewReader(lockBody), false)
	lockReq.Header.Set("Content-Type", "application/xml; charset=utf-8")
	lockReq.Header.Set("Timeout", "Second-3600")
	lockReq.Header.Set("Depth", "0")
	lockResp, lockRespBody := e.do(t, lockReq)
	if lockResp.StatusCode != http.StatusOK && lockResp.StatusCode != http.StatusCreated {
		t.Fatalf("LOCK = %d %s", lockResp.StatusCode, lockRespBody)
	}
	lockToken := lockResp.Header.Get("Lock-Token")
	if lockToken == "" {
		t.Fatalf("LOCK response has no Lock-Token: headers=%v", lockResp.Header)
	}
	if n, ok := e.mock.FindByPath("/dst/lock.txt"); !ok || n.Size != 0 {
		t.Fatalf("lock-null resource was not created as empty file: ok=%v node=%+v", ok, n)
	}
	if resp, body := e.do(t, e.req(t, "PUT", "/dst/lock.txt", strings.NewReader("blocked"), false)); resp.StatusCode != http.StatusLocked {
		t.Fatalf("PUT to locked resource = %d %s, want 423", resp.StatusCode, body)
	}
	putLocked := e.req(t, "PUT", "/dst/lock.txt", strings.NewReader("locked content"), false)
	putLocked.Header.Set("If", "("+lockToken+")")
	if resp, body := e.do(t, putLocked); resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT with lock token = %d %s", resp.StatusCode, body)
	}
	if n, ok := e.mock.FindByPath("/dst/lock.txt"); !ok || string(n.Data) != "locked content" {
		t.Fatalf("locked PUT content = %+v ok=%v", n, ok)
	}
	unlockReq := e.req(t, "UNLOCK", "/dst/lock.txt", nil, false)
	unlockReq.Header.Set("Lock-Token", lockToken)
	if resp, body := e.do(t, unlockReq); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("UNLOCK = %d %s", resp.StatusCode, body)
	}
	if resp, body := e.do(t, e.req(t, "PUT", "/dst/lock.txt", strings.NewReader("after unlock"), false)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT after UNLOCK = %d %s", resp.StatusCode, body)
	}
}

func TestReadOnlyRejectsAllMutations(t *testing.T) {
	e := newEnv(t, true, false)
	e.mock.CreateFile("0", "ro.txt", []byte("read only"))
	e.client.InvalidateCache()
	beforePre := e.mock.PreCount()
	beforeNodes := len(e.mock.Snapshot())

	if resp, body := e.do(t, e.req(t, "GET", "/ro.txt", nil, false)); resp.StatusCode != http.StatusOK || string(body) != "read only" {
		t.Fatalf("read-only GET = %d %q", resp.StatusCode, body)
	}
	if resp, _ := e.propfind(t, "/", "1", false); resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("read-only PROPFIND = %d", resp.StatusCode)
	}
	checks := []struct {
		method string
		path   string
		body   io.Reader
		dest   string
	}{
		{"PUT", "/ro.txt", strings.NewReader("changed"), ""},
		{"PUT", "/new.txt", strings.NewReader("new"), ""},
		{"MKCOL", "/newdir", nil, ""},
		{"DELETE", "/ro.txt", nil, ""},
		{"MOVE", "/ro.txt", nil, "/moved.txt"},
		{"COPY", "/ro.txt", nil, "/copied.txt"},
		{"LOCK", "/ro.txt", strings.NewReader(`<D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockinfo>`), ""},
	}
	for _, c := range checks {
		req := e.req(t, c.method, c.path, c.body, false)
		if c.dest != "" {
			req.Header.Set("Destination", e.url(c.dest))
		}
		if c.method == "LOCK" {
			req.Header.Set("Content-Type", "application/xml")
			req.Header.Set("Timeout", "Second-3600")
		}
		resp, body := e.do(t, req)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("read-only %s %s = %d %s, want 403", c.method, c.path, resp.StatusCode, body)
		}
	}
	if after := len(e.mock.Snapshot()); after != beforeNodes {
		t.Fatalf("read-only mount changed node count %d -> %d", beforeNodes, after)
	}
	if e.mock.PreCount() != beforePre {
		t.Fatal("read-only mount reached upload/pre")
	}
	if n, ok := e.mock.FindByPath("/ro.txt"); !ok || string(n.Data) != "read only" {
		t.Fatalf("read-only original changed: %+v ok=%v", n, ok)
	}
	if _, ok := e.mock.FindByPath("/new.txt"); ok {
		t.Fatal("read-only PUT created a file")
	}
}

func TestDirectFileSystemErrors(t *testing.T) {
	s := testquark.New(t)
	store := quark.NewCookieStore("")
	client := quark.NewClient(store, quark.Options{DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL, AllowInsecure: true})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := client.LoginWithQR(ctx, quark.LoginHooks{PollInterval: time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	fs, err := dav.NewFileSystem(client, dav.Options{TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(ctx, "/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing Stat error = %v", err)
	}
	if err := fs.Mkdir(ctx, "/", 0o755); !errors.Is(err, os.ErrExist) {
		t.Fatalf("Mkdir / error = %v", err)
	}
	if err := fs.RemoveAll(ctx, "/"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("RemoveAll / error = %v", err)
	}
	// Rename onto an existing name must report ErrExist for the library's MOVE
	// overwrite logic.
	s.CreateFile("0", "one.txt", []byte("1"))
	s.CreateFile("0", "two.txt", []byte("2"))
	client.InvalidateCache()
	if err := fs.Rename(ctx, "/one.txt", "/two.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("Rename onto existing error = %v", err)
	}
	// A folder cannot be moved into its own subtree.
	if err := fs.Mkdir(ctx, "/parent", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rename(ctx, "/parent", "/parent/child"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("Rename into self subtree error = %v", err)
	}
}

func TestDownloadFailuresNeverMasqueradeAsSuccessfulBody(t *testing.T) {
	// 1) The drive API refuses /file/download (real-world code 23018). GET
	// must surface the failure before committing any bytes.
	e := newEnv(t, false, false)
	fid := e.mock.CreateFile("0", "movie.mp4", patternBytes(512))
	e.client.InvalidateCache()
	e.mock.SetDownloadFailure(23018, "download file size limit["+fid+"]")
	var logs bytes.Buffer
	ts := httptest.NewServer(dav.NewHandler(e.fs, dav.ServerOptions{Logger: log.New(&logs, "", 0)}))
	t.Cleanup(ts.Close)

	doReq := func(method, rng string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+"/movie.mp4", nil)
		if err != nil {
			t.Fatal(err)
		}
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s body: %v", method, err)
		}
		return resp, body
	}

	resp, body := doReq(http.MethodGet, "bytes=0-9")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET with code 23018 = %d %q, want 403; logs:\n%s", resp.StatusCode, body, logs.String())
	}
	if resp.Header.Get("Content-Range") != "" {
		t.Fatalf("error response kept stale Content-Range %q", resp.Header.Get("Content-Range"))
	}
	for _, want := range []string{"download unavailable", "23018", "文件不支持下载"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("error body %q missing %q", body, want)
		}
	}
	logText := logs.String()
	for _, want := range []string{"[dav] error GET /movie.mp4", "23018", "-> 403"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("GET error log missing %q:\n%s", want, logText)
		}
	}

	logs.Reset()
	before := e.mock.DownloadRequestCount()
	resp, body = doReq(http.MethodHead, "bytes=0-9")
	if resp.StatusCode != http.StatusPartialContent || resp.ContentLength != 10 || len(body) != 0 {
		t.Fatalf("metadata-only HEAD = %d length=%d body=%q, want 206 with empty body", resp.StatusCode, resp.ContentLength, body)
	}
	if e.mock.DownloadRequestCount() != before || e.mock.CDNGetCount() != 0 {
		t.Fatal("HEAD attempted to sign or download a media file")
	}
	if !strings.Contains(logs.String(), "-> 206") || strings.Contains(logs.String(), "[dav] error HEAD /movie.mp4") {
		t.Fatalf("incorrect HEAD log:\n%s", logs.String())
	}

	// 2) The signed URL was issued, but the first CDN read fails (for example
	// HTTP 403/412). The deferred writer must replace the would-be 206 with 502
	// and log the upstream status; the client must never observe "206 0 bytes".
	e2 := newEnv(t, false, false)
	e2.mock.CreateFile("0", "broken.bin", patternBytes(256))
	e2.client.InvalidateCache()
	e2.mock.SetCDNFailStatus(http.StatusForbidden)
	var logs2 bytes.Buffer
	ts2 := httptest.NewServer(dav.NewHandler(e2.fs, dav.ServerOptions{Logger: log.New(&logs2, "", 0)}))
	t.Cleanup(ts2.Close)
	req, _ := http.NewRequest(http.MethodGet, ts2.URL+"/broken.bin", nil)
	req.Header.Set("Range", "bytes=0-15")
	resp2, err := ts2.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("GET with failing CDN = %d %q, want 502", resp2.StatusCode, body2)
	}
	if resp2.Header.Get("Content-Range") != "" {
		t.Fatalf("CDN failure response kept stale Content-Range %q", resp2.Header.Get("Content-Range"))
	}
	if !strings.Contains(string(body2), "download failed") || !strings.Contains(string(body2), "HTTP 403") {
		t.Fatalf("CDN failure body = %q", body2)
	}
	logText = logs2.String()
	for _, want := range []string{"[dav] error GET /broken.bin", "HTTP 403", "-> 502"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("CDN failure log missing %q:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, "-> 206") || strings.Contains(logText, "-> 200") {
		t.Fatalf("failing CDN read was logged as success:\n%s", logText)
	}
}

func patternBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i%251 + 1)
	}
	return out
}
