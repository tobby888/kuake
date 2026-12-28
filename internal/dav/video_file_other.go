//go:build !windows

package dav

import "os"

func createVideoFile(dir string) (*os.File, error) {
	file, err := os.CreateTemp(dir, "quarkdav-video-*")
	if err != nil {
		return nil, err
	}
	// Keep only the open descriptor, even if the process exits abruptly.
	if err := os.Remove(file.Name()); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}
