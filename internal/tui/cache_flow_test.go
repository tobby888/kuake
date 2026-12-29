package tui

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/pkg/quark"
)

func TestCacheVideoAndDeleteOffline(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	defer c.Close()
	dir := t.TempDir()
	m := newModel(ctx, filepath.Join(dir, "session.json"), quark.Options{})
	m.client, m.localDir = c, dir
	const name = "第 01 集 # 正片.MKV"
	data := bytes.Repeat([]byte("video"), 20000)
	fid := s.CreateFile("0", name, data)
	dirID := s.CreateFolder("0", "目录.mp4")
	subtitleID := s.CreateFile("0", "字幕.srt", []byte("text"))
	drive(m, press(m, "2"))
	for _, id := range []string{dirID, subtitleID} {
		m.browser.focus(id)
		drive(m, press(m, "z"))
		if m.job != nil || m.picker != nil || s.DownloadRequestCount() != 0 {
			t.Fatalf("started caching a non-video: %s", m.View())
		}
	}

	// An ordinary download of the same video must remain independent.
	m.browser.focus(fid)
	drive(m, press(m, "d"))
	drive(m, press(m, " "))
	if m.failed || m.job != nil {
		t.Fatal(m.View())
	}
	cmd := press(m, "z")
	if cmd == nil || m.job == nil || m.picker != nil {
		t.Fatal(m.View())
	}
	job := m.job
	drive(m, cmd)
	if m.failed || m.job != nil || job.bytes.Load() != int64(len(data)) {
		t.Fatal(m.View())
	}
	drive(m, press(m, "2"))
	reads := s.CDNGetCount()
	drive(m, press(m, "z"))
	drive(m, press(m, "6"))
	if m.page != caches || len(m.cache.items) != 1 || s.CDNGetCount() != reads {
		t.Fatalf("duplicate cache triggered another download or listing is wrong: %s", m.View())
	}

	requests := len(s.Requests())
	offline := newModel(ctx, m.session, quark.Options{})
	drive(offline, press(offline, "6"))
	if offline.page != caches || len(offline.cache.items) != 1 || !strings.Contains(offline.View(), name) {
		t.Fatal(offline.View())
	}
	v := offline.cache.items[0]
	store := newCacheStore(m.session)
	path, err := store.path(v)
	if err != nil || v.name != name || v.size != int64(len(data)) || !filepath.IsAbs(path) {
		t.Fatalf("bad cache entry: %+v, path=%q, err=%v", v, path, err)
	}
	drive(offline, press(offline, "d"))
	if offline.cache.confirm == nil {
		t.Fatal("missing local deletion confirmation")
	}
	drive(offline, press(offline, "esc"))
	if got, err := os.ReadFile(path); offline.cache.confirm != nil || err != nil || !bytes.Equal(got, data) {
		t.Fatalf("cache lost after canceling deletion: %v", err)
	}
	drive(offline, press(offline, "d"))
	drive(offline, press(offline, "y"))
	if _, err := os.Stat(path); !os.IsNotExist(err) || len(offline.cache.items) != 0 {
		t.Fatalf("cache not deleted: %v\n%s", err, offline.View())
	}
	if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("ordinary download lost: %v", err)
	}
	if node, ok := s.Node(fid); !ok || !bytes.Equal(node.Data, data) || len(s.Requests()) != requests {
		t.Fatal("offline management contacted or changed the cloud drive")
	}
}

func TestCancelVideoCacheFromCachePage(t *testing.T) {
	second := make(chan struct{})
	c, s, ctx := transferClient(t, transferTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=65536-") {
			close(second)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	defer c.Close()
	s.CreateFile("0", "movie.mp4", make([]byte, 128<<10))
	m := newModel(ctx, filepath.Join(t.TempDir(), "session.json"), quark.Options{})
	m.client = c
	drive(m, press(m, "2"))
	cmd := press(m, "z")
	if cmd == nil || m.job == nil {
		t.Fatal(m.View())
	}
	select {
	case <-second:
	case <-ctx.Done():
		t.Fatal("did not reach the second segment")
	}
	drive(m, press(m, "6"))
	if m.page != caches || len(m.cache.items) != 0 || m.job == nil {
		t.Fatal(m.View())
	}
	drive(m, press(m, "x"))
	drive(m, cmd)
	if ctx.Err() != nil {
		t.Fatal("cache did not stop before the test context expired")
	}
	if items, err := newCacheStore(m.session).list(); err != nil || len(items) != 0 || m.job != nil {
		t.Fatalf("canceled cache visible: %v, %v\n%s", items, err, m.View())
	}
}
