package quark

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// decodeContentEncoding decodes an HTTP Content-Encoding chain. The macOS
// renderer sends Chromium's full Accept-Encoding ("gzip, deflate, br, zstd")
// and Chromium transparently decodes any encoding the server chooses. Go's
// net/http only auto-decodes gzip when it added the header itself; because
// this client sets the browser-exact header explicitly, doJSON/AccountInfo
// must decode here. limit bounds the post-decompression size.
func decodeContentEncoding(body []byte, encoding string, limit int64) ([]byte, error) {
	if len(body) == 0 || encoding == "" {
		return body, nil
	}
	encodings := strings.Split(encoding, ",")
	for i := len(encodings) - 1; i >= 0; i-- {
		enc := strings.ToLower(strings.TrimSpace(encodings[i]))
		switch enc {
		case "", "identity":
			continue
		}
		decoded, err := decodeOneEncoding(body, enc, limit)
		if err != nil {
			return nil, err
		}
		body = decoded
	}
	return body, nil
}

func decodeOneEncoding(body []byte, enc string, limit int64) ([]byte, error) {
	readAll := func(r io.Reader) ([]byte, error) {
		out, err := io.ReadAll(io.LimitReader(r, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(out)) > limit {
			return nil, fmt.Errorf("decoded %s response exceeds %d bytes", enc, limit)
		}
		return out, nil
	}
	switch enc {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("open gzip response: %w", err)
		}
		defer zr.Close()
		return readAll(zr)
	case "deflate":
		// HTTP deflate is zlib-wrapped, but some servers emit raw DEFLATE.
		if zr, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			out, readErr := readAll(zr)
			_ = zr.Close()
			if readErr == nil {
				return out, nil
			}
			if !errors.Is(readErr, zlib.ErrHeader) {
				return nil, readErr
			}
			// fall through to raw flate below
		}
		fr := flate.NewReader(bytes.NewReader(body))
		defer fr.Close()
		return readAll(fr)
	case "br":
		return readAll(brotli.NewReader(bytes.NewReader(body)))
	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("open zstd response: %w", err)
		}
		defer zr.Close()
		return readAll(zr)
	default:
		return nil, fmt.Errorf("unsupported content encoding %q", enc)
	}
}
