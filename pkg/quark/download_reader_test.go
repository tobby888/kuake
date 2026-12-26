package quark

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type downloadTransport func(*http.Request) (*http.Response, error)

func (f downloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testReader(t *testing.T, ctx context.Context, size int64, transport downloadTransport) *DownloadReader {
	t.Helper()
	c := NewClient(nil, Options{Transport: transport, DownloadSegmentSize: 8})
	c.dlCache["movie"] = downloadLink{URL: "https://cdn.example/movie?sig=PRIVATE"}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancel)
	r, err := c.OpenReader(ctx, "movie", size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func partial(span, data string) *http.Response {
	return &http.Response{
		StatusCode:    206,
		Header:        http.Header{"Content-Range": {"bytes " + span}},
		Body:          io.NopCloser(strings.NewReader(data)),
		ContentLength: -1,
	}
}

func awaitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not start or stop in time")
	}
}

func TestDownloadPrefetchCancellation(t *testing.T) {
	for _, mode := range []string{"seek", "close", "context"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			started, stopped := make(chan struct{}), make(chan struct{})
			r := testReader(t, ctx, 100, func(req *http.Request) (*http.Response, error) {
				switch req.Header.Get("Range") {
				case "bytes=0-7":
					return partial("0-7/100", "abcdefgh"), nil
				case "bytes=8-13":
					close(started)
					<-req.Context().Done()
					close(stopped)
					return nil, req.Context().Err()
				case "bytes=98-99":
					return partial("98-99/100", "yz"), nil
				}
				t.Errorf("unexpected Range %q", req.Header.Get("Range"))
				return nil, errors.New("bad range")
			})
			r.SetReadLimit(14)
			// Only half the first range has been consumed. The second
			// must already have started and must respect the smaller limit.
			if n, err := r.Read(make([]byte, 4)); n != 4 || err != nil {
				t.Fatalf("first read = %d, %v", n, err)
			}
			awaitSignal(t, started)
			switch mode {
			case "seek":
				if n, err := r.Seek(-2, io.SeekEnd); n != 98 || err != nil {
					t.Fatalf("SeekEnd = %d, %v", n, err)
				}
				r.SetReadLimit(-1)
				if b, err := io.ReadAll(r); err != nil || string(b) != "yz" {
					t.Fatalf("post-seek read = %q, %v", b, err)
				}
			case "close":
				_ = r.Close()
			case "context":
				cancel()
			}
			awaitSignal(t, stopped)
		})
	}
}

func TestDownloadCloseInterruptsRead(t *testing.T) {
	started := make(chan struct{})
	r := testReader(t, context.Background(), 10, func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(make([]byte, 1))
		done <- err
	}()
	awaitSignal(t, started)
	_ = r.Close()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight Read returned %v", err)
	}
}

func TestDownloadPrefetchDisabled(t *testing.T) {
	r := testReader(t, context.Background(), 9, func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Range") == "bytes=0-7" {
			return partial("0-7/9", "abcdefgh"), nil
		}
		return partial("8-8/9", "i"), nil
	})
	r.c.opts.DisablePrefetch = true
	if n, err := r.Read(make([]byte, 7)); n != 7 || err != nil || r.next != nil {
		t.Fatalf("read with prefetch disabled = %d, %v, pending = %v", n, err, r.next != nil)
	}
	if data, err := io.ReadAll(r); err != nil || string(data) != "hi" {
		t.Fatalf("remaining bytes = %q, %v", data, err)
	}
}

func TestDownloadRangeProbeBeyond4GiB(t *testing.T) {
	const size int64 = 12 << 30
	const start int64 = 9 << 30
	var hits atomic.Int32
	r := testReader(t, context.Background(), size, func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		if got, want := req.Header.Get("Range"), fmt.Sprintf("bytes=%d-%d", start, start+1); got != want {
			t.Errorf("Range = %q, want %q", got, want)
		}
		return partial(fmt.Sprintf("%d-%d/%d", start, start+1, size), "ab"), nil
	})
	r.SetReadLimit(start + 2)
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(r); err != nil || string(data) != "ab" || hits.Load() != 1 {
		t.Fatalf("probe = %q, %v (%d requests)", data, err, hits.Load())
	}
}

