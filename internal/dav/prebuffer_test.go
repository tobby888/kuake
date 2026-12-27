package dav_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"testing"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

// 180 s at a constant bitrate. The first minute ends inside a CDN segment.
func testMovie(t *testing.T, e *env) (quark.FileItem, []byte) {
	t.Helper()
	data := patternBytes(6 << 20)
	copy(data, "\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x15\x49\xa9\x66\x87\x44\x89\x84")
	binary.BigEndian.PutUint32(data[18:], math.Float32bits(180000))
	e.mock.CreateFile("0", "movie.mkv", data)
	e.client.InvalidateCache()
	item, err := e.client.StatPath(context.Background(), "/movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.fs.Close() })
	return item, data
}

func TestPrebufferFirstMinute(t *testing.T) {
	e := newEnv(t, true, true)
	item, data := testMovie(t, e)
	var done, total int64
	err := e.fs.Prebuffer(context.Background(), item, func(n, size int64) {
		done, total = n, size
	})
	if err != nil || done != 2<<20 || total != done {
		t.Fatalf("prebuffer %d / %d: %v", done, total, err)
	}
	gets := e.mock.CDNGetCount()
	if err := e.fs.Prebuffer(context.Background(), item, nil); err != nil {
		t.Fatal(err)
	}
	check := func(rng string, want []byte, upstream int) {
		t.Helper()
		req := e.req(t, "GET", "/movie.mkv", nil, true)
		req.Header.Set("Range", rng)
		resp, body := e.do(t, req)
		if resp.StatusCode != 206 || !bytes.Equal(body, want) || e.mock.CDNGetCount() != gets+upstream {
			t.Fatalf("%s: HTTP %d, %d bytes, %d new upstream calls", rng, resp.StatusCode, len(body), e.mock.CDNGetCount()-gets)
		}
		gets += upstream
	}
	check("bytes=0-1", data[:2], 0)
	check("bytes=349525-350000", data[349525:350001], 0)
	check("bytes=2097150-2097151", data[2097150:2097152], 0)
	check("bytes=2097150-2097155", data[2097150:2097156], 1)
	check("bytes=-10", data[len(data)-10:], 1)
	resp, _ := e.do(t, e.req(t, "GET", "/movie.mkv", nil, false))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("cached bytes bypassed authentication")
	}
}

func TestInfusePrebufferAfterProbes(t *testing.T) {
	e := newEnv(t, true, true)
	_, data := testMovie(t, e)
	get := func(rng string, want []byte) {
		t.Helper()
		req := e.req(t, "GET", "/movie.mkv", nil, true)
		req.Header.Set("User-Agent", "Infuse/8")
		req.Header.Set("Range", rng)
		resp, body := e.do(t, req)
		if resp.StatusCode != 206 || !bytes.Equal(body, want) {
			t.Fatalf("%s: HTTP %d, %d bytes", rng, resp.StatusCode, len(body))
		}
	}
	get("bytes=0-1", data[:2])
	get("bytes=-16", data[len(data)-16:])
	if got := e.mock.CDNGetCount(); got != 2 {
		t.Fatalf("probes started preloading: %d GETs", got)
	}
	get("bytes=0-1048575", data[:1<<20])
	// The player may finish reading the header before the next block
	// arrives. The two probes and two startup blocks each cost one GET.
	get("bytes=2097148-2097151", data[2097148:2<<20])
	if e.mock.CDNGetCount() != 4 {
		t.Fatal("direct playback did not cache the first minute")
	}
}

func TestPrebufferCanceledAndClosed(t *testing.T) {
	e := newEnv(t, true, false)
	item, _ := testMovie(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := e.fs.Prebuffer(ctx, item, func(n, total int64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled prebuffer: %v", err)
	}
	if err := e.fs.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.fs.Prebuffer(context.Background(), item, nil); err == nil {
		t.Fatal("started a new prebuffer after shutdown")
	}
	if dav.IsVideo("track.mp3") || !dav.IsVideo("movie.MKV") {
		t.Fatal("unexpected media types")
	}
}

func TestInfusePrebufferRefused(t *testing.T) {
	e := newEnv(t, false, true)
	e.mock.CreateFile("0", "blocked.mkv", patternBytes(1<<20))
	e.client.InvalidateCache()
	e.mock.SetDownloadFailure(23018, "refused")
	req := e.req(t, "GET", "/blocked.mkv", nil, true)
	req.Header.Set("User-Agent", "Infuse/8")
	res, _ := e.do(t, req)
	if res.StatusCode != 403 || e.mock.DownloadRequestCount() != 1 {
		t.Fatalf("HTTP %d, %d link requests", res.StatusCode, e.mock.DownloadRequestCount())
	}
}

func TestPrebufferSwitchAndRetry(t *testing.T) {
	e := newEnv(t, true, true)
	item, data := testMovie(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = e.fs.Prebuffer(ctx, item, func(n, total int64) { cancel() })
	if err := e.fs.Prebuffer(context.Background(), item, nil); err != nil {
		t.Fatalf("restarting canceled download: %v", err)
	}
	other := quark.FileItem{FileName: "second.mp4", Size: 5, FID: e.mock.CreateFile("0", "second.mp4", []byte("other"))}
	if err := e.fs.Prebuffer(context.Background(), other, nil); err != nil {
		t.Fatal(err)
	}
	before := e.mock.CDNGetCount()
	req := e.req(t, "GET", "/movie.mkv", nil, true)
	req.Header.Set("Range", "bytes=0-4")
	res, got := e.do(t, req)
	if res.StatusCode != 206 || !bytes.Equal(got, data[:5]) || e.mock.CDNGetCount() != before+1 {
		t.Fatal("switched movie was not evicted")
	}
}
