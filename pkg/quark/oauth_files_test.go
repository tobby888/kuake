package quark

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func oauthFilesClient(t *testing.T, respond func(*http.Request) string) *Client {
	return oauthFilesClientWithMetadata(t, respond, `{}`)
}

func oauthFilesClientWithMetadata(t *testing.T, respond func(*http.Request) string, metadata string) *Client {
	t.Helper()
	c := NewClient(nil, Options{
		OAuth: &OAuthSession{AccessToken: "test", UserID: "user", DeviceID: "device"},
		Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "open-api-drive.quark.cn" || req.URL.Query().Get("access_token") != "test" || req.Header.Get("Cookie") != "" {
				t.Fatal("unexpected OAuth file API host or authentication")
			}
			body := `{"status":0,"errno":0,"data":` + respond(req) + `,"metadata":` + metadata + `}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	})
	t.Cleanup(c.Close)
	return c
}

func TestOAuthDirectoryCursorAndCache(t *testing.T) {
	ctx := context.Background()
	calls := 0
	c := oauthFilesClient(t, func(req *http.Request) string {
		calls++
		var b struct {
			Parent string            `json:"parent_fid"`
			Size   int               `json:"size"`
			Sort   string            `json:"sort"`
			Cursor map[string]string `json:"query_cursor"`
		}
		if req.Method != "POST" || req.URL.Path != "/open/v1/file/list" || json.NewDecoder(req.Body).Decode(&b) != nil ||
			b.Parent != "0" || b.Size != 100 || b.Sort != "updated_at:desc" {
			t.Fatalf("incorrect file/list request on page %d", calls)
		}
		switch calls {
		case 1:
			if b.Cursor != nil {
				t.Fatal("first request has cursor")
			}
			return `{"last_page":false,"file_list":[{"fid":"d","filename":"a&amp;b","file_type":"0"}],"next_query_cursor":{"version":"v","token":"a"}}`
		case 2:
			if b.Cursor["version"] != "v" || b.Cursor["token"] != "a" {
				t.Fatal("incorrect second cursor")
			}
			return `{"last_page":false,"file_list":null,"next_query_cursor":{"version":"v","token":"b"}}`
		case 3:
			if b.Cursor["token"] != "b" {
				t.Fatal("incorrect third cursor")
			}
			return `{"last_page":true,"file_list":[{"fid":"d","filename":"duplicate"},{"fid":"z","filename":"a&amp;b"},{"fid":"f","parent_fid":"0","filename":"film","size":"123","file_type":1,"updated_at":1700000000000,"format_type":"video/mp4"}]}`
		}
		t.Fatal("unexpected request")
		return ""
	})
	items, err := c.ListDir(ctx, "")
	if err != nil || len(items) != 2 || items[0].FileName != "a&b" || !items[0].IsDir() || items[0].PdirFID != "0" {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	f, err := c.FindChild(ctx, "0", "film")
	if err != nil || f.FID != "f" || f.IsDir() || f.Size != 123 || f.ModTime().Unix() != 1700000000 || f.FormatType != "video/mp4" || calls != 3 {
		t.Fatalf("file = %+v, err = %v, requests = %d", f, err, calls)
	}
}

func TestOAuthDirectoryPaginationFailure(t *testing.T) {
	for _, response := range []string{
		`{"file_list":[]}`,
		`{"last_page":false,"next_query_cursor":{"version":"v"}}`,
		`{"last_page":false,"next_query_cursor":{"version":"v","token":"private"}}`,
	} {
		calls := 0
		c := oauthFilesClient(t, func(*http.Request) string {
			calls++
			if calls > 2 {
				t.Fatal("pagination loop")
			}
			return response
		})
		if items, err := c.ListDir(context.Background(), "0"); err == nil || items != nil || strings.Contains(err.Error(), "private") {
			t.Errorf("pagination error expected, got %+v %v", items, err)
		}
	}
}

func TestOAuthDirectoryGapCancellation(t *testing.T) {
	calls := 0
	c := oauthFilesClientWithMetadata(t, func(*http.Request) string {
		calls++
		return `{"last_page":false,"next_query_cursor":{"version":"v","token":"a"}}`
	}, `{"tq_gap":10000}`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.ListDir(ctx, "0"); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("gap cancellation: %v, requests = %d", err, calls)
	}
}

func TestOAuthFileOperations(t *testing.T) {
	ctx := context.Background()
	calls := 0
	c := oauthFilesClient(t, func(req *http.Request) string {
		calls++
		var body map[string]any
		if req.Method == "POST" {
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
		}
		switch req.Method + " " + req.URL.Path {
		case "POST /open/v1/dir":
			if body["pdir_fid"] != "0" || body["dir_path"] != "old" {
				t.Fatal("invalid folder request")
			}
			return `{"fid":"d"}`
		case "GET /open/v1/file/info":
			if req.URL.Query().Get("fid") != "d" {
				t.Fatal("invalid file info request")
			}
			return `{"filename":"old"}`
		case "POST /open/v1/file/rename/batch":
			item := body["rename_list"].([]any)[0].(map[string]any)
			if len(body["batch_id"].(string)) != 16 || body["operation"] != "RENAME" || item["fid"] != "d" || item["origin_file_name"] != "old" || item["file_name"] != "new" {
				t.Fatal("invalid rename request")
			}
			return `{"finish":false,"task_id":"rename"}`
		case "POST /open/v1/task/query":
			if body["task_id"] != "rename" {
				t.Fatal("invalid rename task")
			}
			return `{"finish":1,"success_count":1}`
		case "POST /open/v1/file/move":
			if body["action_type"] != float64(1) || body["fid_list"].([]any)[0] != "d" || body["to_pdir_fid"] != "target" {
				t.Fatal("invalid move request")
			}
			return `{"finish":false,"task_id":"move"}`
		case "GET /open/v1/file/query_task":
			if req.URL.Query().Get("task_id") != "move" {
				t.Fatal("invalid move task")
			}
			return `{"status":2}`
		}
		t.Fatalf("unexpected API call %s", req.URL.Path)
		return ""
	})
	if fid, err := c.CreateFolder(ctx, "", "old"); err != nil || fid != "d" {
		t.Fatalf("create: %q %v", fid, err)
	}
	if err := c.RenameFID(ctx, "d", "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.MoveFID(ctx, "d", "target"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFID(ctx, "d"); !errors.Is(err, ErrOAuthUnsupported) {
		t.Fatalf("delete: %v", err)
	}
	if calls != 6 {
		t.Fatalf("requests = %d", calls)
	}
}

func TestOAuthFailedFileTasks(t *testing.T) {
	ctx := context.Background()
	c := oauthFilesClient(t, func(req *http.Request) string {
		switch req.URL.Path {
		case "/open/v1/file/info":
			return `{"filename":"old"}`
		case "/open/v1/file/rename/batch":
			return `{"finish":true,"fail_count":1}`
		case "/open/v1/file/move":
			return `{"task_id":"move"}`
		case "/open/v1/file/query_task":
			return `{"status":3}`
		}
		t.Fatal("unexpected API call")
		return ""
	})
	if err := c.RenameFID(ctx, "d", "new"); err == nil {
		t.Fatal("failed rename accepted")
	}
	if err := c.MoveFID(ctx, "d", "target"); err == nil {
		t.Fatal("failed move accepted")
	}
}
