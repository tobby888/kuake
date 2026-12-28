package dav

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

const videoHead = 1 << 20

func (b *videoBuffer) matches(item quark.FileItem, restart bool) bool {
	// A canceled command can be followed immediately by a new play command.
	completed := false
	select {
	case <-b.done:
		completed = true
	default:
		if b.ctx.Err() != nil {
			return false
		}
	}
	if restart {
		// A cold resume or jump back to zero can leave a partially
		// refilled window even after the original startup completed.
		n, total, atStart := b.cacheSize()
		if !atStart || completed && n != total {
			return false
		}
	}
	v := b.item
	return v.FID == item.FID && v.Size == item.Size && v.MD5 == item.MD5 &&
		v.SHA1 == item.SHA1 && v.ModTime().Equal(item.ModTime())
}

// Close releases the playback cache and interrupts unfinished downloads.
func (fs *FileSystem) Close() error {
	fs.videoMu.Lock()
	defer fs.videoMu.Unlock()
	fs.closed = true
	fs.clearVideoLocked()
	return nil
}

// VideoCacheSize returns the bytes currently held in the playback window.
func (fs *FileSystem) VideoCacheSize() int64 {
	fs.videoMu.Lock()
	defer fs.videoMu.Unlock()
	if fs.video == nil {
		return 0
	}
	n, _, _ := fs.video.cacheSize()
	return n
}

// ClearVideoCache releases temporary video files without stopping WebDAV.
func (fs *FileSystem) ClearVideoCache() {
	fs.videoMu.Lock()
	defer fs.videoMu.Unlock()
	fs.clearVideoLocked()
}

func (fs *FileSystem) clearVideoLocked() {
	if fs.video != nil {
		fs.video.close()
		fs.video = nil
	}
}

// A single timer per movie checks activity, without allocating or resetting
// timers for each packet. An old timer must never clear a replacement movie.
func (fs *FileSystem) expireVideo(b *videoBuffer) {
	fs.videoMu.Lock()
	defer fs.videoMu.Unlock()
	if fs.video != b {
		return
	}
	b.mu.Lock()
	remaining := videoIdle - time.Since(b.lastRead)
	if b.readers > 0 {
		remaining = videoIdle
	}
	b.mu.Unlock()
	if remaining > 0 {
		b.idle.Reset(remaining)
		return
	}
	fs.clearVideoLocked()
}

// Prebuffer waits for the startup prefix before the TUI launches a player.
// The target size is unknown (zero) until the header has been parsed.
func (fs *FileSystem) Prebuffer(ctx context.Context, item quark.FileItem, progress func(done, total int64)) error {
	if item.Size <= 0 {
		return os.ErrInvalid
	}
	b, err := fs.videoFor(ctx, item, 0, true)
	if err != nil {
		return err
	}
	// Sample here so callbacks are serialized and cannot outlive Prebuffer.
	var ticks <-chan time.Time
	if progress != nil {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		ticks = ticker.C
	}
	var reported, target int64
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.done:
			if b.err != nil {
				return b.err
			}
			// A concurrent seek may have replaced the startup window.
			n, total, atStart := b.cacheSize()
			if !atStart || n != total {
				return context.Canceled
			}
			if progress != nil {
				progress(n, total)
			}
			return ctx.Err()
		case <-ticks:
			n, total, atStart := b.cacheSize()
			if atStart && (n > reported || total != target) && (total == 0 || n < total) {
				progress(n, total)
				reported, target = n, total
			}
		}
	}
}

// A negative offset only looks up an existing cache (e.g. for a tail probe).
func (fs *FileSystem) videoFor(ctx context.Context, item quark.FileItem, off int64, restart bool) (*videoBuffer, error) {
	fs.videoMu.Lock()
	defer fs.videoMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fs.closed {
		return nil, os.ErrClosed
	}
	if fs.video != nil && fs.video.matches(item, restart) {
		if off >= 0 {
			fs.video.mu.Lock()
			fs.video.lastRead = time.Now()
			// A seek can arrive while the very first header is still in
			// flight. Do not prefetch the abandoned opening position.
			if fs.video.minute == 0 {
				fs.video.anchor = off
			}
			fs.video.mu.Unlock()
		}
		return fs.video, nil
	}
	if off < 0 {
		return nil, nil
	}
	fs.clearVideoLocked()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	first := &videoChunk{}
	b := &videoBuffer{
		item: item, client: fs.client, dir: fs.tempDir, ctx: ctx, cancel: cancel, anchor: off,
		head: make(chan struct{}), done: make(chan struct{}),
		// Include the header worker so Close cannot return while it is
		// still creating its temporary file.
		chunks: map[int64]*videoChunk{0: first}, active: 1,
	}
	first.buffer = b
	fs.video = b
	go func() {
		defer cancel()
		b.err = b.fill(first)
		fs.videoMu.Lock()
		defer fs.videoMu.Unlock()
		close(b.done)
		if fs.video == b {
			if b.err != nil {
				fs.clearVideoLocked()
			} else {
				b.mu.Lock()
				b.lastRead = time.Now()
				b.idle = time.AfterFunc(videoIdle, func() { fs.expireVideo(b) })
				b.mu.Unlock()
			}
		}
	}()
	return b, nil
}

