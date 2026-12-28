package tui

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

// The TUI fixture speaks the same WSG frame as the SDK: base64(be16(0x3714) ||
// AES-128-CBC-PKCS7(json)) with the derived account key.
// decodeWSGTest decrypts a WSG request body received by the fake drive.
func decodeWSGTest(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	plain, err := wsgTestDecrypt(strings.TrimSpace(string(raw)))
	if err != nil || plain == "" {
		return nil, fmt.Errorf("not a WSG frame")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(plain), &body); err != nil {
		return nil, err
	}
	return body, nil
}

func wsgTestKey() []byte {
	sum := md5.Sum([]byte("64b6dab569294b3e99ad04e140b66302"))
	full := hex.EncodeToString(sum[:])
	return []byte(full[:16])
}

func wsgTestEncrypt(plain string) string {
	key := wsgTestKey()
	block, _ := aes.NewCipher(key)
	data := []byte(plain)
	pad := aes.BlockSize - len(data)%aes.BlockSize
	for i := 0; i < pad; i++ {
		data = append(data, byte(pad))
	}
	out := make([]byte, 2+len(data))
	binary.BigEndian.PutUint16(out[:2], 0x3714)
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out[2:], data)
	return base64.StdEncoding.EncodeToString(out)
}

func wsgTestDecrypt(encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) < 18 || (len(raw)-2)%aes.BlockSize != 0 {
		return "", err
	}
	key := wsgTestKey()
	block, _ := aes.NewCipher(key)
	out := make([]byte, len(raw)-2)
	cipher.NewCBCDecrypter(block, key).CryptBlocks(out, raw[2:])
	n := int(out[len(out)-1])
	if n < 1 || n > aes.BlockSize || n > len(out) {
		return "", nil
	}
	return string(out[:len(out)-n]), nil
}

// fakeDrive is a minimal in-memory Drive server for the links page tests. It
// covers file/sort, share token/detail/save, task, system_path and the upload
// pre/hash/finish chain (including the OSS PUT).
type fakeDrive struct {
	mu            sync.Mutex
	files         map[string]*fakeFile // fid -> file
	parent        map[string]string    // fid -> pdir_fid
	uploads       map[string]*fakeUpload
	nextID        int
	systemDir     map[string]string // scene -> fid
	offlineParse  int
	offlineSubmit int
	offlinePoll   int
	offlineDir    string
}

type fakeFile struct {
	fid, parent, name, format string
	data                      []byte
}

type fakeUpload struct {
	fid, parent, name, format string
	objKey, uploadID, taskID  string
	data                      []byte
	done                      bool
}

