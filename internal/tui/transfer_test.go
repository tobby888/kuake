package tui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

func TestProgressDuringBurstsAndStalls(t *testing.T) {
	var m meter
	now := time.Unix(100, 0)
	m.updateSpeed(now)
	for i := 1; i <= 8; i++ {
		if i%2 == 1 {
			m.bytes.Add(1 << 20)
		}
		m.updateSpeed(now.Add(time.Duration(i) * 250 * time.Millisecond))
	}
	if m.speed != 2<<20 {
		t.Fatalf("speed after alternating bursts and gaps = %d, want 2 MiB/s", m.speed)
	}
	m.updateSpeed(now.Add(4 * time.Second))
	if m.speed != 0 {
		t.Fatalf("stalled transfer still shows %d B/s", m.speed)
	}
}

func TestProgressSmoothsOnlyTheBarAndPercentage(t *testing.T) {
	var m meter
	now := time.Unix(100, 0)
	m.updateSpeed(now)
	m.bytes.Store(6 << 20)
	var previous int64
	for frame := 1; frame <= 8; frame++ {
		m.updateSpeed(now.Add(time.Duration(frame) * progressInterval))
		if m.shown <= previous || m.shown > m.bytes.Load() {
			t.Fatalf("frame %d: displayed %d after %d", frame, m.shown, previous)
		}
		previous = m.shown
	}
	if m.shown != m.bytes.Load() {
		t.Fatal("progress did not settle during a stall")
	}
	m.bytes.Add(6 << 20)
	m.updateSpeed(now.Add(9 * progressInterval))
	got := ansi.Strip(progressLine(100, "下载", "movie.mkv", 24<<20, &m).text)
	if !strings.Contains(got, "12.0 MiB") || strings.Contains(got, "50.0%") {
		t.Fatalf("burst frame: %s", got)
	}
}

func TestProgressLine(t *testing.T) {
	var m meter
	render := func(total int64) string {
		return ansi.Strip(progressLine(76, "下载", "movie.mkv", total, &m).text)
	}
	m.bytes.Store(12)
	if got := render(1000); !strings.Contains(got, "1.2%") || !strings.ContainsAny(got, "▏▎▍▌▋▊▉") {
		t.Fatalf("missing sub-cell progress: %s", got)
	}
	m.bytes.Store(9999)
	if got := render(10000); strings.Contains(got, "100%") || strings.Contains(got, "100.0%") {
		t.Fatalf("rounded up to completion: %s", got)
	}
	if got := render(0); strings.Contains(got, "100") {
		t.Fatalf("unknown target shown as complete: %s", got)
	}
}

