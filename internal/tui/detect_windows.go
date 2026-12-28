package tui

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// Only use registration data to locate a known executable. Never execute
// a shell command, arguments or the uninstaller from a registry value.
func registeredPlayerPath(raw string, names []string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, `"`) {
		var ok bool
		raw, _, ok = strings.Cut(raw[1:], `"`)
		if !ok {
			return ""
		}
	} else {
		// Find the end of an unquoted executable in the original string.
		// Case conversion can change byte offsets in Unicode directory names.
		const ext = ".exe"
		for end, r := range raw {
			if end >= len(ext) && strings.ContainsRune(", \t", r) && strings.EqualFold(raw[end-len(ext):end], ext) {
				raw = raw[:end]
				break
			}
		}
	}
	if strings.Contains(raw, "%") {
		expanded, err := registry.ExpandString(raw)
		if err != nil {
			return ""
		}
		raw = expanded
	}
	if !filepath.IsAbs(raw) || strings.HasPrefix(filepath.ToSlash(raw), "//") {
		return ""
	}
	for _, name := range names {
		if strings.EqualFold(filepath.Base(raw), name) && executable(raw) {
			return filepath.Clean(raw)
		}
	}
	return playerInDir(raw, names)
}

// The native and 32-bit registry views can point to different installations.
func platformPlayers() map[int]string {
	found := make(map[int]string)
	for _, id := range localPlayers {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
				file := windowsPlayer(id, func(key, value string) string {
					k, err := registry.OpenKey(root, key, registry.QUERY_VALUE|view)
					if err != nil {
						return ""
					}
					defer k.Close()
					v, _, _ := k.GetStringValue(value)
					return v
				})
				if file != "" {
					found[id] = file
					break
				}
			}
			if found[id] != "" {
				break
			}
		}
		if found[id] == "" {
			found[id] = windowsDefaultPath(id)
		}
	}
	return found
}

func windowsPlayer(id int, read func(key, value string) string) string {
	const current = `Software\Microsoft\Windows\CurrentVersion\`
	names := playerExecutables(id)
	lookup := func(key string, values ...string) string {
		for _, value := range values {
			if file := registeredPlayerPath(read(key, value), names); file != "" {
				return file
			}
		}
		return ""
	}
	for _, name := range names {
		key := current + `App Paths\` + name
		if file := lookup(key, ""); file != "" {
			return file
		}
		// Path can contain several search directories. Only split this value,
		// never a shell command or its arguments.
		for _, path := range filepath.SplitList(read(key, "Path")) {
			if file := registeredPlayerPath(path, names); file != "" {
				return file
			}
		}
	}
	var products []string
	switch id {
	case potPlayer:
		products = []string{"PotPlayer64", "PotPlayer"}
		for _, product := range products {
			if file := lookup(`Software\DAUM\`+product, "ProgramPath", "ProgramFolder"); file != "" {
				return file
			}
		}
	case vlc:
		products = []string{"VLC media player", "VLC"}
		if file := lookup(`Software\VideoLAN\VLC`, "InstallDir", ""); file != "" {
			return file
		}
	case mpv:
		products = []string{"mpv"}
	default:
		return ""
	}
	for _, name := range names {
		if file := lookup(`Software\Classes\Applications\`+name+`\shell\open\command`, ""); file != "" {
			return file
		}
	}
	for _, product := range products {
		if file := lookup(current+`Uninstall\`+product, "InstallLocation", "DisplayIcon"); file != "" {
			return file
		}
		if file := lookup(`Software\Classes\`+product+`\shell\open\command`, ""); file != "" {
			return file
		}
	}
	return ""
}

func windowsDefaultPath(id int) string {
	names := playerExecutables(id)
	folders := map[int][]string{
		potPlayer: {"DAUM/PotPlayer", "PotPlayer", "PotPlayer64"},
		vlc:       {"VideoLAN/VLC", "VLC"},
		mpv:       {"mpv"},
	}
	for _, variable := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		root := os.Getenv(variable)
		if !filepath.IsAbs(root) {
			continue
		}
		for _, sub := range folders[id] {
			if file := playerInDir(filepath.Join(root, sub), names); file != "" {
				return file
			}
			if variable == "LOCALAPPDATA" {
				if file := playerInDir(filepath.Join(root, "Programs", sub), names); file != "" {
					return file
				}
			}
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
		return playerInDir(filepath.Join(local, "Microsoft", "WinGet", "Links"), names)
	}
	return ""
}
