//go:build unix

package quark

import (
	"errors"
	"syscall"
)

func isRetryableSyscallError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case syscall.EADDRNOTAVAIL, syscall.EADDRINUSE, syscall.ECONNREFUSED,
		syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ETIMEDOUT,
		syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.ENETDOWN,
		syscall.EPIPE, syscall.EAGAIN, syscall.EINTR, syscall.ENOBUFS:
		return true
	default:
		return false
	}
}
