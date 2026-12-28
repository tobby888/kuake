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

const oauthSharePageSize = 200

// PrivateShareDays is the lifetime of a link created by CreatePrivateShare.
const PrivateShareDays = 7

// CreatedShare contains both parts needed to access a private link.
type CreatedShare struct {
	ShareURL string `json:"share_url"`
	Passcode string `json:"passcode"`
}

var privateShareCode = regexp.MustCompile(`^[A-Za-z0-9]{4}$`)

// CreatePrivateShare asks Quark to generate a passcode for one item.
// There is no fallback to a public or permanent link.
func (c *Client) CreatePrivateShare(ctx context.Context, fid, title string) (*CreatedShare, error) {
	if !c.IsOAuth() {
		return nil, errors.New("创建私密分享需使用官方 OAuth 登录")
	}
	fid = strings.TrimSpace(fid)
	if fid == "" || fid == rootFID {
		return nil, errors.New("请选择要分享的文件或文件夹")
	}
	body := map[string]any{
		"fid_list":     []string{fid},
		"url_type":     2, // private, server-generated passcode
		"expired_type": 3, // seven days
	}
	if title != "" {
		body["title"] = title
	}
	var result CreatedShare
	if err := c.openAPI(ctx, http.MethodPost, "/agent/v1/share/create", nil, body, &result); err != nil {
		return nil, err
	}
	links := ParseShareLinks(result.ShareURL)
	if !strings.HasPrefix(result.ShareURL, "https://") || len(links) != 1 || links[0].URL != result.ShareURL ||
		!privateShareCode.MatchString(result.Passcode) {
		return nil, errors.New("未收到有效的私密链接和提取码，请先在夸克网盘中检查分享记录")
	}
	return &result, nil
}

// The skill's first page is bundled with token_info. Later pages expose
// these same fields directly. file_type can be either a string or a number.
type oauthShareListing struct {
	Share struct {
		Title string `json:"title"`
	} `json:"share"`
	List []struct {
		ShareItem
		Type json.Number     `json:"file_type"`
		Size json.RawMessage `json:"size"`
	} `json:"list"`
}

func (p oauthShareListing) detail(pwdID, stoken, dir string, meta json.RawMessage) *ShareDetail {
	out := &ShareDetail{
		PWDID: pwdID, SToken: stoken, DirFID: dir, Title: p.Share.Title,
		Total: decodeListMetadata(meta).Total,
	}
	for _, file := range p.List {
		item := file.ShareItem
		item.FileType, _ = strconv.Atoi(file.Type.String())
		item.Dir = item.Dir || file.Type == "0"
		item.Size = flexInt(file.Size)
		if name := CleanFileName(item.FileName); name != "" {
			item.FileName = name
		}
		out.List = append(out.List, item)
	}
	return out
}

func (c *Client) oauthShareRoot(ctx context.Context, pwdID, passcode string) (*ShareToken, *ShareDetail, error) {
	if pwdID == "" {
		return nil, nil, ErrShareLinkInvalid
	}
	var data struct {
		Token  ShareToken         `json:"token_info"`
		Detail *oauthShareListing `json:"detail_info"`
	}
	var meta json.RawMessage
	q := url.Values{"pr": {"ucpro"}, "fr": {"third"}}
	body := map[string]any{
		"pwd_id": pwdID, "page": 1, "size": oauthSharePageSize, "fetch_total": 1, "fetch_share": 1,
	}
	if passcode != "" {
		body["passcode"] = passcode
	}
	if err := c.openAPIWithMetadata(ctx, http.MethodPost, "/open/v1/share/detail", q, body, &data, &meta); err != nil {
		return nil, nil, err
	}
	tok := &data.Token
	if strings.TrimSpace(tok.SToken) == "" {
		return nil, nil, fmt.Errorf("%w: 分享详情缺少转存令牌", ErrShareLinkInvalid)
	}
	tok.PWDID, tok.Passcode = pwdID, passcode
	if data.Detail == nil {
		return tok, nil, nil
	}
	detail := data.Detail.detail(pwdID, tok.SToken, rootFID, meta)
	if detail.Title == "" {
		detail.Title = tok.Title
	}
	return tok, detail, nil
}

func (c *Client) oauthSharePage(ctx context.Context, pwdID, stoken, dir string, page, size int) (*ShareDetail, error) {
	q := url.Values{
		"pr": {"ucpro"}, "fr": {"third"}, "pwd_id": {pwdID}, "stoken": {stoken}, "pdir_fid": {dir},
		"_page": {strconv.Itoa(page)}, "_size": {strconv.Itoa(size)}, "_fetch_total": {"1"}, "_fetch_share": {"1"},
	}
	var data oauthShareListing
	var meta json.RawMessage
	if err := c.openAPIWithMetadata(ctx, http.MethodGet, "/open/v1/share/page_detail", q, nil, &data, &meta); err != nil {
		return nil, err
	}
	return data.detail(pwdID, stoken, dir, meta), nil
}

