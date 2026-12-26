package main

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

func TestTransferOptions(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	options := transferFlags(fs)
	if err := fs.Parse([]string{"--segment-mib", "8", "--no-prefetch"}); err != nil {
		t.Fatal(err)
	}
	opts, err := options()
	if err != nil || opts.DownloadSegmentSize != 8<<20 || !opts.DisablePrefetch {
		t.Fatal("incorrect transfer options")
	}
}

func TestServePolicyBeforeSessionAccess(t *testing.T) {
	for _, key := range []string{"QUARK_COOKIE", "QUARKDAV_USER", "QUARKDAV_PASSWORD"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		args []string
		part string
	}{
		{[]string{"--download-mode", "302"}, "302"},
		{[]string{"--addr", "localhost:8080", "--download-mode", "redirect", "--user", "user", "--password", "test"}, "302"},
		{[]string{"--addr", "0.0.0.0:8080", "--user", "user", "--password", "test"}, "通配"},
		{[]string{"--addr", "192.168.1.2:8080"}, "密码"},
		{[]string{"--segment-mib", "33"}, "segment-mib"},
	} {
		args := append([]string{"--session", filepath.Join(t.TempDir(), "missing.json")}, tc.args...)
		if err := runServe(args); err == nil || !strings.Contains(err.Error(), tc.part) {
			t.Errorf("got %v, want %q", err, tc.part)
		}
	}
}
