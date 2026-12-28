package quark

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseShareLinks(t *testing.T) {
	cases := []struct {
		name, text string
		want       []ShareLink
	}{
		{
			name: "plain link",
			text: "https://pan.quark.cn/s/abc123def456",
			want: []ShareLink{{PWDID: "abc123def456", URL: "https://pan.quark.cn/s/abc123def456"}},
		},
		{
			name: "pwd query",
			text: "https://pan.quark.cn/s/abc123def456?pwd=Ab12",
			want: []ShareLink{{PWDID: "abc123def456", Passcode: "Ab12", URL: "https://pan.quark.cn/s/abc123def456?pwd=Ab12"}},
		},
		{
			name: "share message",
			text: "我用夸克网盘分享了「电影合集」，点击链接即可保存。\n链接：https://pan.quark.cn/s/AbC_123-xyz\n提取码：Q1w2",
			want: []ShareLink{{PWDID: "AbC_123-xyz", Passcode: "Q1w2", URL: "https://pan.quark.cn/s/AbC_123-xyz"}},
		},
		{
			name: "extra mirror host",
			text: "https://pan.quarkdisk.cn/s/mirror01",
			want: []ShareLink{{PWDID: "mirror01", URL: "https://pan.quarkdisk.cn/s/mirror01"}},
		},
		{
			name: "not a share",
			text: "https://pan.quark.cn/list",
			want: nil,
		},
		{
			name: "no link",
			text: "magnet:?xt=urn:btih:ABCDEF",
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseShareLinks(tc.text)
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %+v want %+v", got[i], tc.want[i])
				}
			}
		})
	}
}

func TestExtractMagnetLink(t *testing.T) {
	cases := []struct {
		text, want string
	}{
		{"magnet:?xt=urn:btih:abcdef0123456789", "magnet:?xt=urn:btih:abcdef0123456789"},
		{"复制这段内容 magnet:?xt=urn:btih:1234&dn=test%20file 打开夸克", "magnet:?xt=urn:btih:1234&dn=test%20file"},
		{"first\nmagnet:?xt=urn:btih:aaaa\nsecond magnet:?xt=urn:btih:bbbb", "magnet:?xt=urn:btih:aaaa"},
		{"no magnet here", ""},
		{"magnet:?dn=filename-only", ""},
	}
	for _, tc := range cases {
		if got := ExtractMagnetLink(tc.text); got != tc.want {
			t.Errorf("ExtractMagnetLink(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestIsMagnet(t *testing.T) {
	if !IsMagnet("magnet:?xt=urn:btih:abc") || !IsMagnet(" stream-magnet:?xt=urn:btih:abc ") {
		t.Fatal("valid magnet rejected")
	}
	if IsMagnet("https://example.com") || IsMagnet("magnet:") || IsMagnet("") {
		t.Fatal("invalid magnet accepted")
	}
}

func TestShareFlowAgainstFixture(t *testing.T) {
	var calls atomic.Int32
	var taskPolls atomic.Int32
	stoken := "stoken-secret-1"
	fileTok := "fid-token-1"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.URL.Path == "/1/clouddrive/share/sharepage/token":
			body, _ := io.ReadAll(r.Body)
			var got map[string]any
			_ = json.Unmarshal(body, &got)
			if got["pwd_id"] != "abc123def456" || got["passcode"] != "Ab12" {
				t.Errorf("token request body = %v", got)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"stoken":"`+stoken+`"}}`)
		case r.URL.Path == "/1/clouddrive/share/sharepage/detail":
			q := r.URL.Query()
			if q.Get("pwd_id") != "abc123def456" || q.Get("stoken") != stoken || q.Get("pdir_fid") != "0" || q.Get("ver") != "2" {
				t.Errorf("detail query = %v", q)
			}
			if r.Method != http.MethodGet {
				t.Errorf("detail method = %s", r.Method)
			}
			_, _ = io.WriteString(w, `{"code":0,"metadata":{"_total":2,"_count":2},"data":{"title":"电影合集","list":[{"fid":"f1","file_name":"a.mp4","size":100,"dir":false,"file":true,"share_fid_token":"`+fileTok+`"},{"fid":"d1","file_name":"sub","dir":true,"share_fid_token":"tok-dir"}]}}`)
		case r.URL.Path == "/1/clouddrive/share/sharepage/save":
			body, _ := io.ReadAll(r.Body)
			var got map[string]any
			_ = json.Unmarshal(body, &got)
			if got["pwd_id"] != "abc123def456" || got["stoken"] != stoken || got["pdir_fid"] != "0" || got["to_pdir_fid"] != "dest-fid" {
				t.Errorf("save body = %v", got)
			}
			fids, _ := got["fid_list"].([]any)
			toks, _ := got["fid_token_list"].([]any)
			if len(fids) != 2 || len(toks) != 2 || fids[0] != "f1" || toks[0] != fileTok || fids[1] != "d1" {
				t.Errorf("save selection = %v / %v", fids, toks)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"task_id":"task-1"}}`)
		case r.URL.Path == "/1/clouddrive/task":
			if r.Method != http.MethodGet {
				t.Errorf("task method = %s", r.Method)
			}
			q := r.URL.Query()
			if q.Get("task_id") != "task-1" {
				t.Errorf("task query = %v", q)
			}
			if taskPolls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"code":0,"data":{"status":1,"progress":50}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"status":2,"save_as":{"save_as_top_fids":["f1"],"to_pdir_fid":"dest-fid"}}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := NewClient(NewCookieStore("__puus=test"), Options{DriveBaseURL: s.URL, PanBaseURL: s.URL})
	res, err := c.SaveShareFromText(context.Background(), "链接：https://pan.quark.cn/s/abc123def456?pwd=Ab12 提取码：Ab12", "", "dest-fid")
	if err != nil {
		t.Fatal(err)
	}
	if res.TaskID != "task-1" || res.Status != 2 || len(res.SavedFIDs) != 1 || res.SavedFIDs[0] != "f1" || res.ToPdirFID != "dest-fid" {
		t.Fatalf("unexpected result %+v", res)
	}
	if taskPolls.Load() != 2 {
		t.Fatalf("task polled %d times", taskPolls.Load())
	}
}