func (c *Client) lookupOAuthShare(ctx context.Context, pwdID, passcode string) (*ShareToken, *ShareDetail, error) {
	tok, detail, err := c.oauthShareRoot(ctx, pwdID, passcode)
	if err != nil {
		return nil, nil, err
	}
	if detail == nil {
		detail, err = c.oauthSharePage(ctx, pwdID, tok.SToken, rootFID, 1, oauthSharePageSize)
		if err != nil {
			return nil, nil, err
		}
	}
	// A full page may have a continuation even when the total is missing.
	seen := make(map[string]bool)
	for page, batch := 1, detail.List; ; page++ {
		for _, item := range batch {
			if item.FID == "" || seen[item.FID] {
				return nil, nil, errors.New("分享列表返回重复或无效文件")
			}
			seen[item.FID] = true
		}
		if len(batch) == 0 || (detail.Total > 0 && int64(len(detail.List)) >= detail.Total) ||
			(detail.Total <= 0 && len(batch) < oauthSharePageSize) {
			return tok, detail, nil
		}
		if page >= maxListPages {
			return nil, nil, errors.New("分享列表超出分页上限")
		}
		next, err := c.oauthSharePage(ctx, pwdID, tok.SToken, rootFID, page+1, oauthSharePageSize)
		if err != nil {
			return nil, nil, err
		}
		batch = next.List
		detail.List = append(detail.List, batch...)
	}
}

func (c *Client) saveOAuthShare(ctx context.Context, req ShareSaveRequest, wait bool) (*ShareSaveResult, error) {
	body := map[string]any{"pwd_id": req.PWDID, "stoken": req.SToken}
	dst := strings.TrimSpace(req.ToPdirFID)
	if dst != "" {
		body["to_pdir_fid"] = dst
	}
	if req.PdirSaveAll {
		// save_all covers the entire link. Never widen a directory or
		// exclusion-based selection into an all-files request.
		if (req.SourceDirFID != "" && req.SourceDirFID != rootFID) || len(req.ExcludeFIDs) > 0 ||
			len(req.FIDList) > 0 || len(req.FIDTokenList) > 0 {
			return nil, ErrShareLinkInvalid
		}
		body["save_all"] = true
	} else {
		if len(req.FIDList) == 0 || (len(req.FIDTokenList) > 0 && len(req.FIDList) != len(req.FIDTokenList)) {
			return nil, ErrShareLinkInvalid
		}
		body["fid_list"] = req.FIDList
		// The official skill sends per-file tokens only when all selected
		// entries supplied one; otherwise the server resolves the FIDs.
		complete := len(req.FIDTokenList) > 0
		for _, token := range req.FIDTokenList {
			complete = complete && token != ""
		}
		if complete {
			body["fid_token_list"] = req.FIDTokenList
		}
	}
	var data struct {
		TaskID string `json:"task_id"`
	}
	if err := c.openAPI(ctx, http.MethodPost, "/open/v1/share/saveas", nil, body, &data); err != nil {
		return nil, err
	}
	if data.TaskID == "" {
		return nil, errors.New("转存未返回任务编号")
	}
	res := &ShareSaveResult{TaskID: data.TaskID, ToPdirFID: dst}
	if !wait {
		return res, nil
	}
	return c.waitShareResult(ctx, res)
}

func (c *Client) waitOAuthShare(ctx context.Context, taskID string, onUpdate func(int, json.RawMessage)) error {
	const endpoint = "/open/v1/task/query"
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	query := map[string]string{"task_id": taskID}
	failures := 0
	for {
		var raw json.RawMessage
		err := c.openAPI(ctx, http.MethodPost, endpoint, nil, query, &raw)
		if err != nil {
			// Only retry the status check. Resubmitting a save can duplicate files.
			failures++
			var api *APIError
			if failures >= 3 || errors.Is(err, ErrAuthExpired) || ctx.Err() != nil ||
				(errors.As(err, &api) && !api.Temporary()) {
				return err
			}
		} else {
			failures = 0
			var task struct {
				Status *int `json:"status"`
				Code   int  `json:"fail_code"`
			}
			if json.Unmarshal(raw, &task) != nil || task.Status == nil {
				return errors.New("转存任务响应缺少有效状态")
			}
			if onUpdate != nil {
				onUpdate(*task.Status, raw)
			}
			switch *task.Status {
			case 2:
				c.invalidateAll()
				return nil
			case 3:
				return &APIError{Code: task.Code, Endpoint: endpoint, Tip: driveErrorTips[task.Code], Message: "转存任务失败"}
			case 4:
				return errors.New("转存任务已暂停")
			case 0, 1:
			default:
				return errors.New("转存任务状态异常")
			}
		}
		if err := sleepWithContext(ctx, time.Second); err != nil {
			return err
		}
	}
}
