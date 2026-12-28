package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Share-link protocol recovered from the official Windows desktop renderer
// 7.7.5.1119 (index.js modules 552932 "getAllShareByText", 502088/688221
// "fetchShareToken"/"getShareDetail" and 992787 "saveToMyCloudDriver"):
//
//	POST /1/clouddrive/share/sharepage/token   {pwd_id, passcode, support_visit_limit_private_share}
//	GET  /1/clouddrive/share/sharepage/detail  pwd_id, stoken, pdir_fid, _page, _size, ver=2 ...
//	POST /1/clouddrive/share/sharepage/save    {pwd_id, stoken, pdir_fid, fid_list, fid_token_list, to_pdir_fid}
//	GET  /1/clouddrive/task                    task_id, retry_index  (status 2=finish, 3=fail)
//
// Share page tokens (stoken, share_fid_token) are short-lived and bound to a
// single share; they are never logged or surfaced in error strings.

var shareURLRE = regexp.MustCompile(`https?://(?:[A-Za-z0-9-]+\.)*(?:pan\.quark\.cn|pan\.quarkcloud\.cn|pan\.quarkdisk\.cn)/[A-Za-z]{1,4}/[A-Za-z0-9_-]+[A-Za-z0-9_/?=&%+.#~:-]*`)
var sharePwdRE = regexp.MustCompile(`[?&#]pwd=([A-Za-z0-9]{4})`)
var shareExtractRE = regexp.MustCompile(`(?:提取码|提取密码|访问码|密码)\s*[:：=]?\s*([A-Za-z0-9]{4})`)

// ShareLink is a Quark share URL extracted from arbitrary text.
type ShareLink struct {
	PWDID    string `json:"pwd_id"`
	Passcode string `json:"passcode"`
	URL      string `json:"url"`
}

// ParseShareLinks extracts Quark share links and their passcodes from text.
// It understands both links carrying ?pwd=XXXX and the typical copied share
// message ("链接：https://... 提取码：XXXX").
func ParseShareLinks(text string) []ShareLink {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	found := shareURLRE.FindAllString(text, -1)
	if len(found) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(found))
	out := make([]ShareLink, 0, len(found))
	fallbackCode := ""
	if m := shareExtractRE.FindStringSubmatch(text); len(m) == 2 {
		fallbackCode = m[1]
	}
	for _, raw := range found {
		cleaned := strings.TrimRight(raw, `.,;，。；、)）]】"'`)
		link := ShareLink{URL: cleaned}
		if m := sharePwdRE.FindStringSubmatch(cleaned); len(m) == 2 {
			link.Passcode = m[1]
		}
		// Strip query/fragment before matching the share id.
		pathPart := cleaned
		if i := strings.IndexAny(pathPart, "?#"); i >= 0 {
			pathPart = pathPart[:i]
		}
		pathPart = strings.TrimRight(pathPart, "/")
		segs := strings.Split(pathPart, "/")
		if len(segs) >= 2 {
			link.PWDID = segs[len(segs)-1]
			kind := segs[len(segs)-2]
			if kind != "s" && kind != "p" {
				link.PWDID = ""
			}
		}
		if link.PWDID == "" {
			continue
		}
		if link.Passcode == "" {
			link.Passcode = fallbackCode
		}
		key := link.PWDID + "\x00" + link.Passcode
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, link)
	}
	return out
}

// ShareToken is the short-lived access token for one share link.
type ShareToken struct {
	SToken   string `json:"stoken"`
	Title    string `json:"title,omitempty"`
	ShareID  string `json:"share_id,omitempty"`
	PWDID    string `json:"pwd_id,omitempty"`
	Passcode string `json:"passcode,omitempty"`
}

// ShareItem is one file or folder inside a share listing.
type ShareItem struct {
	FID        string `json:"fid"`
	PdirFID    string `json:"pdir_fid"`
	FileName   string `json:"file_name"`
	Size       int64  `json:"size"`
	Dir        bool   `json:"dir"`
	File       *bool  `json:"file"`
	FileType   int    `json:"file_type"`
	FormatType string `json:"format_type"`
	// ShareToken is the per-file share_fid_token required by sharepage/save.
	ShareToken  string `json:"share_fid_token"`
	SharedToken string `json:"shared_fid_token,omitempty"`
	UpdatedAt   int64  `json:"updated_at"`
	CreatedAt   int64  `json:"created_at"`
}

// IsDir reports whether the shared entry is a folder.
func (s ShareItem) IsDir() bool {
	return s.Dir || (s.File != nil && !*s.File)
}

// Token returns the per-file token required by the save endpoint.
func (s ShareItem) Token() string {
	if s.ShareToken != "" {
		return s.ShareToken
	}
	return s.SharedToken
}