// Estimate one minute at the average bitrate. Limit disk use even for bad
// timestamps, and use a bounded estimate when the index is at the end.
func minuteBytes(size int64, seconds float64) int64 {
	target := min(int64(32<<20), size/10)
	if seconds > 0 {
		target = int64(math.Ceil(min(64<<20, float64(size)*60/max(60, seconds))))
	}
	return min(size, max(videoHead, target))
}

func (b *videoBuffer) fill(first *videoChunk) error {
	n := min(b.item.Size, videoHead)
	err := b.download(b.ctx, 0, n, first)
	b.mu.Lock()
	b.active--
	b.notifyLocked()
	b.mu.Unlock()
	if err != nil {
		return err
	}
	// Most container headers fit in the first 32 KiB. Keep the full
	// inspection range available for unusually large metadata boxes.
	head := make([]byte, min(n, 32<<10))
	if _, err := first.file.ReadAt(head, 0); err != nil {
		return err
	}
	seconds := videoDuration(head)
	if seconds == 0 && int64(len(head)) < n {
		head = make([]byte, n)
		if _, err := first.file.ReadAt(head, 0); err != nil {
			return err
		}
		seconds = videoDuration(head)
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return context.Canceled
	}
	b.minute = minuteBytes(b.item.Size, seconds)
	close(b.head)
	if b.anchor > 0 {
		// A cold resume can already be streaming directly. Let readAt
		// start the window at the first byte still needed by the player.
		b.anchor, _ = b.bounds(b.anchor)
		b.notifyLocked()
		b.mu.Unlock()
		return nil
	}
	b.moveLocked(0)
	start := b.anchor
	end := b.windowEnd()
	b.mu.Unlock()

	// Wait for completed chunks in order. A seek can supersede the initial
	// target while the player is still opening the first connection.
	for pos := start; pos < end; {
		b.mu.Lock()
		if b.anchor != start || b.closed {
			b.mu.Unlock()
			return b.ctx.Err()
		}
		chunk := b.chunks[pos]
		if chunk != nil && chunk.err != nil {
			b.mu.Unlock()
			return chunk.err
		}
		if chunk == nil || chunk.cancel != nil {
			change := b.changeLocked()
			b.mu.Unlock()
			select {
			case <-b.ctx.Done():
				return b.ctx.Err()
			case <-change:
				continue
			}
		}
		_, pos = b.bounds(pos)
		b.mu.Unlock()
		if err := b.ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// Direct playback streams cached bytes immediately, including the header.
func (f *remoteFile) read(p []byte) (int, error) {
	b := f.video
	if b == nil || len(p) == 0 {
		return f.reader.Read(p)
	}
	if f.pos >= f.limit {
		return 0, io.EOF
	}
	// While the header is pending, stream one bounded range at a time.
	// Finish it before switching to the cache so the two readers never
	// compete for the same bytes or leave speculative requests open.
	if f.stream != 0 && !f.fromHead && f.pos >= f.directEnd {
		select {
		case <-b.head:
		case <-b.done:
			if b.err != nil {
				f.video = nil
				return f.reader.Read(p)
			}
		default:
			f.directEnd = f.pos + min(f.limit-f.pos, 2<<20)
			f.reader.SetReadLimit(f.directEnd)
		}
	}
	if f.pos < f.directEnd {
		n, err := f.reader.Read(p)
		f.pos += int64(n)
		if f.pos == f.directEnd {
			f.reader.SetReadLimit(f.limit)
		}
		return n, err
	}
	n, err := b.readAt(f.ctx, p[:min(int64(len(p)), f.limit-f.pos)], f.pos, f.stream)
	if n > 0 {
		f.pos += int64(n)
		_, err = f.reader.Seek(f.pos, io.SeekStart)
		return n, err
	}
	if err == nil && f.stream != 0 {
		select {
		case <-b.done:
			err = b.err
		default:
		}
	}
	var local *os.PathError
	if err != nil && !errors.Is(err, context.Canceled) && !errors.As(err, &local) {
		return 0, err
	}
	f.video = nil
	return f.reader.Read(p)
}
