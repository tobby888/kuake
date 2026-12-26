package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var macBundles = map[int]struct{ executable, identifier string }{
	infuse: {"Infuse", "com.firecore.infuse"},
	vlc:    {"VLC", "org.videolan.vlc"},
	mpv:    {"mpv", "io.mpv"},
}

// macPlayerPath checks the binary even when Launch Services will open the
// enclosing bundle. This also excludes stale Spotlight entries and empty apps.
func macPlayerPath(id int, bundle string) string {
	app, ok := macBundles[id]
	if !ok || !filepath.IsAbs(bundle) {
		return ""
	}
	bundle = filepath.Clean(bundle)
	if !strings.EqualFold(filepath.Ext(bundle), ".app") {
		return ""
	}
	exe := filepath.Join(bundle, "Contents", "MacOS", app.executable)
	if !executable(exe) {
		return ""
	}
	if id == infuse {
		return bundle
	}
	return exe
}

func platformPlayers() map[int]string {
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return detectMacPlayers(dirs, spotlightBundles)
}

// Ask Spotlight once for the missing applications by bundle identifier.
// This works with renamed bundles and does not launch them or walk the disk.
func spotlightBundles(ctx context.Context, query string) []string {
	cmd := exec.CommandContext(ctx, "/usr/bin/mdfind", "-0", query)
	cmd.Env = childEnvironment()
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return strings.Split(string(out), "\x00")
}

func detectMacPlayers(dirs []string, lookup func(context.Context, string) []string) map[int]string {
	found := make(map[int]string)
	var missing []string
	for id, app := range macBundles {
		names := []string{app.executable + ".app"}
		if id == infuse {
			names = append(names, "infuse.localized/infuse.app")
		}
		for _, dir := range dirs {
			for _, name := range names {
				if path := macPlayerPath(id, filepath.Join(dir, name)); path != "" {
					found[id] = path
					break
				}
			}
			if found[id] != "" {
				break
			}
		}
		if found[id] == "" {
			missing = append(missing, `kMDItemCFBundleIdentifier == "`+app.identifier+`"`)
		}
	}
	if len(missing) == 0 {
		return found
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	for _, bundle := range lookup(ctx, strings.Join(missing, " || ")) {
		if ctx.Err() != nil || len(found) == len(macBundles) {
			break
		}
		if strings.Contains(bundle, "/.Trash/") || strings.Contains(bundle, "/.Trashes/") {
			continue
		}
		for id := range macBundles {
			if found[id] != "" {
				continue
			}
			if path := macPlayerPath(id, bundle); path != "" {
				found[id] = path
				break
			}
		}
	}
	return found
}
