package quark_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

func newMockClient(t *testing.T, s *testquark.Server, cacheTTL time.Duration, mutate func(*quark.Options)) (*quark.Client, *quark.CookieStore) {
	t.Helper()
	store := quark.NewCookieStore("")
	opts := quark.Options{
		DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL,
		AllowInsecure: true, CacheTTL: cacheTTL,
	}
	if mutate != nil {
		mutate(&opts)
	}
	return quark.NewClient(store, opts), store
}

func loginClient(t *testing.T, c *quark.Client) quark.AccountInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	acc, err := c.LoginWithQR(ctx, quark.LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode:     func(string) error { return nil },
	})
	if err != nil {
		t.Fatalf("LoginWithQR: %v", err)
	}
	return acc
}

func patternData(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*31 + 7) % 251)
	}
	return out
}

func TestLoginWithQRRedirectCookiesAndSession(t *testing.T) {
	s := testquark.New(t)
	// Keep this test as the regression guard for the original Windows/web
	// profile even when the suite runs on macOS.
	client, store := newMockClient(t, s, time.Minute, func(o *quark.Options) {
		o.Platform = quark.PlatformWindows
	})
	var statuses []quark.QRStatus
	qrCalls := 0
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	acc, err := client.LoginWithQR(ctx, quark.LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode: func(raw string) error {
			qrCalls++
			u, err := url.Parse(raw)
			if err != nil {
				return err
			}
			if u.Scheme != "https" || u.Host != "su.quark.cn" || u.Path != "/4_eMHBJ" {
				t.Errorf("unexpected QR URL shape: %s", raw)
			}
			q := u.Query()
			if q.Get("token") == "" || q.Get("client_id") != "532" || q.Get("ssb") != "weblogin" {
				t.Errorf("QR query parameters missing: %v", q)
			}
			if !strings.Contains(q.Get("uc_biz_str"), "IMMERSIVE") {
				t.Errorf("uc_biz_str = %q", q.Get("uc_biz_str"))
			}
			return nil
		},
		OnStatus: func(st quark.QRStatus, _ string) { statuses = append(statuses, st) },
	})
	if err != nil {
		t.Fatalf("LoginWithQR: %v", err)
	}
	if acc.Nickname != "测试用户" {
		t.Fatalf("nickname = %q", acc.Nickname)
	}
	if qrCalls != 1 {
		t.Fatalf("QR callbacks = %d, want 1", qrCalls)
	}
	wantStatuses := []quark.QRStatus{quark.QRWaiting, quark.QRScanned, quark.QRConfirmed}
	if fmt.Sprint(statuses) != fmt.Sprint(wantStatuses) {
		t.Fatalf("statuses = %v, want %v", statuses, wantStatuses)
	}
	// Cookies issued at different points and on different redirect hops must all
	// be present in the flat store.
	for _, name := range []string{"_UP_SESSION", "__pus", "__cookie_on_302", "ctoken", "__puus"} {
		if store.Get(name) == "" {
			t.Errorf("cookie %s missing after login: names=%v", name, store.Names())
		}
	}
	if !store.HasAuthCookie() {
		t.Fatal("HasAuthCookie is false after login")
	}
	if err := client.ValidateSession(ctx); err != nil {
		t.Fatalf("ValidateSession after login: %v", err)
	}
	profile, err := client.AccountInfo(ctx)
	if err != nil || profile.Nickname != "测试用户" {
		t.Fatalf("AccountInfo = %+v, %v", profile, err)
	}

	sessionPath := filepath.Join(t.TempDir(), "nested", "session.json")
	if err := quark.SaveSession(sessionPath, store, acc.Nickname); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(sessionPath)
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("session permission = %o, want 600", perm)
		}
	}
	raw, err := os.ReadFile(sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(store.Get("__pus"))) != true {
		t.Fatal("saved session does not contain the login cookie")
	}
	if strings.Contains(string(raw), "\n  \"cookie\": \"\"") {
		t.Fatal("saved session has an empty cookie")
	}
	loaded, err := quark.LoadSession(sessionPath)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if loaded.Cookie != store.Header() || loaded.Nickname != acc.Nickname || loaded.SavedAt.IsZero() {
		t.Fatalf("loaded session mismatch: nickname=%q savedAt=%v", loaded.Nickname, loaded.SavedAt)
	}
	if _, err := quark.LoadSession(filepath.Join(t.TempDir(), "missing.json")); err == nil || !strings.Contains(err.Error(), "login") {
		t.Fatalf("missing session error = %v", err)
	}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badPath, []byte(`{"cookie":""}`), 0o600)
	if _, err := quark.LoadSession(badPath); err == nil {
		t.Fatal("empty-cookie session loaded")
	}
}