func transferClient(t *testing.T, rt http.RoundTripper) (*quark.Client, *testquark.Server, context.Context) {
	t.Helper()
	s := testquark.New(t)
	c := quark.NewClient(nil, quark.Options{
		DriveBaseURL: s.URL, AuthBaseURL: s.URL, PanBaseURL: s.URL, AllowInsecure: true,
		Transport: rt, DownloadSegmentSize: 64 << 10, DisablePrefetch: true,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	if _, err := c.LoginWithQR(ctx, quark.LoginHooks{
		OnQRCode: func(string) error { return nil }, PollInterval: time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	return c, s, ctx
}

func TestTransferUploadAndDownload(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	parent := s.CreateFolder("0", "电视剧")
	dir := t.TempDir()
	const name = "第 01 集 & 花絮.mkv"
	source := filepath.Join(dir, name)
	body := bytes.Repeat([]byte("content"), 160000)
	if err := os.WriteFile(source, body, 0600); err != nil {
		t.Fatal(err)
	}
	m := &model{ctx: ctx, client: c, browser: browser{trail: []folder{{fid: parent}}}, picker: &picker{upload: true}}
	m.handleLocal(m.openLocal(source)().(localMsg))
	if m.picker.item.FileName != name || m.job != nil || s.PreCount() != 0 {
		t.Fatal("picking a source must require confirmation before upload")
	}
	cmd := m.pickerKey("enter")
	if cmd == nil || m.job == nil || m.picker != nil {
		t.Fatal("confirmed upload didn't start")
	}
	done := cmd().(doneMsg)
	if done.err != nil || done.job.bytes.Load() != int64(len(body)) {
		t.Fatalf("upload: progress=%d err=%v", done.job.bytes.Load(), done.err)
	}
	refresh := m.finishTransfer(done)
	if refresh == nil || m.job != nil {
		t.Fatal("successful upload didn't trigger a listing refresh")
	}
	m.handleList(refresh().(listMsg))
	item, ok := m.browser.selected()
	if !ok || item.FileName != name || item.PdirFID != parent {
		t.Fatalf("missing upload in refreshed list: %+v", item)
	}
	if err := done.job.send(ctx, c); !errors.Is(err, quark.ErrConflict) || s.PreCount() != 1 {
		t.Fatalf("duplicate upload: err=%v pre=%d", err, s.PreCount())
	}
	dst := t.TempDir()
	m.picker = &picker{item: item, dir: dst}
	done = m.pickerKey(" ")().(doneMsg)
	m.finishTransfer(done)
	if done.err != nil || done.job.bytes.Load() != int64(len(body)) {
		t.Fatalf("download: progress=%d err=%v", done.job.bytes.Load(), done.err)
	}
	got, err := os.ReadFile(filepath.Join(dst, name))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("downloaded content differs: %v", err)
	}
	if err := done.job.download(ctx, c); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate download: %v", err)
	}
}

func TestTransferDownloadFailureCleanup(t *testing.T) {
	c, s, ctx := transferClient(t, nil)
	dir := t.TempDir()
	fid := s.CreateFile("0", "file", []byte("abc"))
	job := &transfer{item: quark.FileItem{FID: fid, FileName: "file", Size: 3, MD5: "bad"}, local: filepath.Join(dir, "file")}
	if err := job.download(ctx, c); !errors.Is(err, errChecksum) {
		t.Fatalf("expected checksum failure, got %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("failed download left files: %v, %v", files, err)
	}
	job.item.MD5 = ""
	s.SetCDNFailStatus(404)
	if err := job.download(ctx, c); !errors.Is(err, quark.ErrNotFound) {
		t.Fatalf("expected upstream failure, got %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("upstream failure left files: %v, %v", files, err)
	}
}

type transferTransport func(*http.Request) (*http.Response, error)

func (fn transferTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestTransferUploadCancellationAndInstantRetry(t *testing.T) {
	uploading := make(chan struct{})
	c, s, ctx := transferClient(t, transferTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			close(uploading)
			defer r.Body.Close()
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	dir := t.TempDir()
	data := []byte("local file")
	item := quark.FileItem{FileName: "test.txt", Size: int64(len(data))}
	if err := os.WriteFile(filepath.Join(dir, item.FileName), data, 0600); err != nil {
		t.Fatal(err)
	}
	m := &model{ctx: ctx, client: c, picker: &picker{upload: true, dir: dir, item: item}}
	cmd := m.startTransfer()
	select {
	case <-uploading:
	case <-ctx.Done():
		t.Fatal("upload didn't start")
	}
	m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	done := cmd().(doneMsg)
	m.finishTransfer(done)
	if !errors.Is(done.err, context.Canceled) || m.job != nil || s.CommitCount() != 0 || s.FinishCount() != 0 {
		t.Fatalf("unexpected cancellation: %v, commit=%d finish=%d", done.err, s.CommitCount(), s.FinishCount())
	}
	s.AddRapidData(data)
	m.picker = &picker{upload: true, dir: dir, item: item}
	done = m.startTransfer()().(doneMsg)
	if done.err != nil || done.job.bytes.Load() != item.Size || s.CommitCount() != 0 {
		t.Fatalf("instant retry: %v, progress=%d", done.err, done.job.bytes.Load())
	}
}

func TestTransferDownloadConcurrentDestination(t *testing.T) {
	for _, action := range []string{"cancel", "conflict", "conflict-and-cancel"} {
		t.Run(action, func(t *testing.T) {
			second, resume := make(chan struct{}), make(chan struct{})
			c, s, ctx := transferClient(t, transferTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.Header.Get("Range"), "bytes=65536-") {
					close(second)
					select {
					case <-resume:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			}))
			data := bytes.Repeat([]byte{1}, 128<<10)
			item := quark.FileItem{FID: s.CreateFile("0", "test.mp4", data), FileName: "test.mp4", Size: int64(len(data))}
			dir := t.TempDir()
			m := &model{ctx: ctx, client: c, picker: &picker{dir: dir, item: item}}
			cmd := m.startTransfer()
			select {
			case <-second:
			case <-ctx.Done():
				t.Fatal("didn't reach second segment")
			}
			if got := m.job.bytes.Load(); got != 64<<10 {
				t.Fatalf("progress before second segment = %d", got)
			}
			dest := filepath.Join(dir, item.FileName)
			conflict := strings.Contains(action, "conflict")
			if conflict {
				// A different application creates the target during the transfer.
				f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString("external"); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			want := os.ErrExist
			if strings.Contains(action, "cancel") {
				m.job.cancel()
				want = context.Canceled
			} else {
				close(resume)
			}
			done := cmd().(doneMsg)
			if !errors.Is(done.err, want) {
				t.Fatalf("download returned %v, want %v", done.err, want)
			}
			files, err := os.ReadDir(dir)
			if err != nil || !conflict && len(files) != 0 || conflict && len(files) != 1 {
				t.Fatalf("unexpected leftovers: %v, %v", files, err)
			}
			if conflict {
				if got, err := os.ReadFile(dest); err != nil || string(got) != "external" {
					t.Fatalf("concurrent file lost: %q, %v", got, err)
				}
			}
		})
	}
}

func TestTransferRejectsUnsafeFilename(t *testing.T) {
	names := []string{"", ".", "..", "../x", "a/b", "a\\b", "a\x00b"}
	if runtime.GOOS == "windows" {
		names = append(names, "con", "LPT1.mkv", "trailing.", "space ", "a:b", "a?b", "a|b", "a*b", "a<b", "a>b", "a\"b")
	}
	m := &model{ctx: context.Background(), picker: &picker{dir: t.TempDir()}}
	for _, name := range names {
		m.picker.item.FileName = name
		if cmd := m.startTransfer(); cmd != nil || !m.failed || m.job != nil {
			t.Fatalf("started transfer for unsafe file %q", name)
		}
	}
}
