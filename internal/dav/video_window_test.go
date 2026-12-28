package dav

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

// Serve a sparse 10-minute video. Each MiB starts with its offset marker.
func windowFixture(t testing.TB, minute int64, gate func(*http.Request, int64)) (*FileSystem, quark.FileItem) {
	t.Helper()
	item := quark.FileItem{FID: "movie", FileName: "movie.mkv", Size: minute * 10}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1/clouddrive/file/download" {
			fmt.Fprintf(w, `{"data":[{"download_url":"http://%s/cdn","size":%d}]}`, r.Host, item.Size)
			return
		}
		var start, last int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &last); err != nil || last < start || last >= item.Size {
			t.Errorf("bad upstream range %q", r.Header.Get("Range"))
			http.Error(w, "bad range", 400)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, last, item.Size))
		w.WriteHeader(206)
		var data [32 << 10]byte
		for pos := start; pos <= last; {
			if gate != nil {
				gate(r, pos)
			}
			data[0] = byte(pos >> 20)
			if pos == 0 {
				copy(data[:], "\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x15\x49\xa9\x66\x87\x44\x89\x84")
				binary.BigEndian.PutUint32(data[18:], math.Float32bits(600000))
			}
			n, err := w.Write(data[:min(int64(len(data)), last+1-pos)])
			if err != nil {
				return
			}
			pos += int64(n)
		}
	}))
	t.Cleanup(origin.Close)
	c := quark.NewClient(nil, quark.Options{DriveBaseURL: origin.URL, AllowInsecure: true})
	t.Cleanup(c.Close)
	fs, err := NewFileSystem(c, Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fs.Close() })
	return fs, item
}

