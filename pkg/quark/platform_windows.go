//go:build windows

package quark

import (
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/sys/windows/registry"
)

var (
	windowsModelOnce sync.Once
	windowsModelName string
)

// windowsDeviceModel mirrors the renderer's getDeviceInfo() path: on Windows it
// takes the manufacturer (for example "ASUSTeK COMPUTER INC."), strips
// parenthesized/bracketed suffixes and truncates to 20 characters + "...".
func windowsDeviceModel() string {
	windowsModelOnce.Do(func() {
		windowsModelName = "Windows"
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
		if err != nil {
			return
		}
		defer key.Close()
		raw, _, err := key.GetStringValue("SystemManufacturer")
		if err != nil {
			return
		}
		name := sanitizeOfficialDeviceModel(raw)
		if name == "" {
			return
		}
		if utf8.RuneCountInString(name) > 20 {
			name = string([]rune(name)[:20]) + "..."
		}
		windowsModelName = name
	})
	return windowsModelName
}

func sanitizeOfficialDeviceModel(raw string) string {
	var b strings.Builder
	inParen := false
	for _, r := range raw {
		switch r {
		case '(':
			inParen = true
		case ')':
			inParen = false
		case '[', ']':
		default:
			if !inParen {
				b.WriteRune(r)
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
