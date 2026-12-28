// Package testquark provides an in-memory HTTP mock of the Quark endpoints used
// by the project's tests. It verifies the OSS authorization canonical strings
// and assembles uploaded bytes so tests can exercise the real HTTP client code
// without a Quark account.
package testquark

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	qrWelcome = 2000000
	qrWait    = 50004001
	qrScan    = 50004003
	qrExpire  = 50004002
	qrCancel  = 50004004
	bucket    = "test-bucket"
)

// Node is a snapshot of one remote drive entry.
type Node struct {
	FID       string
	FileName  string
	PdirFID   string
	Size      int64
	Dir       bool
	MD5       string
	SHA1      string
	UpdatedAt int64
	Data      []byte
}

type node struct {
	Node
	seq int
}

// ReceivedRequest is a copy of the method, path, query and User-Agent seen by
// the mock. Tests use it to assert the platform protocol without reaching into
// the HTTP client's private state.
type ReceivedRequest struct {
	Method    string
	Path      string
	Query     url.Values
	UserAgent string
}

// Server is the mock HTTP server. Create it with New, use URL in quark.Options,
// and set AllowInsecure because httptest uses http://127.0.0.1.
type Server struct {
	mu  sync.Mutex
	URL string
	ts  *httptest.Server

	nodes map[string]*node
	seq   int

	ticket       string
	pollSequence []int64
	pollIndex    int
	casTokens    int

	// Behaviour switches, guarded by mu.
	pageCap          int
	escapeHTML       bool
	asyncMutations   bool
	asyncDownload    bool
	nestDownload     bool
	cdnRedirect      bool
	ignoreRange      bool
	requireCDNCookie bool
	cdnFailStatus    int
	downloadFailure  int
	downloadFailMsg  string
	downloadGateSize int64
	partSize         int
	callbackRaw      json.RawMessage
	authInfoRaw      json.RawMessage
	rapidData        map[string][]byte
	failUploadName   string
	failFinish       bool
	failAuth         bool

	cdnVersion map[string]int

	tasks     map[string]*mockTask
	nextTask  int
	sessions  map[string]*uploadSession
	issued    map[string]*issuedAuth
	nextAuth  int
	preCount  int
	finishCnt int
	commitCnt int

	offlineParseCalls  int
	offlineSubmitCalls int
	offlineTaskID      string
	offlineTaskPoll    int

	ossCookieSeen  bool
	cdnCookieSeen  bool
	cdnGETs        int
	downloadCalls  int
	cdnNoStoreSeen bool
	authMetas      []string
	lastCommitXML  string
	requests       []ReceivedRequest
}

type mockTask struct {
	pollsLeft int
	result    map[string]any
	action    func()
	done      bool
}

type uploadSession struct {
	TaskID      string
	FID         string
	ParentFID   string
	FileName    string
	ObjKey      string
	UploadID    string
	FormatType  string
	LUpdatedAt  int64
	Size        int64
	AuthInfoRaw json.RawMessage
	CallbackRaw json.RawMessage
	Parts       map[int][]byte
	PartETags   map[int]string
	Committed   bool
	Data        []byte
	Finished    bool
}

type issuedAuth struct {
	TaskID   string
	AuthMeta string
	Used     bool
}

type envelope struct {
	Status   int    `json:"status"`
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Data     any    `json:"data,omitempty"`
	Metadata any    `json:"metadata,omitempty"`
}

// New starts a mock server and registers cleanup on t.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		nodes:        make(map[string]*node),
		ticket:       "ticket-test-123",
		pollSequence: []int64{qrWait, qrScan, qrWelcome},
		partSize:     64 << 10,
		cdnVersion:   make(map[string]int),
		tasks:        make(map[string]*mockTask),
		sessions:     make(map[string]*uploadSession),
		issued:       make(map[string]*issuedAuth),
		rapidData:    make(map[string][]byte),
		callbackRaw:  json.RawMessage(`{"callbackUrl":"https://callback.invalid/notify","callbackBody":"{\"fid\":\"${x:fid}\"}"}`),
		authInfoRaw:  json.RawMessage(`{"mock":"auth-info"}`),
	}
	s.nodes["0"] = &node{Node: Node{FID: "0", FileName: "", PdirFID: "0", Dir: true}, seq: 0}
	s.ts = httptest.NewServer(http.HandlerFunc(s.handle))
	s.URL = s.ts.URL
	t.Cleanup(s.Close)
	return s
}

// Close shuts down the HTTP server.
func (s *Server) Close() { s.ts.Close() }

// ---------------------------------------------------------------------------
// Test controls and inspection helpers

func (s *Server) SetPageCap(n int)         { s.mu.Lock(); s.pageCap = n; s.mu.Unlock() }
func (s *Server) SetEscapeHTML(v bool)     { s.mu.Lock(); s.escapeHTML = v; s.mu.Unlock() }
func (s *Server) SetAsyncMutations(v bool) { s.mu.Lock(); s.asyncMutations = v; s.mu.Unlock() }
func (s *Server) SetAsyncDownload(v bool)  { s.mu.Lock(); s.asyncDownload = v; s.mu.Unlock() }
func (s *Server) SetNestDownload(v bool)   { s.mu.Lock(); s.nestDownload = v; s.mu.Unlock() }
func (s *Server) SetCDNRedirect(v bool)    { s.mu.Lock(); s.cdnRedirect = v; s.mu.Unlock() }
func (s *Server) SetIgnoreRange(v bool)    { s.mu.Lock(); s.ignoreRange = v; s.mu.Unlock() }
func (s *Server) SetRequireCDNCookie(v bool) {
	s.mu.Lock()
	s.requireCDNCookie = v
	s.mu.Unlock()
}

// SetCDNFailStatus makes every CDN GET fail with the given HTTP status.
func (s *Server) SetCDNFailStatus(status int) {
	s.mu.Lock()
	s.cdnFailStatus = status
	s.mu.Unlock()
}

// SetDownloadFailure makes /1/clouddrive/file/download return a business
// error envelope (for example code 23018) instead of a download URL. A zero
// code clears the injected failure.
func (s *Server) SetDownloadFailure(code int, message string) {
	s.mu.Lock()
	s.downloadFailure = code
	s.downloadFailMsg = message
	s.mu.Unlock()
}

