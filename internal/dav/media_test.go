package dav_test

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestLibraryProbesNeverOpenAStream(t *testing.T) {
	e := newEnv(t, true, true)
	files := map[string]string{
		"影片 #01.MKV": "video/x-matroska",
		"影片.mp4":     "video/mp4",
		"直播.TS":      "video/mp2t",
		"音轨.flac":    "audio/flac",
		"字幕.SRT":     "application/x-subrip",
		"字幕.ass":     "text/x-ssa",
		"无扩展名":       "application/octet-stream",
	}
	for name := range files {
		e.mock.CreateFile("0", name, patternBytes(1024))
	}
	e.client.InvalidateCache()
	e.mock.SetDownloadFailure(23018, "refused")

	req := e.req(t, "PROPFIND", "/", nil, true) // implicit allprop
	req.Header.Set("Depth", "1")
	resp, xml := e.do(t, req)
	if resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("list: HTTP %d %s", resp.StatusCode, xml)
	}
	etags := make(map[string]string)
	for _, file := range parseMultistatus(t, xml).Responses {
		etags[hrefPath(t, file.Href)] = file.etag()
	}
	for name, wantType := range files {
		path := "/" + name
		res, _ := e.do(t, e.req(t, http.MethodHead, path, nil, true))
		if res.StatusCode != 200 || res.ContentLength != 1024 || res.Header.Get("Accept-Ranges") != "bytes" {
			t.Fatalf("HEAD %s: %d %v", name, res.StatusCode, res.Header)
		}
		if got := res.Header.Get("Content-Type"); got != wantType || !bytes.Contains(xml, []byte(wantType)) {
			t.Fatalf("%s: expected %q, HEAD returned %q, PROPFIND %s", name, wantType, got, xml)
		}
		if got := res.Header.Get("ETag"); got == "" || got != etags[path] {
			t.Fatalf("%s: HEAD ETag %q, PROPFIND ETag %q", name, got, etags[path])
		}
	}
	for _, probe := range []struct {
		header, value string
		status        int
	}{
		{"If-None-Match", etags["/无扩展名"], http.StatusNotModified},
		{"If-Match", `"stale"`, http.StatusPreconditionFailed},
		{"Range", "bytes=1024-", http.StatusRequestedRangeNotSatisfiable},
		{"Range", "bytes=20-10", http.StatusRequestedRangeNotSatisfiable},
		{"Range", "bytes=-0", http.StatusRequestedRangeNotSatisfiable},
		{"Range", "bytes=,", http.StatusRequestedRangeNotSatisfiable},
		{"Range", "bytes=" + strings.Repeat("0-0,", 200) + "0-0", http.StatusRequestedRangeNotSatisfiable},
	} {
		req = e.req(t, http.MethodGet, "/无扩展名", nil, true)
		req.Header.Set(probe.header, probe.value)
		res, _ := e.do(t, req)
		if res.StatusCode != probe.status {
			t.Errorf("%s %q got %d, want %d", probe.header, probe.value, res.StatusCode, probe.status)
		}
		if res.StatusCode == http.StatusRequestedRangeNotSatisfiable && res.Header.Get("Content-Range") != "bytes */1024" {
			t.Errorf("%q did not include the current file size", probe.value)
		}
	}
	if e.mock.DownloadRequestCount() != 0 || e.mock.CDNGetCount() != 0 {
		t.Fatalf("probes generated %d link and %d CDN requests", e.mock.DownloadRequestCount(), e.mock.CDNGetCount())
	}
}

