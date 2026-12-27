package dav_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

func BenchmarkCachedMediaStat(b *testing.B) {
	drive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pdir_fid") == "0" {
			fmt.Fprint(w, `{"data":{"list":[{"fid":"dir","file_name":"films","dir":true}]}}`)
			return
		}
		fmt.Fprint(w, `{"metadata":{"_total":1000},"data":{"list":[`)
		for i := 0; i < 999; i++ {
			fmt.Fprintf(w, `{"fid":"%d","file_name":"%d.mkv"},`, i, i)
		}
		fmt.Fprint(w, `{"fid":"movie","file_name":"movie.mkv"}]}}`)
	}))
	defer drive.Close()
	c := quark.NewClient(nil, quark.Options{DriveBaseURL: drive.URL, CacheTTL: time.Hour})
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: true, TempDir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	if _, err := fs.Stat(ctx, "/films/movie.mkv"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := fs.Stat(ctx, "/films/movie.mkv"); err != nil {
			b.Fatal(err)
		}
	}
}
