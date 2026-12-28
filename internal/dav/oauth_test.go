package dav_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

const oauthDirectory = `{"status":0,"data":{"last_page":true,"file_list":[{"fid":"d","filename":"folder","file_type":"0"},{"fid":"f","filename":"test.txt","file_type":"1","size":6,"format_type":"text/plain"}]}}`

func oauthDAV(t *testing.T, readOnly bool, mode dav.DownloadMode, serve http.HandlerFunc) http.Handler {
	t.Helper()
	api := httptest.NewServer(serve)
	t.Cleanup(api.Close)
	c := quark.NewClient(nil, quark.Options{
		OAuth:       &quark.OAuthSession{AccessToken: "fixture", UserID: "user", DeviceID: "device"},
		OpenBaseURL: api.URL, AllowInsecure: true,
	})
	t.Cleanup(c.Close)
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: readOnly, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	return dav.NewHandler(fs, dav.ServerOptions{DownloadMode: mode})
}

func oauthRequest(h http.Handler, method, path string, headers map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestOAuthDAVListingAndRelay(t *testing.T) {
	var signs atomic.Int32
	h := oauthDAV(t, true, dav.DownloadRelay, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/v1/file/list":
			fmt.Fprint(w, oauthDirectory)
		case "/open/v1/file/get_download_url":
			signs.Add(1)
			fmt.Fprintf(w, `{"status":0,"data":{"download_url":"http://%s/cdn","size":6}}`, r.Host)
		case "/cdn":
			if token, err := r.Cookie("x_pan_access_token"); err != nil || token.Value != "fixture" {
				t.Error("relay did not authenticate to mock CDN")
			}
			http.ServeContent(w, r, "test.txt", time.Time{}, strings.NewReader("abcdef"))
		default:
			t.Errorf("unexpected upstream request %s", r.URL.Path)
			w.WriteHeader(500)
		}
	})
	list := oauthRequest(h, "PROPFIND", "/", map[string]string{"Depth": "1"}, propfindBody)
	if list.Code != 207 {
		t.Fatalf("PROPFIND: %d, %s", list.Code, list.Body)
	}
	ms := parseMultistatus(t, list.Body.Bytes())
	if len(ms.Responses) != 3 || !ms.Responses[1].collection() || ms.Responses[2].length() != 6 || signs.Load() != 0 {
		t.Fatalf("unexpected directory: %s", list.Body)
	}
	get := oauthRequest(h, "GET", "/test.txt", map[string]string{"Range": "bytes=2-4"}, "")
	if get.Code != 206 || get.Body.String() != "cde" || get.Header().Get("Location") != "" || get.Header().Get("Set-Cookie") != "" || signs.Load() != 1 {
		t.Fatalf("GET: %d, %s", get.Code, get.Body)
	}
}

func TestOAuthDAVUnsupportedOperations(t *testing.T) {
	var calls atomic.Int32
	h := oauthDAV(t, false, dav.DownloadRelay, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/open/v1/file/list" {
			t.Errorf("unexpected upstream operation %s", r.URL.Path)
		}
		fmt.Fprint(w, oauthDirectory)
	})
	for _, method := range []string{"DELETE", "PUT", "MOVE", "COPY"} {
		path := "/test.txt"
		if method == "MOVE" || method == "COPY" {
			path = "/folder"
		}
		rec := oauthRequest(h, method, path, map[string]string{"Destination": "/test.txt", "Overwrite": "T"}, "payload")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), quark.ErrOAuthUnsupported.Error()) {
			t.Errorf("%s: %d, %s", method, rec.Code, rec.Body)
		}
		if method == "DELETE" && calls.Load() != 0 {
			t.Error("DELETE contacted upstream")
		}
	}
	options := oauthRequest(h, "OPTIONS", "/test.txt", nil, "")
	allow := options.Header().Get("Allow")
	if strings.Contains(allow, "DELETE") || strings.Contains(allow, "PUT") || !strings.Contains(allow, "MOVE") {
		t.Errorf("Allow = %q", allow)
	}
	rec := oauthRequest(h, "MOVE", "/folder", map[string]string{"Destination": "/test.txt", "Overwrite": "F"}, "")
	if rec.Code != http.StatusPreconditionFailed {
		t.Errorf("explicit no-overwrite: %d", rec.Code)
	}
}

