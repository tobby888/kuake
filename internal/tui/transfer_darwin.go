package tui

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// The verified file and destination are on the same volume. Prefer an
// exclusive rename, including on external drives that lack hard links.
func publishDownload(ctx context.Context, staged, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := unix.RenamexNp(staged, target, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		return publishByLink(ctx, staged, target)
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: staged, New: target, Err: err}
	}
	return nil
}
