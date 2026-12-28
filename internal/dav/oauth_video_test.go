package dav_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

type oauthVideoTransport func(*http.Request) (*http.Response, error)

func (tr oauthVideoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return tr(r)
}

func TestOAuthVideoSizeLimitStopsPrebuffer(t *testing.T) {
	const token = "fixture-access-token"
	var signs atomic.Int32
	tr := oauthVideoTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		if r.URL.Host != "open-api-drive.quark.cn" || r.Method != http.MethodPost ||
			r.Header.Get("Cookie") != "" || r.URL.Query().Get("access_token") != token {
			t.Error("OAuth size refusal triggered a non-OAuth request")
			return nil, errors.New("unexpected request")
		}
		rec := httptest.NewRecorder()
		switch r.URL.Path {
		case "/open/v1/file/list":
			fmt.Fprint(rec, `{"status":0,"data":{"last_page":true,"file_list":[{"fid":"large","filename":"large.mkv","file_type":"1","size":8589934592}]}}`)
		case "/open/v1/file/get_download_url":
			signs.Add(1)
			rec.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(rec, `{"status":-1,"errno":23018,"error_info":"download file size limit[example]"}`)
		default:
			t.Error("unexpected upstream operation after size refusal")
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})
	c := quark.NewClient(nil, quark.Options{
		OAuth:     &quark.OAuthSession{UserID: "user", DeviceID: "device", AccessToken: token},
		Transport: tr,
	})
	defer c.Close()
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	item, err := c.StatPath(ctx, "/large.mkv")
	if err != nil {
		t.Fatal(err)
	}
	err = fs.Prebuffer(ctx, item, func(done, total int64) {
		if done != 0 {
			t.Errorf("refused download reported %d bytes", done)
		}
	})
	if !errors.Is(err, quark.ErrOAuthDownloadSizeLimit) || !errors.Is(err, quark.ErrDownloadUnsupported) || ctx.Err() != nil {
		t.Fatalf("expected immediate OAuth size rejection, got %v", err)
	}
	if fs.VideoCacheSize() != 0 || signs.Load() != 1 {
		t.Fatalf("refused prebuffer: cache=%d, signing calls=%d", fs.VideoCacheSize(), signs.Load())
	}

	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/large.mkv", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("User-Agent", "Infuse/8")
	r.Header.Set("Range", "bytes=0-1048575")
	rec := httptest.NewRecorder()
	dav.NewHandler(fs, dav.ServerOptions{}).ServeHTTP(rec, r)
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || fs.VideoCacheSize() != 0 || signs.Load() > 2 {
		t.Fatalf("refused playback: HTTP %d, cache=%d, signing calls=%d", rec.Code, fs.VideoCacheSize(), signs.Load())
	}
	for _, want := range []string{"23018", "OAuth", "Cookie", "大小"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in WebDAV size limit guidance", want)
		}
	}
	for _, secret := range []string{"example", token} {
		if strings.Contains(err.Error(), secret) || strings.Contains(body, secret) || strings.Contains(fmt.Sprint(rec.Header()), secret) {
			t.Error("OAuth failure exposed upstream details or credentials")
		}
	}
}

