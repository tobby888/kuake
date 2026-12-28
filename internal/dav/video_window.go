package dav

import (
	"context"
	"io"
	"os"
	"sync"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

const (
	videoWorkers = 4
	videoStartup = 8 << 20
	videoHistory = 16 << 20
	videoIdle    = 2 * time.Minute
	seekLead     = 256 << 10
)

// A seek stores only [from, end). Byte zero in the file is the first byte
// the player requested, even if the seek was in the middle of a block.
type videoChunk struct {
	buffer  *videoBuffer
	file    *os.File
	cancel  context.CancelFunc
	err     error
	from    int64
	written int64
}

// A negative result means there is a gap before off. Zero means the
// next write will supply exactly the byte the player is waiting for.
func (c *videoChunk) available(off int64) int64 {
	if off < c.from {
		return -1
	}
	return c.written - (off - c.from)
}

// Called by MultiWriter only after a successful write to the cache file.
func (c *videoChunk) Write(p []byte) (int, error) {
	b := c.buffer
	b.mu.Lock()
	defer b.mu.Unlock()
	before := c.written
	c.written += int64(len(p))
	if b.minute == 0 || b.chunks[b.anchor] == c {
		if b.minute > 0 && before < seekLead && c.written >= seekLead {
			b.pumpLocked()
		}
		b.notifyLocked()
	}
	return len(p), nil
}

func (c *videoChunk) close() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.file != nil {
		c.file.Close()
	}
}

type videoBuffer struct {
	item   quark.FileItem
	client *quark.Client
	dir    string
	ctx    context.Context // initial prebuffer only
	cancel context.CancelFunc
	head   chan struct{}
	done   chan struct{}
	err    error // published by closing done

	mu       sync.Mutex
	chunks   map[int64]*videoChunk
	changed  chan struct{}
	closed   bool
	minute   int64
	anchor   int64
	target   int64
	active   int
	stream   uint64
	readers  int
	lastRead time.Time
	idle     *time.Timer
}

// Include in-flight writes, but exclude failed and evicted ranges.
func (b *videoBuffer) cacheSize() (bytes, target int64, atStart bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.chunks {
		if c.err == nil {
			bytes += c.written
		}
	}
	return bytes, min(videoStartup, b.minute), !b.closed && b.anchor == 0
}

// A fast download often writes many packets before the next read.
// Allocate a wake-up channel only when there is a waiter.
func (b *videoBuffer) changeLocked() <-chan struct{} {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}

func (b *videoBuffer) notifyLocked() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

func (b *videoBuffer) close() {
	b.cancel()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.idle != nil {
		b.idle.Stop()
	}
	for start, c := range b.chunks {
		c.close()
		delete(b.chunks, start)
	}
	b.notifyLocked()
	for b.active > 0 {
		change := b.changeLocked()
		b.mu.Unlock()
		<-change
		b.mu.Lock()
	}
}

// Repeat the same boundaries every minute, so advancing by one block
// drops one old block and makes room for exactly one new one.
func (b *videoBuffer) bounds(off int64) (int64, int64) {
	base := off - off%b.minute
	if off-base < videoHead {
		return base, min(base+videoHead, b.item.Size)
	}
	const block = 4 << 20
	start := off - (off-base)%block
	return max(start, base+videoHead), min(start+block, base+b.minute, b.item.Size)
}

// Reserve the stream number before waiting for the header. Otherwise a
// delayed first GET could move the window back after a more recent seek.
func (b *videoBuffer) beginStream() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stream++
	select {
	case <-b.done:
		for start, c := range b.chunks {
			if c.err != nil {
				c.close()
				delete(b.chunks, start)
			}
		}
	default:
	}
	return b.stream
}

// Do not grow the window beyond the startup budget until the player
// advances past the header. A player that never opens costs at most 8 MiB.
func (b *videoBuffer) windowEnd() int64 {
	if b.anchor == 0 {
		return min(videoStartup, b.minute)
	}
	return min(b.item.Size, b.anchor+b.minute)
}

func (b *videoBuffer) moveLocked(pos int64) {
	start, _ := b.bounds(pos)
	b.anchor, b.target = start, pos
	current := b.chunks[start]
	miss := current == nil || current.available(pos) < 0
	lo, hi := start-min(videoHistory, b.minute), b.windowEnd()
	for start, c := range b.chunks {
		// A jump inside the old window can also land beyond all four
		// active downloads. Free capacity without discarding cache hits.
		// After rewinding, a partial block ahead needs its prefix again.
		partialAhead := start > b.anchor && c.from > start
		obsolete := miss && (c == current || c.cancel != nil)
		if start < lo || start >= hi || partialAhead || obsolete {
			c.close()
			delete(b.chunks, start)
		}
	}
	b.pumpLocked()
	b.notifyLocked()
}

