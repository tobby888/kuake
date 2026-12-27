//go:build !darwin && !windows

package quark

import "context"

// OfficialLoginAvailable reports whether an installed official desktop client
// can be used as an isolated native account bridge on this platform.
func OfficialLoginAvailable() bool { return false }

// LoginWithOfficialQR is implemented on macOS and Windows.
func (c *Client) LoginWithOfficialQR(context.Context, LoginHooks) (AccountInfo, error) {
	return AccountInfo{}, ErrOfficialLoginUnavailable
}
