//go:build !windows && !darwin

package tui

import "context"

func publishDownload(ctx context.Context, staged, target string) error {
	return publishByLink(ctx, staged, target)
}