// Keep previously read bytes for rewinds, but never fetch skipped history.
func (b *videoBuffer) pumpLocked() {
	if b.closed {
		return
	}
	for pos := b.anchor; pos < b.windowEnd() && b.active < videoWorkers; {
		start, end := b.bounds(pos)
		c := b.chunks[start]
		if c != nil && c.err != nil {
			return
		}
		if c == nil {
			c = b.startLocked(start, end)
		}
		// Give a cold seek the connection first. Near a block boundary
		// open the next range immediately to avoid a second round trip.
		if start == b.anchor && c.written < seekLead && end-c.from > 2*seekLead {
			return
		}
		pos = end
	}
}

func (b *videoBuffer) startLocked(start, end int64) *videoChunk {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	c := &videoChunk{buffer: b, from: start, cancel: cancel}
	if start == b.anchor {
		c.from = b.target
	}
	b.chunks[start] = c
	b.active++
	go func() {
		defer cancel()
		err := b.download(ctx, start, end, c)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.active--
		c.cancel, c.err = nil, err
		b.pumpLocked()
		b.notifyLocked()
	}()
	return c
}

func (b *videoBuffer) openChunk(start int64, c *videoChunk) error {
	file, err := createVideoFile(b.dir)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c.file = file
	if b.chunks[start] != c {
		c.close()
		return context.Canceled
	}
	return nil
}

func (b *videoBuffer) download(ctx context.Context, start, end int64, c *videoChunk) error {
	if err := b.openChunk(start, c); err != nil {
		return err
	}
	r, err := b.client.OpenReader(ctx, b.item.FID, b.item.Size)
	if err != nil {
		return err
	}
	defer r.Close()
	r.SetReadLimit(end)
	if _, err := r.Seek(c.from, io.SeekStart); err != nil {
		return err
	}
	_, err = io.CopyN(io.MultiWriter(c.file, c), r, end-c.from)
	return err
}

// Wait for a shared in-flight range rather than duplicating its download.
// A miss outside the current window falls back to the regular Range reader.
func (b *videoBuffer) readAt(ctx context.Context, p []byte, off int64, stream uint64) (int, error) {
	b.mu.Lock()
	b.readers++
	defer func() {
		b.readers--
		b.lastRead = time.Now()
		b.mu.Unlock()
	}()
	var grace <-chan time.Time
	for {
		// The very first block is readable as it arrives, before the
		// header is complete and the bitrate-based window is known.
		var start int64
		if b.minute != 0 {
			start, _ = b.bounds(off)
			c := b.chunks[start]
			// Some players repeatedly open the URL from byte zero. Serve a
			// cached header without shrinking the rolling window to startup
			// size. A real rewind advances it on the next block or cache miss.
			headerHit := start == 0 && c != nil && c.available(off) > 0
			move := start != b.anchor || c == nil || c.available(off) < 0
			if !b.closed && stream != 0 && stream == b.stream && move && !headerHit {
				b.moveLocked(off)
			}
		}
		c := b.chunks[start]
		if c != nil {
			if n := c.available(off); n > 0 {
				return c.file.ReadAt(p[:min(int64(len(p)), n)], off-c.from)
			}
			if c.err != nil {
				return 0, c.err
			}
			if b.minute == 0 {
				if stream == 0 && c.written < videoHead {
					return 0, nil
				}
			} else if c.cancel == nil || off < c.from {
				return 0, nil
			}
		} else if b.closed || stream == 0 {
			return 0, nil
		} else if stream != b.stream {
			// Players often close the previous connection only after the
			// new one responds. Give it a head start, but bound the delay
			// in case the old request belongs to another viewer.
			lead := b.chunks[b.anchor]
			if b.active == 0 || lead != nil && (lead.cancel == nil || lead.written >= seekLead) {
				return 0, nil
			}
			if grace == nil {
				grace = time.After(250 * time.Millisecond)
			}
		}
		changed := b.changeLocked()
		b.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		case <-grace:
			b.mu.Lock()
			return 0, ctx.Err()
		}
		b.mu.Lock()
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
}