func TestPrebufferProgressDuringParallelWrites(t *testing.T) {
	const minute = 8 << 20
	resume := make(chan struct{})
	fs, item := windowFixture(t, minute, func(r *http.Request, pos int64) {
		// Block the first range after the header and let the next write just 1 MiB.
		if pos == videoHead || pos == 5<<20 {
			select {
			case <-resume:
			case <-r.Context().Done():
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var done, total int64
	err := fs.Prebuffer(ctx, item, func(n, size int64) {
		if n < done || n > minute || size != minute && size != 0 {
			t.Errorf("invalid progress %d / %d after %d", n, size, done)
		}
		if done <= videoHead && n > videoHead {
			if n > 2<<20 || size != minute {
				t.Errorf("in-flight progress %d / %d", n, size)
			}
			if got := fs.VideoCacheSize(); got < n || got > 2<<20 {
				t.Errorf("in-flight cache size %d, reported progress %d", got, n)
			}
			close(resume)
		}
		done, total = n, size
	})
	if err != nil {
		t.Fatalf("waiting for progress before either range finishes: %v", err)
	}
	if done != minute || total != minute {
		t.Fatalf("final progress %d / %d", done, total)
	}
}

func TestPrebufferSupersededBySeek(t *testing.T) {
	const minute = 8 << 20
	fs, item := windowFixture(t, minute, func(r *http.Request, pos int64) {
		if pos == videoHead {
			<-r.Context().Done()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var moved, complete bool
	err := fs.Prebuffer(ctx, item, func(n, total int64) {
		if total > 0 && !moved {
			b := fs.video
			b.mu.Lock()
			b.moveLocked(7 * minute)
			b.mu.Unlock()
			moved = true
		}
		complete = n == minute
	})
	if !moved || complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("superseded prebuffer: moved=%v complete=%v err=%v", moved, complete, err)
	}
}

// Inspect the open files: on macOS an empty temp directory alone cannot
// prove that the storage of unlinked files has actually been released.
func checkWindow(t *testing.T, b *videoBuffer, pos, lo, hi int64) *os.File {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.active != 0 {
		changed := b.changeLocked()
		b.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		b.mu.Lock()
		if ctx.Err() != nil {
			t.Fatal("window did not settle")
		}
	}
	var total int64
	for start, c := range b.chunks {
		if c.file == nil {
			t.Fatalf("missing chunk %d: %v", start, c.err)
		}
		info, err := c.file.Stat()
		if err != nil || c.from < lo || c.from+info.Size() > hi || c.written != info.Size() {
			t.Fatalf("chunk %d outside [%d,%d) or unreadable: %v", start, lo, hi, err)
		}
		total += info.Size()
	}
	if total != hi-lo || b.anchor != pos {
		t.Fatalf("anchor %d, disk bytes %d, want %d and %d", b.anchor, total, pos, hi-lo)
	}
	return b.chunks[pos].file
}

func checkReleased(t *testing.T, file *os.File) {
	t.Helper()
	// Stat on a closed Windows handle reports ERROR_INVALID_HANDLE. ReadAt
	// checks Go's closed state on every platform. Also verify actual unlink.
	if _, err := file.ReadAt(make([]byte, 1), 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("cache handle %q was not closed: %v", file.Name(), err)
	}
	if _, err := os.Lstat(file.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache file %q was not removed: %v", file.Name(), err)
	}
}

func TestVideoFileDeleteOnClose(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		dir = filepath.Join(dir, "视频 缓存 "+strings.Repeat("x", 80))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := createVideoFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("media"); err != nil {
		t.Fatal(err)
	}
	var buf [5]byte
	if _, err := file.ReadAt(buf[:], 0); err != nil || string(buf[:]) != "media" {
		t.Fatalf("cache read = %q, %v", buf, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	checkReleased(t, file)
}

func TestWindowClearDuringHeader(t *testing.T) {
	blocked := make(chan struct{})
	fs, item := windowFixture(t, 8<<20, func(r *http.Request, pos int64) {
		if pos == 0 {
			close(blocked)
			<-r.Context().Done()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := fs.videoFor(ctx, item, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("header did not reach the CDN")
	}
	b.mu.Lock()
	head, active := b.chunks[0].file, b.active
	b.mu.Unlock()
	if active != 1 {
		t.Fatalf("header worker count = %d", active)
	}
	fs.ClearVideoCache()
	checkReleased(t, head)
	select {
	case <-b.done:
		if !errors.Is(b.err, context.Canceled) {
			t.Fatalf("header result after clear: %v", b.err)
		}
	case <-ctx.Done():
		t.Fatal("header download still pending after clear")
	}
}

func TestWindowEvictionSeekAndClose(t *testing.T) {
	const minute = 9<<20 + 123
	fs, item := windowFixture(t, minute, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	b := fs.video
	head := checkWindow(t, b, 0, 0, videoStartup)
	old := b.beginStream()
	read := func(pos int64, stream uint64) {
		t.Helper()
		var p [1]byte
		n, err := b.readAt(ctx, p[:], pos, stream)
		if err != nil || n != 1 || p[0] != byte(pos>>20) {
			t.Fatalf("offset %d: %d %v %v", pos, n, p, err)
		}
	}
	read(videoStartup, old)
	checkWindow(t, b, videoStartup, 0, videoStartup+minute)
	read(minute, old)
	checkWindow(t, b, minute, 0, 2*minute)
	read(minute+videoHead, old)
	checkWindow(t, b, minute+videoHead, videoHead, 2*minute+videoHead)
	if got := fs.VideoCacheSize(); got != 2*minute {
		t.Fatalf("cache after eviction = %d, want %d", got, 2*minute)
	}
	checkReleased(t, head)
	seek := b.beginStream()
	read(7*minute, seek)
	current := checkWindow(t, b, 7*minute, 7*minute, 8*minute)
	if n, _ := b.readAt(ctx, make([]byte, 1), 2*minute, old); n != 0 {
		t.Fatal("stale stream moved the window back")
	}
	read(6*minute, b.beginStream())
	checkWindow(t, b, 6*minute, 6*minute, 7*minute)
	checkReleased(t, current)
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	restart := checkWindow(t, fs.video, 0, 0, videoStartup)
	item.FID = "other"
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	checkReleased(t, restart)
	last := checkWindow(t, fs.video, 0, 0, videoStartup)
	fs.ClearVideoCache()
	checkReleased(t, last)
	if fs.VideoCacheSize() != 0 {
		t.Fatal("clearing the video cache retained cached data")
	}
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	last = checkWindow(t, fs.video, 0, 0, videoStartup)
	if got := fs.VideoCacheSize(); got != videoStartup {
		t.Fatalf("cache after refilling = %d, want %d", got, videoStartup)
	}
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	checkReleased(t, last)
}

func TestWindowCancelsObsoleteDownloads(t *testing.T) {
	const minute = 8 << 20
	blocked, stopped := make(chan struct{}), make(chan struct{})
	fs, item := windowFixture(t, minute, func(r *http.Request, start int64) {
		if start == minute {
			close(blocked)
			<-r.Context().Done()
			close(stopped)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	b := fs.video
	p := make([]byte, 1)
	if _, err := b.readAt(ctx, p, videoHead, b.beginStream()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("did not request the next chunk")
	}
	if _, err := b.readAt(ctx, p, 7*minute, b.beginStream()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("seek left obsolete download running")
	}
}

func TestWindowStreamsUnalignedSeek(t *testing.T) {
	const minute = 8 << 20
	const start = 7*minute + 4<<20
	const skipped = start + 1<<20 + 17
	const target = start + 2<<20 + 17
	resume := make(chan struct{})
	fs, item := windowFixture(t, minute, func(r *http.Request, pos int64) {
		// Only the first 32 KiB at the requested position can arrive.
		if pos >= start && pos < 8*minute && pos != skipped && pos != target {
			select {
			case <-resume:
			case <-r.Context().Done():
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	b := fs.video
	read := func(off int64, stream uint64) {
		t.Helper()
		var p [1]byte
		if n, err := b.readAt(ctx, p[:], off, stream); err != nil || n != 1 || p[0] != byte(off>>20) {
			t.Fatalf("read at %d: got %d, %v, %v", off, n, p, err)
		}
	}
	// A second seek within the same block must also skip the stalled gap.
	read(skipped, b.beginStream())
	read(target, b.beginStream())
	read(target, 0)
	if n, err := b.readAt(ctx, make([]byte, 1), start, 0); n != 0 || err != nil {
		t.Fatalf("probe in unwritten prefix: %d, %v", n, err)
	}
	close(resume)
	checkWindow(t, b, start, target, start+minute)
	if n, err := b.readAt(ctx, make([]byte, 1), start, 0); n != 0 || err != nil {
		t.Fatalf("skipped prefix was backfilled: %d, %v", n, err)
	}
	read(target, 0)
	read(start, b.beginStream())
	checkWindow(t, b, start, start, start+minute)
	read(target-17, 0) // offset marker in the refetched, aligned block
}

func TestWindowBudgetAndIdleRelease(t *testing.T) {
	const minute = 24 << 20
	fs, item := windowFixture(t, minute, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var done, target int64
	if err := fs.Prebuffer(ctx, item, func(n, total int64) { done, target = n, total }); err != nil {
		t.Fatal(err)
	}
	if done != videoStartup || target != videoStartup {
		t.Fatalf("startup progress = %d/%d", done, target)
	}
	b := fs.video
	head := checkWindow(t, b, 0, 0, videoStartup)
	stream := b.beginStream()
	read := func(off int64) {
		t.Helper()
		if n, err := b.readAt(ctx, make([]byte, 1), off, stream); n != 1 || err != nil {
			t.Fatalf("read at %d: %d, %v", off, n, err)
		}
	}
	read(videoHead)
	checkWindow(t, b, videoHead, 0, videoHead+minute)
	// PotPlayer reopens the same URL several times for format detection.
	// Reading the cached header must not discard work beyond the first 8 MiB.
	stream = b.beginStream()
	read(0)
	checkWindow(t, b, videoHead, 0, videoHead+minute)
	read(minute)
	current := checkWindow(t, b, minute, minute-videoHistory, 2*minute)
	checkReleased(t, head)
	age := func() {
		b.mu.Lock()
		b.lastRead = time.Now().Add(-videoIdle)
		b.mu.Unlock()
	}
	age()
	read(minute)
	fs.expireVideo(b)
	if got := fs.VideoCacheSize(); got != minute+videoHistory {
		t.Fatalf("active cache size = %d, want %d", got, minute+videoHistory)
	}
	age()
	fs.expireVideo(b)
	checkReleased(t, current)
	if fs.VideoCacheSize() != 0 {
		t.Fatal("idle window still on disk")
	}
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	fs.expireVideo(b)
	if fs.VideoCacheSize() != videoStartup {
		t.Fatal("a stale timer cleared a new cache")
	}
}

func TestWindowIdleTimerPreservesWaitingReader(t *testing.T) {
	const minute = 8 << 20
	blocked, resume := make(chan struct{}), make(chan struct{})
	fs, item := windowFixture(t, minute, func(r *http.Request, pos int64) {
		if pos == 7*minute {
			close(blocked)
			select {
			case <-resume:
			case <-r.Context().Done():
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := fs.Prebuffer(ctx, item, nil); err != nil {
		t.Fatal(err)
	}
	b := fs.video
	result := make(chan int, 1)
	go func() {
		n, _ := b.readAt(ctx, make([]byte, 1), 7*minute, b.beginStream())
		result <- n
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("seek did not reach the CDN")
	}
	b.mu.Lock()
	b.lastRead = time.Now().Add(-videoIdle)
	b.mu.Unlock()
	fs.expireVideo(b)
	close(resume)
	if n := <-result; n != 1 {
		t.Fatal("idle timer interrupted the blocked seek")
	}
}

func BenchmarkVideoPrebuffer(b *testing.B) {
	fs, item := windowFixture(b, 64<<20, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fs.ClearVideoCache()
		if err := fs.Prebuffer(context.Background(), item, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(fs.VideoCacheSize())/(1<<20), "MiB/cached")
}