// SetDownloadGate makes /1/clouddrive/file/download for nodes of at least
// minSize bytes require the official desktop UA marker and
// support_error_code ["41060"], mirroring the real multi-GiB download policy.
func (s *Server) SetDownloadGate(minSize int64) {
	s.mu.Lock()
	s.downloadGateSize = minSize
	s.mu.Unlock()
}

func (s *Server) SetPartSize(n int) { s.mu.Lock(); s.partSize = n; s.mu.Unlock() }
func (s *Server) SetPollSequence(seq ...int64) {
	s.mu.Lock()
	s.pollSequence = append([]int64(nil), seq...)
	s.pollIndex = 0
	s.mu.Unlock()
}
func (s *Server) SetCallbackRaw(raw json.RawMessage) {
	s.mu.Lock()
	s.callbackRaw = append(json.RawMessage(nil), raw...)
	s.mu.Unlock()
}
func (s *Server) SetAuthInfoRaw(raw json.RawMessage) {
	s.mu.Lock()
	s.authInfoRaw = append(json.RawMessage(nil), raw...)
	s.mu.Unlock()
}
func (s *Server) SetFailUploadName(name string) { s.mu.Lock(); s.failUploadName = name; s.mu.Unlock() }
func (s *Server) SetFailFinish(v bool)          { s.mu.Lock(); s.failFinish = v; s.mu.Unlock() }
func (s *Server) SetFailAuth(v bool)            { s.mu.Lock(); s.failAuth = v; s.mu.Unlock() }

// AddRapidData makes update/hash report an instant upload for this MD5.
func (s *Server) AddRapidData(data []byte) string {
	sum := md5.Sum(data)
	key := hex.EncodeToString(sum[:])
	s.mu.Lock()
	s.rapidData[key] = append([]byte(nil), data...)
	s.mu.Unlock()
	return key
}

func (s *Server) addNodeLocked(parent, fid, name string, isDir bool, data []byte) *node {
	now := time.Now().UnixMilli()
	n := &node{Node: Node{
		FID: fid, FileName: name, PdirFID: parent, Dir: isDir,
		UpdatedAt: now, Data: append([]byte(nil), data...),
	}, seq: s.nextSeqLocked()}
	if isDir {
		n.Size = 0
	} else {
		n.Size = int64(len(data))
		m := md5.Sum(data)
		n.MD5 = hex.EncodeToString(m[:])
		s1 := sha1Sum(data)
		n.SHA1 = s1
	}
	s.nodes[fid] = n
	return n
}

func sha1Sum(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

func (s *Server) nextSeqLocked() int { s.seq++; return s.seq }

func (s *Server) nextFIDLocked() string {
	for {
		s.nextTask++
		fid := fmt.Sprintf("fid-%d", s.nextTask)
		if _, exists := s.nodes[fid]; !exists {
			return fid
		}
	}
}

// CreateFolder adds a folder directly to the mock store and returns its FID.
func (s *Server) CreateFolder(parent, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.nodes[parent]; !ok || !p.Dir {
		panic("testquark: invalid parent " + parent)
	}
	fid := s.nextFIDLocked()
	s.addNodeLocked(parent, fid, name, true, nil)
	return fid
}

// CreateFile adds a file directly to the mock store and returns its FID.
func (s *Server) CreateFile(parent, name string, data []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.nodes[parent]; !ok || !p.Dir {
		panic("testquark: invalid parent " + parent)
	}
	fid := s.nextFIDLocked()
	s.addNodeLocked(parent, fid, name, false, data)
	return fid
}

// RemoveDirect deletes a node without going through the API (test setup).
func (s *Server) RemoveDirect(fid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.nodes, fid)
}

// ExpireCDN invalidates previously issued download links for fid.
func (s *Server) ExpireCDN(fid string) {
	s.mu.Lock()
	s.cdnVersion[fid]++
	if s.cdnVersion[fid] == 0 {
		s.cdnVersion[fid] = 2
	}
	s.mu.Unlock()
}

func (s *Server) snapshotNodeLocked(n *node) Node {
	out := n.Node
	out.Data = append([]byte(nil), n.Data...)
	return out
}

// Node returns a copy of a node by FID.
func (s *Server) Node(fid string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[fid]
	if !ok {
		return Node{}, false
	}
	return s.snapshotNodeLocked(n), true
}

// Children returns copies of the direct children of parent, in insertion order.
func (s *Server) Children(parent string) []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*node
	for _, n := range s.nodes {
		if n.FID != "0" && n.PdirFID == parent {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	res := make([]Node, 0, len(out))
	for _, n := range out {
		res = append(res, s.snapshotNodeLocked(n))
	}
	return res
}

// Snapshot returns all nodes except root.
func (s *Server) Snapshot() []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*node
	for _, n := range s.nodes {
		if n.FID != "0" {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	res := make([]Node, 0, len(out))
	for _, n := range out {
		res = append(res, s.snapshotNodeLocked(n))
	}
	return res
}

// FindByPath resolves an absolute path using the first matching child.
func (s *Server) FindByPath(p string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := "0"
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if seg == "" {
			continue
		}
		found := ""
		for _, n := range s.nodes {
			if n.PdirFID == cur && n.FileName == seg {
				found = n.FID
				break
			}
		}
		if found == "" {
			return Node{}, false
		}
		cur = found
	}
	if cur == "0" {
		return Node{FID: "0", Dir: true}, true
	}
	return s.snapshotNodeLocked(s.nodes[cur]), true
}

func (s *Server) PreCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preCount
}
func (s *Server) FinishCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finishCnt
}
func (s *Server) CommitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitCnt
}
func (s *Server) AuthMetas() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.authMetas...)
}
func (s *Server) LastCommitXML() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCommitXML
}

// Requests returns a snapshot of all requests received so far, in order.
func (s *Server) Requests() []ReceivedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ReceivedRequest, len(s.requests))
	for i, req := range s.requests {
		out[i] = ReceivedRequest{
			Method: req.Method, Path: req.Path, UserAgent: req.UserAgent,
			Query: req.Query,
		}
	}
	return out
}
func (s *Server) OSSCookieSeen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ossCookieSeen
}
func (s *Server) CDNCookieSeen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cdnCookieSeen
}
func (s *Server) CDNGetCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cdnGETs
}
func (s *Server) DownloadRequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.downloadCalls
}
func (s *Server) CDNNoStoreCacheControlSeen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cdnNoStoreSeen
}

