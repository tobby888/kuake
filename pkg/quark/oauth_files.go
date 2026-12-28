package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// The Open API uses FileVO names and a string "0"/"1" file_type. Some
// gateways return the same type as a number, or supply only the file flag.
type oauthFile struct {
	FID        string          `json:"fid"`
	ParentFID  string          `json:"parent_fid"`
	Name       string          `json:"filename"`
	Type       json.Number     `json:"file_type"`
	File       *bool           `json:"file"`
	FormatType any             `json:"format_type"`
	Size       json.RawMessage `json:"size"`
	CreatedAt  int64           `json:"created_at"`
	UpdatedAt  int64           `json:"updated_at"`
}

func (f oauthFile) item() FileItem {
	dir := f.Type == "0" || (f.Type == "" && f.File != nil && !*f.File)
	format, _ := f.FormatType.(string)
	item := FileItem{
		FID: f.FID, PdirFID: f.ParentFID, FileName: f.Name, Size: flexInt(f.Size),
		Dir: dir, File: boolPtr(!dir), FormatType: format,
		CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt,
	}
	if !dir {
		item.FileType = 1
	}
	return item
}

func (c *Client) fetchOAuthDirPages(ctx context.Context, dirFID string) (*dirSnapshot, error) {
	dir := &dirSnapshot{byName: make(map[string]int)}
	seenFID := make(map[string]struct{})
	seenCursor := make(map[[2]string]bool)
	body := map[string]any{"parent_fid": dirFID, "sort": "updated_at:desc", "size": listPageSize}
	for page := 1; page <= maxListPages; page++ {
		var data struct {
			Files []oauthFile    `json:"file_list"`
			Last  *bool          `json:"last_page"`
			Next  map[string]any `json:"next_query_cursor"`
		}
		var meta struct {
			Gap any `json:"tq_gap"`
		}
		if err := c.openAPIWithMetadata(ctx, http.MethodPost, "/open/v1/file/list", nil, body, &data, &meta); err != nil {
			return nil, fmt.Errorf("list folder %s page %d: %w", dirFID, page, err)
		}
		if data.Last == nil {
			return nil, errors.New("OAuth folder listing missing last_page")
		}
		for _, file := range data.Files {
			dir.add(dirFID, file.item(), seenFID)
		}
		if *data.Last {
			return dir, nil
		}
		// Empty or duplicate-only pages can precede more results. Only the
		// cursor tells us how to advance. Never log this opaque value.
		version, hasVersion := data.Next["version"].(string)
		token, hasToken := data.Next["token"].(string)
		key := [2]string{version, token}
		if !hasVersion || !hasToken || seenCursor[key] {
			return nil, errors.New("invalid or repeated OAuth folder cursor")
		}
		seenCursor[key] = true
		body["query_cursor"] = data.Next
		if gap, ok := meta.Gap.(float64); ok && gap > 0 {
			if err := sleepWithContext(ctx, time.Duration(gap*float64(time.Millisecond))); err != nil {
				return nil, err
			}
		}
	}
	return nil, fmt.Errorf("list folder %s exceeded %d pages", dirFID, maxListPages)
}

func (c *Client) createOAuthFolder(ctx context.Context, parentFID, name string) (string, error) {
	var data struct {
		FID string `json:"fid"`
	}
	body := map[string]string{"pdir_fid": parentFID, "dir_path": name}
	defer c.invalidateAll()
	if err := c.openAPI(ctx, http.MethodPost, "/open/v1/dir", nil, body, &data); err != nil {
		return "", fmt.Errorf("create folder %q: %w", name, err)
	}
	if data.FID == "" {
		return "", errors.New("create folder response missing fid")
	}
	return data.FID, nil
}

// The batch rename endpoint requires the current name for each entry, even
// for a single file. Its task result differs from the move task protocol.
func (c *Client) renameOAuthFile(ctx context.Context, fid, name string) error {
	var info struct {
		Name string `json:"filename"`
	}
	if err := c.openAPI(ctx, http.MethodGet, "/open/v1/file/info", url.Values{"fid": {fid}}, nil, &info); err != nil {
		return err
	}
	if info.Name == "" {
		return errors.New("rename: file info missing filename")
	}
	if info.Name == name {
		return nil
	}
	body := map[string]any{
		"batch_id": randomNativeID(8, ""), "operation": "RENAME",
		"rename_list": []map[string]string{{"fid": fid, "file_name": name, "origin_file_name": info.Name}},
	}
	defer c.invalidateAll()
	var result oauthFileTask
	if err := c.openAPI(ctx, http.MethodPost, "/open/v1/file/rename/batch", nil, body, &result); err != nil {
		return err
	}
	if !result.finished() && result.TaskID == "" {
		return errors.New("rename: missing task_id")
	}
	query := map[string]string{"task_id": result.TaskID}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	for !result.finished() {
		result = oauthFileTask{}
		if err := c.openAPI(ctx, http.MethodPost, "/open/v1/task/query", nil, query, &result); err != nil {
			return err
		}
		if !result.finished() {
			if err := sleepWithContext(ctx, 2*time.Second); err != nil {
				return err
			}
		}
	}
	if result.FailCount != 0 || result.SkipCount != 0 || result.UnknownCount != 0 || len(result.FailedResults) != 0 ||
		(result.SuccessCount != nil && *result.SuccessCount != 1) {
		return errors.New("rename: task failed or outcome unknown")
	}
	return nil
}

type oauthFileTask struct {
	TaskID        string            `json:"task_id"`
	Finish        json.RawMessage   `json:"finish"`
	SuccessCount  *int              `json:"success_count"`
	FailCount     int               `json:"fail_count"`
	SkipCount     int               `json:"skip_count"`
	UnknownCount  int               `json:"unknown_count"`
	FailedResults []json.RawMessage `json:"failed_results"`
}

func (t oauthFileTask) finished() bool {
	return string(t.Finish) == "true" || string(t.Finish) == "1"
}

func (c *Client) moveOAuthFile(ctx context.Context, fid, parentFID string) error {
	body := map[string]any{"action_type": 1, "fid_list": []string{fid}, "to_pdir_fid": parentFID}
	defer c.invalidateAll()
	defer c.evictDownloadLink(fid)
	var data oauthFileTask
	if err := c.openAPI(ctx, http.MethodPost, "/open/v1/file/move", nil, body, &data); err != nil {
		return err
	}
	if data.finished() {
		return nil
	}
	return c.WaitTask(ctx, data.TaskID)
}

func (c *Client) waitOAuthMove(ctx context.Context, taskID string) error {
	query := url.Values{"task_id": {taskID}}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		var data struct {
			Status int `json:"status"`
		}
		if err := c.openAPI(ctx, http.MethodGet, "/open/v1/file/query_task", query, nil, &data); err != nil {
			return err
		}
		switch data.Status {
		case 2:
			return nil
		case 0, 1:
			if err := sleepWithContext(ctx, time.Second); err != nil {
				return err
			}
		default:
			return fmt.Errorf("move: task failed (status=%d)", data.Status)
		}
	}
}
