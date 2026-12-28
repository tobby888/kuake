package quark

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultUploadPartSize = 10 << 20
	uploadWorkers         = 3
	maxOSSParts           = 10000
	maxOSSPartSize        = 5 << 30
	ossUserAgent          = "aliyun-sdk-js/6.6.1 Chrome 98.0.4758.80 on Windows 10 64-bit"
	ossDateLayout         = "Mon, 02 Jan 2006 15:04:05 GMT"
)

// ---------------------------------------------------------------------------
// Upload: pre -> update/hash (rapid upload) -> OSS multipart -> finish

type uploadSession struct {
	TaskID     string
	FID        string
	UploadID   string
	ObjKey     string
	UploadURL  string
	Bucket     string
	AuthInfo   json.RawMessage
	Callback   json.RawMessage
	FormatType string
	PartSize   int64
}

type UploadedPart struct {
	PartNumber int
	ETag       string
}

type xmlUploadPart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartUpload struct {
	XMLName xml.Name        `xml:"CompleteMultipartUpload"`
	Parts   []xmlUploadPart `xml:"Part"`
}

// UploadHasher computes Quark's two rapid-upload checksums in one pass.
// Use NewUploadHasher before writing and only hash bytes successfully staged.
type UploadHasher struct {
	md5, sha1 hash.Hash
	size      int64
}

func NewUploadHasher() *UploadHasher {
	return &UploadHasher{md5: md5.New(), sha1: sha1.New()}
}

func (h *UploadHasher) Write(p []byte) (int, error) {
	_, _ = h.md5.Write(p)
	_, _ = h.sha1.Write(p)
	h.size += int64(len(p))
	return len(p), nil
}

// UploadLocalFile uploads a local regular file to parentFID under fileName.
// It computes MD5/SHA1 for Quark's rapid-upload check and falls back to OSS
// multipart upload.
func (c *Client) UploadLocalFile(ctx context.Context, parentFID, fileName, localPath string, modTime time.Time) (string, error) {
	return c.uploadLocalFile(ctx, parentFID, fileName, localPath, modTime, nil, nil)
}

// UploadLocalFileWithProgress reports the number of bytes accepted per OSS
// part. Calls may be concurrent. Empty and instant uploads do not call progress.
// A file is only committed once the function returns successfully.
func (c *Client) UploadLocalFileWithProgress(ctx context.Context, parentFID, fileName, localPath string, modTime time.Time, progress func(int64)) (string, error) {
	return c.uploadLocalFile(ctx, parentFID, fileName, localPath, modTime, nil, progress)
}

// UploadStagedFile reuses checksums computed when staging an immutable file.
// Pass nil if any bytes were overwritten or written out of order.
func (c *Client) UploadStagedFile(ctx context.Context, parentFID, fileName, localPath string, digest *UploadHasher) (string, error) {
	return c.uploadLocalFile(ctx, parentFID, fileName, localPath, time.Time{}, digest, nil)
}