// ---------------------------------------------------------------------------
// HTTP helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOK(w http.ResponseWriter, data any, metadata any) {
	writeJSON(w, http.StatusOK, envelope{Status: 200, Code: 0, Message: "ok", Data: data, Metadata: metadata})
}

func writeCodeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, http.StatusOK, envelope{Status: 200, Code: code, Message: message})
}

func writeAuthError(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, envelope{Status: 401, Code: 31001, Message: "login expired (mock)"})
}

func cookieMap(r *http.Request) map[string]string {
	out := make(map[string]string)
	for _, c := range r.Cookies() {
		out[c.Name] = c.Value
	}
	return out
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true})
}

func (s *Server) driveAuthorized(w http.ResponseWriter, r *http.Request, allowMissingPuus bool) bool {
	ck := cookieMap(r)
	if ck["__pus"] != "pus-"+s.ticket {
		writeAuthError(w)
		return false
	}
	if ck["__puus"] != "puus-"+s.ticket {
		if allowMissingPuus {
			s.setCookie(w, "__puus", "puus-"+s.ticket)
		} else {
			writeAuthError(w)
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Router

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, ReceivedRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), UserAgent: r.UserAgent(),
	})
	s.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/cas/ajax/getTokenForQrcodeLogin":
		s.handleQRToken(w, r)
	case p == "/cas/ajax/getServiceTicketByQrcodeToken":
		s.handleQRPoll(w, r)
	case p == "/account/info":
		s.handleAccountInfo(w, r)
	case p == "/account/info-step2":
		s.handleAccountStep2(w, r)
	case p == "/account/info-final":
		s.handleAccountFinal(w, r)
	case p == "/account/user_login_method_info":
		if cookieMap(r)["__pus"] != "pus-"+s.ticket {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "message": "not logged in"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": 200, "code": 0, "data": map[string]any{"methods": []string{"password", "qrcode"}}})
	case p == "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>mock</body></html>")
	case p == "/1/clouddrive/auth/pc/flush":
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if cookieMap(r)["__pus"] != "pus-"+s.ticket {
			writeAuthError(w)
			return
		}
		s.setCookie(w, "__puus", "puus-"+s.ticket)
		writeOK(w, map[string]any{}, nil)
	case p == "/1/clouddrive/file/sort":
		s.handleList(w, r)
	case p == "/1/clouddrive/file":
		s.handleCreateFolder(w, r)
	case p == "/1/clouddrive/file/rename":
		s.handleRename(w, r)
	case p == "/1/clouddrive/file/move":
		s.handleMove(w, r)
	case p == "/1/clouddrive/file/delete":
		s.handleDelete(w, r)
	case p == "/1/clouddrive/task":
		s.handleTask(w, r)
	case p == "/1/clouddrive/file/download":
		s.handleDownload(w, r)
	case p == "/1/clouddrive/file/upload/pre":
		s.handleUploadPre(w, r)
	case p == "/1/clouddrive/file/system_path":
		s.handleSystemPath(w, r)
	case p == "/1/clouddrive/offline/download/parse":
		s.handleOfflineParse(w, r)
	case p == "/1/clouddrive/offline/download/submit":
		s.handleOfflineSubmit(w, r)
	case p == "/1/clouddrive/offline/save_to/progress":
		s.handleOfflineProgress(w, r)
	case p == "/1/clouddrive/file/update/hash":
		s.handleUpdateHash(w, r)
	case p == "/1/clouddrive/file/upload/auth":
		s.handleUploadAuth(w, r)
	case p == "/1/clouddrive/file/upload/finish":
		s.handleUploadFinish(w, r)
	case strings.HasPrefix(p, "/test-bucket/"):
		s.handleOSS(w, r)
	case strings.HasPrefix(p, "/cdn/"):
		s.handleCDN(w, r, false)
	case strings.HasPrefix(p, "/cdn2/"):
		s.handleCDN(w, r, true)
	default:
		http.NotFound(w, r)
	}
}

// ---------------------------------------------------------------------------
// Login endpoints

func (s *Server) handleQRToken(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.casTokens++
	token := fmt.Sprintf("qr-token-%d", s.casTokens)
	s.mu.Unlock()
	ck := cookieMap(r)
	if ck["cookie_helper"] == "drop" {
		// Test hook: simulate a pre-existing cookie that the token response rotates.
	}
	s.setCookie(w, "_UP_SESSION", "up-"+token)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": qrWelcome, "message": "ok",
		"data": map[string]any{"members": map[string]any{"token": token}},
	})
}

func (s *Server) handleQRPoll(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if cookieMap(r)["_UP_SESSION"] == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": 50004000, "message": "missing _UP_SESSION cookie"})
		return
	}
	if q.Get("request_id") == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": 50004000, "message": "missing request_id"})
		return
	}
	s.mu.Lock()
	idx := s.pollIndex
	if idx >= len(s.pollSequence) {
		idx = len(s.pollSequence) - 1
	}
	status := int64(qrWait)
	if len(s.pollSequence) > 0 {
		status = s.pollSequence[idx]
	}
	if len(s.pollSequence) > 0 && s.pollIndex < len(s.pollSequence)-1 {
		s.pollIndex++
	}
	ticket := s.ticket
	token := fmt.Sprintf("qr-token-%d", s.casTokens)
	s.mu.Unlock()
	if q.Get("token") != token {
		writeJSON(w, http.StatusOK, map[string]any{"status": 50004000, "message": "token mismatch"})
		return
	}
	resp := map[string]any{"status": status, "message": ""}
	switch status {
	case qrWelcome:
		resp["data"] = map[string]any{"members": map[string]any{"service_ticket": ticket}}
	case qrWait:
		resp["message"] = "waiting"
	case qrScan:
		resp["message"] = "scanned"
	case qrExpire:
		resp["message"] = "expired"
	case qrCancel:
		resp["message"] = "canceled"
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) accountJSON() map[string]any {
	return map[string]any{"success": true, "data": map[string]any{"nickname": "测试用户", "uid": "10001"}}
}