func TestSeekIfRangeAndMultipartFailure(t *testing.T) {
	e := newEnv(t, true, false)
	content := patternBytes(2048)
	e.mock.CreateFile("0", "media.mkv", content)
	e.client.InvalidateCache()
	e.mock.SetDownloadFailure(23018, "refused")
	req := e.req(t, http.MethodGet, "/media.mkv", nil, false)
	req.Header.Set("Range", "bytes=0-1,512-515")
	resp, body := e.do(t, req)
	if resp.StatusCode != 403 || !bytes.Contains(body, []byte("23018")) || strings.HasPrefix(resp.Header.Get("Content-Type"), "multipart/") {
		t.Fatalf("multipart refusal committed MIME headers: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	e.mock.SetDownloadFailure(0, "")
	req = e.req(t, http.MethodGet, "/media.mkv", nil, false)
	req.Header.Set("Range", "bytes=0-1")
	req.Header.Set("If-Range", `"stale"`)
	resp, body = e.do(t, req)
	if resp.StatusCode != 200 || !bytes.Equal(body, content) {
		t.Fatalf("stale If-Range truncated full response: %d, len %d", resp.StatusCode, len(body))
	}
	req = e.req(t, http.MethodGet, "/media.mkv", nil, false)
	req.Header.Set("Range", "bytes=0-1")
	req.Header.Set("If-Range", resp.Header.Get("ETag"))
	resp, body = e.do(t, req)
	if resp.StatusCode != 206 || !bytes.Equal(body, content[:2]) {
		t.Fatalf("matching If-Range: %d, len %d", resp.StatusCode, len(body))
	}
}

func TestLargeMediaExactUpstreamRanges(t *testing.T) {
	// A sparse 6 GiB file. Generate only the requested bytes and fail if
	// even a single probe is inflated to a full segment.
	const size int64 = 6 << 30
	var mu sync.Mutex
	var ranges []string
	listings := 0
	drive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			mu.Lock()
			listings++
			mu.Unlock()
			fmt.Fprintf(w, `{"data":{"list":[{"fid":"movie","file_name":"movie.mkv","size":%d}]}}`, size)
		case "/1/clouddrive/file/download":
			fmt.Fprintf(w, `{"data":[{"download_url":"http://%s/cdn","size":%d}]}`, r.Host, size)
		case "/cdn":
			rng := r.Header.Get("Range")
			mu.Lock()
			ranges = append(ranges, rng)
			mu.Unlock()
			var first, last int64
			if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &first, &last); err != nil || first < 0 || last >= size || first > last || last-first > 64 {
				http.Error(w, "over-read", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, size))
			w.WriteHeader(http.StatusPartialContent)
			for i := first; i <= last; i++ {
				_, _ = w.Write([]byte{byte(i)})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer drive.Close()
	client := quark.NewClient(nil, quark.Options{DriveBaseURL: drive.URL, AllowInsecure: true, CacheTTL: -1})
	fs, err := dav.NewFileSystem(client, dav.Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	h := dav.NewHandler(fs, dav.ServerOptions{})
	list := httptest.NewRequest("PROPFIND", "/", nil)
	list.RemoteAddr = "127.0.0.1:8090"
	list.Header.Set("Depth", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, list)
	mu.Lock()
	count := listings
	mu.Unlock()
	if count != 1 || rec.Code != 207 || !strings.Contains(rec.Body.String(), "6442450944") {
		t.Fatalf("depth 1 listing took %d upstream requests: HTTP %d %s", count, rec.Code, rec.Body)
	}
	get := func(rng string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/movie.mkv", nil)
		req.RemoteAddr = "127.0.0.1:8090"
		req.Header.Set("Range", rng)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("GET %s: HTTP %d %s", rng, rec.Code, rec.Body)
		}
		return rec
	}
	for _, tc := range []struct {
		rng, contentRange string
		want              []byte
	}{
		{"bytes=0-1", "bytes 0-1/6442450944", []byte{0, 1}},
		{"bytes=4294967297-4294967299", "bytes 4294967297-4294967299/6442450944", []byte{1, 2, 3}},
		{"bytes=-2", "bytes 6442450942-6442450943/6442450944", []byte{254, 255}},
		{"bytes=6442450943-", "bytes 6442450943-6442450943/6442450944", []byte{255}},
	} {
		rec := get(tc.rng)
		if !bytes.Equal(rec.Body.Bytes(), tc.want) || rec.Header().Get("Content-Range") != tc.contentRange {
			t.Fatalf("%s got %q %v", tc.rng, rec.Header().Get("Content-Range"), rec.Body.Bytes())
		}
	}
	rec = get("Bytes=0-0, 8000000000-, -0, 4294967298-4294967300, -3")
	typ, params, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if err != nil || typ != "multipart/byteranges" {
		t.Fatalf("expected multipart/byteranges: %q, %v", typ, err)
	}
	reader := multipart.NewReader(rec.Body, params["boundary"])
	for i, want := range [][]byte{{0}, {2, 3, 4}, {253, 254, 255}} {
		p, err := reader.NextPart()
		if err != nil {
			t.Fatalf("part %d: %v", i, err)
		}
		got, err := io.ReadAll(p)
		if err != nil || !bytes.Equal(got, want) || p.Header.Get("Content-Type") != "video/x-matroska" {
			t.Fatalf("part %d: %v %v %v", i, p.Header, got, err)
		}
	}
	if _, err := reader.NextPart(); err != io.EOF {
		t.Fatalf("multipart end: %v", err)
	}
	want := []string{
		"bytes=0-1", "bytes=4294967297-4294967299", "bytes=6442450942-6442450943", "bytes=6442450943-6442450943",
		"bytes=0-0", "bytes=4294967298-4294967300", "bytes=6442450941-6442450943",
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ranges, want) {
		t.Fatalf("CDN requests = %v, want %v", ranges, want)
	}
}
