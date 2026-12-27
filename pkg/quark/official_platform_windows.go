//go:build windows

package quark

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
)

const officialWindowsExecutableEnv = "QUARKDAV_OFFICIAL_QUARK_EXE"

// officialClientExecutable locates the actually versioned Windows client
// executable. The root quark.exe beside an InstallLocation can be an older
// bootstrapper, so version subdirectories with both quark.exe and
// resources\app.asar are preferred and selected by numeric version order.
func officialClientExecutable() (string, error) {
	if override := strings.TrimSpace(os.Getenv(officialWindowsExecutableEnv)); override != "" {
		if isRegularFile(override) {
			return override, nil
		}
		return "", fmt.Errorf("%w: %s is not a regular executable", ErrOfficialLoginUnavailable, officialWindowsExecutableEnv)
	}
	for _, root := range officialWindowsInstallRoots() {
		if exe := selectOfficialWindowsExecutable(root); exe != "" {
			return exe, nil
		}
	}
	return "", ErrOfficialLoginUnavailable
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func officialWindowsInstallRoots() []string {
	var roots []string
	type uninstallKey struct {
		hive registry.Key
		path string
	}
	locations := []uninstallKey{
		{registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.LOCAL_MACHINE, `Software\Microsoft\Windows\CurrentVersion\Uninstall`},
		{registry.LOCAL_MACHINE, `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
	}
	for _, loc := range locations {
		parent, err := registry.OpenKey(loc.hive, loc.path, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		names, _ := parent.ReadSubKeyNames(-1)
		_ = parent.Close()
		for _, name := range names {
			key, err := registry.OpenKey(loc.hive, loc.path+`\`+name, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			displayName, _, _ := key.GetStringValue("DisplayName")
			location, _, _ := key.GetStringValue("InstallLocation")
			_ = key.Close()
			lowerName := strings.ToLower(displayName)
			if location == "" || !(strings.Contains(lowerName, "quark") || strings.Contains(displayName, "夸克")) {
				continue
			}
			roots = append(roots, location)
		}
	}
	for _, env := range []string{"LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
		if base := strings.TrimSpace(os.Getenv(env)); base != "" {
			roots = append(roots, filepath.Join(base, "Programs", "Quark"), filepath.Join(base, "Quark"))
		}
	}
	seen := make(map[string]bool, len(roots))
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		key := strings.ToLower(filepath.Clean(root))
		if root == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, root)
	}
	return out
}

type windowsQuarkVersion struct {
	parts [4]int
	path  string
}

func parseWindowsQuarkVersion(name string) ([4]int, bool) {
	var parts [4]int
	fields := strings.Split(name, ".")
	if len(fields) != len(parts) {
		return parts, false
	}
	for i, field := range fields {
		if field == "" {
			return parts, false
		}
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

func versionPartsLess(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// selectOfficialWindowsExecutable is pure filesystem selection so it can be
// tested without an installed client. It returns "" when no usable executable
// layout exists.
func selectOfficialWindowsExecutable(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	entries, err := os.ReadDir(root)
	if err == nil {
		var versions []windowsQuarkVersion
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			parts, ok := parseWindowsQuarkVersion(entry.Name())
			if !ok {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			exe := filepath.Join(dir, "quark.exe")
			asar := filepath.Join(dir, "resources", "app.asar")
			if isRegularFile(exe) && isRegularFile(asar) {
				versions = append(versions, windowsQuarkVersion{parts: parts, path: exe})
			}
		}
		sort.Slice(versions, func(i, j int) bool {
			return versionPartsLess(versions[i].parts, versions[j].parts)
		})
		if len(versions) > 0 {
			return versions[len(versions)-1].path
		}
	}
	// Some layouts install the versioned resources directly under the root.
	exe := filepath.Join(root, "quark.exe")
	asar := filepath.Join(root, "resources", "app.asar")
	if isRegularFile(exe) && isRegularFile(asar) {
		return exe
	}
	return ""
}

func configureOfficialCommand(cmd *exec.Cmd) {
	// The official Windows binary is a GUI process. Avoid allocating a console
	// window; stopOfficialProcess terminates the root and all descendants via
	// taskkill /T.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// stopOfficialProcess terminates this isolated process tree. Chromium spawns
// GPU, renderer, network, crashpad and utility children; killing only the
// launcher would leave helpers holding the temporary profile open.
func stopOfficialProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	kill := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	_ = kill.Run()
	cancel()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}