func (s *Server) handleAccountInfo(w http.ResponseWriter, r *http.Request) {
	st := r.URL.Query().Get("st")
	if st == "" {
		if cookieMap(r)["__pus"] != "pus-"+s.ticket {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "code": 31001, "message": "not logged in"})
			return
		}
		writeJSON(w, http.StatusOK, s.accountJSON())
		return
	}
	if st != s.ticket {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "success": false, "message": "bad ticket"})
		return
	}
	s.setCookie(w, "__pus", "pus-"+s.ticket)
	s.setCookie(w, "__cookie_on_302", "present")
	w.Header().Set("Location", "/account/info-step2?st="+url.QueryEscape(st))
	w.WriteHeader(http.StatusFound)
}

func (s *Server) handleAccountStep2(w http.ResponseWriter, r *http.Request) {
	ck := cookieMap(r)
	if ck["__pus"] != "pus-"+s.ticket || ck["__cookie_on_302"] != "present" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "message": "missing cookie from first redirect"})
		return
	}
	s.setCookie(w, "ctoken", "ctoken-"+s.ticket)
	w.Header().Set("Location", "/account/info-final")
	w.WriteHeader(http.StatusFound)
}

func (s *Server) handleAccountFinal(w http.ResponseWriter, r *http.Request) {
	ck := cookieMap(r)
	if ck["__pus"] != "pus-"+s.ticket || ck["ctoken"] != "ctoken-"+s.ticket {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status": 401, "message": "missing cookie from earlier hop"})
		return
	}
	writeJSON(w, http.StatusOK, s.accountJSON())
}

