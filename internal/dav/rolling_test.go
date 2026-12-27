package dav_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestInfuseRollingPrebuffer(t *testing.T) {
	const size, minute, probeEnd = 64 << 20, 16 << 20, 20 << 20
	data := patternBytes(size)
	copy(data, "\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x15\x49\xa9\x66\x87\x44\x89\x84")
	binary.BigEndian.PutUint32(data[18:], math.Float32bits(240000))

	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	parallel, advanced := make(chan struct{}), make(chan struct{})
	var initial, probes atomic.Int32
	var startup atomic.Int64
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
			if first < 8<<20 {
				startup.Add(int64(len(body)))
			}
			if first > 0 && first < minute {
				// Allow streaming readers to start prefetching, then hold the
				// responses until both startup ranges overlap.
				if initial.Add(1) == 2 {
					close(parallel)
				}
				n := min(256<<10, len(body)/2)
				w.Write(body[:n])
				body = body[n:]
				select {
				case <-parallel:
				case <-r.Context().Done():
					return
				case <-ctx.Done():
					return
				}
			}
			if _, err := w.Write(body); err == nil && first < probeEnd && last >= probeEnd-1 && probes.Add(1) == 1 {
				close(advanced)
			}
		default:
			http.NotFound(w, r)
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
	item := quark.FileItem{FID: "movie", FileName: "movie.mkv", Size: size}
	play, cancel := context.WithCancel(ctx)
	err = fs.Prebuffer(play, item, nil)
	cancel() // The terminal command ends before Infuse connects.
	if err != nil || initial.Load() != 2 || probes.Load() != 0 {
		t.Fatalf("startup: %v, %d initial ranges, %d ranges reaching 20 MiB", err, initial.Load(), probes.Load())
	}

	if got := fs.VideoCacheSize(); got != 8<<20 {
		t.Fatalf("initial cache = %d, want 8 MiB", got)
	}
	h := dav.NewHandler(fs, dav.ServerOptions{})
	get := func(first, end int) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/movie.mkv", nil)
		req.RemoteAddr = "127.0.0.1:8090"
		req.Header.Set("User-Agent", "Infuse/8")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", first, end-1))
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != http.StatusPartialContent || !bytes.Equal(res.Body.Bytes(), data[first:end]) {
			t.Fatalf("GET %s: HTTP %d, %d bytes", req.Header.Get("Range"), res.Code, res.Body.Len())
		}
	}
	// A player can read the container index with absolute offsets before
	// it starts decoding. This must not evict the startup prefix.
	get(size-(2<<20), size)
	get(0, 8<<20)
	select {
	case <-advanced:
	case <-ctx.Done():
		t.Fatal("playing 8 MiB did not advance the cache to 20 MiB")
	}
	get(probeEnd-32, probeEnd)
	if startup.Load() != 8<<20 || probes.Load() != 1 {
		t.Fatal("playback or the probe re-fetched cached bytes")
	}
}
