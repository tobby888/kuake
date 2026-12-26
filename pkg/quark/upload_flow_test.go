package quark_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

type uploadTransport func(*http.Request) (*http.Response, error)

func (f uploadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUploadStreamingRetryAndProgress(t *testing.T) {
	s := testquark.New(t)
	const part = 256 << 10
	s.SetPartSize(part)
	data := patternData(part*6 + 17)
	src := uploadTempFile(t, "movie.mkv", data)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var active, putCount, retried atomic.Int32
	allActive := make(chan struct{})
	transport := uploadTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPut {
			return http.DefaultTransport.RoundTrip(r)
		}
		if n := active.Add(1); n > 3 {
			t.Errorf("concurrent PUTs = %d, want at most 3", n)
		}
		defer active.Add(-1)
		// No PUT can finish until three have started.
		if putCount.Add(1) == 3 {
			close(allActive)
		}
		select {
		case <-allActive:
		case <-ctx.Done():
			_ = r.Body.Close()
			return nil, ctx.Err()
		}
		number := r.URL.Query().Get("partNumber")
		if number == "2" && retried.Add(1) == 1 {
			// Force a retry after a partially consumed body. The next PUT
			// must restart at the beginning of this section.
			_, _ = io.CopyN(io.Discard, r.Body, 4096)
			_ = r.Body.Close()
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		res, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && number == "3" {
			res.Header.Del("ETag") // exercise the local fallback
		}
		return res, err
	})
	client, _ := newMockClient(t, s, time.Minute, func(o *quark.Options) { o.Transport = transport })
	loginClient(t, client)
	var total atomic.Int64
	var parts atomic.Int32
	fid, err := client.UploadLocalFileWithProgress(ctx, "0", "movie.mkv", src, time.Time{}, func(n int64) {
		total.Add(n)
		parts.Add(1)
	})
	if err != nil {
		t.Fatal(err)
	}
	if node, ok := s.Node(fid); !ok || !bytes.Equal(node.Data, data) {
		t.Fatal("assembled content differs from source")
	}
	if total.Load() != int64(len(data)) || parts.Load() != 7 || putCount.Load() != 8 || retried.Load() != 2 {
		t.Fatalf("progress=%d, parts=%d, attempts=%d, #2 attempts=%d", total.Load(), parts.Load(), putCount.Load(), retried.Load())
	}
	xml := s.LastCommitXML()
	for i := 1; i <= 7; i++ {
		_, rest, ok := strings.Cut(xml, fmt.Sprintf("<PartNumber>%d</PartNumber>", i))
		if !ok {
			t.Fatalf("commit XML is missing or misordered part %d", i)
		}
		xml = rest
	}
}

func TestUploadPartFailureCancelsSiblings(t *testing.T) {
	s := testquark.New(t)
	s.SetPartSize(256 << 10)
	src := uploadTempFile(t, "movie.mkv", patternData(1<<20))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var blocked, stopped atomic.Int32
	waiting := make(chan struct{})
	transport := uploadTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPut {
			return http.DefaultTransport.RoundTrip(r)
		}
		defer r.Body.Close()
		if r.URL.Query().Get("partNumber") == "1" {
			select {
			case <-waiting:
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader("secret response"))}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if blocked.Add(1) == 2 {
			close(waiting)
		}
		<-r.Context().Done()
		stopped.Add(1)
		return nil, r.Context().Err()
	})
	client, _ := newMockClient(t, s, time.Minute, func(o *quark.Options) { o.Transport = transport })
	loginClient(t, client)
	_, err := client.UploadLocalFile(ctx, "0", "movie.mkv", src, time.Time{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unexpected primary error: %v", err)
	}
	if stopped.Load() != 2 || ctx.Err() != nil || s.CommitCount() != 0 || s.FinishCount() != 0 {
		t.Fatalf("stopped=%d, ctx=%v, commit=%d, finish=%d", stopped.Load(), ctx.Err(), s.CommitCount(), s.FinishCount())
	}
}

func TestUploadStagedSizeMismatch(t *testing.T) {
	s := testquark.New(t)
	client, _ := newMockClient(t, s, time.Minute, nil)
	src := uploadTempFile(t, "movie.mkv", []byte("staged"))
	h := quark.NewUploadHasher()
	_, _ = h.Write([]byte("short"))
	_, err := client.UploadStagedFile(context.Background(), "0", "movie.mkv", src, h)
	if err == nil || !strings.Contains(err.Error(), "size") || s.PreCount() != 0 {
		t.Fatalf("size mismatch reached upstream: err=%v pre=%d", err, s.PreCount())
	}
}
