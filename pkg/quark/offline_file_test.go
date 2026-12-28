package quark_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

const sampleMagnet = "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01&dn=Movie+Name+%E4%B8%AD%E6%96%87"

func TestMagnetDisplayName(t *testing.T) {
	cases := []struct{ in, want string }{
		{sampleMagnet, "Movie Name 中文"},
		{"magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01", "abcdef0123456789abcdef0123456789abcdef01"},
		{"magnet:?xt=urn:btih:abc&dn=plain.iso", "plain.iso"},
	}
	for _, tc := range cases {
		if got := quark.MagnetDisplayName(tc.in); got != tc.want {
			t.Errorf("MagnetDisplayName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestMagnetSaveTransfersRealFilesIntoBTFolder is the behaviour the user asked
// for: the magnet's REAL files are transferred by the cloud into the official
// "来自：BT磁力链下载" folder, with progress tracked through save_to/progress and
// no text-file upload at all.
func TestMagnetSaveTransfersRealFilesIntoBTFolder(t *testing.T) {
	s := testquark.New(t)
	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var progress []quark.OfflineProgress
	res, err := client.SaveMagnetToCloud(ctx, sampleMagnet, "", func(p quark.OfflineProgress) {
		progress = append(progress, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Parse == nil || res.Parse.Token != "parse-token" || res.Parse.Title != "movie.mkv" {
		t.Fatalf("unexpected parse: %+v", res.Parse)
	}
	if len(res.Parse.Files) != 1 || res.Parse.Files[0].FileNo != 0 || res.Parse.Files[0].FileName != "movie.mkv" {
		t.Fatalf("unexpected parsed files: %+v", res.Parse.Files)
	}
	if res.Submit == nil || res.Submit.TaskID != "offline-task" || res.Submit.DirFID == "" {
		t.Fatalf("unexpected submit: %+v", res.Submit)
	}
	if res.Final == nil || res.Final.Status != 2 {
		t.Fatalf("unexpected final: %+v", res.Final)
	}
	if len(progress) < 2 {
		t.Fatalf("progress callbacks = %d", len(progress))
	}
	if s.PreCount() != 0 {
		t.Fatalf("text file upload must not happen: pre=%d", s.PreCount())
	}
	// The BT folder must contain the new torrent sub-folder with the real file.
	btDir, _, err := client.SaveToCloudDir(ctx, "offline_bt")
	if err != nil || btDir == "" {
		t.Fatalf("BT folder lookup: %q %v", btDir, err)
	}
	items, err := client.ListDir(ctx, btDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].FileName != "movie.mkv" || !items[0].IsDir() || items[0].FID != res.Submit.DirFID {
		t.Fatalf("BT folder contents = %+v", items)
	}
	inner, err := client.ListDir(ctx, items[0].FID)
	if err != nil {
		t.Fatal(err)
	}
	if len(inner) != 1 || inner[0].FileName != "movie.mkv" || inner[0].IsDir() || inner[0].Size == 0 {
		t.Fatalf("torrent folder contents = %+v", inner)
	}
}

func TestMagnetSaveRejectsNonMagnet(t *testing.T) {
	c := quark.NewClient(nil, quark.Options{})
	if _, err := c.ParseOfflineMagnet(context.Background(), "https://example.com/x", ""); err == nil {
		t.Fatal("expected error for non-magnet")
	}
	if _, err := c.ParseOfflineMagnet(context.Background(), "magnet:?dn=no-hash", ""); err == nil {
		t.Fatal("expected error for magnet without xt")
	}
	if _, err := c.SaveMagnetToCloud(context.Background(), "https://example.com/x", "", nil); err == nil {
		t.Fatal("expected error for non-magnet")
	}
}

func TestMagnetSubmitUsesBTFolderAndSelectedFiles(t *testing.T) {
	s := testquark.New(t)
	client, _ := newMockClient(t, s, time.Minute, nil)
	loginClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir, _, err := client.SaveToCloudDir(ctx, "offline_bt")
	if err != nil || dir == "" {
		t.Fatalf("SaveToCloudDir: %q %v", dir, err)
	}
	parsed, err := client.ParseOfflineMagnetFull(ctx, sampleMagnet)
	if err != nil || !parsed.Finished {
		t.Fatalf("parse: %+v %v", parsed, err)
	}
	// The first parse call only returned a token; Polling the parse endpoint
	// with that token yields the finished file list.
	sub, err := client.SubmitOfflineMagnet(ctx, parsed.Token, dir, parsed.Title, quark.FileNumbers(parsed.SelectableFiles()))
	if err != nil {
		t.Fatal(err)
	}
	if sub.DirFID == "" {
		t.Fatalf("submit dir = %q", sub.DirFID)
	}
}

func TestMagnetProgressFailureIsReported(t *testing.T) {
	var polls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		_, _ = w.Write([]byte(`{"code":0,"data":{"list":[{"task_id":"t1","status":3,"error_code":32005,"error_msg":"空间不足"}]}}`))
	}))
	defer s.Close()
	c := quark.NewClient(quark.NewCookieStore("x=y"), quark.Options{DriveBaseURL: s.URL, PanBaseURL: s.URL})
	_, err := c.WaitOfflineTask(context.Background(), "t1", nil)
	if err == nil || !strings.Contains(err.Error(), "空间不足") {
		t.Fatalf("expected failure, got %v", err)
	}
	if polls.Load() != 1 {
		t.Fatalf("polls = %d", polls.Load())
	}
}

func TestMagnetSubmitBlockedIsReported(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"req_blocked":true,"finished":false}}`))
	}))
	defer s.Close()
	c := quark.NewClient(quark.NewCookieStore("x=y"), quark.Options{DriveBaseURL: s.URL, PanBaseURL: s.URL})
	_, err := c.SubmitOfflineMagnet(context.Background(), "tok", "dir", "t", nil)
	if err == nil {
		t.Fatal("expected error for blocked submit")
	}
}
