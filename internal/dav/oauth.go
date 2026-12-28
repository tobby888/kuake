package dav

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/kuake/quarkdav/pkg/quark"
)

// The official Skill has no delete API. A replacement PUT needs to delete
// its backup, and x/net/webdav calls RemoveAll for overwriting COPY/MOVE.
func withOAuthGuard(next http.Handler, fs *FileSystem, mode DownloadMode) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			http.Error(w, quark.ErrOAuthUnsupported.Error(), http.StatusForbidden)
			return
		case http.MethodGet, http.MethodHead:
			if mode == DownloadRedirect {
				http.Error(w, "302 重定向请改用 relay 中转模式。"+quark.ErrOAuthUnsupported.Error(), http.StatusForbidden)
				return
			}
		case http.MethodOptions:
			next.ServeHTTP(w, r)
			// x/net/webdav sets Allow without committing the response.
			allow := w.Header().Get("Allow")
			if strings.Contains(allow, "DELETE") {
				allow = strings.Replace(allow, ", DELETE", "", 1)
				w.Header().Set("Allow", strings.Replace(allow, ", PUT", "", 1))
			}
			return
		case "MOVE", "COPY":
			// Check before COPY requests a signed download for its source.
			// Leave malformed destinations and explicit no-overwrite requests
			// to x/net/webdav for the usual 400/502 and 412 responses.
			dst, err := url.Parse(r.Header.Get("Destination"))
			if err == nil && dst.Path != "" && (dst.Host == "" || dst.Host == r.Host) && r.Header.Get("Overwrite") != "F" {
				fs.client.InvalidateCache()
				if _, err := fs.Stat(r.Context(), dst.Path); err == nil {
					http.Error(w, quark.ErrOAuthUnsupported.Error(), http.StatusForbidden)
					return
				}
			}
			fallthrough
		case http.MethodPut:
			ow := &oauthWriteResponse{ResponseWriter: w}
			r = r.WithContext(context.WithValue(r.Context(), oauthWriteKey{}, ow))
			w = ow
		}
		next.ServeHTTP(w, r)
	})
}

// x/net/webdav turns PUT open/close failures into generic 404/405 replies.
// Carry just this permission failure from the actual, fresh lookup (including
// the final check under writeMu) to the response. Other errors pass through.
type oauthWriteKey struct{}
type oauthWriteResponse struct {
	http.ResponseWriter
	denied bool
}

func denyOAuthWrite(ctx context.Context) error {
	if w, ok := ctx.Value(oauthWriteKey{}).(*oauthWriteResponse); ok {
		w.denied = true
	}
	return quark.ErrOAuthUnsupported
}

func (w *oauthWriteResponse) WriteHeader(code int) {
	if w.denied {
		http.Error(w.ResponseWriter, quark.ErrOAuthUnsupported.Error(), http.StatusForbidden)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *oauthWriteResponse) Write(p []byte) (int, error) {
	if w.denied {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
