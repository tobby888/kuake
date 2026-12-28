package dav

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
	"golang.org/x/net/webdav"
)

// Options configures the WebDAV file system.
type Options struct {
	ReadOnly bool
	TempDir  string
}

// FileSystem adapts a Quark Client to webdav.FileSystem. Remote directories
// are addressed by FID; paths are resolved by walking directory listings.
// Mutations are serialized with writeMu and each upload is staged to a local
// temporary file, then committed on Close.
type FileSystem struct {
	client   *quark.Client
	readOnly bool
	tempDir  string
	writeMu  sync.Mutex
	videoMu  sync.Mutex
	video    *videoBuffer
	closed   bool
}

var _ webdav.FileSystem = (*FileSystem)(nil)

// NewFileSystem creates the adapter and prepares the upload staging directory.
func NewFileSystem(client *quark.Client, opts Options) (*FileSystem, error) {
	if client == nil {
		return nil, errors.New("dav: nil quark client")
	}
	dir := opts.TempDir
	if dir == "" {
		dir = defaultTempDir()
	}
	// A read-only service can relay directly when no default cache is
	// available. An explicit --temp-dir must still be honored or rejected.
	if err := os.MkdirAll(dir, 0o700); err != nil && (!opts.ReadOnly || opts.TempDir != "") {
		return nil, fmt.Errorf("dav: prepare temp dir: %w", err)
	}
	return &FileSystem{client: client, readOnly: opts.ReadOnly, tempDir: dir}, nil
}

// TempDir lets the TUI keep temporary playlists alongside playback chunks.
func (fs *FileSystem) TempDir() string { return fs.tempDir }

func defaultTempDir() string {
	dir := os.TempDir()
	if runtime.GOOS != "windows" {
		return dir
	}
	// A low-integrity Windows terminal may see the normal temp directory
	// but only be allowed to create files in its Low subdirectory.
	dirs := []string{dir, filepath.Join(dir, "Low", "quarkdav")}
	if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
		dirs = append(dirs, filepath.Join(local, "Temp", "Low", "quarkdav"))
	}
	for _, candidate := range dirs {
		if err := os.MkdirAll(candidate, 0o700); err != nil {
			continue
		}
		if probe, err := createVideoFile(candidate); err == nil {
			probe.Close()
			return candidate
		}
	}
	return dir
}

type requestStateKey struct{}

// x/net/webdav reopens and stats every child of a PROPFIND listing. Keep
// the depth-one Readdir results for this request so those lookups are O(1)
// and don't each copy a potentially large directory from the client's cache.
type propfindKey struct{}
type propfindSnapshot map[string]*fileInfo

type requestBodyState struct {
	mu       sync.Mutex
	method   string
	expected int64
	read     int64
	eof      bool
	err      error
}

func (s *requestBodyState) record(n int, err error) {
	s.mu.Lock()
	s.read += int64(n)
	if err != nil {
		if errors.Is(err, io.EOF) {
			s.eof = true
		} else {
			s.err = err
		}
	}
	s.mu.Unlock()
}

// bodyComplete reports whether the PUT request body reached EOF without an
// error. For other methods, or direct FileSystem use without HTTP, it returns
// true. This prevents an interrupted PUT from publishing a partial upload.
func bodyComplete(ctx context.Context) error {
	st, _ := ctx.Value(requestStateKey{}).(*requestBodyState)
	if st == nil || st.method != "PUT" {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.err != nil {
		return st.err
	}
	if !st.eof {
		return errors.New("upload aborted: request body was not consumed completely")
	}
	if st.expected >= 0 && st.read != st.expected {
		return fmt.Errorf("upload aborted: received %d of %d bytes", st.read, st.expected)
	}
	return nil
}

func cleanRemotePath(name string) (string, []string) {
	segs := quark.SplitPath(name)
	if len(segs) == 0 {
		return "/", nil
	}
	return "/" + strings.Join(segs, "/"), segs
}

func mapQuarkError(op, name string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, quark.ErrNotFound):
		return &os.PathError{Op: op, Path: name, Err: os.ErrNotExist}
	case errors.Is(err, quark.ErrConflict):
		return &os.PathError{Op: op, Path: name, Err: os.ErrExist}
	case errors.Is(err, quark.ErrInvalidName):
		return &os.PathError{Op: op, Path: name, Err: os.ErrInvalid}
	case errors.Is(err, quark.ErrAuthExpired):
		return &os.PathError{Op: op, Path: name, Err: fmt.Errorf("%w: %v", os.ErrPermission, err)}
	default:
		return &os.PathError{Op: op, Path: name, Err: err}
	}
}