func TestLoginRefreshesExpiredQRAndHandlesCancel(t *testing.T) {
	s := testquark.New(t)
	s.SetPollSequence(50004002, 50004001, 50004003, 2000000)
	client, _ := newMockClient(t, s, time.Minute, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var qrURLs []string
	statuses := map[quark.QRStatus]int{}
	acc, err := client.LoginWithQR(ctx, quark.LoginHooks{
		PollInterval: time.Millisecond,
		OnQRCode: func(raw string) error {
			qrURLs = append(qrURLs, raw)
			return nil
		},
		OnStatus: func(st quark.QRStatus, _ string) { statuses[st]++ },
	})
	if err != nil {
		t.Fatalf("LoginWithQR with expiry: %v", err)
	}
	if acc.Nickname != "测试用户" || len(qrURLs) != 2 || qrURLs[0] == qrURLs[1] {
		t.Fatalf("refresh behaviour: nickname=%q qrURLs=%d", acc.Nickname, len(qrURLs))
	}
	if statuses[quark.QRExpired] != 1 || statuses[quark.QRWaiting] != 1 || statuses[quark.QRScanned] != 1 || statuses[quark.QRConfirmed] != 1 {
		t.Fatalf("status counts = %v", statuses)
	}

	s2 := testquark.New(t)
	s2.SetPollSequence(50004001, 50004004)
	client2, store2 := newMockClient(t, s2, time.Minute, nil)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	_, err = client2.LoginWithQR(ctx2, quark.LoginHooks{PollInterval: time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "cancel") {
		t.Fatalf("cancel error = %v", err)
	}
	if store2.HasAuthCookie() {
		t.Fatal("canceled login stored an auth cookie")
	}
}

func TestListPaginationHTMLDedupeAndMutations(t *testing.T) {
	s := testquark.New(t)
	s.SetPageCap(2)
	s.SetEscapeHTML(true)
	client, _ := newMockClient(t, s, time.Hour, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	names := []string{"a&b.txt", "c d.txt", "c d.txt", "e<f>.txt", "plain.txt"}
	fids := make([]string, len(names))
	for i, name := range names {
		fids[i] = s.CreateFile("0", name, []byte(fmt.Sprintf("content-%d", i)))
	}
	items, err := client.ListDir(ctx, "0")
	if err != nil {
		t.Fatalf("ListDir paginated: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("ListDir returned %d entries, want 4 after dedupe: %+v", len(items), items)
	}
	byName := map[string]quark.FileItem{}
	for _, it := range items {
		byName[it.FileName] = it
		if it.FileName == "" || strings.HasPrefix(it.FileName, ".") && it.FileName == "." {
			t.Errorf("invalid listed name %q", it.FileName)
		}
	}
	for _, want := range []string{"a&b.txt", "c d.txt", "e<f>.txt", "plain.txt"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("decoded name %q missing from %v", want, byName)
		}
	}
	if byName["c d.txt"].FID != fids[1] {
		t.Errorf("duplicate name kept %q, want first fid %q", byName["c d.txt"].FID, fids[1])
	}

	// The second call is served from the 5s(custom 1h) cache, not a fresh scan.
	s.CreateFile("0", "added-later.txt", []byte("later"))
	if cached, err := client.ListDir(ctx, "0"); err != nil || len(cached) != 4 {
		t.Fatalf("cached ListDir = %d entries, err=%v; want 4", len(cached), err)
	}
	client.InvalidateCache()
	if fresh, err := client.ListDir(ctx, "0"); err != nil || len(fresh) != 5 {
		t.Fatalf("fresh ListDir = %d entries, err=%v; want 5", len(fresh), err)
	}

	docsFID, err := client.CreateFolder(ctx, "0", "docs")
	if err != nil {
		t.Fatalf("CreateFolder docs: %v", err)
	}
	if _, err := client.CreateFolder(ctx, "0", "docs"); !errors.Is(err, quark.ErrConflict) {
		t.Fatalf("duplicate CreateFolder error = %v, want ErrConflict", err)
	}
	subFID, err := client.CreateFolder(ctx, docsFID, "sub")
	if err != nil {
		t.Fatalf("CreateFolder sub: %v", err)
	}
	s.CreateFile(subFID, "x.txt", []byte("nested"))
	client.InvalidateCache()
	item, err := client.StatPath(ctx, "/docs/sub/x.txt")
	if err != nil || item.FileName != "x.txt" || item.Size != 6 || item.IsDir() {
		t.Fatalf("StatPath nested = %+v, %v", item, err)
	}
	if _, err := client.StatPath(ctx, "/docs/missing"); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("missing StatPath error = %v", err)
	}
	if _, err := client.StatPath(ctx, "/a&b.txt/child"); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("non-folder parent StatPath error = %v", err)
	}
	if child, err := client.FindChild(ctx, docsFID, "sub"); err != nil || child.FID != subFID {
		t.Fatalf("FindChild = %+v, %v", child, err)
	}

	// Rename, conflict, move and delete. Move/delete run asynchronously so the
	// task polling path is exercised as well.
	if err := client.RenameFID(ctx, fids[0], "plain.txt"); !errors.Is(err, quark.ErrConflict) {
		t.Fatalf("rename onto existing error = %v, want ErrConflict", err)
	}
	if err := client.RenameFID(ctx, fids[0], "renamed.bin"); err != nil {
		t.Fatalf("RenameFID: %v", err)
	}
	if _, err := client.StatPath(ctx, "/renamed.bin"); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}
	s.SetAsyncMutations(true)
	if err := client.MoveFID(ctx, fids[0], docsFID); err != nil {
		t.Fatalf("MoveFID async: %v", err)
	}
	if _, err := client.StatPath(ctx, "/docs/renamed.bin"); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}
	if _, err := client.StatPath(ctx, "/renamed.bin"); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("old path still resolves: %v", err)
	}
	if err := client.DeleteFID(ctx, fids[0]); err != nil {
		t.Fatalf("DeleteFID async: %v", err)
	}
	if _, err := client.StatPath(ctx, "/docs/renamed.bin"); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("deleted file still resolves: %v", err)
	}
}

