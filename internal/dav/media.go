package dav

import (
	"context"
	"mime"
	"net/http"
	"path"
	"runtime"
	"strings"

	"golang.org/x/net/webdav"
)

var _ webdav.ContentTyper = (*fileInfo)(nil)

// Registry and system MIME tables vary by machine. In particular .ts can be
// advertised as TypeScript, and MKV or subtitle types can be missing entirely.
var mediaTypes = map[string]string{
	".mkv":  "video/x-matroska",
	".mk3d": "video/x-matroska",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/quicktime",
	".avi":  "video/x-msvideo",
	".ts":   "video/mp2t",
	".mts":  "video/mp2t",
	".m2ts": "video/mp2t",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".webm": "video/webm",
	".flv":  "video/x-flv",
	".wmv":  "video/x-ms-wmv",
	".vob":  "video/mpeg",
	".3gp":  "video/3gpp",
	".rmvb": "video/vnd.rn-realvideo",
	".m3u":  "audio/x-mpegurl",
	".m3u8": "application/vnd.apple.mpegurl",
	".mka":  "audio/x-matroska",
	".m4a":  "audio/mp4",
	".mp3":  "audio/mpeg",
	".aac":  "audio/aac",
	".flac": "audio/flac",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".opus": "audio/ogg",
	".srt":  "application/x-subrip",
	".ass":  "text/x-ssa",
	".ssa":  "text/x-ssa",
	".vtt":  "text/vtt",
}

// IsVideo reports whether the file has a known video extension.
func IsVideo(name string) bool {
	return strings.HasPrefix(mediaTypes[strings.ToLower(path.Ext(name))], "video/")
}

// Only explicit player identifiers should start a rolling cache. Generic
// clients (including Lavf) may be probes or ordinary file downloads.
func isRollingClient(userAgent string) bool {
	ua := strings.ToLower(userAgent)
	if strings.Contains(ua, "infuse") || strings.Contains(ua, "firecore") {
		return true
	}
	if runtime.GOOS == "windows" {
		for _, token := range strings.Fields(ua) {
			product, _, _ := strings.Cut(token, "/")
			switch product {
			case "potplayer", "potplayer64", "potplayermini", "potplayermini64", "vlc", "libvlc", "mpv":
				return true
			}
		}
	}
	return false
}

// Conditional requests must evaluate validators against the normal listing.
func isMediaSeek(r *http.Request) bool {
	if r.Method != http.MethodGet || mediaTypes[strings.ToLower(path.Ext(r.URL.Path))] == "" {
		return false
	}
	for name := range r.Header {
		if strings.HasPrefix(name, "If-") {
			return false
		}
	}
	return true
}

// ContentType is used for both DAV:getcontenttype and HTTP responses. Always
// supply a type so a library scan or tail probe never causes a sniffing GET.
func (fi *fileInfo) ContentType(context.Context) (string, error) {
	ext := strings.ToLower(path.Ext(fi.Name()))
	if typ, ok := mediaTypes[ext]; ok {
		return typ, nil
	}
	if typ := mime.TypeByExtension(ext); typ != "" {
		return typ, nil
	}
	// A file without a known extension can still have a useful media type.
	// DAV properties are inserted into XML, so omit parameters and markup.
	if typ, _, err := mime.ParseMediaType(fi.item.FormatType); err == nil &&
		(strings.HasPrefix(typ, "video/") || strings.HasPrefix(typ, "audio/")) &&
		!strings.ContainsAny(typ, "<>&") {
		return typ, nil
	}
	return "application/octet-stream", nil
}
