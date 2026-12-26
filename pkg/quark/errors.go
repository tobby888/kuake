package quark

import (
	"errors"
	"fmt"
	"net/http"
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
		return e.Code == 31001 || e.Code == 31004 || e.HTTPStatus == http.StatusUnauthorized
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
		return e.Code == 429 || e.HTTPStatus == http.StatusTooManyRequests
	case ErrDownloadUnsupported:
		return e.Code == 23018 || e.Code == 38001 || e.Code == 41060 || e.Code == 25004
	}
	return false
}

func (e *APIError) Temporary() bool {
	return e.HTTPStatus == http.StatusTooManyRequests || e.HTTPStatus >= 500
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
