package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Magnet / BT transfer endpoints recovered from the official Windows desktop
// renderer (index.js modules 476193, 962684 and the parse-resource window).
//
// A magnet link is resolved to its real files by the cloud:
//
//	POST /1/clouddrive/offline/download/parse?api_ver=2   (WSG body)
//	    -> {token, finished, title, total_size, files:[{file_no,file_name,size,...}]}
//	POST /1/clouddrive/offline/download/submit             (WSG body)
//	    -> {task_id, dir_fid, finished, files:[...]}
//	POST /1/clouddrive/offline/save_to/progress?api_ver=3  (WSG body)
//	    -> {list:[{task_id,status,progress,...}]}   status 2 = finished, 3 = failed
//
// The cloud creates a sub-folder named after the torrent inside the target
// directory (for magnets: the "来自：BT磁力链下载" folder, scene offline_bt) and
// saves the torrent's actual files there. No text file is uploaded.
const (
	offlineParseModeMagnet    = 0 // ParseMode.INSIDE_BT
	offlineConflictMode       = 4 // rename / keep both
	offlineParseTimeout       = 60 * time.Second
	offlineParsePollEvery     = 600 * time.Millisecond
	offlineProgressPollEvery  = time.Second
	offlineProgressMaxPolls   = 3600
	offlineProgressAPIVersion = "3"
)

// decodeWSGResponse decrypts a WSG-wrapped JSON response. The official
// quarkBizPrivate.encryptOrDecrypt primitive is base64(be16(number) ||
// AES-CBC-PKCS7(json)). If the body is already plaintext JSON it is returned
// unchanged so mixed-encoding gateways keep working.
func decodeWSGResponse(raw []byte) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return raw, nil
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return []byte(trimmed), nil
	}
	trimmed = strings.Trim(trimmed, `"`)
	if n, plain, err := nativeWSGDecryptBase64(trimmed); err == nil && n == nativeWSGNumber {
		return plain, nil
	}
	return nil, errors.New("wsg: invalid encrypted response")
}

// OfflineParse is one parse attempt's result. Finished=false means the cloud
// is still resolving the magnet's metadata; call ParseOfflineMagnet again with
// the same Token to continue polling.
type OfflineParse struct {
	Token      string        `json:"token"`
	Finished   bool          `json:"finished"`
	ReqBlocked bool          `json:"req_blocked"`
	TaskID     string        `json:"task_id"`
	Title      string        `json:"title"`
	Total      int64         `json:"total_size"`
	Files      []OfflineFile `json:"files"`
	File       *OfflineFile  `json:"file_info,omitempty"`
	// GapMS is the server-suggested poll interval from metadata.tq_gap.
	GapMS int `json:"-"`
}

// OfflineFile is one real file inside a parsed magnet. FileNo is the index the
// submit endpoint expects in selected_files. FileType mirrors the official
// parse-resource FileItem subset (format_type in the wire response).
type OfflineFile struct {
	FileNo     int    `json:"file_no"`
	FileType   string `json:"file_type"`
	FID        string `json:"fid"`
	PdirFID    string `json:"pdir_fid"`
	FileName   string `json:"file_name"`
	Size       int64  `json:"size"`
	Path       string `json:"path"`
	Torrent    string `json:"torrent_name"`
	FormatType string `json:"format_type"`
	Selected   bool   `json:"-"`
}

// OfflineSubmit is the task returned after submitting the selected files.
// DirFID is the new server-side folder that holds the torrent's files (it is
// named after the torrent and lives inside the requested pdir). Finished in
// this response is only an optimistic flag; real completion comes from
// WaitOfflineTask.
type OfflineSubmit struct {
	TaskID     string        `json:"task_id"`
	Finished   bool          `json:"finished"`
	ReqBlocked bool          `json:"req_blocked"`
	Token      string        `json:"token"`
	DirFID     string        `json:"dir_fid,omitempty"`
	Files      []OfflineFile `json:"files,omitempty"`
}

// OfflineProgress is one poll of /offline/save_to/progress. Status follows the
// official renderer: 0/1 running, 2 finished, 3 failed, 4 canceled. Progress
// is 0..1000.
type OfflineProgress struct {
	TaskID     string `json:"task_id"`
	Status     int    `json:"status"`
	Progress   int    `json:"progress"`
	Finished   bool   `json:"finished"`
	ReqBlocked bool   `json:"req_blocked"`
	ErrorCode  int    `json:"error_code"`
	ErrorMsg   string `json:"error_msg"`
	FileName   string `json:"file_name"`
	DirFID     string `json:"pdir_fid"`
}

