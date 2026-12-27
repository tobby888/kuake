package quark

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
)

// A 10-second jump in a high-bitrate film can land well beyond the current
// segment. After the first bytes, both following bodies should be filling.
func TestVideoSeekReadAhead(t *testing.T) {
	const size int64 = 16729249123
	const start int64 = 9<<30 + 31500003
	const segment = 2 << 20
	const limit = start + 2*segment + 17
	pipes := make(chan *io.PipeWriter, 1)
	tail := make(chan struct{})
	r := testReader(t, context.Background(), size, func(req *http.Request) (*http.Response, error) {
		var a, b int64
		fmt.Sscanf(req.Header.Get("Range"), "bytes=%d-%d", &a, &b)
		res := partial(fmt.Sprintf("%d-%d/%d", a, b, size), "")
		switch {
		case a == start && b == start+segment-1:
			res.Body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{1}, segment)))
		case a == start+segment && b == start+2*segment-1:
			rd, wr := io.Pipe()
			res.Body = rd
			pipes <- wr
		case a == start+2*segment && b == limit-1:
			res.Body = io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{3}, 17)))
			close(tail)
		default:
			t.Errorf("unexpected range %s", req.Header.Get("Range"))
			return &http.Response{StatusCode: 400, Body: http.NoBody}, nil
		}
		return res, nil
	})
	r.segSize = downloadSegmentSize
	r.EnableVideoPrefetch()
	r.SetReadLimit(limit)
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, r, 256<<10); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, tail)
	var writer *io.PipeWriter
	select {
	case writer = <-pipes:
	case <-r.ctx.Done():
		t.Fatal("second range did not start")
	}
	// The next body must accept data before the current range completes.
	wrote := make(chan struct{})
	go func() {
		_, _ = writer.Write([]byte{2, 2})
		close(wrote)
	}()
	awaitSignal(t, wrote)
	// A slow remainder cannot hold up the available prefix.
	if _, err := io.CopyN(io.Discard, r, segment-256<<10); err != nil {
		t.Fatal(err)
	}
	var prefix [2]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil || prefix != [2]byte{2, 2} {
		t.Fatalf("prefix = %v, %v", prefix, err)
	}
	go func() {
		_, _ = writer.Write(bytes.Repeat([]byte{2}, segment-2))
		writer.Close()
	}()
	data, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(data, append(bytes.Repeat([]byte{2}, segment-2), bytes.Repeat([]byte{3}, 17)...)) {
		t.Fatalf("out-of-order or incomplete read, got %d bytes, %v", len(data), err)
	}
}

type trackedVideoBody struct {
	io.ReadCloser
	stopped chan<- struct{}
}

func (b trackedVideoBody) Close() error {
	err := b.ReadCloser.Close()
	b.stopped <- struct{}{}
	return err
}

func TestVideoSeekCancelsBothPendingRanges(t *testing.T) {
	started := make(chan struct{}, 2)
	stopped := make(chan struct{}, 2)
	r := testReader(t, context.Background(), 32, func(req *http.Request) (*http.Response, error) {
		switch req.Header.Get("Range") {
		case "bytes=0-7":
			return partial("0-7/32", "abcdefgh"), nil
		case "bytes=8-15", "bytes=16-23":
			res := partial(req.Header.Get("Range")[6:]+"/32", "")
			rd, _ := io.Pipe()
			res.Body = trackedVideoBody{rd, stopped}
			started <- struct{}{}
			return res, nil
		case "bytes=30-31":
			return partial("30-31/32", "yz"), nil
		default:
			t.Errorf("unexpected range %s", req.Header.Get("Range"))
			return &http.Response{StatusCode: 400, Body: http.NoBody}, nil
		}
	})
	r.EnableVideoPrefetch()
	if _, err := io.ReadFull(r, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, started)
	awaitSignal(t, started)
	if _, err := r.Seek(-2, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, stopped)
	awaitSignal(t, stopped)
	if got, err := io.ReadAll(r); err != nil || string(got) != "yz" {
		t.Fatalf("after seek: %q, %v", got, err)
	}
}

func TestVideoResumePrefetchedRange(t *testing.T) {
	r := testReader(t, context.Background(), 20, func(req *http.Request) (*http.Response, error) {
		switch req.Header.Get("Range") {
		case "bytes=0-7":
			return partial("0-7/20", "abcdefgh"), nil
		case "bytes=8-15":
			return partial("8-15/20", "ijk"), nil
		case "bytes=11-15":
			return partial("11-15/20", "lmnop"), nil
		case "bytes=16-19":
			return partial("16-19/20", "qrst"), nil
		default:
			t.Errorf("unexpected range %s", req.Header.Get("Range"))
			return &http.Response{StatusCode: 400, Body: http.NoBody}, nil
		}
	})
	r.EnableVideoPrefetch()
	if _, err := io.CopyN(io.Discard, r, 4); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || string(got) != "efghijklmnopqrst" {
		t.Fatalf("after resume: %q, %v", got, err)
	}
}

func TestVideoReadAheadRecyclesOnlyAfterLastByte(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	buffer := make([]byte, videoChunkSize)
	free := make(chan []byte, 1)
	free <- buffer
	stopped := make(chan struct{}, 1)
	src := trackedVideoBody{io.NopCloser(bytes.NewReader([]byte("abc"))), stopped}
	r := readAhead(ctx, src, free)
	awaitSignal(t, stopped)

	var first [1]byte
	if _, err := io.ReadFull(r, first[:]); err != nil || first[0] != 'a' || len(free) != 0 {
		t.Fatalf("first byte = %q, %v, free buffers = %d", first, err, len(free))
	}
	if rest, err := io.ReadAll(r); err != nil || string(rest) != "bc" || len(free) != 1 {
		t.Fatalf("remainder = %q, %v, free buffers = %d", rest, err, len(free))
	}
	if got := <-free; len(got) != len(buffer) || &got[0] != &buffer[0] {
		t.Fatal("short read did not return the original full-size buffer")
	}
}

func TestVideoReadAheadCancelFullQueue(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rd, wr := io.Pipe()
	defer wr.Close()
	full := make(chan struct{})
	stopped := make(chan struct{}, 1)
	readAhead(ctx, trackedVideoBody{rd, stopped}, make(chan []byte, videoQueueSlots))
	go func() {
		// No consumer. The last block is held by the blocked producer.
		_, _ = wr.Write(make([]byte, (videoQueueSlots-1)*videoChunkSize))
		close(full)
	}()
	awaitSignal(t, full)
	cancel()
	awaitSignal(t, stopped)
}

// Measure allocations over a video stream without network I/O.
func BenchmarkVideoPrefetch(b *testing.B) {
	const size = 64 << 20
	total := fmt.Sprintf("/%d", size)
	segment := make([]byte, downloadSegmentSize)
	c := NewClient(nil, Options{Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
		res := partial(req.Header.Get("Range")[6:]+total, "")
		res.Body = io.NopCloser(bytes.NewReader(segment))
		return res, nil
	})})
	c.dlCache["movie"] = downloadLink{URL: "https://cdn.example/movie"}
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := c.OpenReader(context.Background(), "movie", size)
		if err != nil {
			b.Fatal(err)
		}
		r.EnableVideoPrefetch()
		n, err := io.Copy(io.Discard, r)
		r.Close()
		if err != nil || n != size {
			b.Fatalf("stream = %d, %v", n, err)
		}
	}
}