// ---------------------------------------------------------------------------
// Drive listing and mutations

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, true) {
		return
	}
	q := r.URL.Query()
	parent := q.Get("pdir_fid")
	if parent == "" {
		parent = "0"
	}
	page, _ := strconv.Atoi(q.Get("_page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(q.Get("_size"))
	if size <= 0 {
		size = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.nodes[parent]
	if !ok || !p.Dir {
		writeCodeError(w, 14013, "parent folder not found")
		return
	}
	if s.pageCap > 0 && size > s.pageCap {
		size = s.pageCap
	}
	var all []*node
	for _, n := range s.nodes {
		if n.FID != "0" && n.PdirFID == parent {
			all = append(all, n)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].seq < all[j].seq })
	total := len(all)
	start := (page - 1) * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	items := make([]map[string]any, 0, end-start)
	for _, n := range all[start:end] {
		name := n.FileName
		if s.escapeHTML {
			name = html.EscapeString(name)
		}
		items = append(items, map[string]any{
			"fid": n.FID, "file_name": name, "pdir_fid": n.PdirFID, "size": n.Size,
			"dir": n.Dir, "file": !n.Dir, "md5": n.MD5, "sha1": n.SHA1, "updated_at": n.UpdatedAt,
		})
	}
	writeOK(w, map[string]any{"list": items}, map[string]any{"_total": total, "_count": len(items)})
}

type fidBody struct {
	PdirFID          string   `json:"pdir_fid"`
	FileName         string   `json:"file_name"`
	FID              string   `json:"fid"`
	Fids             []string `json:"fids"`
	Filelist         []string `json:"filelist"`
	SupportErrorCode []string `json:"support_error_code"`
	ToPdir           string   `json:"to_pdir_fid"`
	Action           int      `json:"action_type"`
}

func decodeBody(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(v)
}

func (s *Server) isDescendantLocked(candidate, ancestor string) bool {
	for cur := candidate; cur != "" && cur != "0"; {
		n, ok := s.nodes[cur]
		if !ok {
			return false
		}
		if n.PdirFID == ancestor {
			return true
		}
		cur = n.PdirFID
	}
	return false
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b fidBody
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.nodes[b.PdirFID]
	if !ok || !p.Dir {
		writeCodeError(w, 14013, "parent not found")
		return
	}
	for _, n := range s.nodes {
		if n.PdirFID == b.PdirFID && n.FileName == b.FileName {
			writeCodeError(w, 23008, "name already exists")
			return
		}
	}
	fid := s.nextFIDLocked()
	s.addNodeLocked(b.PdirFID, fid, b.FileName, true, nil)
	writeOK(w, map[string]any{"fid": fid}, nil)
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b fidBody
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[b.FID]
	if !ok || b.FID == "0" {
		writeCodeError(w, 14013, "not found")
		return
	}
	for _, other := range s.nodes {
		if other.FID != n.FID && other.PdirFID == n.PdirFID && other.FileName == b.FileName {
			writeCodeError(w, 23008, "name already exists")
			return
		}
	}
	n.FileName = b.FileName
	n.UpdatedAt = time.Now().UnixMilli()
	writeOK(w, map[string]any{}, nil)
}

func (s *Server) applyMoveLocked(fids []string, toPdir string) (int, string) {
	p, ok := s.nodes[toPdir]
	if !ok || !p.Dir {
		return 14013, "destination not found"
	}
	for _, fid := range fids {
		n, ok := s.nodes[fid]
		if !ok || fid == "0" {
			return 14013, "source not found"
		}
		if toPdir == fid || s.isDescendantLocked(toPdir, fid) {
			return 14000, "cannot move folder into itself"
		}
		for _, other := range s.nodes {
			if other.FID != fid && other.PdirFID == toPdir && other.FileName == n.FileName {
				return 23008, "name already exists in destination"
			}
		}
	}
	for _, fid := range fids {
		n := s.nodes[fid]
		if n.PdirFID != toPdir {
			old := n.PdirFID
			n.PdirFID = toPdir
			n.UpdatedAt = time.Now().UnixMilli()
			_ = old
		}
	}
	return 0, ""
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b fidBody
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	fids := b.Filelist
	if len(fids) == 0 {
		fids = b.Fids
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if code, msg := s.applyMoveLocked(fids, b.ToPdir); code != 0 {
		writeCodeError(w, code, msg)
		return
	}
	if s.asyncMutations {
		taskID := s.newTaskLocked(1, nil, func() {}) // action already applied
		writeOK(w, map[string]any{"task_id": taskID, "finish": false}, nil)
		return
	}
	writeOK(w, map[string]any{"finish": true}, nil)
}

func (s *Server) deleteLocked(fid string) {
	n, ok := s.nodes[fid]
	if !ok || fid == "0" {
		return
	}
	for _, child := range s.nodes {
		if child.PdirFID == fid {
			s.deleteLocked(child.FID)
		}
	}
	_ = n
	delete(s.nodes, fid)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b fidBody
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	fids := b.Filelist
	if len(fids) == 0 {
		fids = b.Fids
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asyncMutations {
		batch := append([]string(nil), fids...)
		taskID := s.newTaskLocked(1, nil, func() {
			for _, fid := range batch {
				s.deleteLocked(fid)
			}
		})
		writeOK(w, map[string]any{"task_id": taskID, "finish": false}, nil)
		return
	}
	for _, fid := range fids {
		s.deleteLocked(fid)
	}
	writeOK(w, map[string]any{"finish": true}, nil)
}

func (s *Server) newTaskLocked(pollsLeft int, result map[string]any, action func()) string {
	s.nextTask++
	id := fmt.Sprintf("task-%d", s.nextTask)
	s.tasks[id] = &mockTask{pollsLeft: pollsLeft, result: result, action: action}
	return id
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request) {
	if !s.driveAuthorized(w, r, false) {
		return
	}
	id := r.URL.Query().Get("task_id")
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		writeCodeError(w, 14013, "task not found")
		return
	}
	if t.pollsLeft > 0 {
		t.pollsLeft--
		writeOK(w, map[string]any{"status": 1, "finish": false, "task_id": id}, nil)
		return
	}
	if !t.done {
		if t.action != nil {
			t.action()
		}
		t.done = true
	}
	data := map[string]any{"status": 2, "finish": true, "task_id": id}
	for k, v := range t.result {
		data[k] = v
	}
	writeOK(w, data, nil)
}

// ---------------------------------------------------------------------------
// Download CDN

func (s *Server) cdnURLLocked(fid string) string {
	v := s.cdnVersion[fid]
	if v == 0 {
		v = 1
		s.cdnVersion[fid] = v
	}
	return fmt.Sprintf("%s/cdn/%s?sig=%d", s.URL, url.PathEscape(fid), v)
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b fidBody
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	if len(b.Fids) != 1 {
		writeCodeError(w, 14000, "mock supports one fid per download request")
		return
	}
	fid := b.Fids[0]
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[fid]
	if !ok {
		writeCodeError(w, 14013, "file not found")
		return
	}
	s.downloadCalls++
	if s.downloadFailure != 0 {
		writeJSON(w, http.StatusBadRequest, envelope{Status: 400, Code: s.downloadFailure, Message: s.downloadFailMsg})
		return
	}
	if s.downloadGateSize > 0 && n.Size >= s.downloadGateSize {
		officialUA := strings.Contains(r.Header.Get("User-Agent"), "quark-cloud-drive/")
		supported := false
		for _, code := range b.SupportErrorCode {
			if code == "41060" {
				supported = true
				break
			}
		}
		if !officialUA || !supported {
			writeJSON(w, http.StatusBadRequest, envelope{Status: 400, Code: 23018, Message: "download file size limit[" + fid + "]"})
			return
		}
	}
	link := s.cdnURLLocked(fid)
	if s.asyncDownload {
		var result map[string]any
		if s.nestDownload {
			result = map[string]any{"task_resp": map[string]any{"data": []map[string]any{{"fid": fid, "download_url": link, "size": n.Size}}}}
		} else {
			result = map[string]any{"download_url": link, "size": n.Size}
		}
		taskID := s.newTaskLocked(1, result, nil)
		writeOK(w, map[string]any{"task_id": taskID, "finish": false}, nil)
		return
	}
	writeOK(w, []map[string]any{{"fid": fid, "download_url": link, "size": n.Size, "md5": n.MD5}}, nil)
}

func (s *Server) handleCDN(w http.ResponseWriter, r *http.Request, secondHop bool) {
	if r.Method != http.MethodGet {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var fid string
	if secondHop {
		fid = strings.TrimPrefix(r.URL.Path, "/cdn2/")
	} else {
		fid = strings.TrimPrefix(r.URL.Path, "/cdn/")
	}
	s.mu.Lock()
	s.cdnGETs++
	if r.Header.Get("Cookie") != "" {
		s.cdnCookieSeen = true
	}
	if r.Header.Get("Cache-Control") == "no-store, no-cache, must-revalidate, proxy-revalidate, max-age=0" {
		s.cdnNoStoreSeen = true
	}
	requireCookie := s.requireCDNCookie
	failStatus := s.cdnFailStatus
	version := s.cdnVersion[fid]
	if version == 0 {
		version = 1
	}
	redirect := s.cdnRedirect && !secondHop
	ignoreRange := s.ignoreRange
	var data []byte
	n, ok := s.nodes[fid]
	if ok {
		data = append([]byte(nil), n.Data...)
	}
	s.mu.Unlock()

	if requireCookie && r.Header.Get("Cookie") == "" {
		http.Error(w, "cookie required", http.StatusPreconditionFailed)
		return
	}
	if failStatus != 0 {
		http.Error(w, "injected CDN failure", failStatus)
		return
	}
	sig, _ := strconv.Atoi(r.URL.Query().Get("sig"))
	if !ok || n.Dir {
		http.NotFound(w, r)
		return
	}
	if sig != version {
		http.Error(w, "link expired", http.StatusForbidden)
		return
	}
	if redirect {
		http.Redirect(w, r, fmt.Sprintf("%s/cdn2/%s?sig=%d", s.URL, url.PathEscape(fid), version), http.StatusFound)
		return
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "application/octet-stream")
	size := int64(len(data))
	rangeHeader := r.Header.Get("Range")
	if ignoreRange || rangeHeader == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}
	if !strings.HasPrefix(rangeHeader, "bytes=") {
		http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	spec := strings.TrimPrefix(rangeHeader, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	start, err1 := strconv.ParseInt(parts[0], 10, 64)
	if err1 != nil || start < 0 || start >= size {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	end := size - 1
	if parts[1] != "" {
		parsed, err2 := strconv.ParseInt(parts[1], 10, 64)
		if err2 != nil {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if parsed < end {
			end = parsed
		}
	}
	if end < start {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	length := end - start + 1
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(http.StatusPartialContent)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data[start : end+1])
	}
}

// ---------------------------------------------------------------------------
// Upload: pre / hash / auth / OSS / finish

func (s *Server) nextFIDForUploadLocked() string {
	for {
		s.nextTask++
		fid := fmt.Sprintf("fid-%d", s.nextTask)
		if _, exists := s.nodes[fid]; !exists {
			return fid
		}
	}
}

func (s *Server) handleUploadPre(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b struct {
		FileName   string `json:"file_name"`
		PdirFID    string `json:"pdir_fid"`
		FormatType string `json:"format_type"`
		Size       int64  `json:"size"`
		LUpdatedAt int64  `json:"l_updated_at"`
	}
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.nodes[b.PdirFID]
	if !ok || !p.Dir {
		writeCodeError(w, 14013, "parent not found")
		return
	}
	if b.FileName == "" || b.FormatType == "" {
		writeCodeError(w, 14000, "missing file_name or format_type")
		return
	}
	s.preCount++
	s.nextTask++
	n := s.nextTask
	taskID := fmt.Sprintf("upload-task-%d", n)
	fid := fmt.Sprintf("fid-%d", n)
	sess := &uploadSession{
		TaskID: taskID, FID: fid, ParentFID: b.PdirFID, FileName: b.FileName,
		ObjKey: "quarkdav-test-objects/" + taskID + "/" + b.FileName, UploadID: "upload-" + taskID,
		FormatType: b.FormatType, LUpdatedAt: b.LUpdatedAt, Size: b.Size,
		AuthInfoRaw: append(json.RawMessage(nil), s.authInfoRaw...), CallbackRaw: append(json.RawMessage(nil), s.callbackRaw...),
		Parts: make(map[int][]byte), PartETags: make(map[int]string),
	}
	s.sessions[taskID] = sess
	writeOK(w, map[string]any{
		"task_id": taskID, "fid": fid, "upload_id": sess.UploadID, "obj_key": sess.ObjKey,
		"upload_url": s.URL, "bucket": bucket, "auth_info": sess.AuthInfoRaw, "callback": sess.CallbackRaw,
		"format_type": sess.FormatType, "finish": false,
	}, map[string]any{"part_size": s.partSize})
}

func (s *Server) handleUpdateHash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b struct {
		TaskID string `json:"task_id"`
		MD5    string `json:"md5"`
		SHA1   string `json:"sha1"`
	}
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[b.TaskID]
	if !ok {
		writeCodeError(w, 14013, "upload task not found")
		return
	}
	data, rapid := s.rapidData[strings.ToLower(b.MD5)]
	if !rapid {
		writeOK(w, map[string]any{"finish": false}, nil)
		return
	}
	p := s.nodes[sess.ParentFID]
	if p == nil || !p.Dir {
		writeCodeError(w, 14013, "parent not found")
		return
	}
	s.addNodeLocked(sess.ParentFID, sess.FID, sess.FileName, false, data)
	sess.Data = append([]byte(nil), data...)
	sess.Finished = true
	writeOK(w, map[string]any{"finish": true, "fid": sess.FID}, nil)
}

func (s *Server) handleUploadAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b struct {
		TaskID   string          `json:"task_id"`
		AuthInfo json.RawMessage `json:"auth_info"`
		AuthMeta string          `json:"auth_meta"`
	}
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[b.TaskID]
	if !ok {
		writeCodeError(w, 14013, "upload task not found")
		return
	}
	trimmed := strings.TrimSpace(string(b.AuthInfo))
	if trimmed == "" || trimmed == "null" {
		writeCodeError(w, 14000, "missing auth_info")
		return
	}
	if s.failAuth {
		writeCodeError(w, 50000, "mock upload/auth failure")
		return
	}
	s.nextAuth++
	key := fmt.Sprintf("mock-auth-key-%d", s.nextAuth)
	s.issued[key] = &issuedAuth{TaskID: sess.TaskID, AuthMeta: b.AuthMeta}
	s.authMetas = append(s.authMetas, b.AuthMeta)
	writeOK(w, map[string]any{"auth_key": key}, nil)
}

func (s *Server) handleUploadFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b struct {
		ObjKey string `json:"obj_key"`
		TaskID string `json:"task_id"`
	}
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[b.TaskID]
	if !ok || b.ObjKey != sess.ObjKey {
		writeCodeError(w, 14013, "upload task not found")
		return
	}
	if s.failFinish {
		writeCodeError(w, 50000, "mock upload/finish failure")
		return
	}
	s.finishCnt++
	if sess.Finished {
		writeOK(w, map[string]any{"fid": sess.FID}, nil)
		return
	}
	if !sess.Committed {
		writeCodeError(w, 50000, "upload not committed")
		return
	}
	if p := s.nodes[sess.ParentFID]; p == nil || !p.Dir {
		writeCodeError(w, 14013, "parent not found")
		return
	}
	s.addNodeLocked(sess.ParentFID, sess.FID, sess.FileName, false, sess.Data)
	sess.Finished = true
	writeOK(w, map[string]any{"fid": sess.FID}, nil)
}

func xmlError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?><Error><Code>%s</Code><Message>%s</Message></Error>", code, message)
}

// handleSystemPath emulates /1/clouddrive/file/system_path for the two
// official scenes the tests use: offline_bt ("来自：BT磁力链下载") and offline
// ("来自：云收藏"). Folders are created lazily once and reused thereafter.
func (s *Server) handleSystemPath(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	var b struct {
		Scene string `json:"scene"`
	}
	if err := decodeBody(r, &b); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	names := map[string]string{"offline_bt": "来自：BT磁力链下载", "offline": "来自：云收藏"}
	name, ok := names[b.Scene]
	if !ok {
		writeCodeError(w, 14000, "unknown scene")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var fid string
	for _, n := range s.nodes {
		if n.FileName == name && n.Dir && n.PdirFID == "0" {
			fid = n.FID
			break
		}
	}
	if fid == "" {
		fid = s.nextFIDLocked()
		s.addNodeLocked("0", fid, name, true, nil)
	}
	writeOK(w, map[string]any{"path_files": []map[string]any{
		{"fid": "0", "file_name": "全部文件"},
		{"fid": fid, "file_name": name},
	}}, nil)
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// decodeOfflineBody decodes an offline-endpoint request body. The SDK sends
// WSG frames: base64(be16(0x3714) || AES-128-CBC-PKCS7(json)) with the key
// derived from the production seed. Plaintext JSON is also accepted so the
// mock can be driven by hand.
func decodeOfflineBody(r *http.Request) (map[string]any, error) {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") {
		var b map[string]any
		return b, json.Unmarshal(raw, &b)
	}
	enc, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil || len(enc) < 18 || (len(enc)-2)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid WSG frame")
	}
	if binary.BigEndian.Uint16(enc[:2]) != 0x3714 {
		return nil, fmt.Errorf("unexpected WSG key number")
	}
	sum := md5.Sum([]byte("64b6dab569294b3e99ad04e140b66302"))
	key := []byte(hex.EncodeToString(sum[:]))[:16]
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(enc)-2)
	cipher.NewCBCDecrypter(block, key).CryptBlocks(plain, enc[2:])
	if len(plain) == 0 {
		return nil, fmt.Errorf("empty WSG plaintext")
	}
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, fmt.Errorf("bad WSG padding")
	}
	plain = plain[:len(plain)-pad]
	var b map[string]any
	return b, json.Unmarshal(plain, &b)
}