func (c *Client) uploadLocalFile(ctx context.Context, parentFID, fileName, localPath string, modTime time.Time, digest *UploadHasher, progress func(int64)) (string, error) {
	if parentFID == "" {
		parentFID = rootFID
	}
	if err := ValidateName(fileName); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("open upload source: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("stat upload source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("upload source must be a regular file")
	}
	if c.IsOAuth() {
		return c.uploadOAuth(ctx, parentFID, fileName, file, info, modTime, digest, progress)
	}
	size := info.Size()
	if digest == nil {
		digest, err = hashLocalFile(ctx, file)
		if err != nil {
			return "", err
		}
	}
	if digest.md5 == nil || digest.sha1 == nil || digest.size != size {
		return "", errors.New("upload checksums do not match source size")
	}
	md5Hex := hex.EncodeToString(digest.md5.Sum(nil))
	sha1Hex := hex.EncodeToString(digest.sha1.Sum(nil))
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(fileName)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	if mediaType, _, err := mime.ParseMediaType(mimeType); err == nil && mediaType != "" {
		mimeType = mediaType
	}
	if modTime.IsZero() {
		modTime = info.ModTime()
	}
	nowMs := modTime.UTC().UnixMilli()
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	prePayload := map[string]any{
		"ccp_hash_update": true,
		"dir_name":        "",
		"file_name":       fileName,
		"format_type":     mimeType,
		"l_created_at":    nowMs,
		"l_updated_at":    nowMs,
		"pdir_fid":        parentFID,
		"size":            size,
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/upload/pre", nil, prePayload)
	if err != nil {
		return "", fmt.Errorf("upload/pre: %w", err)
	}
	var pre struct {
		TaskID     string          `json:"task_id"`
		Finish     bool            `json:"finish"`
		FID        string          `json:"fid"`
		UploadID   string          `json:"upload_id"`
		ObjKey     string          `json:"obj_key"`
		UploadURL  string          `json:"upload_url"`
		Bucket     string          `json:"bucket"`
		AuthInfo   json.RawMessage `json:"auth_info"`
		Callback   json.RawMessage `json:"callback"`
		FormatType string          `json:"format_type"`
	}
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &pre); err != nil {
			return "", fmt.Errorf("decode upload/pre: %w", err)
		}
	}
	if pre.Finish {
		return c.uploadFinalFID(ctx, parentFID, fileName, pre.FID)
	}
	if pre.TaskID == "" {
		return "", errors.New("upload/pre response is missing task_id")
	}
	var meta struct {
		PartSize int64 `json:"part_size"`
	}
	if len(env.Metadata) > 0 {
		_ = json.Unmarshal(env.Metadata, &meta)
	}
	partSize := meta.PartSize
	if partSize <= 0 {
		partSize = defaultUploadPartSize
	}
	formatType := strings.TrimSpace(pre.FormatType)
	if formatType == "" {
		formatType = mimeType
	}
	sess := uploadSession{
		TaskID: pre.TaskID, FID: pre.FID, UploadID: pre.UploadID, ObjKey: pre.ObjKey,
		UploadURL: pre.UploadURL, Bucket: pre.Bucket, AuthInfo: pre.AuthInfo,
		Callback: pre.Callback, FormatType: formatType, PartSize: partSize,
	}

	hashEnv, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/update/hash", nil, map[string]any{
		"md5": md5Hex, "sha1": sha1Hex, "task_id": sess.TaskID,
	})
	if err != nil {
		return "", fmt.Errorf("upload/update/hash: %w", err)
	}
	var hashResult struct {
		Finish bool   `json:"finish"`
		FID    string `json:"fid"`
	}
	if len(hashEnv.Data) > 0 {
		if err := json.Unmarshal(hashEnv.Data, &hashResult); err != nil {
			return "", fmt.Errorf("decode upload/hash: %w", err)
		}
	}
	if hashResult.Finish {
		fid := hashResult.FID
		if fid == "" {
			fid = sess.FID
		}
		return c.uploadFinalFID(ctx, parentFID, fileName, fid)
	}
	if sess.UploadID == "" || sess.ObjKey == "" || sess.UploadURL == "" || sess.Bucket == "" {
		return "", errors.New("upload/pre returned an unsupported layout (missing old-style OSS fields); see docs/protocol.md")
	}

	parts, err := c.uploadParts(ctx, sess, file, size, progress)
	if err != nil {
		return "", err
	}
	current, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("check upload source: %w", err)
	}
	if current.Size() != size || !current.ModTime().Equal(info.ModTime()) {
		return "", errors.New("source file changed while uploading")
	}
	if err := c.completeUpload(ctx, sess, parts); err != nil {
		return "", err
	}
	finishEnv, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/upload/finish", nil, map[string]any{
		"obj_key": sess.ObjKey,
		"task_id": sess.TaskID,
	})
	if err != nil {
		return "", fmt.Errorf("upload/finish: %w", err)
	}
	var finishData struct {
		FID string `json:"fid"`
	}
	if len(finishEnv.Data) > 0 {
		_ = json.Unmarshal(finishEnv.Data, &finishData)
	}
	fid := finishData.FID
	if fid == "" {
		fid = sess.FID
	}
	return c.uploadFinalFID(ctx, parentFID, fileName, fid)
}

// Keep the service's preferred part size unless it would exceed an OSS
// limit. Even the largest supported part is streamed from a SectionReader.
func uploadLayout(size, preferred int64) (partSize int64, count int, err error) {
	if size > maxOSSParts*maxOSSPartSize {
		return 0, 0, fmt.Errorf("OSS multipart upload: %w", ErrTooLarge)
	}
	partSize = min(maxOSSPartSize, max(preferred, (size+maxOSSParts-1)/maxOSSParts))
	if size == 0 {
		return partSize, 1, nil
	}
	return partSize, int(1 + (size-1)/partSize), nil
}