func TestDownloadResumeAtFirstMissingByte(t *testing.T) {
	var hits atomic.Int32
	r := testReader(t, context.Background(), 14, func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		switch req.Header.Get("Range") {
		case "bytes=0-7":
			return partial("0-7/14", "abcdef"), nil
		case "bytes=6-7":
			return partial("6-7/14", "gh"), nil
		case "bytes=8-13":
			return partial("8-13/14", "ijklmn"), nil
		}
		t.Errorf("unexpected Range %q", req.Header.Get("Range"))
		return nil, errors.New("unexpected offset")
	})
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "abcdefghijklmn" || hits.Load() != 3 {
		t.Fatalf("resumed stream = %q, %v (%d requests)", data, err, hits.Load())
	}
}

func TestDownloadFailureBudget(t *testing.T) {
	for _, failure := range []string{"empty", "network"} {
		t.Run(failure, func(t *testing.T) {
			var hits atomic.Int32
			r := testReader(t, context.Background(), 8, func(req *http.Request) (*http.Response, error) {
				hits.Add(1)
				if failure == "network" {
					return nil, errors.New("connection lost")
				}
				return partial("0-7/8", ""), nil
			})
			_, err := io.ReadAll(r)
			if err == nil || hits.Load() != downloadMaxAttempts || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("error = %v after %d requests", err, hits.Load())
			}
			if failure == "empty" && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("empty response = %v", err)
			}
		})
	}
}

func TestDownloadRejectsInconsistentRanges(t *testing.T) {
	for _, span := range []string{"0-9/10", "1-7/8", "0-7/9", "0-8/8", "0-7/bad", "0-wrong/8"} {
		r := testReader(t, context.Background(), 8, func(*http.Request) (*http.Response, error) {
			return partial(span, "abcdefgh"), nil
		})
		if data, err := io.ReadAll(r); err == nil || len(data) != 0 {
			t.Errorf("invalid range %q yielded %q, %v", span, data, err)
		}
	}
}

func TestDownloadIgnoredRangeLargeFile(t *testing.T) {
	const size = 5 << 20
	data := strings.Repeat("x", size)
	var hits atomic.Int32
	r := testReader(t, context.Background(), size, func(*http.Request) (*http.Response, error) {
		hits.Add(1)
		return &http.Response{StatusCode: 200, ContentLength: size, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	if n, err := io.Copy(io.Discard, r); n != size || err != nil || hits.Load() != 1 {
		t.Fatalf("full download = %d bytes, %v (%d requests)", n, err, hits.Load())
	}
	if _, err := r.Seek(-1, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(make([]byte, 1)); n != 0 || err == nil || err == io.EOF {
		t.Fatalf("expected unsupported seek, got %d, %v", n, err)
	}
}

func TestDownloadLinkSharedByConcurrentRequests(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	tr := downloadTransport(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			const payload = `{"data":[{"download_url":"https://cdn.example/movie?sig=new"}]}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})
	c := NewClient(nil, Options{Transport: tr})
	first := make(chan error, 1)
	go func() {
		first <- c.PrepareDownload(ctx, "movie")
	}()
	awaitSignal(t, started)
	waiter, stop := context.WithTimeout(ctx, 30*time.Millisecond)
	defer stop()
	if err := c.PrepareDownload(waiter, "movie"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled waiter = %v", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	c.rejectDownloadLink("movie", "https://cdn.example/movie?sig=old")
	if err := c.PrepareDownload(ctx, "movie"); err != nil || calls.Load() != 1 {
		t.Fatalf("shared signing = %d calls, %v", calls.Load(), err)
	}
}