func (fs *FileSystem) resolveSegments(ctx context.Context, segs []string) (quark.FileItem, string, error) {
	parentFID := "0"
	for i, seg := range segs {
		current, err := fs.client.FindChild(ctx, parentFID, seg)
		if errors.Is(err, quark.ErrNotFound) {
			return quark.FileItem{}, "", fmt.Errorf("%w: /%s", quark.ErrNotFound, strings.Join(segs[:i+1], "/"))
		}
		if err != nil {
			return quark.FileItem{}, "", err
		}
		if i == len(segs)-1 {
			return current, parentFID, nil
		}
		if !current.IsDir() {
			return quark.FileItem{}, "", fmt.Errorf("%w: /%s is not a folder", quark.ErrNotFound, strings.Join(segs[:i+1], "/"))
		}
		parentFID = current.FID
	}
	return quark.FileItem{}, parentFID, nil
}

func (fs *FileSystem) resolveParent(ctx context.Context, segs []string) (string, error) {
	if len(segs) == 0 {
		return "0", nil
	}
	item, _, err := fs.resolveSegments(ctx, segs)
	if err != nil {
		return "", err
	}
	if !item.IsDir() {
		return "", fmt.Errorf("%w: parent is not a folder", quark.ErrNotFound)
	}
	return item.FID, nil
}

func (fs *FileSystem) resolveInfo(ctx context.Context, clean string, segs []string) (*fileInfo, string, error) {
	if st, _ := ctx.Value(streamStateKey{}).(*streamState); fs.readOnly && st != nil && st.mediaSeek {
		if item, ok := fs.client.CachedDownloadItem(segs); ok {
			return newFileInfo(item, clean), item.PdirFID, nil
		}
	}
	snapshot, _ := ctx.Value(propfindKey{}).(propfindSnapshot)
	if info := snapshot[clean]; info != nil {
		return info, info.item.PdirFID, nil
	}
	item, parentFID, err := fs.resolveSegments(ctx, segs)
	if err != nil {
		return nil, "", err
	}
	info := newFileInfo(item, clean)
	if snapshot != nil {
		snapshot[clean] = info
	}
	return info, parentFID, nil
}

// Stat implements webdav.FileSystem.
func (fs *FileSystem) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	clean, segs := cleanRemotePath(name)
	if len(segs) == 0 {
		return newFileInfo(quark.FileItem{FID: "0", Dir: true}, "/"), nil
	}
	info, _, err := fs.resolveInfo(ctx, clean, segs)
	if err != nil {
		return nil, mapQuarkError("stat", clean, err)
	}
	return info, nil
}

// Mkdir implements webdav.FileSystem.
func (fs *FileSystem) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	clean, segs := cleanRemotePath(name)
	if len(segs) == 0 {
		return &os.PathError{Op: "mkdir", Path: clean, Err: os.ErrExist}
	}
	if fs.readOnly {
		return &os.PathError{Op: "mkdir", Path: clean, Err: os.ErrPermission}
	}
	base := segs[len(segs)-1]
	if err := quark.ValidateName(base); err != nil {
		return mapQuarkError("mkdir", clean, err)
	}
	fs.writeMu.Lock()
	defer fs.writeMu.Unlock()
	fs.client.InvalidateCache()
	parentFID, err := fs.resolveParent(ctx, segs[:len(segs)-1])
	if err != nil {
		return mapQuarkError("mkdir", clean, err)
	}
	if _, err := fs.client.FindChild(ctx, parentFID, base); err == nil {
		return &os.PathError{Op: "mkdir", Path: clean, Err: os.ErrExist}
	} else if !errors.Is(err, quark.ErrNotFound) {
		return mapQuarkError("mkdir", clean, err)
	}
	if _, err := fs.client.CreateFolder(ctx, parentFID, base); err != nil {
		return mapQuarkError("mkdir", clean, err)
	}
	fs.client.InvalidateCache()
	return nil
}

// RemoveAll implements webdav.FileSystem. Removing a missing path succeeds,
// matching os.RemoveAll and WebDAV DELETE semantics.
func (fs *FileSystem) RemoveAll(ctx context.Context, name string) error {
	clean, segs := cleanRemotePath(name)
	if len(segs) == 0 {
		return &os.PathError{Op: "remove", Path: "/", Err: os.ErrPermission}
	}
	if fs.readOnly {
		return &os.PathError{Op: "remove", Path: clean, Err: os.ErrPermission}
	}
	if fs.client.IsOAuth() {
		return denyOAuthWrite(ctx)
	}
	fs.writeMu.Lock()
	defer fs.writeMu.Unlock()
	fs.client.InvalidateCache()
	item, _, err := fs.resolveSegments(ctx, segs)
	if err != nil {
		if errors.Is(err, quark.ErrNotFound) {
			return nil
		}
		return mapQuarkError("remove", clean, err)
	}
	if err := fs.client.DeleteFID(ctx, item.FID); err != nil {
		if errors.Is(err, quark.ErrNotFound) {
			fs.client.InvalidateCache()
			return nil
		}
		return mapQuarkError("remove", clean, err)
	}
	fs.client.InvalidateCache()
	return nil
}

