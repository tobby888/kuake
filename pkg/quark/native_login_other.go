//go:build !darwin

package quark

import "context"

// OfficialLoginAvailable reports whether the installed macOS official client
// can be used as an isolated native account bridge.
func OfficialLoginAvailable() bool { return false }

// LoginWithOfficialQR is implemented only on macOS.
func (c *Client) LoginWithOfficialQR(context.Context, LoginHooks) (AccountInfo, error) {
	return AccountInfo{}, ErrOfficialLoginUnavailable
}