// Workers own disjoint slots in parts, so the commit XML remains in ascending
// order even if requests finish out of sequence. A failed part cancels its
// siblings, and all readers stop before the caller closes the source file.
func (c *Client) uploadParts(ctx context.Context, sess uploadSession, file *os.File, size int64, progress func(int64)) ([]UploadedPart, error) {
	partSize, count, err := uploadLayout(size, sess.PartSize)
	if err != nil {
		return nil, err
	}
	parts := make([]UploadedPart, count)
	workers := min(count, uploadWorkers)
	if size < 1<<20 {
		workers = 1
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var next atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				number := int(next.Add(1))
				if number > count {
					return
				}
				offset := int64(number-1) * partSize
				length := min(partSize, size-offset)
				etag, err := c.uploadPart(ctx, sess, number, file, offset, length)
				if err != nil {
					cancel(err)
					return
				}
				parts[number-1] = UploadedPart{PartNumber: number, ETag: etag}
				if progress != nil && length != 0 {
					progress(length)
				}
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return parts, nil
}

func (c *Client) uploadFinalFID(ctx context.Context, parentFID, fileName, candidate string) (string, error) {
	c.invalidateAll()
	if candidate != "" {
		return candidate, nil
	}
	item, err := c.FindChild(ctx, parentFID, fileName)
	if err != nil {
		return "", fmt.Errorf("upload finished but the new file could not be found: %w", err)
	}
	return item.FID, nil
}

func hashLocalFile(ctx context.Context, f *os.File) (*UploadHasher, error) {
	h := NewUploadHasher()
	buf := make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			return h, nil
		}
		if err != nil {
			return nil, fmt.Errorf("hash upload source: %w", err)
		}
	}
}

func buildOSSCanonicalResource(bucket, objKey string) string {
	key := strings.TrimPrefix(objKey, "/")
	if bucket != "" {
		return "/" + strings.Trim(bucket, "/") + "/" + key
	}
	return "/" + key
}

func escapeOSSKey(key string) string {
	key = strings.TrimPrefix(key, "/")
	if key == "" {
		return ""
	}
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}