func pathHasPrefix(segs, prefix []string) bool {
	if len(segs) < len(prefix) {
		return false
	}
	for i := range prefix {
		if segs[i] != prefix[i] {
			return false
		}
	}
	return true
}

// Rename implements webdav.FileSystem, including cross-folder moves. When
// both the parent folder and the basename change, the source is first renamed
// to a unique staging name so the move cannot collide with an unrelated file
// in the destination folder; rollback is attempted on partial failure.
func (fs *FileSystem) Rename(ctx context.Context, oldName, newName string) error {
	oldClean, oldSegs := cleanRemotePath(oldName)
	newClean, newSegs := cleanRemotePath(newName)
	if len(oldSegs) == 0 || len(newSegs) == 0 {
		return &os.PathError{Op: "rename", Path: oldClean, Err: os.ErrPermission}
	}
	if fs.readOnly {
		return &os.PathError{Op: "rename", Path: oldClean, Err: os.ErrPermission}
	}
	if oldClean == newClean {
		return nil
	}
	if pathHasPrefix(newSegs, oldSegs) {
		return &os.PathError{Op: "rename", Path: newClean, Err: os.ErrInvalid}
	}
	oldBase := oldSegs[len(oldSegs)-1]
	newBase := newSegs[len(newSegs)-1]
	if err := quark.ValidateName(newBase); err != nil {
		return mapQuarkError("rename", newClean, err)
	}
	fs.writeMu.Lock()
	defer fs.writeMu.Unlock()
	fs.client.InvalidateCache()
	item, oldParentFID, err := fs.resolveSegments(ctx, oldSegs)
	if err != nil {
		return mapQuarkError("rename", oldClean, err)
	}
	newParentFID, err := fs.resolveParent(ctx, newSegs[:len(newSegs)-1])
	if err != nil {
		return mapQuarkError("rename", newClean, err)
	}
	// A destination that is the same object (case-only path aliases do not
	// exist on Quark) is a no-op; any other existing entry is a conflict.
	if existing, err := fs.client.FindChild(ctx, newParentFID, newBase); err == nil {
		if existing.FID != item.FID {
			if fs.client.IsOAuth() {
				return denyOAuthWrite(ctx)
			}
			return &os.PathError{Op: "rename", Path: newClean, Err: os.ErrExist}
		}
		return nil
	} else if !errors.Is(err, quark.ErrNotFound) {
		return mapQuarkError("rename", newClean, err)
	}

	if oldParentFID == newParentFID {
		if oldBase == newBase {
			return nil
		}
		if err := fs.client.RenameFID(ctx, item.FID, newBase); err != nil {
			return mapQuarkError("rename", newClean, err)
		}
		fs.client.InvalidateCache()
		return nil
	}
	if oldBase == newBase {
		if err := fs.client.MoveFID(ctx, item.FID, newParentFID); err != nil {
			return mapQuarkError("rename", newClean, err)
		}
		fs.client.InvalidateCache()
		return nil
	}

	// Both folder and name change: stage a unique name, move, then rename.
	fs.client.InvalidateCache()
	stageName := ""
	siblings, err := fs.client.ListDir(ctx, oldParentFID)
	if err != nil {
		return mapQuarkError("rename", oldClean, err)
	}
	for attempt := 0; attempt < 5 && stageName == ""; attempt++ {
		candidate := ".quarkdav-mv-" + randomHex(6)
		free := true
		for _, sibling := range siblings {
			if sibling.FileName == candidate {
				free = false
				break
			}
		}
		if free {
			stageName = candidate
		}
	}
	if stageName == "" {
		return errors.New("rename: could not allocate a staging name")
	}
	if err := fs.client.RenameFID(ctx, item.FID, stageName); err != nil {
		return mapQuarkError("rename", oldClean, err)
	}
	rollback := func() {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = fs.client.RenameFID(rbCtx, item.FID, oldBase)
		fs.client.InvalidateCache()
	}
	if err := fs.client.MoveFID(ctx, item.FID, newParentFID); err != nil {
		rollback()
		return mapQuarkError("rename", newClean, err)
	}
	if err := fs.client.RenameFID(ctx, item.FID, newBase); err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_ = fs.client.MoveFID(rbCtx, item.FID, oldParentFID)
		_ = fs.client.RenameFID(rbCtx, item.FID, oldBase)
		cancel()
		fs.client.InvalidateCache()
		return mapQuarkError("rename", newClean, err)
	}
	fs.client.InvalidateCache()
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing is practically impossible; fall back to time.
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func remoteBase(clean string) string {
	if clean == "/" {
		return "/"
	}
	return path.Base(clean)
}
