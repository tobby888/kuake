//go:build !unix

package quark

// Non-Unix builds still retry net.Error timeouts, temporary DNS failures and
// closed streams through the portable classification above.
func isRetryableSyscallError(error) bool { return false }
