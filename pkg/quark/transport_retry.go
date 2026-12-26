package quark

import (
	"context"
	"errors"
	"io"
	"net"
)

// isRetryableTransportError identifies failures before an HTTP response was
// received. Only idempotent callers use this classification; application
// errors such as 14007 are never retried here.
func isRetryableTransportError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()) {
		return true
	}
	return isRetryableSyscallError(err)
}
