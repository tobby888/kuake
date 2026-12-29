package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kuake/quarkdav/pkg/quark"
)

func TestCacheStoreIdentityAndOrdering(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	defer c.Close()
	dir := t.TempDir()
	store := newCacheStore(filepath.Join(dir, "first.json"))
	const name = "正片.MKV"
	first := quark.FileItem{FID: s.CreateFile("0", name, []byte("abc")), FileName: name, Size: 3}
	second := first
	second.FID = s.CreateFile(s.CreateFolder("0", "other"), name, []byte("xyz"))
	if err := store.save(ctx, c, &transfer{item: first}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(store.dir, cacheKey(first), name), old, old); err != nil {
		t.Fatal(err)
	}
	if err := store.save(ctx, c, &transfer{item: second}); err != nil {
		t.Fatal(err)
	}
	if err := store.save(ctx, c, &transfer{item: first}); !errors.Is(err, os.ErrExist) || s.CDNGetCount() != 2 {
		t.Fatalf("duplicate cache: %v, CDN requests=%d", err, s.CDNGetCount())
	}
	if other, err := newCacheStore(filepath.Join(dir, "second.json")).list(); err != nil || len(other) != 0 {
		t.Fatalf("shared cache between session files: %v, %v", other, err)
	}
	items, err := store.list()
	if err != nil || len(items) != 2 || items[0].key != cacheKey(second) || items[1].key != cacheKey(first) {
		t.Fatalf("items=%+v, err=%v", items, err)
	}
	if err := store.remove(items[1]); err != nil {
		t.Fatal(err)
	}
	path, err := store.path(items[0])
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "xyz" {
		t.Fatalf("wrong video after deletion: %q, %v", data, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, item := range []quark.FileItem{first, second} {
		if err := store.save(ctx, c, &transfer{item: item}); err != nil {
			t.Fatalf("re-caching after deletion: %v", err)
		}
	}
}

func TestCacheStoreFailureAndConflict(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	defer c.Close()
	store := newCacheStore(filepath.Join(t.TempDir(), "session.json"))
	item := quark.FileItem{FID: s.CreateFile("0", "movie.mp4", []byte("abc")), FileName: "../movie.mp4", Size: 3}
	if err := store.save(ctx, c, &transfer{item: item}); !errors.Is(err, quark.ErrInvalidName) {
		t.Fatalf("accepted unsafe file name: %v", err)
	}
	item.FileName = strings.Repeat("正片", 80) + "第01集.mp4"
	item.MD5 = "bad"
	if err := store.save(ctx, c, &transfer{item: item}); !errors.Is(err, errChecksum) {
		t.Fatalf("checksum: %v", err)
	}
	if files, err := os.ReadDir(store.dir); err != nil || len(files) > 0 {
		t.Fatalf("leftover files: %v, %v", files, err)
	}
	item.MD5 = ""
	if err := store.save(ctx, c, &transfer{item: item}); err != nil {
		t.Fatal(err)
	}
	items, err := store.list()
	if err != nil || len(items) != 1 || !utf8.ValidString(items[0].name) || !strings.HasSuffix(items[0].name, "第01集.mp4") {
		t.Fatalf("invalid shortened title: %+v, %v", items, err)
	}
	v := items[0]
	path, err := store.path(v)
	if err != nil {
		t.Fatal(err)
	}
	// A video can be replaced between listing it and confirming deletion.
	if err := os.Rename(path, filepath.Join(store.dir, "original.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, v.saved, v.saved); err != nil {
		t.Fatal(err)
	}
	if err := store.remove(v); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("removed a substitute file: %v", err)
	}
	if err := os.Truncate(path, 2); err != nil {
		t.Fatal(err)
	}
	if err := store.save(ctx, c, &transfer{item: item}); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("truncated file treated as valid: %v", err)
	}
	if files, err := store.list(); err != nil || len(files) != 0 {
		t.Fatalf("listed unverified or unrelated files: %v, %v", files, err)
	}
}

func TestCacheStoreRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	store := newCacheStore(filepath.Join(root, "session.json"))
	if err := os.Symlink(t.TempDir(), store.dir); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	if _, err := store.list(); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("followed cache root symlink: %v", err)
	}
}

func TestCacheWithFinderMetadata(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	defer c.Close()
	store := newCacheStore(filepath.Join(t.TempDir(), "Application Support", "quarkdav", "session.json"))
	name := "影片 #1 & 50%.mkv"
	item := quark.FileItem{FID: s.CreateFile("0", name, []byte("abc")), FileName: name, Size: 3}
	if err := store.save(ctx, c, &transfer{item: item}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.dir, cacheKey(item))
	for _, file := range []string{".DS_Store", "._" + name} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("metadata"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	items, err := store.list()
	if err != nil || len(items) != 1 || items[0].name != name {
		t.Fatalf("Finder metadata hid the cached video: %+v, %v", items, err)
	}
	if err := store.remove(items[0]); err != nil {
		t.Fatal(err)
	}
	if items, err := store.list(); err != nil || len(items) != 0 {
		t.Fatalf("listed metadata as a movie: %+v, %v", items, err)
	}
	if err := store.save(ctx, c, &transfer{item: item}); err != nil {
		t.Fatalf("could not cache again: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".DS_Store")); err != nil || string(data) != "metadata" {
		t.Fatalf("altered Finder metadata: %v", err)
	}
	if finderMetadata(cacheFileName(dir, "._movie.mkv")) {
		t.Fatal("legitimate cloud title would be hidden as a metadata file")
	}
}

func TestCacheStoreConcurrentPublish(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	defer c.Close()
	store := newCacheStore(filepath.Join(t.TempDir(), "session.json"))
	item := quark.FileItem{FID: s.CreateFile("0", "movie.mp4", []byte("abc")), FileName: "片名:提问?.mp4", Size: 3}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- store.save(ctx, c, &transfer{item: item}) }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, os.ErrExist) {
		t.Fatalf("expected one successful save, one duplicate: %v, %v", first, second)
	}
	items, err := store.list()
	if err != nil || len(items) != 1 || !safeTransferName(items[0].name) {
		t.Fatalf("bad concurrent result: %+v, %v", items, err)
	}
	if dirs, err := os.ReadDir(store.dir); err != nil || len(dirs) != 1 {
		t.Fatalf("leftover files: %v, %v", dirs, err)
	}
}
