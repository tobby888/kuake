package dav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
	"golang.org/x/net/webdav"
)

var unknownModTime = time.Unix(0, 0).UTC()

type fileInfo struct {
	item    quark.FileItem
	path    string
	dir     bool
	modTime time.Time
}

var _ os.FileInfo = (*fileInfo)(nil)

func newFileInfo(item quark.FileItem, cleanPath string) *fileInfo {
	dir := item.IsDir()
	mt := item.ModTime()
	if mt.IsZero() {
		mt = unknownModTime
	}
	return &fileInfo{item: item, path: cleanPath, dir: dir, modTime: mt}
}

func (fi *fileInfo) Name() string { return remoteBase(fi.path) }
func (fi *fileInfo) Size() int64 {
	if fi.dir || fi.item.Size < 0 {
		return 0
	}
	return fi.item.Size
}
func (fi *fileInfo) Mode() os.FileMode {
	if fi.dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
func (fi *fileInfo) ModTime() time.Time { return fi.modTime }
func (fi *fileInfo) IsDir() bool        { return fi.dir }
func (fi *fileInfo) Sys() any           { return nil }

// ETag lets x/net/webdav emit a content-derived ETag when the listing includes
// MD5/SHA1. For folders and hash-less entries it falls back to the default
// modification-time/size heuristic.
func (fi *fileInfo) ETag(ctx context.Context) (string, error) {
	if fi.dir {
		return "", webdav.ErrNotImplemented
	}
	if fi.item.MD5 != "" {
		return `"` + fi.item.MD5 + `"`, nil
	}
	if fi.item.SHA1 != "" {
		return `"sha1-` + fi.item.SHA1 + `"`, nil
	}
	return "", webdav.ErrNotImplemented
}

// dirHandle serves Readdir from a snapshot of a remote folder.
type dirHandle struct {
	fs      *FileSystem
	ctx     context.Context
	info    *fileInfo
	mu      sync.Mutex
	loaded  bool
	entries []os.FileInfo
	next    int
}

func newDirHandle(fs *FileSystem, ctx context.Context, info *fileInfo) *dirHandle {
	return &dirHandle{fs: fs, ctx: ctx, info: info}
}

func (d *dirHandle) Read([]byte) (int, error) {
	return 0, &os.PathError{Op: "read", Path: d.info.path, Err: os.ErrInvalid}
}

func (d *dirHandle) Seek(int64, int) (int64, error) {
	return 0, &os.PathError{Op: "seek", Path: d.info.path, Err: os.ErrInvalid}
}

func (d *dirHandle) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: d.info.path, Err: os.ErrPermission}
}

func (d *dirHandle) Close() error { return nil }

func (d *dirHandle) Stat() (os.FileInfo, error) { return d.info, nil }

func (d *dirHandle) Readdir(count int) ([]os.FileInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.loaded {
		items, err := d.fs.client.ListDir(d.ctx, d.info.item.FID)
		if err != nil {
			return nil, mapQuarkError("readdir", d.info.path, err)
		}
		entries := make([]os.FileInfo, 0, len(items))
		snapshot, _ := d.ctx.Value(propfindKey{}).(propfindSnapshot)
		for _, item := range items {
			// ListDir has already decoded and validated the remote names.
			info := newFileInfo(item, path.Join(d.info.path, item.FileName))
			entries = append(entries, info)
			if snapshot != nil {
				snapshot[info.path] = info
			}
		}
		d.entries = entries
		d.loaded = true
	}
	if count <= 0 {
		out := d.entries[d.next:]
		d.next = len(d.entries)
		return out, nil
	}
	if d.next >= len(d.entries) {
		return nil, io.EOF
	}
	end := d.next + count
	if end > len(d.entries) {
		end = len(d.entries)
	}
	out := d.entries[d.next:end]
	d.next = end
	return out, nil
}

