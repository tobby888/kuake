package quark

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newOAuthShareClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer entry" || r.Header.Get("Cookie") != "" {
			t.Error("expected bearer authentication without desktop cookies")
		}
		if strings.HasPrefix(r.URL.Path, "/1/clouddrive/") {
			q := r.URL.Query()
			if q.Get("pr") != "ucpro" || q.Get("fr") != "third" || r.Header.Get("X-Pan-Token") != "" {
				t.Error("unexpected share gateway authentication")
			}
		} else if r.Header.Get("X-Pan-Token") == "" {
			t.Error("missing Open API signature")
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(nil, Options{
		DriveBaseURL: srv.URL, OpenBaseURL: srv.URL, AllowInsecure: true,
		OAuth: &OAuthSession{AccessToken: "entry", UserID: "user", DeviceID: "device"},
	})
	t.Cleanup(c.Close)
	return c
}

func TestOAuthSharePreviewAndSave(t *testing.T) {
	c := newOAuthShareClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /1/clouddrive/share/sharepage/v2/detail":
			if body["pwd_id"] != "abc" || body["passcode"] != "x123" || body["page"] != float64(1) {
				t.Error("unexpected share token request")
			}
			io.WriteString(w, `{"status":200,"code":0,"metadata":{"_total":2},"data":{"token_info":{"title":"demo","stoken":"key"},"detail_info":{"list":[{"fid":"d","file_type":"0","file_name":"a&amp;b"}]}}}`)
		case "GET /1/clouddrive/share/sharepage/detail":
			q := r.URL.Query()
			if q.Get("pwd_id") != "abc" || q.Get("stoken") != "key" || q.Get("_page") != "2" || q.Get("pdir_fid") != "0" {
				t.Error("unexpected pagination request")
			}
			io.WriteString(w, `{"status":200,"code":0,"data":{"list":[{"fid":"f","file_type":1,"file_name":"movie","size":"48","share_fid_token":"part"}]}}`)
		case "POST /open/v1/share/saveas":
			if body["pwd_id"] != "abc" || body["stoken"] != "key" || body["to_pdir_fid"] != "dst" ||
				body["save_all"] != nil || body["pdir_fid"] != nil {
				t.Error("unexpected save request")
			}
			fids, _ := body["fid_list"].([]any)
			tokens, _ := body["fid_token_list"].([]any)
			if len(fids) != 1 || fids[0] != "f" || len(tokens) != 1 || tokens[0] != "part" {
				t.Error("share save did not preserve the selection")
			}
			io.WriteString(w, `{"status":0,"data":{"task_id":"work"}}`)
		case "POST /open/v1/task/query":
			if body["task_id"] != "work" {
				t.Error("unexpected task")
			}
			io.WriteString(w, `{"status":0,"data":{"status":2,"save_as":{"to_pdir_fid":"dst","save_as_top_fids":["saved"]}}}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	tok, detail, err := c.LookupShare(ctx, "abc", "x123")
	if err != nil || detail.Title != "demo" || len(detail.List) != 2 || !detail.List[0].IsDir() ||
		detail.List[0].FileName != "a&b" || detail.List[1].Size != 48 || detail.List[1].IsDir() {
		t.Fatalf("invalid share preview: %v", err)
	}
	selected := detail.List[1]
	res, err := c.SaveShare(ctx, ShareSaveRequest{
		PWDID: tok.PWDID, SToken: tok.SToken, ToPdirFID: "dst",
		FIDList: []string{selected.FID}, FIDTokenList: []string{selected.Token()},
	})
	if err != nil || res.Status != 2 || res.TaskID != "work" || res.ToPdirFID != "dst" ||
		len(res.SavedFIDs) != 1 || res.SavedFIDs[0] != "saved" {
		t.Fatalf("unexpected share task result: %v", err)
	}
}

func TestOAuthShareWholeLinkAndTaskFailure(t *testing.T) {
	c := newOAuthShareClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/v2/detail":
			io.WriteString(w, `{"status":200,"code":0,"data":{"token_info":{"stoken":"secret"}}}`)
		case "/open/v1/share/saveas":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["save_all"] != true || body["pwd_id"] != "abc" || body["stoken"] != "secret" || len(body) != 3 {
				t.Error("whole share must use save_all and the server default destination")
			}
			io.WriteString(w, `{"status":0,"data":{"task_id":"work"}}`)
		case "/open/v1/task/query":
			io.WriteString(w, `{"status":0,"data":{"status":3,"fail_code":32003,"fail_msg":"SECRET LINK"}}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	res, err := c.SaveShareFromText(ctx, "https://pan.quark.cn/s/abc", "", "")
	if !errors.Is(err, ErrQuotaExceeded) || strings.Contains(err.Error(), "SECRET") || res.Status != 3 {
		t.Fatalf("failed task did not return a sanitized quota error: %v", err)
	}
	if _, err := c.SaveShare(ctx, ShareSaveRequest{
		PWDID: "abc", SToken: "secret", SourceDirFID: "sub", PdirSaveAll: true,
	}); !errors.Is(err, ErrShareLinkInvalid) {
		t.Fatal("saving a subdirectory must not become a whole-share request")
	}
}

func TestOAuthCreatePrivateShare(t *testing.T) {
	c := newOAuthShareClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/agent/v1/share/create" {
			t.Errorf("unexpected share endpoint %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		fids, _ := body["fid_list"].([]any)
		if len(fids) != 1 || fids[0] != "fid" || body["url_type"] != float64(2) ||
			body["expired_type"] != float64(3) || body["title"] != "demo" || len(body) != 4 {
			t.Error("expected a single private share with a 7-day expiry and server-generated passcode")
		}
		io.WriteString(w, `{"status":0,"data":{"share_url":"https://pan.quark.cn/s/demo","passcode":"aB12"}}`)
	})
	res, err := c.CreatePrivateShare(context.Background(), "fid", "demo")
	if err != nil || res.ShareURL != "https://pan.quark.cn/s/demo" || res.Passcode != "aB12" {
		t.Fatalf("private share response invalid: %v", err)
	}
}

func TestOAuthCreateShareRejectsUnusableLinks(t *testing.T) {
	for _, data := range []string{
		`{"share_url":"https://pan.quark.cn/s/private"}`,
		`{"share_url":"https://example.org/https://pan.quark.cn/s/private","passcode":"aB12"}`,
		`{"share_url":"http://pan.quark.cn/s/private","passcode":"aB12"}`,
	} {
		c := newOAuthShareClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"status":0,"data":`+data+`}`)
		})
		res, err := c.CreatePrivateShare(context.Background(), "fid", "demo")
		if err == nil || res != nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "aB12") {
			t.Fatal("malformed response was accepted or exposed share credentials")
		}
	}
}