// ---- Offline / magnet endpoints (WSG bodies are accepted as plaintext JSON) ----

// handleOfflineParse emulates /1/clouddrive/offline/download/parse. The first
// request (no token) returns a short-lived parse token; a follow-up carrying
// that token reports finished=true with a real file named movie.mkv (123456
// bytes) plus the torrent title used by the tests.
func (s *Server) handleOfflineParse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	if r.Header.Get("X-U-Content-Encoding") != "wg" {
		writeCodeError(w, 14000, "missing wg content encoding")
		return
	}
	b, err := decodeOfflineBody(r)
	if err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	magnet, _ := b["url"].(string)
	if magnet == "" || !strings.Contains(strings.ToLower(magnet), "xt=") {
		writeCodeError(w, 14000, "invalid magnet")
		return
	}
	s.mu.Lock()
	s.offlineParseCalls++
	s.mu.Unlock()
	token := "parse-token"
	if tok, _ := b["token"].(string); tok == "" {
		writeOK(w, map[string]any{"token": token, "finished": false, "files": []any{}}, map[string]any{"tq_gap": 10})
		return
	}
	writeOK(w, map[string]any{
		"token": token, "finished": true, "title": "movie.mkv", "total_size": 123456,
		"files": []map[string]any{{"file_no": 0, "file_name": "movie.mkv", "size": 123456, "format_type": "video/x-matroska"}},
	}, map[string]any{"tq_gap": 10})
}

