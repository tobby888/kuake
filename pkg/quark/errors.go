package quark

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

var (
	// ErrAuthExpired means the saved login session is missing, expired, or was
	// rejected by the API. The user must run `quarkdav login` again.
	ErrAuthExpired = errors.New("quark: login expired or missing")
	// ErrNotFound maps known "not found" business codes and HTTP 404.
	ErrNotFound = errors.New("quark: not found")
	// ErrConflict maps duplicate-name errors.
	ErrConflict = errors.New("quark: already exists")
	// ErrInvalidName maps the API's illegal-filename code.
	ErrInvalidName = errors.New("quark: invalid file name")
	// ErrQuotaExceeded means the account has run out of space.
	ErrQuotaExceeded = errors.New("quark: storage quota exceeded")
	// ErrTooLarge means the file exceeds the account's per-file limit.
	ErrTooLarge = errors.New("quark: file too large")
	// ErrRateLimited means the service is throttling requests.
	ErrRateLimited = errors.New("quark: rate limited")
	// ErrDownloadUnsupported means the drive refuses to hand out a download
	// URL for this file. The official desktop error table maps 23018 and 38001
	// to "文件不支持下载", 41060 to "版权文件不支持下载" and 25004 to
	// "文件总大小超限". These are policy answers, not transient failures.
	ErrDownloadUnsupported = errors.New("quark: file does not support download")
	// ErrOfflineInvalidLink means the value is not a magnet:? URI.
	ErrOfflineInvalidLink = errors.New("quark: invalid offline link")
	// ErrOfflineTimeout means the cloud did not finish parsing within 60s.
	ErrOfflineTimeout = errors.New("quark: offline parse timed out")
	// ErrShareLinkInvalid means the text is not a recognised Quark share link.
	ErrShareLinkInvalid = errors.New("quark: invalid share link")
	// ErrSharePasscodeRequired means the share needs an extraction code.
	ErrSharePasscodeRequired = errors.New("quark: share passcode required")
	// ErrShareExpired means the share was deleted, expired, or cancelled.
	ErrShareExpired = errors.New("quark: share expired or deleted")
	// ErrShareNotFound means the share listing is empty.
	ErrShareNotFound = errors.New("quark: no files in share")
)

// APIError is a structured business or HTTP error returned by Quark.
type APIError struct {
	HTTPStatus int
	Status     int
	Code       int
	Message    string
	Endpoint   string
	// Tip is the user-facing text from the official desktop client's error
	// table (for example "文件不支持下载" for code 23018).
	Tip string
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("quark API")
	if e.Endpoint != "" {
		b.WriteString(" ")
		b.WriteString(e.Endpoint)
	}
	if e.HTTPStatus != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.HTTPStatus)
	}
	if e.Code != 0 {
		fmt.Fprintf(&b, ": code=%d", e.Code)
	}
	if e.Tip != "" {
		b.WriteString(": ")
		b.WriteString(e.Tip)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

// Is lets callers use errors.Is with the sentinel errors above.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrAuthExpired:
		return e.Code == 31001 || e.Code == 31004 || e.Code == 11000 || e.Code == 11001 || e.HTTPStatus == http.StatusUnauthorized
	case ErrNotFound:
		return e.Code == 14013 || e.Code == 21001 || e.HTTPStatus == http.StatusNotFound
	case ErrConflict:
		return e.Code == 23008
	case ErrInvalidName:
		return e.Code == 14012
	case ErrQuotaExceeded:
		return e.Code == 32003
	case ErrTooLarge:
		return e.Code == 32004
	case ErrRateLimited:
		return e.Code == 429 || e.Code == 42900 || e.HTTPStatus == http.StatusTooManyRequests
	case ErrDownloadUnsupported:
		return e.Code == 23018 || e.Code == 38001 || e.Code == 41060 || e.Code == 25004
	}
	return false
}

func (e *APIError) Temporary() bool {
	return e.HTTPStatus == http.StatusTooManyRequests || e.HTTPStatus >= 500
}

// SessionValidationError describes a syntactically successful Drive response
// that still did not contain a usable directory list. It carries only numeric
// envelope fields, the server message, and the *shape/keys* of data, never
// response values or credentials.
type SessionValidationError struct {
	HTTPStatus int
	Status     int
	Code       int
	Message    string
	DataShape  string
}

func (e *SessionValidationError) Error() string {
	if e == nil {
		return "<nil>"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "drive validation unusable response (HTTP %d, status=%d, code=%d, data=%s)", e.HTTPStatus, e.Status, e.Code, e.DataShape)
	if e.Message != "" {
		b.WriteString(", message=")
		b.WriteString(e.Message)
	}
	return b.String()
}

func validationDataShape(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "absent"
	}
	if trimmed == "null" {
		return "null"
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) == nil {
		keys := make([]string, 0, len(object))
		for key := range object {
			if len(key) == 0 || len(key) > 48 {
				continue
			}
			safe := true
			for _, r := range key {
				if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
					continue
				}
				safe = false
				break
			}
			if safe {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return "object(no named fields)"
		}
		if len(keys) > 12 {
			return "object(" + strings.Join(keys[:12], ",") + ",...)"
		}
		return "object(" + strings.Join(keys, ",") + ")"
	}
	var array []json.RawMessage
	if json.Unmarshal(raw, &array) == nil {
		return fmt.Sprintf("array(%d)", len(array))
	}
	return fmt.Sprintf("non-container(%d bytes)", len(raw))
}

func newSessionValidationError(env *envelope, data string) *SessionValidationError {
	message := env.Message
	if message == "" {
		message = env.Msg
	}
	return &SessionValidationError{
		HTTPStatus: env.HTTPStatus,
		Status:     env.Status,
		Code:       env.Code,
		Message:    trimForError(message, 180),
		DataShape:  data,
	}
}

func trimForError(s string, limit int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}

func apiError(endpoint string, httpStatus int, env envelope) *APIError {
	msg := env.Message
	if msg == "" {
		msg = env.Msg
	}
	return &APIError{
		HTTPStatus: httpStatus,
		Status:     env.Status,
		Code:       env.Code,
		Message:    trimForError(msg, 300),
		Endpoint:   endpoint,
		Tip:        driveErrorTips[env.Code],
	}
}

// driveErrorTips is the download-relevant subset of the official desktop
// client's driveRequest error table (renderer index.js, driveRequest module).
var driveErrorTips = map[int]string{
	14013: "文件不存在",
	21001: "云端已不存在该文件",
	23005: "下载失败，请稍后重试",
	23018: "文件不支持下载",
	25004: "文件总大小超限",
	25008: "下载链接失效",
	31001: "请重新登录",
	32003: "空间不足",
	32004: "文件大小超限",
	38001: "文件不支持下载",
	41060: "版权文件不支持下载",
	43004: "本地时间差异较大",
}