// remoteFile adapts quark.DownloadReader to webdav.File for GET/HEAD/Range.
type remoteFile struct {
	reader    *quark.DownloadReader
	info      *fileInfo
	state     *streamState
	started   bool
	fs        *FileSystem
	ctx       context.Context
	video     *videoBuffer
	stream    uint64
	pos       int64
	limit     int64
	directEnd int64
	fromHead  bool
}

var _ webdav.File = (*remoteFile)(nil)

func (f *remoteFile) Read(p []byte) (int, error) {
	if f.state != nil && !f.started {
		f.limit = f.state.nextReadLimit()
		if f.limit < 0 {
			f.limit = f.info.Size()
		}
		f.reader.SetReadLimit(f.limit)
		if f.fs != nil {
			// An absolute read of the last few MiB can be an index probe,
			// just like a suffix range. Keep the playback window in place.
			tail := f.pos > 0 && f.info.Size()-f.pos <= 4<<20
			playback := f.state.single && !tail && f.limit-f.pos >= videoHead
			off := int64(-1)
			if playback && f.state.rollingClient {
				off = f.pos
			}
			f.fromHead = f.pos == 0
			// The server owns the cache across player reconnects.
			f.video, _ = f.fs.videoFor(context.Background(), f.info.item, off, false)
			if f.video != nil && playback {
				f.stream = f.video.beginStream()
			}
		}
		f.started = true
	}
	n, err := f.read(p)
	if n > 0 && f.state != nil && !f.state.received.Load() {
		f.state.received.Store(true)
	}
	if err != nil && !errors.Is(err, io.EOF) && f.state != nil {
		f.state.setReadError(err)
	}
	return n, err
}
func (f *remoteFile) Seek(off int64, whence int) (int64, error) {
	f.started = false
	f.stream = 0
	f.directEnd = 0
	pos, err := f.reader.Seek(off, whence)
	f.pos = pos
	return pos, err
}
func (f *remoteFile) Close() error               { return f.reader.Close() }
func (f *remoteFile) Stat() (os.FileInfo, error) { return f.info, nil }
func (f *remoteFile) Readdir(int) ([]os.FileInfo, error) {
	return nil, &os.PathError{Op: "readdir", Path: f.info.path, Err: os.ErrInvalid}
}
func (f *remoteFile) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: f.info.path, Err: os.ErrPermission}
}

type stagedInfo struct {
	name    string
	size    int64
	modTime time.Time
}

func (s stagedInfo) Name() string       { return s.name }
func (s stagedInfo) Size() int64        { return s.size }
func (s stagedInfo) Mode() os.FileMode  { return 0o644 }
func (s stagedInfo) ModTime() time.Time { return s.modTime }
func (s stagedInfo) IsDir() bool        { return false }
func (s stagedInfo) Sys() any           { return nil }

// uploadHandle stages PUT/COPY content in a local temp file. Close validates
// the request body was fully received, closes the temp file, uploads it to
// Quark, and only then reports success to the WebDAV handler.
type uploadHandle struct {
	fs        *FileSystem
	ctx       context.Context
	parentFID string
	name      string
	path      string
	mu        sync.Mutex
	file      *os.File
	localPath string
	digest    *quark.UploadHasher
	writeErr  error
	closed    bool
	closeErr  error
	offset    int64
	size      int64
	modTime   time.Time
}

var _ webdav.File = (*uploadHandle)(nil)

func newUploadHandle(fs *FileSystem, ctx context.Context, parentFID, name, cleanPath string) (*uploadHandle, error) {
	if err := os.MkdirAll(fs.tempDir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare upload temp dir: %w", err)
	}
	f, err := os.CreateTemp(fs.tempDir, "quarkdav-upload-*")
	if err != nil {
		return nil, fmt.Errorf("create upload temp file: %w", err)
	}
	_ = f.Chmod(0o600)
	return &uploadHandle{
		fs: fs, ctx: ctx, parentFID: parentFID, name: name, path: cleanPath,
		file: f, localPath: f.Name(), modTime: time.Now().UTC(), digest: quark.NewUploadHasher(),
	}, nil
}