func newFakeDrive(t *testing.T) (*fakeDrive, *httptest.Server) {
	t.Helper()
	d := &fakeDrive{files: map[string]*fakeFile{}, parent: map[string]string{}, uploads: map[string]*fakeUpload{}, systemDir: map[string]string{}}
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/1/clouddrive/file/sort":
			q := r.URL.Query()
			parent := q.Get("pdir_fid")
			if parent == "" {
				parent = "0"
			}
			d.mu.Lock()
			var list []map[string]any
			for fid, f := range d.files {
				if d.parent[fid] == parent {
					list = append(list, map[string]any{"fid": fid, "file_name": f.name, "pdir_fid": parent, "size": len(f.data), "file": true})
				}
			}
			d.mu.Unlock()
			if list == nil {
				list = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "metadata": map[string]any{"_total": len(list), "_count": len(list)}, "data": map[string]any{"list": list}})
		case r.URL.Path == "/1/clouddrive/member":
			_, _ = io.WriteString(w, `{"code":0,"data":{"member_type":"NORMAL"}}`)
		case r.URL.Path == "/1/clouddrive/share/sharepage/token":
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			if got["pwd_id"] != "abc123def456" {
				t.Errorf("token pwd_id = %v", got["pwd_id"])
			}
			if got["passcode"] != "Ab12" {
				_, _ = io.WriteString(w, `{"code":41008,"message":"need passcode"}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"stoken":"stoken-1"}}`)
		case r.URL.Path == "/1/clouddrive/share/sharepage/detail":
			q := r.URL.Query()
			if q.Get("pwd_id") != "abc123def456" || q.Get("stoken") != "stoken-1" || q.Get("pdir_fid") != "0" {
				t.Errorf("detail query = %v", q)
			}
			_, _ = io.WriteString(w, `{"code":0,"metadata":{"_total":2,"_count":2},"data":{"title":"电影合集","list":[{"fid":"f1","file_name":"a.mp4","size":100,"file":true,"share_fid_token":"tok1"},{"fid":"f2","file_name":"b.mp4","size":200,"file":true,"share_fid_token":"tok2"}]}}`)
		case r.URL.Path == "/1/clouddrive/share/sharepage/save":
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			fl, _ := got["fid_list"].([]any)
			// The test deselects the second entry before saving.
			if len(fl) != 1 || (len(fl) > 0 && fl[0] != "f1") {
				t.Errorf("fid_list = %v", fl)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"task_id":"task-9","save_as":{"save_as_top_fids":["new1"]}}}`)
		case r.URL.Path == "/1/clouddrive/task":
			_, _ = io.WriteString(w, `{"code":0,"data":{"status":2,"save_as":{"save_as_top_fids":["new1"]}}}`)
		case r.URL.Path == "/1/clouddrive/file/system_path":
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			scene, _ := got["scene"].(string)
			name := map[string]string{"offline_bt": "来自：BT磁力链下载", "offline": "来自：云收藏"}[scene]
			if name == "" {
				t.Errorf("unknown scene %q", scene)
				_, _ = io.WriteString(w, `{"code":14000,"message":"unknown scene"}`)
				return
			}
			d.mu.Lock()
			fid := d.systemDir[scene]
			if fid == "" {
				fid = d.addFile("0", name, "dir", nil)
				d.systemDir[scene] = fid
			}
			d.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"path_files": []map[string]any{{"fid": "0", "file_name": "全部文件"}, {"fid": fid, "file_name": name}}}})
		case r.URL.Path == "/1/clouddrive/offline/download/parse":
			if r.Header.Get("X-U-Content-Encoding") != "wg" {
				t.Errorf("offline parse must be WSG-wrapped")
			}
			body, err := decodeWSGTest(w, r)
			if err != nil {
				t.Errorf("offline parse body: %v", err)
				w.WriteHeader(500)
				return
			}
			url, _ := body["url"].(string)
			if !strings.HasPrefix(url, "magnet:?") {
				t.Errorf("offline parse url = %q", url)
			}
			d.mu.Lock()
			d.offlineParse++
			d.mu.Unlock()
			if tok, _ := body["token"].(string); tok == "" {
				_, _ = io.WriteString(w, `{"code":0,"data":{"token":"parse-token","finished":false,"files":[]},"metadata":{"tq_gap":10}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"token":"parse-token","finished":true,"title":"Movie Name","total_size":123456,"files":[{"file_no":0,"file_name":"Movie Name.mkv","size":123456,"format_type":"video/x-matroska"}]},"metadata":{"tq_gap":10}}`)
		case r.URL.Path == "/1/clouddrive/offline/download/submit":
			if r.Header.Get("X-U-Content-Encoding") != "wg" {
				t.Errorf("offline submit must be WSG-wrapped")
			}
			body, err := decodeWSGTest(w, r)
			if err != nil {
				t.Errorf("offline submit body: %v", err)
				w.WriteHeader(500)
				return
			}
			if body["token"] != "parse-token" || body["entry"] != "download" {
				t.Errorf("offline submit body = %v", body)
			}
			sel, _ := body["selected_files"].([]any)
			if len(sel) != 1 || sel[0] != float64(0) {
				t.Errorf("selected_files = %v", sel)
			}
			pdir, _ := body["pdir_fid"].(string)
			d.mu.Lock()
			d.offlineSubmit++
			if parent, ok := d.files[pdir]; !ok || parent.format != "dir" {
				d.mu.Unlock()
				t.Errorf("offline submit pdir_fid %q is not the BT folder", pdir)
				w.WriteHeader(500)
				return
			}
			torrentDir := d.addFile(pdir, "Movie Name", "dir", nil)
			d.addFile(torrentDir, "Movie Name.mkv", "video/x-matroska", []byte("real torrent payload"))
			d.offlineDir = torrentDir
			d.offlinePoll = 0
			d.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"task_id": "offline-task", "dir_fid": torrentDir, "finished": true, "files": []map[string]any{{"file_no": 0, "file_name": "Movie Name.mkv", "size": 19}}}})
		case r.URL.Path == "/1/clouddrive/offline/save_to/progress":
			if r.Header.Get("X-U-Content-Encoding") != "wg" {
				t.Errorf("offline progress must be WSG-wrapped")
			}
			if _, err := decodeWSGTest(w, r); err != nil {
				t.Errorf("offline progress body: %v", err)
				w.WriteHeader(500)
				return
			}
			if r.URL.Query().Get("api_ver") != "3" {
				t.Errorf("progress api_ver = %q", r.URL.Query().Get("api_ver"))
			}
			d.mu.Lock()
			d.offlinePoll++
			status, progress := 0, 500
			if d.offlinePoll >= 2 {
				status, progress = 2, 1000
			}
			d.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"list": []map[string]any{{"task_id": "offline-task", "status": status, "progress": progress}}}})
		case r.URL.Path == "/1/clouddrive/file/upload/pre":
			var got struct {
				FileName   string `json:"file_name"`
				PdirFID    string `json:"pdir_fid"`
				FormatType string `json:"format_type"`
				Size       int64  `json:"size"`
			}
			_ = json.NewDecoder(r.Body).Decode(&got)
			d.mu.Lock()
			d.nextID++
			n := d.nextID
			u := &fakeUpload{fid: "txt-" + string(rune('a'+n)), parent: got.PdirFID, name: got.FileName, format: got.FormatType, taskID: "up-" + string(rune('a'+n))}
			u.objKey = "obj/" + u.taskID
			u.uploadID = "uid-" + u.taskID
			d.uploads[u.taskID] = u
			d.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"task_id": u.taskID, "fid": u.fid, "obj_key": u.objKey, "upload_id": u.uploadID, "upload_url": s.URL, "bucket": "test-bucket", "auth_info": map[string]any{}, "callback": map[string]any{}}, "metadata": map[string]any{"part_size": 1 << 20}})
		case r.URL.Path == "/1/clouddrive/file/update/hash":
			var got struct {
				TaskID string `json:"task_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = io.WriteString(w, `{"code":0,"data":{"finish":false}}`)
		case r.URL.Path == "/1/clouddrive/file/upload/finish":
			var got struct {
				TaskID string `json:"task_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&got)
			d.mu.Lock()
			u := d.uploads[got.TaskID]
			d.mu.Unlock()
			if u == nil {
				t.Errorf("finish for unknown task %q", got.TaskID)
				w.WriteHeader(500)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"fid":"`+u.fid+`"}}`)
		case r.URL.Path == "/1/clouddrive/file/upload/auth":
			_, _ = io.WriteString(w, `{"code":0,"data":{"auth_key":"mock-key"}}`)
		case strings.HasPrefix(r.URL.Path, "/test-bucket/"):
			d.mu.Lock()
			for _, u := range d.uploads {
				if strings.Contains(r.URL.Path, u.objKey) || strings.Contains(r.URL.RawQuery, u.uploadID) {
					if r.Method == "PUT" {
						body, _ := io.ReadAll(r.Body)
						u.data = append(u.data, body...)
						d.files[u.fid] = &fakeFile{fid: u.fid, parent: u.parent, name: u.name, format: u.format, data: append([]byte(nil), u.data...)}
						d.parent[u.fid] = u.parent
						w.Header().Set("ETag", `"etag"`)
						w.WriteHeader(200)
					} else if r.Method == "POST" {
						// commit: nothing to do for a single text part
						w.WriteHeader(200)
					} else {
						w.WriteHeader(405)
					}
					d.mu.Unlock()
					return
				}
			}
			d.mu.Unlock()
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return d, s
}