// ShareDetail is the listing returned for a share directory.
type ShareDetail struct {
	PWDID    string      `json:"pwd_id"`
	SToken   string      `json:"-"`
	Title    string      `json:"title"`
	DirFID   string      `json:"-"`
	DirToken string      `json:"dir_token"`
	Total    int64       `json:"-"`
	List     []ShareItem `json:"list"`
}

// ShareSaveRequest selects what to save from a share and where.
type ShareSaveRequest struct {
	PWDID        string
	SToken       string
	SourceDirFID string // directory inside the share; empty means share root "0"
	ToPdirFID    string // empty uses the provider default (root for desktop)
	FIDList      []string
	FIDTokenList []string
	PdirSaveAll  bool
	PdirToken    string
	ExcludeFIDs  []string
}

// ShareSaveResult is the outcome of a share save task.
type ShareSaveResult struct {
	TaskID    string
	Status    int
	ToPdirFID string
	SavedFIDs []string
	TaskData  json.RawMessage
}

// ShareToken exchanges a share id and optional passcode for a stoken.
func (c *Client) ShareToken(ctx context.Context, pwdID, passcode string) (*ShareToken, error) {
	pwdID = strings.TrimSpace(pwdID)
	if pwdID == "" {
		return nil, fmt.Errorf("%w: missing pwd_id", ErrShareLinkInvalid)
	}
	if c.IsOAuth() {
		tok, _, err := c.oauthShareRoot(ctx, pwdID, passcode)
		return tok, err
	}
	payload := map[string]any{
		"pwd_id":                            pwdID,
		"passcode":                          passcode,
		"support_visit_limit_private_share": true,
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/share/sharepage/token", nil, payload)
	if err != nil {
		return nil, err
	}
	out := &ShareToken{PWDID: pwdID, Passcode: passcode}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return nil, fmt.Errorf("decode share token: %w", err)
		}
	}
	// Some responses nest the stoken in a "token_info" object.
	if out.SToken == "" {
		out.SToken = jsonString(env.Data, "token_info")
	}
	if out.SToken == "" {
		var nested struct {
			SToken string `json:"stoken"`
		}
		if len(env.Data) > 0 && json.Unmarshal(env.Data, &nested) == nil {
			out.SToken = nested.SToken
		}
	}
	if out.SToken == "" {
		return nil, errors.New("share token response missing stoken")
	}
	if out.PWDID == "" {
		out.PWDID = pwdID
	}
	if out.Passcode == "" {
		out.Passcode = passcode
	}
	return out, nil
}

// LookupShare returns the token and root listing for a share preview.
// OAuth supplies the first page alongside the token in one response.
func (c *Client) LookupShare(ctx context.Context, pwdID, passcode string) (*ShareToken, *ShareDetail, error) {
	if c.IsOAuth() {
		return c.lookupOAuthShare(ctx, strings.TrimSpace(pwdID), passcode)
	}
	tok, err := c.ShareToken(ctx, pwdID, passcode)
	if err != nil {
		return nil, nil, err
	}
	detail, err := c.ShareDetail(ctx, pwdID, tok.SToken, rootFID, 1, 200)
	return tok, detail, err
}

// ShareDetail lists one directory of a share.
func (c *Client) ShareDetail(ctx context.Context, pwdID, stoken, pdirFID string, page, size int) (*ShareDetail, error) {
	pwdID = strings.TrimSpace(pwdID)
	if pwdID == "" || strings.TrimSpace(stoken) == "" {
		return nil, fmt.Errorf("%w: missing share token", ErrShareLinkInvalid)
	}
	if pdirFID == "" {
		pdirFID = rootFID
	}
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = 100
	}
	if c.IsOAuth() {
		return c.oauthSharePage(ctx, pwdID, stoken, pdirFID, page, size)
	}
	q := url.Values{}
	q.Set("pwd_id", pwdID)
	q.Set("stoken", stoken)
	q.Set("pdir_fid", pdirFID)
	q.Set("force", "0")
	q.Set("_page", fmt.Sprintf("%d", page))
	q.Set("_size", fmt.Sprintf("%d", size))
	q.Set("ver", "2")
	q.Set("fetch_save_as_status", "1")
	q.Set("fetch_save_file_pdir_name", "1")
	q.Set("support_visit_limit_private_share", "true")
	q.Set("fetch_relate_conversation", "0")
	if pdirFID == rootFID {
		q.Set("_fetch_banner", "1")
		q.Set("_fetch_share", "1")
	} else {
		q.Set("_fetch_banner", "0")
		q.Set("_fetch_share", "0")
	}
	q.Set("_fetch_total", "1")
	q.Set("_sort", "")
	q.Set("fetch_update_flag", "1")
	env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/share/sharepage/detail", q, nil)
	if err != nil {
		return nil, err
	}
	out := &ShareDetail{PWDID: pwdID, SToken: stoken, DirFID: pdirFID}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		var data struct {
			List []ShareItem `json:"list"`
		}
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return nil, fmt.Errorf("decode share detail: %w", err)
		}
		out.List = data.List
	}
	for i := range out.List {
		if name := CleanFileName(out.List[i].FileName); name != "" {
			out.List[i].FileName = name
		}
	}
	meta := decodeListMetadata(env.Metadata)
	out.Total = meta.Total
	// Optional share metadata (title/dir token) is best-effort and differs
	// between API revisions; ignore decode failures rather than losing the list.
	out.Title = jsonString(env.Data, "title")
	if out.Title == "" {
		if m := firstStringField(env.Data, "share", "title"); m != "" {
			out.Title = m
		} else if m := firstStringField(env.Data, "share", "share_title"); m != "" {
			out.Title = m
		}
	}
	if tok := firstStringField(env.Data, "dir", "dir_fid_token"); tok != "" {
		out.DirToken = tok
	} else if tok := firstStringField(env.Data, "share", "dir_token"); tok != "" {
		out.DirToken = tok
	}
	return out, nil
}

