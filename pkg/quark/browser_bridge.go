package quark

import "context"

// browserBridge is implemented on macOS and Windows by the isolated official
// desktop renderer (officialBridge). It executes first-party JSON API requests
// inside the official renderer via XMLHttpRequest, so the wire request uses
// the same Chromium TLS/HTTP2 stack, cookies and native header interception as
// the official application itself.
type browserBridge interface {
	fetchXHR(ctx context.Context, method, rawURL string, body []byte, contentType string) (status int, respBody []byte, ct string, err error)
	Close()
}

type browserBridgeFactory func(ctx context.Context, store *CookieStore, auth NativeAuth) (browserBridge, error)