func TestShareFlowMissingTokenFails(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":41008,"message":"需要提取码"}`)
	}))
	defer s.Close()
	c := NewClient(nil, Options{DriveBaseURL: s.URL})
	if _, err := c.ShareToken(context.Background(), "pwdid", ""); err == nil {
		t.Fatal("expected error for missing stoken")
	}
}

func TestSaveShareRejectsMismatchedTokens(t *testing.T) {
	c := NewClient(nil, Options{})
	_, err := c.SaveShare(context.Background(), ShareSaveRequest{PWDID: "p", SToken: "s", FIDList: []string{"a"}, FIDTokenList: nil})
	if err == nil {
		t.Fatal("expected mismatch error")
	}
}

func TestWSGResponseDecode(t *testing.T) {
	plain := `{"code":0,"data":{"token":"t1","finished":true,"files":[{"file_name":"movie.mkv","size":42}]}}`
	enc, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeWSGResponse([]byte(enc))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != plain {
		t.Fatalf("decoded %q", got)
	}
	if _, err := decodeWSGResponse([]byte("not-base64")); err == nil {
		t.Fatal("expected error")
	}
}

func TestOfflineMagnetFlow(t *testing.T) {
	var parseCalls, submitCalls atomic.Int32
	var taskPolls atomic.Int32
	seenToken := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/offline/download/parse":
			parseCalls.Add(1)
			if r.Header.Get("X-U-Content-Encoding") != "wg" {
				t.Errorf("missing wg header")
			}
			raw, _ := io.ReadAll(r.Body)
			n, plain, err := nativeWSGDecryptBase64(string(raw))
			if err != nil || n != nativeWSGNumber {
				t.Errorf("bad encrypted body: %v", err)
			}
			var got map[string]any
			_ = json.Unmarshal(plain, &got)
			if got["parse_mode"] != float64(0) || got["conflict_mode"] != float64(4) {
				t.Errorf("parse payload = %v", got)
			}
			if r.URL.Query().Get("api_ver") != "2" {
				t.Errorf("api_ver = %s", r.URL.Query().Get("api_ver"))
			}
			if tok, ok := got["token"].(string); ok && tok != "" {
				seenToken = tok
			}
			_ = seenToken
			// First call starts parse; second call has token and finishes.
			if got["token"] == nil || got["token"] == "" {
				resp, _ := nativeWSGEncryptBase64(nativeWSGNumber, []byte(`{"code":0,"data":{"token":"parse-token","finished":false}}`))
				w.Header().Set("X-U-Content-Encoding", "wg")
				_, _ = io.WriteString(w, resp)
				return
			}
			resp, _ := nativeWSGEncryptBase64(nativeWSGNumber, []byte(`{"code":0,"data":{"token":"parse-token","finished":true,"files":[{"file_no":0,"file_name":"movie.mkv","size":123456}]}}`))
			w.Header().Set("X-U-Content-Encoding", "wg")
			_, _ = io.WriteString(w, resp)
		case "/1/clouddrive/offline/download/submit":
			submitCalls.Add(1)
			raw, _ := io.ReadAll(r.Body)
			_, plain, _ := nativeWSGDecryptBase64(string(raw))
			var got map[string]any
			_ = json.Unmarshal(plain, &got)
			if got["token"] != "parse-token" || got["entry"] != "download" || got["pdir_fid"] != "bt-dir" || got["auto_select"] != true {
				t.Errorf("submit payload = %v", got)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"task_id":"offline-task","dir_fid":"torrent-dir","finished":true}}`)
		case "/1/clouddrive/offline/save_to/progress":
			if taskPolls.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"code":0,"data":{"list":[{"task_id":"offline-task","status":1,"progress":500}]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"list":[{"task_id":"offline-task","status":2,"progress":1000}]}}`)
		case "/1/clouddrive/file/system_path":
			_, _ = io.WriteString(w, `{"code":0,"data":{"path_files":[{"fid":"root-bt","file_name":"BT"},{"fid":"bt-dir","file_name":"离线"}]}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer s.Close()
	c := NewClient(NewCookieStore("__puus=test"), Options{DriveBaseURL: s.URL, PanBaseURL: s.URL})
	var progress []OfflineProgress
	res, err := c.SaveMagnetToCloud(context.Background(), "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01&dn=movie", "", func(p OfflineProgress) {
		progress = append(progress, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Submit.TaskID != "offline-task" || res.Submit.DirFID != "torrent-dir" || res.Parse.Token != "parse-token" || len(res.Parse.Files) != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
	if parseCalls.Load() != 2 || submitCalls.Load() != 1 || taskPolls.Load() != 2 {
		t.Fatalf("calls parse=%d submit=%d task=%d", parseCalls.Load(), submitCalls.Load(), taskPolls.Load())
	}
	if len(progress) < 2 {
		t.Fatalf("progress callbacks = %d", len(progress))
	}
}

func TestOfflineRejectsNonMagnet(t *testing.T) {
	c := NewClient(nil, Options{})
	if _, err := c.ParseOfflineMagnet(context.Background(), "https://example.com/x", ""); err == nil {
		t.Fatal("expected error for non-magnet")
	}
}

func TestOfflineTaskFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":0,"data":{"list":[{"task_id":"t1","status":3,"error_code":32006,"error_msg":"任务失败"}]}}`)
	}))
	defer s.Close()
	c := NewClient(nil, Options{DriveBaseURL: s.URL})
	_, err := c.WaitOfflineTask(context.Background(), "t1", nil)
	if err == nil || !strings.Contains(err.Error(), "任务失败") {
		t.Fatalf("expected task failure, got %v", err)
	}
}

func TestShareDetailPaginationQuery(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("_page") != "2" || q.Get("_size") != "50" || q.Get("pdir_fid") != "dir9" || q.Get("_fetch_banner") != "0" {
			t.Errorf("detail query = %v", q)
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"list":[{"fid":"x","file_name":"x.zip","share_fid_token":"tk"}]}}`)
	}))
	defer s.Close()
	c := NewClient(nil, Options{DriveBaseURL: s.URL})
	d, err := c.ShareDetail(context.Background(), "pwd", "st", "dir9", 2, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.List) != 1 || d.List[0].Token() != "tk" {
		t.Fatalf("detail = %+v", d)
	}
	_ = url.Values{}
}