// handleOfflineSubmit emulates /1/clouddrive/offline/download/submit. The
// requested pdir_fid must be an existing folder (the BT folder); the cloud
// creates a torrent sub-folder named after the torrent inside it holding the
// real file, and returns {task_id, dir_fid, finished:true, files:[...]}. The
// task is then completed by handleOfflineProgress.
func (s *Server) handleOfflineSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	if r.Header.Get("X-U-Content-Encoding") != "wg" {
		writeCodeError(w, 14000, "missing wg content encoding")
		return
	}
	b, err := decodeOfflineBody(r)
	if err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	token, _ := b["token"].(string)
	pdir, _ := b["pdir_fid"].(string)
	if token != "parse-token" {
		writeCodeError(w, 14000, "invalid token")
		return
	}
	if pdir == "" {
		writeCodeError(w, 14000, "missing pdir_fid")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, ok := s.nodes[pdir]
	if !ok || !parent.Dir {
		writeCodeError(w, 14013, "parent not found")
		return
	}
	s.offlineSubmitCalls++
	// Create the torrent sub-folder + the real file inside it.
	torrentDir := s.nextFIDLocked()
	s.addNodeLocked(pdir, torrentDir, "movie.mkv", true, nil)
	fileFID := s.nextFIDLocked()
	fileData := []byte("real torrent payload")
	s.addNodeLocked(torrentDir, fileFID, "movie.mkv", false, fileData)
	s.offlineTaskID = "offline-task"
	s.offlineTaskPoll = 0
	writeOK(w, map[string]any{
		"token": token, "task_id": s.offlineTaskID, "dir_fid": torrentDir, "finished": true,
		"files": []map[string]any{{"file_no": 0, "file_name": "movie.mkv", "size": len(fileData), "format_type": "video/x-matroska"}},
	}, nil)
}

// handleOfflineProgress emulates /1/clouddrive/offline/save_to/progress.
func (s *Server) handleOfflineProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if !s.driveAuthorized(w, r, false) {
		return
	}
	if _, err := decodeOfflineBody(r); err != nil {
		writeCodeError(w, 14000, "bad body")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offlineTaskPoll++
	status, progress := 0, 0
	if s.offlineTaskPoll >= 2 {
		status, progress = 2, 1000
	} else {
		progress = 500
	}
	writeOK(w, map[string]any{
		"list": []map[string]any{{"task_id": s.offlineTaskID, "status": status, "progress": progress, "pdir_fid": ""}},
	}, nil)
}

