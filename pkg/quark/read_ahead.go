package quark

import (
	"context"
	"io"
)

const (
	videoChunkSize  = 16 << 10
	videoQueueSlots = (1 << 20) / videoChunkSize
)

// Keep reading a prefetched response while the preceding range is being
// delivered. Count the buffers being filled and drained in the 1 MiB budget.
// Only known-length ranges use this reader, so an early EOF triggers the
// same resume logic as a short read from the live response.
func readAhead(ctx context.Context, src io.ReadCloser, free chan []byte) io.ReadCloser {
	chunks := make(chan []byte, videoQueueSlots-2)
	go func() {
		defer close(chunks)
		// Also interrupt a blocked Read when a seek abandons the queue.
		stop := context.AfterFunc(ctx, func() { src.Close() })
		defer func() {
			if stop() {
				src.Close()
			}
		}()
		for ctx.Err() == nil {
			var buf []byte
			select {
			case buf = <-free:
			default:
				buf = make([]byte, videoChunkSize)
			}
			n, err := src.Read(buf)
			if n > 0 {
				select {
				case chunks <- buf[:n]:
				case <-ctx.Done():
					return
				}
			}
			if err != nil || n == 0 {
				return
			}
		}
	}()
	// The owning downloadSegment cancels ctx on close, including on seek.
	return io.NopCloser(&chunkReader{chunks: chunks, free: free})
}

type chunkReader struct {
	chunks <-chan []byte
	free   chan<- []byte
	buf    []byte
	pos    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.buf == nil {
		r.buf = <-r.chunks
		if r.buf == nil {
			return 0, io.EOF
		}
	}
	n := copy(p, r.buf[r.pos:])
	r.pos += n
	if r.pos == len(r.buf) {
		select {
		case r.free <- r.buf[:cap(r.buf)]:
		default:
		}
		r.buf, r.pos = nil, 0
	}
	return n, nil
}