// OfflineSaveResult bundles the handles returned after a successful
// parse -> submit -> wait chain.
type OfflineSaveResult struct {
	Parse  *OfflineParse
	Submit *OfflineSubmit
	Final  *OfflineProgress
}

var (
	magnetInfoHashRE = regexp.MustCompile(`(?i)^(?:stream-)?magnet:\?`)
	// ErrOfflineBlocked means the cloud refused the parse/submit request
	// (envelope code 0 but data.req_blocked=true).
	ErrOfflineBlocked = errors.New("quark: offline task rejected by server")
	// ErrOfflineNoFiles means the parse finished without any usable file.
	ErrOfflineNoFiles = errors.New("quark: magnet has no parsed files")
)

// ExtractMagnetLink pulls the magnet URI out of arbitrary clipboard text.
// Each whitespace-separated field is tried; embedded links after a prefix are
// accepted when they carry an xt= parameter.
func ExtractMagnetLink(text string) string {
	for _, field := range strings.Fields(text) {
		if magnetInfoHashRE.MatchString(field) {
			if IsMagnet(field) {
				return field
			}
			continue
		}
		lower := strings.ToLower(field)
		if i := strings.Index(lower, "magnet:?"); i > 0 {
			token := field[i:]
			if IsMagnet(token) {
				return token
			}
		}
	}
	return ""
}

// IsMagnet reports whether s is a magnet URI carrying an xt= (exact topic)
// parameter, which the offline parser needs to resolve metadata.
func IsMagnet(s string) bool {
	s = strings.TrimSpace(s)
	if !magnetInfoHashRE.MatchString(s) {
		return false
	}
	return strings.Contains(strings.ToLower(s), "xt=")
}

// MagnetDisplayName derives a human title for a magnet link from its dn=
// parameter, or the info hash when dn is absent. It is only used for display
// and request titles; the real file names come from the cloud parse result.
func MagnetDisplayName(magnet string) string {
	if m := regexp.MustCompile(`(?i)[?&]dn=([^&#]+)`).FindStringSubmatch(magnet); len(m) == 2 {
		if dec, err := url.QueryUnescape(m[1]); err == nil && strings.TrimSpace(dec) != "" {
			return strings.TrimSpace(dec)
		}
	}
	lower := strings.ToLower(magnet)
	if i := strings.Index(lower, "btih:"); i >= 0 {
		raw := magnet[i+5:]
		if j := strings.IndexAny(raw, "&"); j >= 0 {
			raw = raw[:j]
		}
		if raw != "" {
			return raw
		}
	}
	return "magnet"
}

// ParseOfflineMagnet starts or continues resolving a magnet link's metadata.
// Call once without token, then repeatedly with the returned Token until
// Finished is true. It mirrors the official renderer's download/parse call.
func (c *Client) ParseOfflineMagnet(ctx context.Context, link string, token string) (*OfflineParse, error) {
	link = strings.TrimSpace(link)
	if !IsMagnet(link) {
		return nil, fmt.Errorf("%w: 仅支持 magnet:? 链接", ErrOfflineInvalidLink)
	}
	payload := map[string]any{
		"url":                     link,
		"title":                   MagnetDisplayName(link),
		"parse_mode":              offlineParseModeMagnet,
		"conflict_mode":           offlineConflictMode,
		"auto_download":           false,
		"entry":                   "download",
		"cookie":                  "",
		"referer":                 "",
		"page_url":                "",
		"req_info":                map[string]any{"method": "", "body": "", "is_multipart": false},
		"support_smooth_progress": 1,
		"support_v2_play":         true,
	}
	if token != "" {
		payload["token"] = token
	}
	env, err := c.doJSONWSG(ctx, http.MethodPost, "/1/clouddrive/offline/download/parse", url.Values{"api_ver": {"2"}}, payload)
	if err != nil {
		return nil, err
	}
	var out OfflineParse
	if len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, &out); err != nil {
			return nil, fmt.Errorf("decode offline parse: %w", err)
		}
	}
	if out.TaskID == "" {
		out.TaskID = jsonString(env.Data, "task_id")
	}
	if out.Title == "" && len(out.Files) > 0 {
		out.Title = out.Files[0].FileName
	}
	if out.Total == 0 {
		var total int64
		for _, f := range out.Files {
			total += f.Size
		}
		if total > 0 {
			out.Total = total
		}
	}
	var meta struct {
		TqGap int `json:"tq_gap"`
	}
	if len(env.Metadata) > 0 {
		_ = json.Unmarshal(env.Metadata, &meta)
	}
	out.GapMS = meta.TqGap
	if out.ReqBlocked {
		return &out, ErrOfflineBlocked
	}
	return &out, nil
}