func TestOAuthDAVNewDestinations(t *testing.T) {
	var creates, renames atomic.Int32
	h := oauthDAV(t, false, dav.DownloadRelay, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/v1/file/list":
			fmt.Fprint(w, oauthDirectory)
		case "/open/v1/dir":
			creates.Add(1)
			fmt.Fprint(w, `{"status":0,"data":{"fid":"new"}}`)
		case "/open/v1/file/info":
			fmt.Fprint(w, `{"status":0,"data":{"filename":"test.txt"}}`)
		case "/open/v1/file/rename/batch":
			renames.Add(1)
			fmt.Fprint(w, `{"status":0,"data":{"finish":true,"success_count":1}}`)
		default:
			t.Errorf("unexpected upstream operation %s", r.URL.Path)
			w.WriteHeader(500)
		}
	})
	create := oauthRequest(h, "MKCOL", "/new", nil, "")
	rename := oauthRequest(h, "MOVE", "/test.txt", map[string]string{"Destination": "/new.txt", "Overwrite": "T"}, "")
	if create.Code != http.StatusCreated || rename.Code != http.StatusCreated || creates.Load() != 1 || renames.Load() != 1 {
		t.Fatalf("MKCOL = %d, MOVE = %d (calls %d/%d)", create.Code, rename.Code, creates.Load(), renames.Load())
	}
}

func TestOAuthDAVConcurrentCreateDuringPUT(t *testing.T) {
	var calls atomic.Int32
	h := oauthDAV(t, false, dav.DownloadRelay, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open/v1/file/list" {
			t.Errorf("unexpected upstream operation %s", r.URL.Path)
		}
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"status":0,"data":{"last_page":true,"file_list":[]}}`)
			return
		}
		fmt.Fprint(w, oauthDirectory)
	})
	rec := oauthRequest(h, "PUT", "/test.txt", nil, "new")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Cookie") || calls.Load() != 2 {
		t.Errorf("concurrent create: %d %s, requests = %d", rec.Code, rec.Body, calls.Load())
	}
}

func TestOAuthDAVNewPUTInstantUpload(t *testing.T) {
	var uploads atomic.Int32
	h := oauthDAV(t, false, dav.DownloadRelay, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/v1/file/list":
			fmt.Fprint(w, oauthDirectory)
		case "/open/v1/file/upload_pre":
			uploads.Add(1)
			var body struct {
				Name   string `json:"file_name"`
				Parent string `json:"pdir_fid"`
				Size   int    `json:"size"`
				MD5    string `json:"md5"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != "new.txt" ||
				body.Parent != "0" || body.Size != 3 || body.MD5 != "900150983cd24fb0d6963f7d28e17f72" {
				t.Error("incorrect metadata for staged OAuth upload")
			}
			fmt.Fprint(w, `{"status":0,"data":{"finish":true,"fid":"new"}}`)
		default:
			t.Errorf("unexpected upstream operation %s", r.URL.Path)
			w.WriteHeader(500)
		}
	})
	rec := oauthRequest(h, "PUT", "/new.txt", nil, "abc")
	if rec.Code != http.StatusCreated || uploads.Load() != 1 {
		t.Fatalf("PUT: %d %s, uploads = %d", rec.Code, rec.Body, uploads.Load())
	}
}

func TestOAuthDAVReadOnlyAndRedirect(t *testing.T) {
	h := oauthDAV(t, true, dav.DownloadRedirect, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream request %s", r.URL.Path)
	})
	rec := oauthRequest(h, "GET", "/test.txt", nil, "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "relay") || rec.Header().Get("Location") != "" {
		t.Errorf("redirect: %d, %s", rec.Code, rec.Body)
	}
	rec = oauthRequest(h, "PUT", "/new", nil, "abc")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "read-only") {
		t.Errorf("read-only: %d, %s", rec.Code, rec.Body)
	}
}
