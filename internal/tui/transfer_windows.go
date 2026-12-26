package tui

import (
	"context"

	"golang.org/x/sys/windows"
)

// The temporary file is on the same volume. MoveFileEx without
// REPLACE_EXISTING works on removable media and refuses a competing target.
func publishDownload(_ context.Context, staged, target string) error {
	from, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, 0)
}