// buildOSSURL builds the virtual-hosted OSS URL. Loopback/IP hosts (only used
// by tests or a local mock) use path-style /bucket/key because bucket.localhost
// may not resolve.
func (c *Client) buildOSSURL(uploadURL, bucket, objKey string, query url.Values) (string, error) {
	raw := strings.TrimSpace(uploadURL)
	if raw == "" {
		return "", errors.New("empty OSS upload_url")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid OSS upload_url")
	}
	if u.Host == "" {
		return "", errors.New("OSS upload_url has no host")
	}
	if strings.EqualFold(u.Scheme, "http") && !c.opts.AllowInsecure {
		u.Scheme = "https"
	}
	if u.Scheme != "https" && !(c.opts.AllowInsecure && u.Scheme == "http") {
		return "", fmt.Errorf("unsafe OSS URL scheme %q", u.Scheme)
	}
	cleanKey := strings.TrimPrefix(objKey, "/")
	escapedKey := escapeOSSKey(cleanKey)
	host := u.Hostname()
	local := isLoopbackHost(host) || net.ParseIP(host) != nil
	if local {
		basePath := strings.TrimRight(u.Path, "/")
		rawBasePath := strings.TrimRight(u.EscapedPath(), "/")
		switch {
		case basePath != "":
			if cleanKey != "" {
				u.Path = basePath + "/" + cleanKey
				u.RawPath = rawBasePath + "/" + escapedKey
			}
		case bucket != "":
			if cleanKey != "" {
				u.Path = "/" + bucket + "/" + cleanKey
				u.RawPath = "/" + url.PathEscape(bucket) + "/" + escapedKey
			} else {
				u.Path = "/" + bucket
				u.RawPath = "/" + url.PathEscape(bucket)
			}
		default:
			u.Path = "/" + cleanKey
			u.RawPath = "/" + escapedKey
		}
	} else {
		if bucket != "" && !strings.HasPrefix(host, bucket+".") {
			u.Host = bucket + "." + u.Host
		}
		u.Path = "/" + cleanKey
		u.RawPath = "/" + escapedKey
	}
	if u.RawPath != "" && u.EscapedPath() == u.Path && strings.ContainsAny(u.Path, "%") == false {
		// Keep RawPath only when it differs from the default escaping.
		if escaped := (&url.URL{Path: u.Path}).EscapedPath(); escaped == u.RawPath {
			u.RawPath = ""
		}
	}
	if len(query) > 0 {
		q := u.Query()
		for k, vals := range query {
			q[k] = append([]string(nil), vals...)
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func buildPartAuthMeta(mimeType, timeStr, bucket, objKey, uploadID string, partNumber int) string {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return fmt.Sprintf("PUT\n\n%s\n%s\nx-oss-date:%s\nx-oss-user-agent:%s\n%s?partNumber=%d&uploadId=%s",
		mimeType, timeStr, timeStr, ossUserAgent, buildOSSCanonicalResource(bucket, objKey), partNumber, uploadID)
}

func buildCommitAuthMeta(contentMD5, timeStr, callbackB64, bucket, objKey, uploadID string) string {
	resource := buildOSSCanonicalResource(bucket, objKey)
	if callbackB64 != "" {
		return fmt.Sprintf("POST\n%s\napplication/xml\n%s\nx-oss-callback:%s\nx-oss-date:%s\nx-oss-user-agent:%s\n%s?uploadId=%s",
			contentMD5, timeStr, callbackB64, timeStr, ossUserAgent, resource, uploadID)
	}
	return fmt.Sprintf("POST\n%s\napplication/xml\n%s\nx-oss-date:%s\nx-oss-user-agent:%s\n%s?uploadId=%s",
		contentMD5, timeStr, timeStr, ossUserAgent, resource, uploadID)
}

// OSSAuthorize requests a per-request authorization from Quark's upload/auth
// endpoint, binding the canonical OSS signature string to the task's auth_info.
func (c *Client) uploadAuth(ctx context.Context, sess uploadSession, authMeta string) (authKey string, uploadURLOverride string, err error) {
	authInfo := sess.AuthInfo
	if len(authInfo) == 0 {
		authInfo = json.RawMessage("null")
	}
	payload := map[string]any{
		"task_id":   sess.TaskID,
		"auth_info": authInfo,
		"auth_meta": authMeta,
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/upload/auth", nil, payload)
	if err != nil {
		return "", "", fmt.Errorf("upload/auth: %w", err)
	}
	var data struct {
		AuthKey   string `json:"auth_key"`
		UploadURL string `json:"upload_url"`
	}
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return "", "", fmt.Errorf("decode upload/auth: %w", err)
		}
	}
	if strings.TrimSpace(data.AuthKey) == "" {
		return "", "", errors.New("upload/auth returned an empty auth_key")
	}
	return data.AuthKey, strings.TrimSpace(data.UploadURL), nil
}

func parseOSSErrorCode(body []byte) string {
	var e struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(body, &e) == nil {
		return trimForError(e.Code, 64)
	}
	return ""
}

// net/http includes the request URL in its errors. It can carry the upload
// ID or signed query parameters and must not appear in access logs.
func ossRequestError(err error) error {
	var e *url.Error
	if errors.As(err, &e) {
		return e.Err
	}
	return err
}

func (c *Client) uploadPart(ctx context.Context, sess uploadSession, partNumber int, file io.ReaderAt, offset, length int64) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		gmtDate := time.Now().UTC().Format(ossDateLayout)
		authMeta := buildPartAuthMeta(sess.FormatType, gmtDate, sess.Bucket, sess.ObjKey, sess.UploadID, partNumber)
		authKey, authURLOverride, err := c.uploadAuth(ctx, sess, authMeta)
		if err != nil {
			lastErr = err
			if attempt == 2 || errors.Is(err, ErrAuthExpired) || errors.Is(err, ErrNotFound) {
				return "", err
			}
			if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
				return "", err
			}
			continue
		}
		targetBase := sess.UploadURL
		if authURLOverride != "" {
			targetBase = authURLOverride
		}
		q := url.Values{}
		q.Set("partNumber", strconv.Itoa(partNumber))
		q.Set("uploadId", sess.UploadID)
		partURL, err := c.buildOSSURL(targetBase, sess.Bucket, sess.ObjKey, q)
		if err != nil {
			return "", err
		}
		// Recreate the exact section on every retry. No shared file offset,
		// no chunk-sized allocation, and an explicit empty body for size 0.
		var body io.Reader = http.NoBody
		if length > 0 {
			body = io.NewSectionReader(file, offset, length)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, partURL, body)
		if err != nil {
			return "", errors.New("invalid OSS part URL")
		}
		req.ContentLength = length
		req.Header.Set("Authorization", authKey)
		req.Header.Set("Content-Type", sess.FormatType)
		req.Header.Set("X-Oss-Date", gmtDate)
		req.Header.Set("X-Oss-User-Agent", ossUserAgent)
		req.Header.Set("Referer", "https://pan.quark.cn/")
		req.Header.Set("Origin", "https://pan.quark.cn")
		resp, err := c.dataClient.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("OSS part #%d PUT: %w", partNumber, ossRequestError(err))
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if attempt == 2 {
				return "", lastErr
			}
			if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
				return "", err
			}
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
		code := parseOSSErrorCode(respBody)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && code == "" {
			etag := strings.TrimSpace(resp.Header.Get("ETag"))
			if etag == "" {
				// Missing ETags are uncommon. Only pay for a local re-read in
				// this case, keeping the common path free of per-part hashing.
				sum := md5.New()
				if _, err := io.CopyN(sum, io.NewSectionReader(file, offset, length), length); err != nil {
					return "", fmt.Errorf("hash upload part %d: %w", partNumber, err)
				}
				etag = `"` + hex.EncodeToString(sum.Sum(nil)) + `"`
			}
			return etag, nil
		}
		lastErr = fmt.Errorf("OSS part #%d PUT failed (HTTP %d, code=%s)", partNumber, resp.StatusCode, code)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			delay := time.Duration(attempt+1) * 300 * time.Millisecond
			if resp.StatusCode == http.StatusTooManyRequests {
				if ra := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ra > delay {
					delay = ra
				}
				if delay > 30*time.Second {
					return "", lastErr
				}
			}
			if attempt < 2 {
				if err := sleepWithContext(ctx, delay); err != nil {
					return "", err
				}
				continue
			}
		}
		return "", lastErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("OSS part #%d PUT failed", partNumber)
	}
	return "", lastErr
}

