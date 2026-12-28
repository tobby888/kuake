package dav

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Let Windows reclaim each chunk with its handle, including on process
// termination. Closing and then removing by name can race a scanner or leave
// a file behind when a console window is closed.
func createVideoFile(dir string) (*os.File, error) {
	name, err := filepath.Abs(filepath.Join(dir, "quarkdav-video-"+randomHex(12)))
	if err != nil {
		return nil, &os.PathError{Op: "abs", Path: dir, Err: err}
	}
	// CreateFile bypasses os.OpenFile's automatic extended-length prefixes.
	path := name
	if len(path) >= windows.MAX_PATH && !strings.HasPrefix(path, `\\?\`) && !strings.HasPrefix(path, `\\.\`) {
		if rest, unc := strings.CutPrefix(path, `\\`); unc {
			path = `\\?\UNC\` + rest
		} else {
			path = `\\?\` + path
		}
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: name, Err: err}
	}
	const flags = windows.FILE_ATTRIBUTE_TEMPORARY | windows.FILE_FLAG_DELETE_ON_CLOSE | windows.FILE_FLAG_OPEN_REPARSE_POINT
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}