func (h *uploadHandle) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, os.ErrClosed
	}
	if h.writeErr != nil {
		return 0, h.writeErr
	}
	n, err := h.file.Write(p)
	h.writeErr = err
	if n > 0 {
		if h.digest != nil {
			_, _ = h.digest.Write(p[:n])
		}
		h.offset += int64(n)
		h.size = max(h.size, h.offset)
		h.modTime = time.Now().UTC()
	}
	return n, err
}

// WebDAV COPY closes the destination even if the source failed mid-stream.
// Record that read error before Close can publish the partial staging file.
func (h *uploadHandle) ReadFrom(src io.Reader) (int64, error) {
	n, err := io.Copy(struct{ io.Writer }{h}, src)
	if err != nil {
		h.mu.Lock()
		if h.writeErr == nil {
			h.writeErr = err
		}
		h.mu.Unlock()
	}
	return n, err
}

func (h *uploadHandle) Read([]byte) (int, error) {
	return 0, &os.PathError{Op: "read", Path: h.path, Err: os.ErrPermission}
}

func (h *uploadHandle) Seek(off int64, whence int) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, os.ErrClosed
	}
	pos, err := h.file.Seek(off, whence)
	if err == nil && pos != h.offset {
		// Only a sequential write can reuse the incremental checksums.
		// A sparse write or overwrite needs a pass over the final file.
		h.digest = nil
		h.offset = pos
	}
	return pos, err
}

func (h *uploadHandle) Readdir(int) ([]os.FileInfo, error) {
	return nil, &os.PathError{Op: "readdir", Path: h.path, Err: os.ErrInvalid}
}

func (h *uploadHandle) Stat() (os.FileInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed && h.closeErr == nil {
		return nil, os.ErrClosed
	}
	return stagedInfo{name: remoteBase(h.path), size: h.size, modTime: h.modTime}, nil
}

// Close uploads the completed staging file. If the request body was cut short
// (or any earlier write failed), it discards the staged bytes and publishes
// nothing, leaving an existing remote file untouched.
func (h *uploadHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return h.closeErr
	}
	h.closed = true
	h.closeErr = h.writeErr
	if h.closeErr == nil {
		h.closeErr = bodyComplete(h.ctx)
	}
	if h.closeErr == nil {
		if err := h.file.Sync(); err != nil {
			h.closeErr = fmt.Errorf("sync upload temp file: %w", err)
		}
	}
	closeErr := h.file.Close()
	if h.closeErr == nil && closeErr != nil {
		h.closeErr = fmt.Errorf("close upload temp file: %w", closeErr)
	}
	if h.closeErr == nil {
		h.closeErr = h.commit()
	}
	_ = os.Remove(h.localPath)
	return h.closeErr
}