func (c *Client) completeUpload(ctx context.Context, sess uploadSession, parts []UploadedPart) error {
	doc := completeMultipartUpload{Parts: make([]xmlUploadPart, 0, len(parts))}
	for _, p := range parts {
		doc.Parts = append(doc.Parts, xmlUploadPart{PartNumber: p.PartNumber, ETag: p.ETag})
	}
	body, err := xml.Marshal(doc)
	if err != nil {
		return err
	}
	fullXML := append([]byte(xml.Header), body...)
	sum := md5.Sum(fullXML)
	contentMD5 := base64.StdEncoding.EncodeToString(sum[:])
	callbackB64 := ""
	callbackTrim := bytes.TrimSpace(sess.Callback)
	if len(callbackTrim) > 0 && string(callbackTrim) != "null" && string(callbackTrim) != "{}" && string(callbackTrim) != `""` {
		callbackB64 = base64.StdEncoding.EncodeToString(callbackTrim)
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		gmtDate := time.Now().UTC().Format(ossDateLayout)
		authMeta := buildCommitAuthMeta(contentMD5, gmtDate, callbackB64, sess.Bucket, sess.ObjKey, sess.UploadID)
		authKey, override, err := c.uploadAuth(ctx, sess, authMeta)
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrAuthExpired) || errors.Is(err, ErrNotFound) {
				return err
			}
			if attempt < 2 {
				if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
					return err
				}
				continue
			}
			break
		}
		targetBase := sess.UploadURL
		if override != "" {
			targetBase = override
		}
		q := url.Values{}
		q.Set("uploadId", sess.UploadID)
		commitURL, err := c.buildOSSURL(targetBase, sess.Bucket, sess.ObjKey, q)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, commitURL, bytes.NewReader(fullXML))
		if err != nil {
			return errors.New("invalid OSS commit URL")
		}
		req.ContentLength = int64(len(fullXML))
		req.Header.Set("Authorization", authKey)
		req.Header.Set("Content-MD5", contentMD5)
		req.Header.Set("Content-Type", "application/xml")
		req.Header.Set("X-Oss-Date", gmtDate)
		req.Header.Set("X-Oss-User-Agent", ossUserAgent)
		if callbackB64 != "" {
			req.Header.Set("X-Oss-Callback", callbackB64)
		}
		req.Header.Set("Referer", "https://pan.quark.cn/")
		req.Header.Set("Origin", "https://pan.quark.cn")
		resp, err := c.dataClient.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("OSS CompleteMultipartUpload request: %w", ossRequestError(err))
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt < 2 {
				if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
					return err
				}
				continue
			}
			break
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		code := parseOSSErrorCode(respBody)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && code == "" {
			return nil
		}
		if code == "" {
			code = fmt.Sprintf("HTTP%d", resp.StatusCode)
		}
		lastErr = fmt.Errorf("OSS CompleteMultipartUpload failed (HTTP %d, code=%s)", resp.StatusCode, code)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
			if attempt < 2 {
				if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
					return err
				}
				continue
			}
		}
		break
	}
	if lastErr == nil {
		lastErr = errors.New("OSS CompleteMultipartUpload failed")
	}
	return lastErr
}