// ParseOfflineMagnetFull polls the parse endpoint (every ~600ms up to 60s, as
// the official renderer does) until the cloud reports finished=true with the
// torrent's file list.
func (c *Client) ParseOfflineMagnetFull(ctx context.Context, link string) (*OfflineParse, error) {
	first, err := c.ParseOfflineMagnet(ctx, link, "")
	if err != nil {
		return nil, err
	}
	if first.Finished {
		return first, nil
	}
	token := first.Token
	if token == "" {
		return nil, errors.New("offline parse returned no token")
	}
	deadline := time.Now().Add(offlineParseTimeout)
	interval := offlineParsePollEvery
	if first.GapMS > 0 && time.Duration(first.GapMS)*time.Millisecond < 2*time.Second {
		interval = time.Duration(first.GapMS) * time.Millisecond
	}
	for {
		if err := sleepWithContext(ctx, interval); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, ErrOfflineTimeout
		}
		next, err := c.ParseOfflineMagnet(ctx, link, token)
		if err != nil {
			return nil, err
		}
		if next.GapMS > 0 {
			if d := time.Duration(next.GapMS) * time.Millisecond; d > 0 && d < 2*time.Second {
				interval = d
			}
		}
		if next.Finished {
			return next, nil
		}
	}
}

// SelectableFiles returns every parsed file the cloud can transfer. When the
// response only carries file_info (single-file torrents) it is normalized into
// a one-element slice.
func (p *OfflineParse) SelectableFiles() []OfflineFile {
	if p == nil {
		return nil
	}
	if len(p.Files) > 0 {
		return p.Files
	}
	if p.File != nil {
		return []OfflineFile{*p.File}
	}
	return nil
}

// FileNumbers returns the file_no list for the given parsed files.
func FileNumbers(files []OfflineFile) []int {
	nos := make([]int, 0, len(files))
	for _, f := range files {
		nos = append(nos, f.FileNo)
	}
	return nos
}

// SubmitOfflineMagnet asks the cloud to transfer the parsed torrent into
// pdirFID. selectedFiles are file_no values from the parse result; nil means
// "all parsed files" (file_no 0 when no list was supplied). The cloud creates
// a sub-folder named after the torrent inside pdirFID holding the real files.
func (c *Client) SubmitOfflineMagnet(ctx context.Context, token, pdirFID, title string, selectedFiles []int) (*OfflineSubmit, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("offline submit requires token")
	}
	if pdirFID == "" {
		pdirFID = rootFID
	}
	if len(selectedFiles) == 0 {
		selectedFiles = []int{0}
	}
	payload := map[string]any{
		"token":          token,
		"entry":          "download",
		"pdir_fid":       pdirFID,
		"auto_select":    true,
		"selected_files": selectedFiles,
		"parse_mode":     offlineParseModeMagnet,
	}
	if title != "" {
		payload["title"] = title
	}
	env, err := c.doJSONWSG(ctx, http.MethodPost, "/1/clouddrive/offline/download/submit", nil, payload)
	if err != nil {
		return nil, err
	}
	out := &OfflineSubmit{DirFID: pdirFID}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		out.TaskID = jsonString(env.Data, "task_id")
		out.Token = jsonString(env.Data, "token")
		if fid := jsonString(env.Data, "dir_fid"); fid != "" {
			out.DirFID = fid
		}
		if jsonBool(env.Data, "finished") {
			out.Finished = true
		}
		if jsonBool(env.Data, "req_blocked") {
			out.ReqBlocked = true
		}
		var probe struct {
			Files json.RawMessage `json:"files"`
		}
		if json.Unmarshal(env.Data, &probe) == nil && len(probe.Files) > 0 {
			var files []OfflineFile
			if json.Unmarshal(probe.Files, &files) == nil {
				out.Files = files
			}
		}
	}
	if out.ReqBlocked {
		return out, ErrOfflineBlocked
	}
	if out.TaskID == "" {
		return out, errors.New("offline submit returned no task_id")
	}
	return out, nil
}