func uniqueTempName(items []quark.FileItem, kind string) string {
	used := make(map[string]struct{}, len(items))
	for _, item := range items {
		used[item.FileName] = struct{}{}
	}
	for attempt := 0; attempt < 8; attempt++ {
		candidate := ".quarkdav-" + kind + "-" + randomHex(8)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
	return ".quarkdav-" + kind + "-" + randomHex(16)
}

func (h *uploadHandle) commit() error {
	fs := h.fs
	fs.writeMu.Lock()
	defer fs.writeMu.Unlock()
	fs.client.InvalidateCache()
	items, err := fs.client.ListDir(h.ctx, h.parentFID)
	if err != nil {
		return fmt.Errorf("refresh destination folder: %w", err)
	}
	var existing *quark.FileItem
	for i := range items {
		if items[i].FileName == h.name {
			existing = &items[i]
			break
		}
	}
	// The destination may have appeared while staging the request body.
	// OAuth cannot delete the backup, so never rename the original.
	if existing != nil && fs.client.IsOAuth() {
		return denyOAuthWrite(h.ctx)
	}
	if existing != nil && existing.IsDir() {
		return fmt.Errorf("cannot overwrite folder %q with a file", h.path)
	}
	if existing == nil {
		_, upErr := fs.client.UploadStagedFile(h.ctx, h.parentFID, h.name, h.localPath, h.digest)
		if upErr != nil {
			if fs.client.IsOAuth() {
				fs.client.InvalidateCache()
				return upErr
			}
			return h.cleanupFailedUpload(upErr, "")
		}
		fs.client.InvalidateCache()
		return nil
	}

	// Replacing an existing file: keep the old entry under a hidden backup
	// name while the new content uploads, then delete the backup. A failure
	// before the new file is committed restores the original name/content.
	backupName := uniqueTempName(items, "bak")
	if err := fs.client.RenameFID(h.ctx, existing.FID, backupName); err != nil {
		return fmt.Errorf("stage existing file for replacement: %w", err)
	}
	fs.client.InvalidateCache()
	fid, upErr := fs.client.UploadStagedFile(h.ctx, h.parentFID, h.name, h.localPath, h.digest)
	if upErr != nil {
		restoreErr := h.restoreBackup(existing.FID, backupName)
		if restoreErr != nil {
			return fmt.Errorf("%w; additionally, restoring the original file from backup %q failed: %v", upErr, backupName, restoreErr)
		}
		return upErr
	}
	fs.client.InvalidateCache()
	if fid == existing.FID {
		// Quark deduplicated the upload to the same entry (identical content).
		// Give it its original name back instead of deleting it as a backup.
		if err := fs.client.RenameFID(h.ctx, existing.FID, h.name); err != nil {
			return fmt.Errorf("upload deduplicated to existing entry but restoring its name failed: %w", err)
		}
		fs.client.InvalidateCache()
		return nil
	}
	if err := fs.client.DeleteFID(h.ctx, existing.FID); err != nil {
		fs.client.InvalidateCache()
		return fmt.Errorf("new content uploaded, but removing replaced backup %q failed: %w", backupName, err)
	}
	fs.client.InvalidateCache()
	return nil
}

func (h *uploadHandle) cleanupFailedUpload(upErr error, extra string) error {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), 15*time.Second)
	defer cancel()
	h.fs.client.InvalidateCache()
	items, listErr := h.fs.client.ListDir(rbCtx, h.parentFID)
	if listErr == nil {
		for _, item := range items {
			if item.FileName == h.name && !item.IsDir() {
				if delErr := h.fs.client.DeleteFID(rbCtx, item.FID); delErr != nil {
					return fmt.Errorf("%w; cleanup of partially uploaded file %q failed: %v", upErr, h.name, delErr)
				}
			}
		}
	}
	h.fs.client.InvalidateCache()
	return upErr
}

func (h *uploadHandle) restoreBackup(oldFID, backupName string) error {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), 15*time.Second)
	defer cancel()
	h.fs.client.InvalidateCache()
	items, err := h.fs.client.ListDir(rbCtx, h.parentFID)
	if err == nil {
		for _, item := range items {
			if item.FileName == h.name && item.FID != oldFID {
				// Remove a partially committed new entry before restoring the
				// original name; otherwise the rename would conflict.
				if delErr := h.fs.client.DeleteFID(rbCtx, item.FID); delErr != nil {
					return fmt.Errorf("delete partial new file: %w", delErr)
				}
				break
			}
		}
	}
	h.fs.client.InvalidateCache()
	if err := h.fs.client.RenameFID(rbCtx, oldFID, h.name); err != nil {
		return err
	}
	h.fs.client.InvalidateCache()
	return nil
}

