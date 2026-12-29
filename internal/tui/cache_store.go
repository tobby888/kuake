package tui

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

// Each published directory contains one verified video. Its name, size and
// completion time survive restarts without a separate, mutable index.
type cacheStore struct{ dir string }

type cachedVideo struct {
	key, name string
	size      int64
	saved     time.Time
	info      os.FileInfo
}

func newCacheStore(session string) cacheStore {
	return cacheStore{dir: session + ".video-cache"}
}

var cacheDirName = regexp.MustCompile(`^[0-9a-f]{32}-[1-9][0-9]{0,18}$`)

func cacheKey(item quark.FileItem) string {
	version := strings.ToLower(item.MD5 + ":" + item.SHA1)
	if version == ":" {
		version = item.ModTime().String()
	}
	sum := sha256.Sum256([]byte(item.FID + "\x00" + version))
	return fmt.Sprintf("%x-%d", sum[:16], item.Size)
}

// Directory keys keep two titles distinct even when their local names
// need the same substitutions. Keep episode numbers and the extension.
func cacheFileName(dir, name string) string {
	limit := 255
	// Finder reserves this prefix for AppleDouble metadata on external
	// volumes. Keep a cloud title with that prefix distinguishable.
	if strings.HasPrefix(name, "._") {
		name = "_" + name
	}
	if runtime.GOOS == "windows" {
		name = strings.Map(func(r rune) rune {
			if strings.ContainsRune(`<>:"|?*`, r) {
				return '-'
			}
			return r
		}, name)
		if !safeTransferName(name) {
			name = "_" + name
		}
		if abs, err := filepath.Abs(dir); err == nil {
			limit = max(32, min(limit, 258-len(abs)))
		}
	}
	if len(name) > limit {
		n := (limit - len("…")) / 2
		name = strings.ToValidUTF8(name[:n], "") + "…" + strings.ToValidUTF8(name[len(name)-n:], "")
	}
	return name
}

func checkCacheDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.ErrInvalid
	}
	return nil
}

func finderMetadata(name string) bool {
	return name == ".DS_Store" || strings.HasPrefix(name, "._")
}

// Finder may leave a directory nonempty after the user deletes the video.
// Reuse it without removing any sidecars or unrelated local files.
func reusableCacheDir(dir string) bool {
	if checkCacheDir(dir) != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !finderMetadata(entry.Name()) {
			return false
		}
	}
	return true
}

func (s cacheStore) read(key string) (cachedVideo, error) {
	var v cachedVideo
	if !cacheDirName.MatchString(key) {
		return v, os.ErrInvalid
	}
	dir := filepath.Join(s.dir, key)
	if err := checkCacheDir(dir); err != nil {
		return v, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return v, err
	}
	_, suffix, _ := strings.Cut(key, "-")
	size, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil {
		return v, os.ErrInvalid
	}
	for _, e := range entries {
		if finderMetadata(e.Name()) || !isVideo(e.Name()) || !safeTransferName(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return v, err
		}
		// Resolve the file identity now. On Windows SameFile looks up
		// directory entries lazily, possibly after a file was replaced.
		if v.info != nil || !info.Mode().IsRegular() || info.Size() != size || !os.SameFile(info, info) {
			return v, os.ErrInvalid
		}
		v = cachedVideo{key: key, name: e.Name(), size: size, saved: info.ModTime(), info: info}
	}
	if v.info == nil {
		return v, os.ErrInvalid
	}
	return v, nil
}

func (s cacheStore) list() ([]cachedVideo, error) {
	if err := checkCacheDir(s.dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var videos []cachedVideo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		v, err := s.read(e.Name())
		if errors.Is(err, os.ErrInvalid) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		videos = append(videos, v)
	}
	sort.SliceStable(videos, func(i, j int) bool { return videos[i].saved.After(videos[j].saved) })
	return videos, nil
}

func (s cacheStore) save(ctx context.Context, c *quark.Client, t *transfer) error {
	item := t.item
	if item.IsDir() || item.FID == "" || item.Size <= 0 || !isVideo(item.FileName) || quark.ValidateName(item.FileName) != nil {
		return quark.ErrInvalidName
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	if err := checkCacheDir(s.dir); err != nil {
		return err
	}
	key := cacheKey(item)
	dest := filepath.Join(s.dir, key)
	name := cacheFileName(dest, item.FileName)
	if _, err := s.read(key); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		if !errors.Is(err, os.ErrInvalid) || !reusableCacheDir(dest) {
			return err
		}
		t.local = filepath.Join(dest, name)
		return t.download(ctx, c)
	}
	// A refresh during a transfer must never see a partial video, even
	// on volumes where publishDownload has to copy instead of linking.
	dir, err := os.MkdirTemp(s.dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	t.local = filepath.Join(dir, name)
	if err := t.download(ctx, c); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ErrInvalid // A collision in staging is not a cache hit.
		}
		return err
	}
	err = ctx.Err()
	if err == nil {
		err = os.Rename(dir, dest)
	}
	if err == nil {
		t.local = filepath.Join(dest, name)
		return nil
	}
	_ = os.Remove(t.local)
	if _, readErr := s.read(key); readErr == nil {
		return os.ErrExist
	}
	if errors.Is(err, os.ErrExist) {
		return os.ErrInvalid
	}
	return err
}

func (s cacheStore) path(v cachedVideo) (string, error) {
	if err := checkCacheDir(s.dir); err != nil {
		return "", err
	}
	current, err := s.read(v.key)
	if err != nil {
		return "", err
	}
	if current.name != v.name || !current.saved.Equal(v.saved) || !os.SameFile(current.info, v.info) {
		return "", os.ErrInvalid
	}
	return filepath.Abs(filepath.Join(s.dir, v.key, v.name))
}

func (s cacheStore) remove(v cachedVideo) error {
	name, err := s.path(v)
	if err != nil {
		return err
	}
	if err := os.Remove(name); err != nil {
		return err
	}
	// Never recursively delete a directory that may contain other files.
	_ = os.Remove(filepath.Dir(name))
	return nil
}