func (s *Server) handleOSS(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Cookie") != "" {
		s.mu.Lock()
		s.ossCookieSeen = true
		s.mu.Unlock()
	}
	escapedKey := strings.TrimPrefix(r.URL.EscapedPath(), "/"+bucket+"/")
	objKey, err := url.PathUnescape(escapedKey)
	if err != nil || objKey == "" {
		xmlError(w, http.StatusBadRequest, "InvalidURI", "bad object key")
		return
	}
	q := r.URL.Query()
	uploadID := q.Get("uploadId")
	s.mu.Lock()
	defer s.mu.Unlock()
	var sess *uploadSession
	for _, candidate := range s.sessions {
		if candidate.UploadID == uploadID {
			sess = candidate
			break
		}
	}
	if sess == nil {
		xmlError(w, http.StatusNotFound, "NoSuchUpload", "upload not found")
		return
	}
	if objKey != sess.ObjKey {
		xmlError(w, http.StatusNotFound, "NoSuchKey", "object key mismatch")
		return
	}
	authKey := r.Header.Get("Authorization")
	issued, ok := s.issued[authKey]
	if !ok || issued.Used {
		xmlError(w, http.StatusForbidden, "InvalidAccessKeyId", "unknown or reused auth key")
		return
	}
	if issued.TaskID != sess.TaskID {
		xmlError(w, http.StatusForbidden, "AccessDenied", "auth key belongs to another task")
		return
	}
	date := r.Header.Get("X-Oss-Date")
	ua := r.Header.Get("X-Oss-User-Agent")
	if date == "" || ua == "" {
		xmlError(w, http.StatusForbidden, "AccessDenied", "missing x-oss headers")
		return
	}
	resource := "/" + bucket + "/" + objKey
	switch r.Method {
	case http.MethodPut:
		partStr := q.Get("partNumber")
		part, err := strconv.Atoi(partStr)
		if err != nil || part < 1 {
			xmlError(w, http.StatusBadRequest, "InvalidArgument", "bad partNumber")
			return
		}
		contentType := r.Header.Get("Content-Type")
		if contentType != sess.FormatType {
			xmlError(w, http.StatusForbidden, "SignatureDoesNotMatch", "content type differs from pre format_type")
			return
		}
		expected := fmt.Sprintf("PUT\n\n%s\n%s\nx-oss-date:%s\nx-oss-user-agent:%s\n%s?partNumber=%d&uploadId=%s",
			contentType, date, date, ua, resource, part, uploadID)
		if issued.AuthMeta != expected {
			xmlError(w, http.StatusForbidden, "SignatureDoesNotMatch", "part auth_meta mismatch")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 128<<20))
		if err != nil {
			xmlError(w, http.StatusBadRequest, "IncompleteBody", "could not read part")
			return
		}
		issued.Used = true
		if s.failUploadName != "" && sess.FileName == s.failUploadName {
			xmlError(w, http.StatusInternalServerError, "InternalError", "mock injected part failure")
			return
		}
		sum := md5.Sum(body)
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		sess.Parts[part] = body
		sess.PartETags[part] = etag
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodPost:
		contentMD5 := r.Header.Get("Content-MD5")
		contentType := r.Header.Get("Content-Type")
		callback := r.Header.Get("X-Oss-Callback")
		expected := fmt.Sprintf("POST\n%s\n%s\n%s\n", contentMD5, contentType, date)
		if callback != "" {
			expected += "x-oss-callback:" + callback + "\n"
		}
		expected += "x-oss-date:" + date + "\n"
		expected += "x-oss-user-agent:" + ua + "\n" + resource + "?uploadId=" + uploadID
		if issued.AuthMeta != expected {
			xmlError(w, http.StatusForbidden, "SignatureDoesNotMatch", "commit auth_meta mismatch")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			xmlError(w, http.StatusBadRequest, "IncompleteBody", "could not read commit body")
			return
		}
		sum := md5.Sum(body)
		if contentMD5 != base64.StdEncoding.EncodeToString(sum[:]) {
			xmlError(w, http.StatusBadRequest, "BadDigest", "Content-MD5 mismatch")
			return
		}
		cbTrim := strings.TrimSpace(string(sess.CallbackRaw))
		hasCallback := cbTrim != "" && cbTrim != "null" && cbTrim != "{}" && cbTrim != `""`
		if hasCallback {
			if callback == "" {
				xmlError(w, http.StatusForbidden, "MissingSecurityHeader", "x-oss-callback missing")
				return
			}
			decoded, err := base64.StdEncoding.DecodeString(callback)
			if err != nil || string(decoded) != cbTrim {
				xmlError(w, http.StatusForbidden, "AccessDenied", "x-oss-callback mismatch")
				return
			}
		} else if callback != "" {
			xmlError(w, http.StatusForbidden, "AccessDenied", "unexpected x-oss-callback")
			return
		}
		var doc struct {
			Parts []struct {
				PartNumber int    `xml:"PartNumber"`
				ETag       string `xml:"ETag"`
			} `xml:"Part"`
		}
		if err := xml.Unmarshal(body, &doc); err != nil || len(doc.Parts) == 0 {
			xmlError(w, http.StatusBadRequest, "MalformedXML", "bad CompleteMultipartUpload XML")
			return
		}
		nums := make([]int, 0, len(doc.Parts))
		for _, p := range doc.Parts {
			nums = append(nums, p.PartNumber)
		}
		sort.Ints(nums)
		var assembled []byte
		for i, num := range nums {
			if num != i+1 {
				xmlError(w, http.StatusBadRequest, "InvalidPart", "part numbers must be contiguous from 1")
				return
			}
			data, exists := sess.Parts[num]
			if !exists || sess.PartETags[num] == "" {
				xmlError(w, http.StatusBadRequest, "InvalidPart", "part was not uploaded")
				return
			}
			found := false
			for _, p := range doc.Parts {
				if p.PartNumber == num {
					if p.ETag != sess.PartETags[num] {
						xmlError(w, http.StatusBadRequest, "InvalidPart", "part ETag mismatch")
						return
					}
					found = true
				}
			}
			if !found {
				xmlError(w, http.StatusBadRequest, "InvalidPart", "part missing from XML")
				return
			}
			assembled = append(assembled, data...)
		}
		if sess.Size != int64(len(assembled)) {
			xmlError(w, http.StatusBadRequest, "InvalidPart", "assembled size differs from pre size")
			return
		}
		issued.Used = true
		sess.Data = assembled
		sess.Committed = true
		s.commitCnt++
		s.lastCommitXML = string(body)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?><CompleteMultipartUploadResult><Bucket>"+bucket+"</Bucket><Key>"+xmlEscape(objKey)+"</Key><ETag>\"mock-multipart-etag\"</ETag></CompleteMultipartUploadResult>")
	default:
		xmlError(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "unsupported OSS method")
	}
}