func TestOAuthVideoPrebufferAndRollingCache(t *testing.T) {
	// A three-minute MKV with a two-MiB startup window. Signing rotates the
	// token before the first CDN request, just as it can on a resumed session.
	const mib = 1 << 20
	data := patternBytes(6 * mib)
	copy(data, "\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x15\x49\xa9\x66\x87\x44\x89\x84")
	binary.BigEndian.PutUint32(data[18:], math.Float32bits(180000))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var signs, gets atomic.Int32
	var fetched atomic.Int64
	advanced := make(chan struct{}, 1)
	tr := oauthVideoTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		rec := httptest.NewRecorder()
		switch r.URL.Host + r.URL.Path {
		case "open-api-drive.quark.cn/open/v1/file/list":
			fmt.Fprintf(rec, `{"status":0,"data":{"last_page":true,"file_list":[{"fid":"movie","filename":"movie.mkv","file_type":"1","size":%d,"updated_at":1700000000000,"format_type":"video/x-matroska"}]}}`, len(data))
		case "open-api-drive.quark.cn/open/v1/file/get_download_url":
			signs.Add(1)
			if r.Method != http.MethodPost || r.Header.Get("Cookie") != "" || r.URL.Query().Get("access_token") != "before" {
				t.Error("unexpected OAuth signing request")
			}
			rec.Header().Set("X-New-Access-Token", "after")
			fmt.Fprintf(rec, `{"status":0,"data":{"download_url":"https://dl.drive.quark.cn/movie?auth_key=%d-signed","size":"%d"}}`,
				time.Now().Add(10*time.Minute).Unix(), len(data))
		case "dl.drive.quark.cn/movie":
			gets.Add(1)
			token, err := r.Cookie("x_pan_access_token")
			id, idErr := r.Cookie("x_pan_client_id")
			if err != nil || token.Value != "after" || idErr != nil || id.Value != "third_party_agent" || r.Header.Get("Authorization") != "" {
				t.Error("CDN request missing rotated OAuth credentials or leaking API authorization")
				rec.WriteHeader(http.StatusForbidden)
				break
			}
			http.ServeContent(rec, r, "movie.mkv", time.Time{}, bytes.NewReader(data))
			if rec.Code != http.StatusPartialContent {
				t.Errorf("upstream Range %q returned %d", r.Header.Get("Range"), rec.Code)
			}
			fetched.Add(int64(rec.Body.Len()))
			if r.Header.Get("Range") == "bytes=2097152-3145727" {
				select {
				case advanced <- struct{}{}:
				default:
				}
			}
		default:
			t.Errorf("unexpected upstream host or path: %s%s", r.URL.Host, r.URL.Path)
			rec.WriteHeader(http.StatusNotFound)
		}
		return rec.Result(), nil
	})
	c := quark.NewClient(nil, quark.Options{
		OAuth:     &quark.OAuthSession{UserID: "user", DeviceID: "device", AccessToken: "before"},
		Transport: tr,
	})
	defer c.Close()
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	item, err := c.StatPath(ctx, "/movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	play, stop := context.WithCancel(ctx)
	var done, total int64
	err = fs.Prebuffer(play, item, func(n, target int64) { done, total = n, target })
	stop() // TUI cancels the completed command before starting the player.
	if err != nil || total != 2*mib || done != total || fs.VideoCacheSize() != total || fetched.Load() != total {
		t.Fatalf("prebuffer %d/%d, cache=%d, fetched=%d: %v", done, total, fs.VideoCacheSize(), fetched.Load(), err)
	}

	h := dav.NewHandler(fs, dav.ServerOptions{DownloadMode: dav.DownloadRelay})
	get := func(start, end int) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/movie.mkv", nil)
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("User-Agent", "Infuse/8")
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), data[start:end]) {
			t.Fatalf("GET %s: HTTP %d, %d bytes", r.Header.Get("Range"), w.Code, w.Body.Len())
		}
	}
	startupCalls := gets.Load()
	get(0, mib)
	get(2*mib-32, 2*mib)
	if gets.Load() != startupCalls || signs.Load() != 1 {
		t.Fatalf("startup was fetched again: signs=%d, CDN calls=%d (initial %d)", signs.Load(), gets.Load(), startupCalls)
	}

	// Consuming the second block should trigger read-ahead for the third.
	get(mib, 2*mib)
	select {
	case <-advanced:
	case <-ctx.Done():
		t.Fatal("playback did not advance the rolling cache")
	}
	get(3*mib-32, 3*mib)
	if signs.Load() != 1 || fetched.Load() != 3*mib || fs.VideoCacheSize() != 3*mib {
		t.Fatalf("rolling cache miss: signs=%d fetched=%d cached=%d", signs.Load(), fetched.Load(), fs.VideoCacheSize())
	}
}