// SaveShare starts saving the selected entries into ToPdirFID and waits for
// the cloud task to finish (status 2). It mirrors the official desktop's
// sharepage/save + /task polling chain.
func (c *Client) SaveShare(ctx context.Context, req ShareSaveRequest) (*ShareSaveResult, error) {
	return c.saveShare(ctx, req, true)
}

// SaveShareAsync starts the save without waiting for task completion. The
// returned TaskID can be polled with WaitShareTask.
func (c *Client) SaveShareAsync(ctx context.Context, req ShareSaveRequest) (*ShareSaveResult, error) {
	return c.saveShare(ctx, req, false)
}

func (c *Client) saveShare(ctx context.Context, req ShareSaveRequest, wait bool) (*ShareSaveResult, error) {
	if strings.TrimSpace(req.PWDID) == "" || strings.TrimSpace(req.SToken) == "" {
		return nil, fmt.Errorf("%w: missing share token", ErrShareLinkInvalid)
	}
	if c.IsOAuth() {
		return c.saveOAuthShare(ctx, req, wait)
	}
	src := strings.TrimSpace(req.SourceDirFID)
	if src == "" {
		src = rootFID
	}
	dst := strings.TrimSpace(req.ToPdirFID)
	if dst == "" {
		dst = rootFID
	}
	payload := map[string]any{
		"pwd_id":      req.PWDID,
		"stoken":      req.SToken,
		"pdir_fid":    src,
		"to_pdir_fid": dst,
	}
	if req.PdirSaveAll {
		payload["pdir_save_all"] = true
		if req.PdirToken != "" {
			payload["pdir_fid_token"] = req.PdirToken
		}
		if len(req.ExcludeFIDs) > 0 {
			payload["exclude_fids"] = req.ExcludeFIDs
		}
	} else {
		if len(req.FIDList) == 0 || len(req.FIDTokenList) != len(req.FIDList) {
			return nil, fmt.Errorf("%w: fid_list and fid_token_list must correspond", ErrShareLinkInvalid)
		}
		payload["fid_list"] = req.FIDList
		payload["fid_token_list"] = req.FIDTokenList
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/share/sharepage/save", nil, payload)
	if err != nil {
		return nil, err
	}
	res := &ShareSaveResult{ToPdirFID: dst}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		res.TaskID = jsonString(env.Data, "task_id")
		res.SavedFIDs = stringSliceField(env.Data, "save_as", "save_as_top_fids")
		if fid := firstStringField(env.Data, "save_as", "to_pdir_fid"); fid != "" {
			res.ToPdirFID = fid
		}
		if jsonBool(env.Data, "finish") || jsonBool(env.Data, "finished") {
			res.Status = 2
		}
	}
	if res.TaskID == "" {
		c.invalidateAll()
		res.Status = 2
		return res, nil
	}
	if !wait {
		return res, nil
	}
	return c.waitShareResult(ctx, res)
}

func (c *Client) waitShareResult(ctx context.Context, res *ShareSaveResult) (*ShareSaveResult, error) {
	if err := c.WaitShareTask(ctx, res.TaskID, func(status int, data json.RawMessage) {
		if status != 0 {
			res.Status = status
		}
		if len(data) > 0 {
			res.TaskData = data
			if fids := stringSliceField(data, "save_as", "save_as_top_fids"); len(fids) > 0 {
				res.SavedFIDs = fids
			}
			if fid := firstStringField(data, "save_as", "to_pdir_fid"); fid != "" {
				res.ToPdirFID = fid
			}
		}
	}); err != nil {
		return res, err
	}
	return res, nil
}

