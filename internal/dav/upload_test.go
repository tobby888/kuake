package dav_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"testing"
)

func TestUploadIncrementalHashAndSeekFallback(t *testing.T) {
	e := newEnv(t, false, false)
	body := bytes.Repeat([]byte("0123456789"), 100000)
	e.mock.AddRapidData(body)
	resp, got := e.do(t, e.req(t, "PUT", "/rapid.bin", bytes.NewReader(body), false))
	if resp.StatusCode != http.StatusCreated || e.mock.CommitCount() != 0 {
		t.Fatalf("incremental PUT didn't trigger rapid upload: status=%d body=%s", resp.StatusCode, got)
	}
	if node, ok := e.mock.FindByPath("/rapid.bin"); !ok || !bytes.Equal(node.Data, body) {
		t.Fatal("rapid upload content mismatch")
	}

	f, err := e.fs.OpenFile(context.Background(), "/seek.bin", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("XY")); err != nil {
		t.Fatal(err)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 6 {
		t.Fatalf("rewritten file size: %v, %v", st, err)
	}
	e.mock.AddRapidData([]byte("abXYef"))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if n, ok := e.mock.FindByPath("/seek.bin"); !ok || string(n.Data) != "abXYef" || e.mock.CommitCount() != 0 {
		t.Fatal("seek did not rehash the final file for rapid upload")
	}
}

func TestUploadCopyReadFailureNeverPublishes(t *testing.T) {
	e := newEnv(t, false, false)
	e.mock.CreateFile("0", "movie.mkv", []byte("contents"))
	e.mock.SetCDNFailStatus(http.StatusNotFound)
	req := e.req(t, "COPY", "/movie.mkv", nil, false)
	req.Header.Set("Destination", e.url("/copy.mkv"))
	resp, _ := e.do(t, req)
	if resp.StatusCode < 400 || e.mock.PreCount() != 0 {
		t.Fatalf("failed COPY response=%d upload attempts=%d", resp.StatusCode, e.mock.PreCount())
	}
	if _, ok := e.mock.FindByPath("/copy.mkv"); ok {
		t.Fatal("published the destination after a source read error")
	}
}
