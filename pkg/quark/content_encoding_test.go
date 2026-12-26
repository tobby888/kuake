package quark

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andybalholm/brotli"
)

const zstdSample = "KLUv/QRYUQEAeyJzdGF0dXMiOjIwMCwiY29kZSI6MCwiZGF0YSI6eyJsaXN0IjpbXX190yAXlA=="

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zlibBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func rawDeflateBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := flate.NewWriter(&b, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeContentEncodingSupportsBrowserEncodings(t *testing.T) {
	want := `{"status":200,"code":0,"data":{"list":[]}}`
	zstdRaw, err := base64.StdEncoding.DecodeString(zstdSample)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		encoding string
		body     []byte
	}{
		{"gzip", "gzip", gzipBytes(t, []byte(want))},
		{"x-gzip", "x-gzip", gzipBytes(t, []byte(want))},
		{"deflate-zlib", "deflate", zlibBytes(t, []byte(want))},
		{"deflate-raw", "deflate", rawDeflateBytes(t, []byte(want))},
		{"zstd", "zstd", zstdRaw},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeContentEncoding(tc.body, tc.encoding, 1<<20)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if string(got) != want {
				t.Fatalf("decoded = %q, want %q", got, want)
			}
		})
	}
	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	if _, err := bw.Write([]byte(want)); err != nil {
		t.Fatal(err)
	}
	if err := bw.Close(); err != nil {
		t.Fatal(err)
	}
	brRaw, err := decodeContentEncoding(br.Bytes(), "br", 1<<20)
	if err != nil || string(brRaw) != want {
		t.Fatalf("brotli decoded = %q, %v", brRaw, err)
	}
	if _, err := decodeContentEncoding([]byte{1, 2, 3}, "unknown-enc", 1<<20); err == nil {
		t.Fatal("unknown encoding accepted")
	}
	if _, err := decodeContentEncoding(gzipBytes(t, bytes.Repeat([]byte("x"), 1000)), "gzip", 100); err == nil {
		t.Fatal("oversized decompressed response was not rejected")
	}
}

func TestDoJSONDecodesExplicitGzipResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != macAcceptEncoding || r.Header.Get("Priority") != macPriority {
			t.Errorf("browser headers missing: AE=%q priority=%q", r.Header.Get("Accept-Encoding"), r.Header.Get("Priority"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzipBytes(t, []byte(`{"status":200,"code":0,"data":{"list":[]}}`)))
	}))
	defer srv.Close()
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, AllowInsecure: true})
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatalf("ValidateSession: %v", err)
	}
}

func TestDoJSONDecodesBrotliResponse(t *testing.T) {
	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	if _, err := bw.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`)); err != nil {
		t.Fatal(err)
	}
	if err := bw.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != macAcceptEncoding {
			t.Errorf("Accept-Encoding = %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(br.Bytes())
	}))
	defer srv.Close()
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, AllowInsecure: true})
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatalf("ValidateSession brotli: %v", err)
	}
}