// OpenFile implements webdav.FileSystem.
func (fs *FileSystem) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	clean, segs := cleanRemotePath(name)
	isWrite := flag&(os.O_WRONLY|os.O_RDWR|os.O_APPEND|os.O_TRUNC) != 0
	if len(segs) == 0 {
		if isWrite {
			return nil, &os.PathError{Op: "open", Path: "/", Err: os.ErrPermission}
		}
		root := newFileInfo(quark.FileItem{FID: "0", Dir: true}, "/")
		return newDirHandle(fs, ctx, root), nil
	}
	if isWrite && fs.readOnly {
		return nil, &os.PathError{Op: "open", Path: clean, Err: os.ErrPermission}
	}
	// A write should begin from fresh metadata, not a snapshot up to five
	// seconds old. This also avoids opening an upload handle for a file that
	// another client already created.
	if isWrite || flag&os.O_CREATE != 0 {
		fs.client.InvalidateCache()
	}
	state, _ := ctx.Value(streamStateKey{}).(*streamState)
	info, parentFID, err := fs.resolveInfo(ctx, clean, segs)
	if err != nil {
		if errors.Is(err, quark.ErrNotFound) && flag&os.O_CREATE != 0 && isWrite {
			base := segs[len(segs)-1]
			if err := quark.ValidateName(base); err != nil {
				return nil, mapQuarkError("open", clean, err)
			}
			parentFID, err := fs.resolveParent(ctx, segs[:len(segs)-1])
			if err != nil {
				return nil, mapQuarkError("open", clean, err)
			}
			h, err := newUploadHandle(fs, ctx, parentFID, base, clean)
			if err != nil {
				return nil, &os.PathError{Op: "open", Path: clean, Err: err}
			}
			return h, nil
		}
		mapped := mapQuarkError("open", clean, err)
		if state != nil {
			state.setOpenError(mapped)
		}
		return nil, mapped
	}
	if isWrite && fs.client.IsOAuth() {
		return nil, denyOAuthWrite(ctx)
	}
	if info.IsDir() {
		if isWrite {
			return nil, &os.PathError{Op: "open", Path: clean, Err: os.ErrInvalid}
		}
		return newDirHandle(fs, ctx, info), nil
	}
	base := segs[len(segs)-1]
	if isWrite {
		if flag&os.O_EXCL != 0 && flag&os.O_CREATE != 0 {
			return nil, &os.PathError{Op: "open", Path: clean, Err: os.ErrExist}
		}
		if flag&os.O_APPEND != 0 {
			return nil, &os.PathError{Op: "open", Path: clean, Err: errors.New("append writes are not supported")}
		}
		if flag&os.O_TRUNC == 0 {
			return nil, &os.PathError{Op: "open", Path: clean, Err: errors.New("random-access writes are not supported; open with O_TRUNC")}
		}
		if err := quark.ValidateName(base); err != nil {
			return nil, mapQuarkError("open", clean, err)
		}
		h, err := newUploadHandle(fs, ctx, parentFID, base, clean)
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: clean, Err: err}
		}
		return h, nil
	}
	_, listing := ctx.Value(propfindKey{}).(propfindSnapshot)
	if state == nil && !listing && info.Size() > 0 {
		// COPY should detect a refused source before creating its destination.
		// GET resolves the URL on first Read, while HEAD and PROPFIND never
		// need a signed URL or a CDN connection.
		if err := fs.client.PrepareDownload(ctx, info.item.FID); err != nil {
			return nil, mapQuarkError("open", clean, err)
		}
	}
	reader, err := fs.client.OpenReader(ctx, info.item.FID, info.item.Size)
	if err != nil {
		mapped := mapQuarkError("open", clean, err)
		if state != nil {
			state.setOpenError(mapped)
		}
		return nil, mapped
	}
	f := &remoteFile{reader: reader, info: info, state: state}
	if state != nil {
		typ, _ := info.ContentType(ctx)
		if strings.HasPrefix(typ, "video/") && reader.EnableVideoPrefetch() {
			f.fs, f.ctx = fs, ctx
		}
		state.header.Set("Content-Type", typ)
		state.size = info.Size()
	}
	return f, nil
}