// WaitShareTask polls until success (2), failure (3), or pause (4 on OAuth).
// onUpdate is called for every valid poll with the numeric status and data.
func (c *Client) WaitShareTask(ctx context.Context, taskID string, onUpdate func(status int, data json.RawMessage)) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("share wait requires task_id")
	}
	if c.IsOAuth() {
		return c.waitOAuthShare(ctx, taskID, onUpdate)
	}
	for retry := 0; retry < taskMaxPolls; retry++ {
		q := url.Values{"task_id": {taskID}, "retry_index": {fmt.Sprintf("%d", retry)}}
		env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/task", q, nil)
		if err != nil {
			return err
		}
		var st struct {
			Status   int    `json:"status"`
			Finish   bool   `json:"finish"`
			Finished bool   `json:"finished"`
			Message  string `json:"message"`
			Msg      string `json:"msg"`
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			if err := json.Unmarshal(env.Data, &st); err != nil {
				return fmt.Errorf("decode task %s: %w", taskID, err)
			}
		}
		status := st.Status
		if status == 0 && (st.Finish || st.Finished) {
			status = 2
		}
		if onUpdate != nil {
			onUpdate(status, env.Data)
		}
		if status == 2 {
			c.invalidateAll()
			return nil
		}
		if status == 3 || status < 0 {
			msg := st.Message
			if msg == "" {
				msg = st.Msg
			}
			if msg == "" {
				msg = "转存任务失败"
			}
			return &APIError{Code: 0, Message: trimForError(msg, 200), Endpoint: "/1/clouddrive/task"}
		}
		if err := sleepWithContext(ctx, taskPollEvery); err != nil {
			return err
		}
	}
	return fmt.Errorf("share task %s did not finish after %d polls", taskID, taskMaxPolls)
}

// SaveShareFromText is the one-shot flow used by CLI integrations: extract the
// first share link from text, resolve its token and save the share contents
// into toPdirFID. OAuth can save a link in full without enumerating its
// contents. The desktop flow saves listed items. explicitPasscode overrides any
// passcode found in the text.
func (c *Client) SaveShareFromText(ctx context.Context, text, explicitPasscode, toPdirFID string) (*ShareSaveResult, error) {
	links := ParseShareLinks(text)
	if len(links) == 0 {
		return nil, fmt.Errorf("%w: 未找到夸克分享链接", ErrShareLinkInvalid)
	}
	link := links[0]
	if explicitPasscode != "" {
		link.Passcode = explicitPasscode
	}
	tok, err := c.ShareToken(ctx, link.PWDID, link.Passcode)
	if err != nil {
		return nil, err
	}
	if c.IsOAuth() {
		return c.SaveShare(ctx, ShareSaveRequest{
			PWDID: link.PWDID, SToken: tok.SToken, ToPdirFID: toPdirFID, PdirSaveAll: true,
		})
	}
	detail, err := c.ShareDetail(ctx, link.PWDID, tok.SToken, rootFID, 1, 200)
	if err != nil {
		return nil, err
	}
	if len(detail.List) == 0 {
		return nil, fmt.Errorf("%w: 分享中没有可转存的文件", ErrShareNotFound)
	}
	req := ShareSaveRequest{
		PWDID: link.PWDID, SToken: tok.SToken, ToPdirFID: toPdirFID,
	}
	for _, item := range detail.List {
		fid := strings.TrimSpace(item.FID)
		token := item.Token()
		if fid == "" || token == "" {
			continue
		}
		req.FIDList = append(req.FIDList, fid)
		req.FIDTokenList = append(req.FIDTokenList, token)
	}
	if len(req.FIDList) == 0 {
		return nil, fmt.Errorf("%w: 分享文件缺少转存令牌", ErrShareLinkInvalid)
	}
	return c.SaveShare(ctx, req)
}

// ---- JSON field helpers ----

func firstStringField(raw json.RawMessage, path ...string) string {
	var cur any
	if err := json.Unmarshal(raw, &cur); err != nil {
		return ""
	}
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur, ok = m[key]
		if !ok {
			return ""
		}
	}
	if s, ok := cur.(string); ok {
		return s
	}
	return ""
}

func stringSliceField(raw json.RawMessage, path ...string) []string {
	var cur any
	if err := json.Unmarshal(raw, &cur); err != nil {
		return nil
	}
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[key]
		if !ok {
			return nil
		}
	}
	arr, ok := cur.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		switch x := v.(type) {
		case string:
			if x != "" {
				out = append(out, x)
			}
		case float64:
			out = append(out, fmt.Sprintf("%.0f", x))
		}
	}
	return out
}