func (d *fakeDrive) addFile(parent, name, format string, data []byte) string {
	d.nextID++
	fid := "node-" + string(rune('a'+d.nextID))
	d.files[fid] = &fakeFile{fid: fid, parent: parent, name: name, format: format, data: data}
	d.parent[fid] = parent
	return fid
}

func (d *fakeDrive) entries(parent string) []*fakeFile {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*fakeFile
	for fid, f := range d.files {
		if d.parent[fid] == parent {
			out = append(out, f)
		}
	}
	return out
}

func (d *fakeDrive) findByName(parent, name string) *fakeFile {
	for _, f := range d.entries(parent) {
		if f.name == name {
			return f
		}
	}
	return nil
}

// linkFixture wires a model to the in-memory fakeDrive.
func linkFixture(t *testing.T) (*model, *fakeDrive) {
	t.Helper()
	t.Setenv("QUARK_COOKIE", "__puus=test")
	d, s := newFakeDrive(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	m := newModel(ctx, filepath.Join(t.TempDir(), "session.json"), quark.Options{DriveBaseURL: s.URL, PanBaseURL: s.URL, AuthBaseURL: s.URL, AllowInsecure: true})
	c := quark.NewClient(quark.NewCookieStore("__puus=test"), quark.Options{DriveBaseURL: s.URL, PanBaseURL: s.URL, AuthBaseURL: s.URL, AllowInsecure: true})
	m.client = c
	m.name = "tester"
	t.Cleanup(c.Close)
	return m, d
}

func TestLinksPageShareSave(t *testing.T) {
	m, _ := linkFixture(t)
	drive(m, m.goTo(links))
	view := m.View()
	if !strings.Contains(view, "分享链接") || !strings.Contains(view, "磁力") {
		t.Fatalf("links page missing actions:\n%s", view)
	}
	// s -> paste link with passcode -> enter -> lookup
	press(m, "s")
	press(m, "https://pan.quark.cn/s/abc123def456?pwd=Ab12")
	drive(m, press(m, "enter"))
	if m.links.task != linkShareReady || m.links.detail == nil || len(m.links.detail.List) != 2 {
		t.Fatalf("task=%v detail=%+v notice=%s", m.links.task, m.links.detail, m.notice)
	}
	// unselect the second item, then save
	press(m, "down")
	press(m, " ")
	drive(m, press(m, "enter"))
	if m.links.task != linkIdle || !strings.Contains(m.View(), "转存完成") {
		t.Fatalf("save result task=%v view=\n%s", m.links.task, m.View())
	}
}

func TestLinksPageOAuthShareSelection(t *testing.T) {
	m, _ := mouseFixture(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/clouddrive/share/sharepage/v2/detail":
			io.WriteString(w, `{"status":200,"code":0,"data":{"token_info":{"stoken":"private-key","title":"分享示例"},"detail_info":{"list":[{"fid":"f1","file_name":"a.txt","file_type":"1"},{"fid":"f2","file_name":"b.txt","file_type":"1","share_fid_token":"private-file"}]}}}`)
		case "/open/v1/share/saveas":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			fids, _ := body["fid_list"].([]any)
			if len(fids) != 1 || fids[0] != "f1" || body["fid_token_list"] != nil || body["save_all"] != nil || body["to_pdir_fid"] != "0" {
				t.Error("unexpected OAuth save selection")
			}
			io.WriteString(w, `{"status":0,"data":{"task_id":"id"}}`)
		case "/open/v1/task/query":
			io.WriteString(w, `{"status":0,"data":{"status":2}}`)
		case "/open/v1/file/list":
			io.WriteString(w, `{"status":0,"data":{"last_page":true,"file_list":[]}}`)
		default:
			t.Errorf("unexpected OAuth endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	m.client = quark.NewClient(nil, quark.Options{
		DriveBaseURL: s.URL, OpenBaseURL: s.URL, AllowInsecure: true,
		OAuth: &quark.OAuthSession{AccessToken: "test", UserID: "user", DeviceID: "device"},
	})
	defer m.client.Close()
	drive(m, m.goTo(links))
	press(m, "s")
	press(m, "https://pan.quark.cn/s/example?pwd=ab12")
	drive(m, press(m, "enter"))
	if m.links.task != linkShareReady || !strings.Contains(m.View(), "分享示例") || strings.Contains(m.View(), "private") {
		t.Fatalf("OAuth share preview failed, notice=%q", m.notice)
	}
	for i := 0; i < 2; i++ {
		if clickLabel(t, m, "b.txt") != nil || m.links.task != linkShareReady || m.links.cursor != 1 ||
			m.linkSelected("f2") != (i == 1) || m.browser.cursor != 0 {
			t.Fatal("a share preview click must toggle just its row without submitting the transfer")
		}
	}
	press(m, " ")
	drive(m, press(m, "enter"))
	if m.links.task != linkIdle || !strings.Contains(m.View(), "转存完成，共 1 项") {
		t.Fatalf("OAuth share save failed, notice=%q", m.notice)
	}
}

func TestLinksPendingShareCannotBeResubmittedByEnter(t *testing.T) {
	m, _ := linkFixture(t)
	drive(m, m.goTo(links))
	m.links = linkState{task: linkSaving, detail: &quark.ShareDetail{}, shareToken: &quark.ShareToken{}}
	m.handleShareSave(shareSaveMsg{
		client: m.client, result: &quark.ShareSaveResult{TaskID: "pending", Status: 1},
		err: context.DeadlineExceeded,
	})
	if m.links.task != linkIdle || !strings.Contains(m.notice, "已提交") || press(m, "enter") != nil {
		t.Fatal("a pending share can be mistakenly retried")
	}
}

func TestLinksPagePasscodeError(t *testing.T) {
	m, _ := linkFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	drive(m, m.goTo(links))
	press(m, "s")
	press(m, "https://pan.quark.cn/s/abc123def456")
	drive(m, press(m, "enter"))
	if m.links.task != linkIdle || !m.failed {
		t.Fatalf("expected passcode error, task=%v failed=%v notice=%s", m.links.task, m.failed, m.notice)
	}
}

const testMagnet = "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01&dn=Movie+Name"

func TestLinksPageMagnetTransfersRealFilesToBTFolder(t *testing.T) {
	m, d := linkFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	drive(m, m.goTo(links))
	press(m, "m")
	press(m, testMagnet)
	drive(m, press(m, "enter"))
	if m.links.task != linkMagnetReady {
		t.Fatalf("magnet parse task=%v notice=%s", m.links.task, m.notice)
	}
	if m.links.parse == nil || len(m.links.parse.SelectableFiles()) != 1 || m.links.parse.Files[0].FileName != "Movie Name.mkv" {
		t.Fatalf("parsed files = %+v", m.links.parse)
	}
	view := m.View()
	if !strings.Contains(view, "Movie Name.mkv") || !strings.Contains(view, "来自：BT磁力链下载") || !strings.Contains(view, "不是文本文件") {
		t.Fatalf("magnet ready view:\n%s", m.View())
	}
	drive(m, press(m, "enter"))
	if m.links.task != linkIdle || !strings.Contains(m.View(), "磁力转存完成") {
		t.Fatalf("magnet save task=%v view=\n%s", m.links.task, m.View())
	}
	if d.offlineParse < 2 || d.offlineSubmit != 1 || d.offlinePoll < 2 {
		t.Fatalf("offline calls parse=%d submit=%d progress=%d", d.offlineParse, d.offlineSubmit, d.offlinePoll)
	}
	// The BT folder must now contain a torrent sub-folder with the real file.
	btFID := d.systemDir["offline_bt"]
	if btFID == "" {
		t.Fatal("offline_bt folder not created")
	}
	sub := d.findByName(btFID, "Movie Name")
	if sub == nil || sub.format != "dir" {
		t.Fatalf("torrent folder not found in BT folder; entries=%v", d.entries(btFID))
	}
	file := d.findByName(sub.fid, "Movie Name.mkv")
	if file == nil || file.format != "video/x-matroska" || len(file.data) == 0 {
		t.Fatalf("real file not found inside torrent folder; entries=%v", d.entries(sub.fid))
	}
	// No .txt is produced anywhere.
	for _, f := range d.entries(btFID) {
		if strings.HasSuffix(strings.ToLower(f.name), ".txt") {
			t.Fatalf("unexpected text file %q", f.name)
		}
	}
	if d.offlineSubmit != 1 {
		t.Fatalf("offline submit count = %d", d.offlineSubmit)
	}
}

func TestLinksPageClipboardSniffsMagnet(t *testing.T) {
	m, d := linkFixture(t)
	drive(m, m.goTo(links))
	_, cmd := m.Update(linkClipboardMsg{client: m.client, text: "随便的文字\n" + testMagnet + "\n结尾"})
	drive(m, cmd)
	if m.links.task != linkMagnetReady || m.links.parse == nil {
		t.Fatalf("clipboard sniff task=%v notice=%s", m.links.task, m.notice)
	}
	drive(m, press(m, "enter"))
	btFID := d.systemDir["offline_bt"]
	sub := d.findByName(btFID, "Movie Name")
	if sub == nil || d.findByName(sub.fid, "Movie Name.mkv") == nil {
		t.Fatal("clipboard magnet real file not transferred")
	}
}

func TestLinksPageRejectsBadInput(t *testing.T) {
	m, _ := linkFixture(t)
	drive(m, m.goTo(links))
	press(m, "s")
	press(m, "not a link")
	drive(m, press(m, "enter"))
	if !m.failed || !strings.Contains(m.notice, "未识别") {
		t.Fatalf("bad share input notice=%q", m.notice)
	}
	press(m, "m")
	press(m, "https://example.com/video.mp4")
	drive(m, press(m, "enter"))
	if !m.failed || !strings.Contains(m.notice, "magnet") {
		t.Fatalf("bad magnet input notice=%q", m.notice)
	}
	press(m, "v") // no clipboard in test env; must not panic
}

func TestLinksPageRequiresLogin(t *testing.T) {
	m, _ := uiFixture(t)
	cmd := m.goTo(links)
	if m.page != account || !m.failed {
		t.Fatalf("page=%v notice=%s", m.page, m.notice)
	}
	_ = cmd
}
