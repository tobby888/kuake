package dav_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestInfuseSeekFirstBytes(t *testing.T) {
	const size, length, prefix = 20 << 20, 3 << 20, 37
	const cold, skipped, target = 4<<20 + 123, 9<<20 + 157, 14<<20 + 191
	data := patternBytes(size)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	head, stopped := make(chan struct{}), make(chan struct{})
	seeHead := sync.OnceFunc(func() { close(head) })
	seeStop := sync.OnceFunc(func() { close(stopped) })
	resume, finish := make(chan struct{}), make(chan struct{})
	gates := map[int]chan struct{}{0: resume, cold: resume, skipped: nil, target: finish}
	var hits, stale atomic.Int32
	drive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			fmt.Fprintf(w, `{"data":{"list":[{"fid":"movie","file_name":"movie.mkv","size":%d}]}}`, size)
		case "/1/clouddrive/file/download":
			fmt.Fprintf(w, `{"data":[{"download_url":"http://%s/cdn","size":%d}]}`, r.Host, size)
		case "/cdn":
			var first, last int
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &last); err != nil || first < 0 || first > last || last >= size {
				http.Error(w, "bad range", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, size))
			w.WriteHeader(http.StatusPartialContent)
			body := data[first : last+1]
			if first == target {
				hits.Add(1)
			}
			if first > 0 && first < cold {
				stale.Add(1)
			}
			if gate, ok := gates[first]; ok {
				if first == 0 {
					seeHead()
				}
				w.Write(body[:prefix])
				w.(http.Flusher).Flush()
				body = body[prefix:]
				select {
				case <-gate:
				case <-r.Context().Done():
					if first == skipped {
						seeStop()
					}
					return
				}
			}
			w.Write(body)
		}
	}))
	defer drive.Close()
	c := quark.NewClient(nil, quark.Options{DriveBaseURL: drive.URL, AllowInsecure: true})
	defer c.Close()
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	server := httptest.NewServer(dav.NewHandler(fs, dav.ServerOptions{}))
	defer server.Close()

	// Only a tiny prefix is available. It must traverse both HTTP buffers
	// before the CDN is allowed to complete the requested range.
	seek := func(off int) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/movie.mkv", nil)
		req.Header.Set("User-Agent", "Infuse/8")
		wantStatus, wantLength := http.StatusOK, int64(size)
		if off != 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+length-1))
			wantStatus, wantLength = http.StatusPartialContent, length
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatalf("seek to %d: %v", off, err)
		}
		defer resp.Body.Close()
		got := make([]byte, length)
		if resp.StatusCode != wantStatus || resp.ContentLength != wantLength {
			t.Fatalf("seek to %d: HTTP %d, length %d", off, resp.StatusCode, resp.ContentLength)
		}
		if _, err := io.ReadFull(resp.Body, got[:prefix]); err != nil || !bytes.Equal(got[:prefix], data[off:off+prefix]) {
			t.Fatalf("wrong prefix at %d: %v", off, err)
		}
		if off == 0 || off == skipped {
			return // abandon the intermediate position
		}
		if off == cold {
			select {
			case <-head:
			case <-ctx.Done():
				t.Fatal("missing header request")
			}
		}
		close(gates[off])
		if _, err := io.ReadFull(resp.Body, got[prefix:]); err != nil || !bytes.Equal(got, data[off:off+length]) {
			t.Fatalf("wrong bytes across blocks at %d: %v", off, err)
		}
	}
	// Opening the video directly must not wait for the rest of the
	// header, let alone the startup window, to start delivering bytes.
	seek(0)
	seek(cold)
	if stale.Load() != 0 {
		t.Fatal("earlier stream prefetched the abandoned opening after a seek")
	}

	item := quark.FileItem{FID: "movie", FileName: "movie.mkv", Size: size}
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	seek(skipped)
	seek(target)
	if hits.Load() != 1 {
		t.Fatalf("CDN ranges starting at target: %d", hits.Load())
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("obsolete CDN request still running")
	}
}
