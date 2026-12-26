//go:build !windows

package tui

import (
	"context"
	"errors"
	"io"
	"os"
)

func publishDownload(ctx context.Context, staged, target string) error {
	if err := os.Link(staged, target); err == nil || errors.Is(err, os.ErrExist) {
		return err
	}

	// Some removable and network filesystems don't support hard links.
	// Preserve exclusive creation there too, at the cost of one local copy.
	src, err := os.Open(staged)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	owned, err := out.Stat()
	if err != nil {
		_ = out.Close()
		return err
	}
	complete := false
	defer func() {
		if !complete {
			removeOwnedFile(target, owned)
			_ = out.Close()
		}
	}()
	buf := make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := src.Read(buf)
		if n > 0 {
			if _, writeErr := out.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	complete = true
	return nil
}
