//go:build !darwin

package quark

import "context"

func newOfficialBrowserBridge(context.Context, *CookieStore, NativeAuth) (browserBridge, error) {
	return nil, ErrOfficialLoginUnavailable
}