// WaitOfflineTask polls /offline/save_to/progress?api_ver=3 until the submit
// task reaches a terminal status: 2 = finished, 3 = failed, 4 = canceled, or
// progress reaches 1000. onProgress is invoked for every poll.
func (c *Client) WaitOfflineTask(ctx context.Context, taskID string, onProgress func(OfflineProgress)) (*OfflineProgress, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, errors.New("offline wait requires task_id")
	}
	for queryTimes := 1; queryTimes <= offlineProgressMaxPolls; queryTimes++ {
		payload := map[string]any{
			"task_ids":        []string{taskID},
			"query_times":     queryTimes,
			"req_scene":       "poll_wait",
			"support_v2_play": true,
		}
		env, err := c.doJSONWSG(ctx, http.MethodPost, "/1/clouddrive/offline/save_to/progress",
			url.Values{"api_ver": {offlineProgressAPIVersion}}, payload)
		if err != nil {
			return nil, err
		}
		var list struct {
			List []OfflineProgress `json:"list"`
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			_ = json.Unmarshal(env.Data, &list)
		}
		if len(list.List) == 0 {
			if err := sleepWithContext(ctx, offlineProgressPollEvery); err != nil {
				return nil, err
			}
			continue
		}
		p := list.List[0]
		if p.TaskID == "" {
			p.TaskID = taskID
		}
		if onProgress != nil {
			onProgress(p)
		}
		if p.ReqBlocked {
			return &p, ErrOfflineBlocked
		}
		switch p.Status {
		case 2:
			return &p, nil
		case 3:
			msg := "磁力转存任务失败"
			if p.ErrorMsg != "" {
				msg = p.ErrorMsg
			}
			return &p, &APIError{Code: p.ErrorCode, Message: msg, Endpoint: "/1/clouddrive/offline/save_to/progress"}
		case 4:
			return &p, errors.New("磁力转存任务已取消")
		}
		if p.Progress >= 1000 {
			return &p, nil
		}
		if err := sleepWithContext(ctx, offlineProgressPollEvery); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("offline task %s did not finish after %d polls", taskID, offlineProgressMaxPolls)
}

// SaveToCloudDir looks up the official cloud system path for a scene
// ("offline_bt" for magnets, "offline" for plain links). It returns the
// directory FID and display name of the last path segment.
func (c *Client) SaveToCloudDir(ctx context.Context, scene string) (fid string, name string, err error) {
	if scene == "" {
		scene = "offline_bt"
	}
	payload := map[string]any{"scene": scene, "init": true}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/system_path", nil, payload)
	if err != nil {
		return "", "", err
	}
	var data struct {
		PathFiles []struct {
			FID      string `json:"fid"`
			FileName string `json:"file_name"`
		} `json:"path_files"`
	}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return "", "", fmt.Errorf("decode system_path: %w", err)
		}
	}
	if len(data.PathFiles) == 0 {
		return "", "", errors.New("system_path returned no folder")
	}
	last := data.PathFiles[len(data.PathFiles)-1]
	var names []string
	for _, f := range data.PathFiles {
		names = append(names, f.FileName)
	}
	return last.FID, strings.Join(names, "/"), nil
}

// SaveMagnetToCloud is the one-shot flow: parse the magnet, submit its real
// files into pdirFID (default: the official "来自：BT磁力链下载" folder, scene
// offline_bt), then poll until the cloud finishes copying them. onProgress is
// optional. No text file is uploaded and no local download happens.
func (c *Client) SaveMagnetToCloud(ctx context.Context, magnet, pdirFID string, onProgress func(OfflineProgress)) (*OfflineSaveResult, error) {
	if !IsMagnet(magnet) {
		return nil, fmt.Errorf("%w: 仅支持 magnet:? 链接", ErrOfflineInvalidLink)
	}
	parsed, err := c.ParseOfflineMagnetFull(ctx, magnet)
	if err != nil {
		return nil, err
	}
	files := parsed.SelectableFiles()
	if len(files) == 0 {
		return nil, ErrOfflineNoFiles
	}
	if pdirFID == "" {
		fid, _, dirErr := c.SaveToCloudDir(ctx, "offline_bt")
		if dirErr == nil && fid != "" {
			pdirFID = fid
		} else {
			pdirFID = rootFID
		}
	}
	sub, err := c.SubmitOfflineMagnet(ctx, parsed.Token, pdirFID, parsed.Title, FileNumbers(files))
	if err != nil {
		return &OfflineSaveResult{Parse: parsed, Submit: sub}, err
	}
	res := &OfflineSaveResult{Parse: parsed, Submit: sub}
	final, err := c.WaitOfflineTask(ctx, sub.TaskID, onProgress)
	res.Final = final
	if err != nil {
		return res, err
	}
	c.invalidateAll()
	return res, nil
}

// ---- small JSON helpers (shared by share.go too) ----

func jsonString(raw json.RawMessage, key string) string {
	return nativeDataString(raw, key)
}

func jsonBool(raw json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return false
	}
	v := m[key]
	if len(v) == 0 {
		return false
	}
	b := strings.Trim(string(v), `"`)
	parsed, err := strconv.ParseBool(b)
	if err == nil {
		return parsed
	}
	if n, err := strconv.Atoi(b); err == nil {
		return n != 0
	}
	return false
}
