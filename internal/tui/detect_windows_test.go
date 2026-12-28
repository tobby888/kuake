//go:build windows

package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsPlayerRegistry(t *testing.T) {
	const (
		appPaths = `Software\Microsoft\Windows\CurrentVersion\App Paths\`
		potApp   = appPaths + "PotPlayerMini64.exe"
		potInfo  = `Software\DAUM\PotPlayer64`
		potSetup = `Software\Microsoft\Windows\CurrentVersion\Uninstall\PotPlayer64`
		potOpen  = `Software\Classes\Applications\PotPlayerMini64.exe\shell\open\command`
	)
	root := t.TempDir()
	// These files only have to be regular files. Nothing in this test
	// accesses the actual registry or runs the selected program.
	makeExe := func(folder, name string) string {
		t.Helper()
		dir := filepath.Join(root, "自选安装位置", folder)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(dir, name)
		if err := os.WriteFile(exe, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return exe
	}
	pot := makeExe("Media Tools 64", "PotPlayerMini64.exe")
	pot32 := makeExe("Media Tools 32", "PotPlayerMini.exe")
	portable := makeExe("Portable.exe", "PotPlayerMini64.exe")
	localized := makeExe("İstanbul", "PotPlayerMini64.exe")
	t.Setenv("QUARKDAV_TEST_POT_DIR", filepath.Dir(pot))
	t.Setenv("PATH", filepath.Dir(pot)) // registry lookup must not fall back to PATH
	videoLAN := makeExe("视频播放", "vlc.exe")
	mpvExe := makeExe("Portable", "mpv.exe")
	uninstall := makeExe("Setup", "Uninstall.exe")
	gone := filepath.Join(root, "moved", "PotPlayerMini64.exe")
	folderOnly := filepath.Join(root, "empty", "PotPlayerMini64.exe")
	if err := os.MkdirAll(folderOnly, 0700); err != nil {
		t.Fatal(err)
	}

	type entry struct{ key, value, data string }
	cases := []struct {
		name    string
		id      int
		entries []entry
		want    string
	}{
		{"app paths with trailing space", potPlayer, []entry{{potApp, "", `"` + pot + `" `}}, pot},
		{"app paths alternate field", potPlayer, []entry{{potApp, "Path", `"` + pot + `" `}}, pot},
		{"app paths directory list", potPlayer, []entry{{potApp, "Path", `"` + filepath.Dir(gone) + `";"%QUARKDAV_TEST_POT_DIR%"`}}, pot},
		{"app paths rejects relative and network directories", potPlayer, []entry{{potApp, "Path", `.;\\server\share;..`}}, ""},
		{"expandable install path", potPlayer, []entry{{potApp, "", `"%QUARKDAV_TEST_POT_DIR%\PotPlayerMini64.exe"`}}, pot},
		{"32 bit application", potPlayer, []entry{{appPaths + "PotPlayerMini.exe", "", pot32}}, pot32},
		{"vendor program folder", potPlayer, []entry{{potInfo, "ProgramFolder", filepath.Dir(pot)}}, pot},
		{"vendor program path", potPlayer, []entry{{potInfo, "ProgramPath", pot}}, pot},
		{"missing app path falls back", potPlayer, []entry{{potApp, "", gone}, {potInfo, "ProgramPath", pot}}, pot},
		{"quoted command with arguments", potPlayer, []entry{{potOpen, "", `"` + pot + `" "%1" /new`}}, pot},
		{"exe directory in unquoted command", potPlayer, []entry{{potOpen, "", portable + ` "%1"`}}, portable},
		{"unicode case mapping in unquoted command", potPlayer, []entry{{potOpen, "", localized + ` "%1"`}}, localized},
		{"protocol command", potPlayer, []entry{{`Software\Classes\potplayer\shell\open\command`, "", pot + ` "%1"`}}, pot},
		{"icon with index", potPlayer, []entry{{potSetup, "DisplayIcon", `"` + pot + `",0`}}, pot},
		{"unquoted icon", potPlayer, []entry{{potSetup, "DisplayIcon", pot + ",-1"}}, pot},
		{"install location", potPlayer, []entry{{potSetup, "InstallLocation", filepath.Dir(pot)}}, pot},
		{"vlc app path", vlc, []entry{{appPaths + "vlc.exe", "", videoLAN}}, videoLAN},
		{"vlc install folder", vlc, []entry{{`Software\VideoLAN\VLC`, "InstallDir", filepath.Dir(videoLAN)}}, videoLAN},
		{"mpv app path", mpv, []entry{{appPaths + "mpv.exe", "", mpvExe}}, mpvExe},
		{"obsolete registration", potPlayer, []entry{{potApp, "", gone}}, ""},
		{"folder named like executable", potPlayer, []entry{{potApp, "", folderOnly}}, ""},
		{"uninstaller icon", potPlayer, []entry{{potSetup, "DisplayIcon", uninstall + ",0"}}, ""},
		{"uninstaller command", potPlayer, []entry{{potSetup, "UninstallString", `"` + uninstall + `" /S`}}, ""},
		{"wrong binary", potPlayer, []entry{{potApp, "", videoLAN}}, ""},
		{"wrong executable with player argument", potPlayer, []entry{{potOpen, "", `"` + uninstall + `" "` + pot + `"`}}, ""},
		{"unclosed quote", potPlayer, []entry{{potApp, "", `"` + pot}}, ""},
		{"not registered", potPlayer, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read := func(key, value string) string {
				for _, e := range tc.entries {
					if strings.EqualFold(key, e.key) && strings.EqualFold(value, e.value) {
						return e.data
					}
				}
				return ""
			}
			if got := windowsPlayer(tc.id, read); !strings.EqualFold(got, tc.want) {
				t.Fatalf("detected %q, want %q", got, tc.want)
			}
		})
	}
}
