package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestOAuthCreatePrivateShareRequiresConfirmationAndExplicitCopy(t *testing.T) {
	m := oauthFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	const title = "课件资料"
	const link = "https://pan.quark.cn/s/abc123def456"
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload struct {
			FIDs  []string `json:"fid_list"`
			Title string   `json:"title"`
		}
		if r.URL.Path != "/agent/v1/share/create" || r.Method != http.MethodPost ||
			json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload.FIDs) != 1 ||
			payload.FIDs[0] != "selected" || payload.Title != title {
			t.Error("unexpected item or share request")
		}
		fmt.Fprintf(w, `{"status":0,"data":{"share_url":%q,"passcode":"xK9m"}}`, link)
	}))
	defer s.Close()
	m.client = quark.NewClient(nil, quark.Options{OpenBaseURL: s.URL, AllowInsecure: true,
		OAuth: &quark.OAuthSession{AccessToken: "private-access", DeviceID: "device", UserID: "user"}})
	defer m.client.Close()
	m.browser = browser{loaded: true, items: []quark.FileItem{{FID: "selected", FileName: title, Dir: true}}}
	m.page = files
	copied := ""
	m.copyText = func(value string) error { copied = value; return nil }
	drive(m, clickLabel(t, m, "分享"))
	for _, label := range []string{title, "整个文件夹", "7 天有效", "需提取码"} {
		if !strings.Contains(m.View(), label) {
			t.Fatalf("missing %q in confirmation", label)
		}
	}
	clickLabel(t, m, "取消")
	if m.outgoing != nil || calls.Load() != 0 {
		t.Fatal("created share before confirmation")
	}
	press(m, "s")
	m.browser.items[0] = quark.FileItem{FID: "different", FileName: "第二项.txt"}
	create := clickLabel(t, m, "创建分享")
	if create == nil || press(m, "enter") != nil {
		t.Fatal("expected one pending request")
	}
	drive(m, create)
	if calls.Load() != 1 || copied != "" || !strings.Contains(m.View(), "xK9m") ||
		strings.Contains(m.View(), "private-access") {
		t.Fatal("expected one private link and no automatic copy")
	}
	drive(m, clickLabel(t, m, "复制链接和提取码"))
	if !strings.Contains(copied, link) || !strings.Contains(copied, "xK9m") {
		t.Fatal("incomplete clipboard contents")
	}
	press(m, "esc")
	if m.outgoing != nil || strings.Contains(m.View(), "xK9m") {
		t.Fatal("share credentials visible after closing the dialog")
	}
}
