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

func directoryResponse(fid string) *http.Response {
	body := fmt.Sprintf(`{"data":{"list":[{"fid":%q,"file_name":"a&amp;b.mkv"}]}}`, fid)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func TestDirectorySharedLookupCancellation(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	c := NewClient(nil, Options{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return directoryResponse("movie"), nil
	})})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	owner, stop := context.WithCancel(ctx)
	defer stop()
	first := make(chan error, 1)
	go func() {
		_, err := c.ListDir(owner, "")
		first <- err
	}()
	awaitSignal(t, started)

	// A canceled probe must not start a second listing or cancel the first.
	probe, cancelProbe := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancelProbe()
	if _, err := c.FindChild(probe, "0", "a&b.mkv"); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
		t.Fatalf("probe: %v after %d requests", err, calls.Load())
	}
	// Remaining requests share one retry if the owner disconnects during a seek.
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			item, err := c.FindChild(ctx, "0", "a&b.mkv")
			if err == nil && item.FID != "movie" {
				err = fmt.Errorf("unexpected FID %q", item.FID)
			}
			results <- err
		}()
	}
	timer := time.AfterFunc(10*time.Millisecond, stop)
	defer timer.Stop()
	for i := 0; i < cap(results); i++ {
		if err := <-results; err != nil {
			t.Errorf("surviving lookup: %v", err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one canceled listing and one retry, got %d requests", calls.Load())
	}
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("owner: %v", err)
	}
}

func TestDirectoryCacheExpiredOrDisabled(t *testing.T) {
	for _, ttl := range []time.Duration{time.Millisecond, -1} {
		var calls int
		c := NewClient(nil, Options{CacheTTL: ttl, Transport: downloadTransport(func(*http.Request) (*http.Response, error) {
			calls++
			return directoryResponse("movie"), nil
		})})
		for i := 0; i < 2; i++ {
			if _, err := c.FindChild(context.Background(), "0", "a&b.mkv"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(ttl)
		}
		if calls != 2 {
			t.Fatalf("TTL %s: got %d requests, want 2", ttl, calls)
		}
	}
}

func TestDirectoryInvalidationDuringFetch(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c := NewClient(nil, Options{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-release:
				return directoryResponse("old"), nil
			}
		}
		return directoryResponse("new"), nil
	})})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.ListDir(ctx, "0")
	}()
	awaitSignal(t, started)
	c.InvalidateCache()
	items, err := c.ListDir(ctx, "0")
	if err != nil || len(items) != 1 || items[0].FID != "new" {
		t.Fatalf("new listing: %+v, %v", items, err)
	}
	items[0].FID = "modified" // callers may modify their copy
	close(release)
	awaitSignal(t, done)
	item, err := c.FindChild(ctx, "0", "a&b.mkv")
	if err != nil || item.FID != "new" || calls.Load() != 2 {
		t.Fatalf("cached lookup: %+v, %v after %d requests", item, err, calls.Load())
	}
}

func TestCachedDownloadItemUsesOnlyRecentSignedFiles(t *testing.T) {
	c := NewClient(nil, Options{Transport: downloadTransport(func(*http.Request) (*http.Response, error) {
		return directoryResponse("movie"), nil
	})})
	path := []string{"a&b.mkv"}
	if _, err := c.ListDir(context.Background(), "0"); err != nil {
		t.Fatal(err)
	}
	entry := c.dirCache["0"]
	entry.loaded = time.Now().Add(-6 * time.Second)
	if _, ok := c.CachedDownloadItem(path); ok {
		t.Fatal("reused expired directory for a file that was never opened")
	}
	c.dlCache["movie"] = downloadLink{URL: "https://cdn.example/movie"}
	if item, ok := c.CachedDownloadItem(path); !ok || item.FID != "movie" {
		t.Fatalf("recently signed movie not found: %v, %v", item, ok)
	}
	if _, ok := c.CachedDownloadItem([]string{"other.mkv"}); ok {
		t.Fatal("reused the wrong file")
	}
	entry.loaded = time.Now().Add(-time.Minute)
	if _, ok := c.CachedDownloadItem(path); ok {
		t.Fatal("reused stale directory")
	}
	entry.loaded = time.Now()
	c.InvalidateCache()
	if _, ok := c.CachedDownloadItem(path); ok {
		t.Fatal("reused invalidated directory")
	}
}

func TestDirectoryScanBoundsSnapshots(t *testing.T) {
	c := NewClient(nil, Options{Transport: downloadTransport(func(*http.Request) (*http.Response, error) {
		return directoryResponse("movie"), nil
	})})
	defer c.Close()
	pending := &dirCacheEntry{done: make(chan struct{})}
	c.dirCache["pending"] = pending
	c.dirCache["old"] = &dirCacheEntry{dir: &dirSnapshot{}, loaded: time.Now().Add(-time.Minute)}
	for i := 0; i < 100; i++ {
		if _, err := c.ListDir(context.Background(), fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.dirCache) > 65 || c.dirCache["pending"] != pending || c.dirCache["old"] != nil || c.dirCache["99"] == nil {
		t.Fatalf("retained %d entries after scanning directories, pending=%v old=%v newest=%v", len(c.dirCache), c.dirCache["pending"] == pending, c.dirCache["old"] != nil, c.dirCache["99"] != nil)
	}
}

func TestDirectoryCacheBudgetAndSeekGrace(t *testing.T) {
	now := time.Now()
	c := NewClient(nil, Options{})
	defer c.Close()
	for _, fid := range []string{"one", "two", "three"} {
		c.dirCache[fid] = &dirCacheEntry{dir: &dirSnapshot{items: make([]FileItem, 8000)}, loaded: now}
		now = now.Add(6 * time.Second)
	}
	c.trimDirCache(now)
	if len(c.dirCache) != 2 || c.dirCache["one"] != nil || c.dirCache["two"] == nil || c.dirCache["three"] == nil {
		t.Fatalf("expected last two snapshots in the seek grace period, got %v", c.dirCache)
	}
}