func TestDownloadReaderSegmentsSeekRedirectAndRefresh(t *testing.T) {
	s := testquark.New(t)
	data := patternData(200 * 1024)
	fid := s.CreateFile("0", "big.bin", data)
	client, _ := newMockClient(t, s, time.Minute, func(o *quark.Options) {
		o.DownloadSegmentSize = 64 << 10
	})
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	r, err := client.OpenReader(ctx, fid, int64(len(data)))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("downloaded bytes differ: got %d bytes, want %d", len(got), len(data))
	}
	if hits := s.CDNGetCount(); hits < 4 {
		t.Fatalf("CDN requests = %d, want at least 4 sequential 64KiB ranges", hits)
	}

	pos, err := r.Seek(12345, io.SeekStart)
	if err != nil || pos != 12345 {
		t.Fatalf("SeekStart = %d, %v", pos, err)
	}
	buf := make([]byte, 257)
	if _, err := io.ReadFull(r, buf); err != nil || !bytes.Equal(buf, data[12345:12345+257]) {
		t.Fatalf("read after SeekStart mismatch: err=%v", err)
	}
	pos, err = r.Seek(-50, io.SeekEnd)
	if err != nil || pos != int64(len(data)-50) {
		t.Fatalf("SeekEnd = %d, %v", pos, err)
	}
	tail, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(tail, data[len(data)-50:]) {
		t.Fatalf("tail mismatch: len=%d err=%v", len(tail), err)
	}
	if _, err := r.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative SeekStart accepted")
	}
	// The cached signed URL is now rejected by the CDN; the reader must evict
	// it, fetch a fresh link, and transparently retry the range.
	s.ExpireCDN(fid)
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 100)
	if _, err := io.ReadFull(r, first); err != nil || !bytes.Equal(first, data[:100]) {
		t.Fatalf("read after link expiry: err=%v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Manual redirect following works for CDN 302s.
	s.SetCDNRedirect(true)
	r2, err := client.OpenReader(ctx, fid, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got2, err := io.ReadAll(r2)
	if err != nil || !bytes.Equal(got2, data) {
		t.Fatalf("redirected download mismatch: len=%d err=%v", len(got2), err)
	}
	_ = r2.Close()
	if !s.CDNCookieSeen() {
		t.Fatal("mock did not observe cookie on loopback CDN; test environment assumption broken")
	}

	if _, err := client.OpenReader(ctx, "missing-fid", 10); err != nil {
		t.Fatalf("OpenReader should be lazy: %v", err)
	}
	missing, _ := client.OpenReader(ctx, "missing-fid", 10)
	if _, err := missing.Read(make([]byte, 1)); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("missing download error = %v, want ErrNotFound", err)
	}
	zero, _ := client.OpenReader(ctx, "missing-fid", 0)
	if got, err := io.ReadAll(zero); err != nil || len(got) != 0 {
		t.Fatalf("zero-length read = %d bytes, %v", len(got), err)
	}
}

func TestDownloadAsyncNestedAndIgnoredRange(t *testing.T) {
	s := testquark.New(t)
	data := patternData(150 * 1024)
	fid := s.CreateFile("0", "async.bin", data)
	s.SetAsyncDownload(true)
	s.SetNestDownload(true)
	s.SetIgnoreRange(true)
	client, _ := newMockClient(t, s, time.Minute, func(o *quark.Options) { o.DownloadSegmentSize = 64 << 10 })
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := client.OpenReader(ctx, fid, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll async/nested/ignored-range: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("bytes mismatch: len=%d want %d", len(got), len(data))
	}
	if hits := s.CDNGetCount(); hits < 3 {
		t.Fatalf("CDN requests = %d, want at least 3", hits)
	}
	// A non-zero offset with a server that ignores Range must still return the
	// correct slice after discarding the prefix.
	if _, err := r.Seek(70000, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	part := make([]byte, 1000)
	if _, err := io.ReadFull(r, part); err != nil || !bytes.Equal(part, data[70000:71000]) {
		t.Fatalf("ignored-range offset read mismatch: err=%v", err)
	}
	_ = r.Close()
}

func uploadTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func TestUploadMultipartZeroByteCallbackAndRapid(t *testing.T) {
	s := testquark.New(t)
	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	data := patternData(150 * 1024) // 3 parts at the mock's 64KiB part size
	name := "report 2026 & final.bin"
	src := uploadTempFile(t, "source.bin", data)
	modTime := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	fid, err := client.UploadLocalFile(ctx, "0", name, src, modTime)
	if err != nil {
		t.Fatalf("UploadLocalFile multipart: %v", err)
	}
	node, ok := s.Node(fid)
	if !ok || node.FileName != name || node.Size != int64(len(data)) || !bytes.Equal(node.Data, data) {
		t.Fatalf("uploaded node mismatch: ok=%v name=%q size=%d dataLen=%d", ok, node.FileName, node.Size, len(node.Data))
	}
	if named, ok := s.FindByPath("/" + name); !ok || named.FID != fid {
		t.Fatalf("FindByPath after upload: ok=%v fid=%q", ok, named.FID)
	}
	if s.CommitCount() != 1 || s.FinishCount() != 1 {
		t.Fatalf("commit/finish counts = %d/%d, want 1/1", s.CommitCount(), s.FinishCount())
	}
	metas := s.AuthMetas()
	if len(metas) != 4 {
		t.Fatalf("upload/auth calls = %d, want 4 (3 parts + commit): %v", len(metas), metas)
	}
	for i := 0; i < 3; i++ {
		if !strings.HasPrefix(metas[i], "PUT\n\n") || !strings.Contains(metas[i], "partNumber="+fmt.Sprint(i+1)+"&uploadId=") {
			t.Errorf("part auth meta %d unexpected: %q", i, metas[i])
		}
	}
	if !strings.HasPrefix(metas[3], "POST\n") || !strings.Contains(metas[3], "x-oss-callback:") || !strings.Contains(metas[3], "x-oss-date:") {
		t.Errorf("commit auth meta unexpected: %q", metas[3])
	}
	commitXML := s.LastCommitXML()
	if strings.Count(commitXML, "<Part>") != 3 || !strings.Contains(commitXML, "<PartNumber>3</PartNumber>") {
		t.Errorf("commit XML unexpected: %s", commitXML)
	}
	if s.OSSCookieSeen() {
		t.Fatal("an OSS request carried a Cookie header")
	}

	// Empty file: one empty part, then commit/finish.
	beforeMeta := len(s.AuthMetas())
	emptyPath := uploadTempFile(t, "empty.bin", nil)
	emptyFID, err := client.UploadLocalFile(ctx, "0", "empty.bin", emptyPath, time.Time{})
	if err != nil {
		t.Fatalf("UploadLocalFile empty: %v", err)
	}
	emptyNode, ok := s.Node(emptyFID)
	if !ok || emptyNode.Size != 0 || len(emptyNode.Data) != 0 || emptyNode.FileName != "empty.bin" {
		t.Fatalf("empty upload node = %+v ok=%v", emptyNode, ok)
	}
	if got := s.AuthMetas()[beforeMeta:]; len(got) != 2 || !strings.Contains(got[0], "partNumber=1") || !strings.Contains(s.LastCommitXML(), "<PartNumber>1</PartNumber>") {
		t.Fatalf("empty upload requests unexpected: metas=%v xml=%s", got, s.LastCommitXML())
	}

	// No callback object and string-valued auth_info must also work.
	s.SetCallbackRaw(nil)
	s.SetAuthInfoRaw(json.RawMessage(`"auth-info-as-string"`))
	small := []byte("small upload without callback")
	smallPath := uploadTempFile(t, "small.bin", small)
	if _, err := client.UploadLocalFile(ctx, "0", "small.bin", smallPath, time.Time{}); err != nil {
		t.Fatalf("upload without callback: %v", err)
	}
	last := s.AuthMetas()[len(s.AuthMetas())-1]
	if strings.Contains(last, "x-oss-callback") || !strings.HasPrefix(last, "POST\n") {
		t.Fatalf("commit without callback still signed callback: %q", last)
	}

	// Rapid upload: update/hash finishes, no OSS auth/commit/finish calls.
	s.AddRapidData([]byte("rapid content"))
	rapidPath := uploadTempFile(t, "rapid.bin", []byte("rapid content"))
	beforeCommit, beforeFinish, beforeAuth := s.CommitCount(), s.FinishCount(), len(s.AuthMetas())
	rapidFID, err := client.UploadLocalFile(ctx, "0", "rapid.bin", rapidPath, time.Time{})
	if err != nil {
		t.Fatalf("rapid upload: %v", err)
	}
	rnode, ok := s.Node(rapidFID)
	if !ok || string(rnode.Data) != "rapid content" {
		t.Fatalf("rapid node = %+v ok=%v", rnode, ok)
	}
	if s.CommitCount() != beforeCommit || s.FinishCount() != beforeFinish || len(s.AuthMetas()) != beforeAuth {
		t.Fatalf("rapid upload fell back to OSS calls unexpectedly")
	}
	_ = md5Hex(data)
}

func TestUploadFailureDoesNotPublish(t *testing.T) {
	s := testquark.New(t)
	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.SetFailUploadName("fail.bin")
	src := uploadTempFile(t, "fail.bin", []byte("will not be committed"))
	beforeCommit := s.CommitCount()
	_, err := client.UploadLocalFile(ctx, "0", "fail.bin", src, time.Time{})
	if err == nil {
		t.Fatal("UploadLocalFile succeeded despite mock OSS failure")
	}
	if !strings.Contains(err.Error(), "InternalError") && !strings.Contains(err.Error(), "OSS") {
		t.Fatalf("unexpected upload error: %v", err)
	}
	if s.CommitCount() != beforeCommit {
		t.Fatal("failed upload committed a multipart upload")
	}
	if _, ok := s.FindByPath("/fail.bin"); ok {
		t.Fatal("failed upload left a published file")
	}
}

// TestDownloadReproducesOfficialDesktopGate locks in the behaviour observed
// against the real service: /file/download refuses multi-GiB files unless the
// request carries the official desktop UA marker, and the CDN refuses ranges
// without the account Cookie. It also checks the official signed-URL reuse
// and Cache-Control header.
func TestDownloadReproducesOfficialDesktopGate(t *testing.T) {
	s := testquark.New(t)
	data := patternData(96 << 10)
	fid := s.CreateFile("0", "large.bin", data)
	s.SetDownloadGate(64 << 10)
	s.SetRequireCDNCookie(true)

	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := client.PrepareDownload(ctx, fid); err != nil {
		t.Fatalf("PrepareDownload with official desktop UA: %v", err)
	}
	if err := client.PrepareDownload(ctx, fid); err != nil {
		t.Fatalf("second PrepareDownload: %v", err)
	}
	if got := s.DownloadRequestCount(); got != 1 {
		t.Fatalf("/file/download calls after two prepares = %d, want 1 cached link", got)
	}
	r, err := client.OpenReader(ctx, fid, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("download with official UA: len=%d err=%v", len(got), err)
	}
	_ = r.Close()
	if got := s.DownloadRequestCount(); got != 1 {
		t.Fatalf("/file/download calls after cached read = %d, want 1", got)
	}
	if !s.CDNCookieSeen() {
		t.Fatal("CDN did not receive the account Cookie")
	}
	if !s.CDNNoStoreCacheControlSeen() {
		t.Fatal("CDN did not receive the official no-store Cache-Control header")
	}

	// A plain browser UA reproduces the real HTTP 400 / code 23018 answer.
	bad, _ := newMockClient(t, s, time.Minute, func(o *quark.Options) {
		o.UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	})
	loginClient(t, bad)
	err = bad.PrepareDownload(ctx, fid)
	if !errors.Is(err, quark.ErrDownloadUnsupported) {
		t.Fatalf("browser UA PrepareDownload error = %v, want ErrDownloadUnsupported", err)
	}
	if !strings.Contains(err.Error(), "23018") || !strings.Contains(err.Error(), "文件不支持下载") {
		t.Fatalf("browser UA error lacks official code/tip: %v", err)
	}
	rBad, _ := bad.OpenReader(ctx, fid, int64(len(data)))
	if _, err := rBad.Read(make([]byte, 1)); !errors.Is(err, quark.ErrDownloadUnsupported) {
		t.Fatalf("browser UA Read error = %v, want ErrDownloadUnsupported", err)
	}
}

func TestResolveDownloadURLReturnsReusableSignedLink(t *testing.T) {
	s := testquark.New(t)
	fid := s.CreateFile("0", "clip.bin", patternData(2048))
	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	got, err := client.ResolveDownloadURL(ctx, fid)
	if err != nil {
		t.Fatalf("ResolveDownloadURL: %v", err)
	}
	want := s.URL + "/cdn/" + url.PathEscape(fid) + "?sig=1"
	if got != want {
		t.Fatalf("ResolveDownloadURL = %q, want %q", got, want)
	}
	again, err := client.ResolveDownloadURL(ctx, fid)
	if err != nil {
		t.Fatalf("second ResolveDownloadURL: %v", err)
	}
	if again != got {
		t.Fatalf("cached link changed: %q -> %q", got, again)
	}
	if calls := s.DownloadRequestCount(); calls != 1 {
		t.Fatalf("/file/download calls after two resolves = %d, want 1", calls)
	}
	if gets := s.CDNGetCount(); gets != 0 {
		t.Fatalf("ResolveDownloadURL fetched CDN bytes %d times, want 0", gets)
	}
	if _, err := client.ResolveDownloadURL(ctx, "  "); err == nil {
		t.Fatal("ResolveDownloadURL with blank fid returned nil error")
	}
}
