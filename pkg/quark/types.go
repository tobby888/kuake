package quark

import (
	"encoding/json"
	"html"
	"strconv"
	"strings"
	"time"
)

type envelope struct {
	Status   int             `json:"status"`
	Code     int             `json:"code"`
	Message  string          `json:"message"`
	Msg      string          `json:"msg"`
	Data     json.RawMessage `json:"data"`
	Metadata json.RawMessage `json:"metadata"`
	// HTTPStatus is response metadata for diagnostics, never decoded from JSON.
	HTTPStatus int `json:"-"`
}

// FileItem is the subset of a Quark drive entry used by a WebDAV mount.
type FileItem struct {
	FID        string `json:"fid"`
	FileName   string `json:"file_name"`
	PdirFID    string `json:"pdir_fid"`
	Size       int64  `json:"size"`
	FormatType string `json:"format_type"`
	Status     int    `json:"status"`
	Dir        bool   `json:"dir"`
	File       *bool  `json:"file"`
	FileType   int    `json:"file_type"`
	MD5        string `json:"md5"`
	SHA1       string `json:"sha1"`
	UpdatedAt  int64  `json:"updated_at"`
	LUpdatedAt int64  `json:"l_updated_at"`
	CreatedAt  int64  `json:"created_at"`
}

// IsDir reports whether the entry is a folder. Quark returns both "dir" and a
// "file" boolean on different endpoints; either signal is sufficient.
func (f FileItem) IsDir() bool {
	return f.Dir || (f.File != nil && !*f.File)
}

// ModTime converts Quark's Unix timestamp into a time.Time. Depending on the
// endpoint the value may be seconds, milliseconds, or microseconds.
func (f FileItem) ModTime() time.Time {
	for _, v := range []int64{f.LUpdatedAt, f.UpdatedAt, f.CreatedAt} {
		if v <= 0 {
			continue
		}
		switch {
		case v > 1e14:
			return time.UnixMicro(v).UTC()
		case v > 1e11:
			return time.UnixMilli(v).UTC()
		default:
			return time.Unix(v, 0).UTC()
		}
	}
	return time.Time{}
}

// CleanFileName reverses the HTML entity escaping occasionally returned by the
// drive endpoints and rejects names that cannot be represented as one WebDAV
// path segment.
func CleanFileName(raw string) string {
	name := html.UnescapeString(raw)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return ""
	}
	return name
}

func decodeFileItems(raw json.RawMessage) ([]FileItem, error) {
	var items []FileItem
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	for i := range items {
		if name := CleanFileName(items[i].FileName); name != "" {
			items[i].FileName = name
		}
	}
	return items, nil
}

// flexInt reads an integer from a JSON number or a numeric string.
func flexInt(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	s = strings.Trim(s, `"`)
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f)
	}
	return 0
}

type listMetadata struct {
	Total int64
	Count int64
}

func decodeListMetadata(raw json.RawMessage) listMetadata {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return listMetadata{}
	}
	return listMetadata{Total: flexInt(m["_total"]), Count: flexInt(m["_count"])}
}
