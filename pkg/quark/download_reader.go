package quark

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// DownloadReader streams CDN ranges in order, overlapping later requests
// with the current transfer.
type DownloadReader struct {
	c       *Client
	ctx     context.Context
	cancel  context.CancelFunc
	fid     string
	size    int64
	segSize int64

	// ServeContent may still be reading a multipart response when the
	// client disconnects and the handler calls Close.
	mu     sync.Mutex
	off    int64
	origin int64
	limit  int64
	closed bool
	video  bool
	part   *downloadSegment
	next   []pendingRange
	free   chan []byte // reusable video buffers, scoped to this stream
}

type pendingRange struct {
	ready  <-chan *downloadSegment
	cancel context.CancelFunc
	end    int64
}

type downloadSegment struct {
	start, end int64 // end is exclusive, or -1 for an unknown length
	limit      int64 // requested stream end if the CDN ignores Range
	attempts   int   // shared budget for opening and resuming this range
	body       io.ReadCloser
	err        error
	cancel     context.CancelFunc
}

func (s *downloadSegment) close() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.body != nil {
		_ = s.body.Close()
		s.body = nil
	}
}

// OpenReader returns a lazy reader. Only Read issues network requests.
func (c *Client) OpenReader(ctx context.Context, fid string, size int64) (*DownloadReader, error) {
	if strings.TrimSpace(fid) == "" {
		return nil, errors.New("download requires fid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if size < 0 {
		size = -1
	}
	ctx, cancel := context.WithCancel(ctx)
	return &DownloadReader{c: c, ctx: ctx, cancel: cancel, fid: fid, size: size, limit: size, segSize: c.downloadSegmentSize}, nil
}

// EnableVideoPrefetch enables bounded read-ahead for video playback. Call
// before the first Read. Returns false if DisablePrefetch takes precedence.
func (r *DownloadReader) EnableVideoPrefetch() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.video = !r.c.opts.DisablePrefetch
	return r.video
}

// SetReadLimit bounds both reads and prefetch at an absolute exclusive
// offset. It does not affect SeekEnd; pass -1 to restore the full stream.
func (r *DownloadReader) SetReadLimit(endExclusive int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if endExclusive < 0 || r.size >= 0 && endExclusive > r.size {
		endExclusive = r.size
	}
	if endExclusive != r.limit {
		r.reset()
		r.limit = endExclusive
	}
}

func (r *DownloadReader) reset() {
	r.cancelPrefetch()
	if r.part != nil {
		r.part.close()
		r.part = nil
	}
}

func (r *DownloadReader) cancelPrefetch() {
	for _, pending := range r.next {
		pending.cancel()
	}
	r.next = nil
}

func (r *DownloadReader) newSegment(start int64) *downloadSegment {
	end := r.limit
	size := r.segSize
	// After a seek, split the first 4 MiB so the second half can download
	// in parallel. Keep the normal segment size for sustained playback.
	if r.video && r.origin > 0 && start-r.origin < 4<<20 {
		size = min(size, 2<<20)
	}
	if end >= 0 && end-start > size {
		end = start + size
	}
	return &downloadSegment{start: start, end: end, limit: r.limit}
}

func (r *DownloadReader) prefetch(start int64) {
	ctx, cancel := context.WithCancel(r.ctx)
	next := r.newSegment(start)
	next.cancel = cancel
	ready := make(chan *downloadSegment)
	r.next = append(r.next, pendingRange{ready, cancel, next.end})
	if r.video && r.free == nil {
		r.free = make(chan []byte, videoQueueSlots)
	}
	free := r.free
	// The unbuffered send transfers sole ownership, including cancellation.
	go func() {
		next.body, next.err = r.c.openDownloadRange(ctx, r.fid, start, r.size, next)
		if free != nil && next.err == nil {
			next.body = readAhead(ctx, next.body, free)
		}
		select {
		case ready <- next:
		case <-ctx.Done():
			next.close()
		}
	}()
}

func (r *DownloadReader) fillPrefetch(s *downloadSegment) {
	depth, threshold := 1, (s.end-s.start)/2
	if r.video {
		depth = 2
		threshold = min(threshold, 256<<10)
		if s.start == 0 {
			// Players often close the initial stream after probing the header.
			threshold = min((s.end-s.start)/2, 1<<20)
		}
	}
	if r.off-s.start < threshold {
		return
	}
	start := s.end
	if len(r.next) > 0 {
		start = r.next[len(r.next)-1].end
	}
	for len(r.next) < depth && start < r.limit {
		r.prefetch(start)
		start = r.next[len(r.next)-1].end
	}
}

func (r *DownloadReader) currentSegment() (*downloadSegment, error) {
	if r.part == nil {
		if len(r.next) == 0 {
			r.part = r.newSegment(r.off)
		} else {
			select {
			case r.part = <-r.next[0].ready:
				r.next = r.next[1:]
			case <-r.ctx.Done():
				return nil, r.ctx.Err()
			}
		}
	}
	s := r.part
	if s.body == nil && s.err == nil {
		s.body, s.err = r.c.openDownloadRange(r.ctx, r.fid, r.off, r.size, s)
	}
	if s.end == r.limit && len(r.next) > 0 {
		// A prefetched or resumed request may have returned a full 200.
		r.cancelPrefetch()
	}
	if s.err != nil {
		s.close()
		r.cancelPrefetch()
	}
	return s, s.err
}

// Read resumes an interrupted stream exactly at the first missing byte.
// Even a server that repeatedly returns an empty 206 exhausts the budget.
func (r *DownloadReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, os.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.limit >= 0 && r.off >= r.limit {
		return 0, io.EOF
	}
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		s, err := r.currentSegment()
		if err != nil {
			return 0, err
		}
		n, err := s.body.Read(p)
		r.off += int64(n)
		if s.end >= 0 && r.off == s.end {
			s.close()
			r.part = nil
			return n, nil
		}
		if err == nil && n > 0 {
			if !r.c.opts.DisablePrefetch && s.end < r.limit {
				r.fillPrefetch(s)
			}
			return n, nil
		}
		s.close()
		if r.ctx.Err() != nil {
			return n, r.ctx.Err()
		}
		if err == io.EOF && s.end < 0 {
			s.err = io.EOF
			return n, io.EOF
		}
		if s.attempts >= downloadMaxAttempts {
			r.cancelPrefetch()
			s.err = fmt.Errorf("download interrupted at byte %d: %w", r.off, io.ErrUnexpectedEOF)
			return n, s.err
		}
		if n > 0 {
			// Deliver the valid prefix immediately; resume on the next read.
			return n, nil
		}
	}
}

// Seek implements io.Seeker. Any pending upstream response is closed and the
// next Read starts a new Range request at the requested offset.
func (r *DownloadReader) Seek(offset int64, whence int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, os.ErrClosed
	}
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = r.off + offset
	case io.SeekEnd:
		if r.size < 0 {
			return 0, errors.New("seek from end on a file of unknown size")
		}
		abs = r.size + offset
	default:
		return 0, errors.New("invalid seek whence")
	}
	if abs < 0 {
		return 0, errors.New("negative seek position")
	}
	r.reset()
	r.off = abs
	r.origin = abs
	return abs, nil
}

// Close interrupts any in-flight request before waiting for Read to exit.
// It is safe to call more than once.
func (r *DownloadReader) Close() error {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.reset()
	r.free = nil
	return nil
}
