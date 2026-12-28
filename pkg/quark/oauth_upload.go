package quark

import (
	"context"
	"crypto/md5"
	"encoding"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type oauthUploadBody func(signature string) (map[string]any, error)

type oauthUploadURL struct {
	Number int    `json:"part_number"`
	URL    string `json:"upload_url"`
	Auth   struct {
		Signature string `json:"signature"`
	} `json:"signature_info"`
}

type oauthUploadReply struct {
	TaskID   string            `json:"task_id"`
	FID      string            `json:"fid"`
	Finish   bool              `json:"finish"`
	PartSize int64             `json:"part_size"`
	URLs     []oauthUploadURL  `json:"upload_urls"`
	Headers  map[string]string `json:"common_headers"`
}

type oauthUploadPart struct {
	Number     int              `json:"part_number"`
	Size       int64            `json:"part_size"`
	Checkpoint *oauthCheckpoint `json:"parallel_sha1_ctx,omitempty"`
}

type oauthCheckpoint struct {
	Offset int64     `json:"part_offset"`
	H      [5]uint32 `json:"h"`
}

// The Skill includes five SHA-1 chaining words at each part boundary. Read
// the standard library's versioned checkpoint, never the final padded digest.
func (h *UploadHasher) oauthCheckpoint(offset int64) (*oauthCheckpoint, error) {
	m, ok := h.sha1.(encoding.BinaryMarshaler)
	if !ok {
		return nil, errors.New("当前 SHA-1 实现不支持分片上传")
	}
	b, err := m.MarshalBinary()
	if err != nil || len(b) < 24 || string(b[:4]) != "sha\x01" {
		return nil, errors.New("无法读取上传分片校验信息")
	}
	p := &oauthCheckpoint{Offset: offset}
	for i := range p.H {
		p.H[i] = binary.BigEndian.Uint32(b[4+i*4:])
	}
	return p, nil
}

// Read the two short samples requested by the official upload_pre protocol.
func addUploadSamples(body map[string]any, file io.ReaderAt, size int64, userID, signature string) error {
	body["proof_version"] = "v1"
	for i, input := range []string{userID + signature, strconv.FormatInt(size, 10)} {
		key := strconv.Itoa(i + 1)
		first := md5.Sum([]byte(input))
		seed := md5.Sum([]byte(hex.EncodeToString(first[:])))
		body["proof_seed"+key] = hex.EncodeToString(seed[:])
		var sample []byte
		if size > 0 {
			offset := int64(binary.BigEndian.Uint64(seed[:8]) % uint64(size))
			sample = make([]byte, min(8, size-offset))
			if _, err := file.ReadAt(sample, offset); err != nil {
				return err
			}
		}
		body["proof_code"+key] = base64.StdEncoding.EncodeToString(sample)
	}
	return nil
}

// Multipart metadata needs prefix checksums at the server-selected offsets.
// Hash in one bounded-memory pass, and stream the actual PUTs from disk.
func oauthUploadParts(ctx context.Context, file io.ReaderAt, size, partSize int64) ([]oauthUploadPart, *UploadHasher, error) {
	if partSize <= 0 || partSize > maxOSSPartSize || size > partSize*maxOSSParts {
		return nil, nil, errors.New("夸克返回了无效的分片大小")
	}
	digest := NewUploadHasher()
	buf := make([]byte, 256<<10)
	var parts []oauthUploadPart
	for offset := int64(0); offset < size; {
		p := oauthUploadPart{Number: len(parts) + 1, Size: min(partSize, size-offset)}
		if offset != 0 {
			state, err := digest.oauthCheckpoint(offset)
			if err != nil {
				return nil, nil, err
			}
			p.Checkpoint = state
		}
		parts = append(parts, p)
		for end := offset + p.Size; offset < end; {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			block := buf[:min(int64(len(buf)), end-offset)]
			if _, err := file.ReadAt(block, offset); err != nil {
				return nil, nil, err
			}
			_, _ = digest.Write(block)
			offset += int64(len(block))
		}
	}
	return parts, digest, nil
}

func (c *Client) uploadOAuth(ctx context.Context, parent, name string, file *os.File, info os.FileInfo, modTime time.Time, digest *UploadHasher, progress func(int64)) (string, error) {
	size := info.Size()
	if modTime.IsZero() {
		modTime = info.ModTime()
	}
	small := size <= 10<<20
	auth := c.oauth.snapshot()
	contentType, _, _ := mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(filepath.Ext(name))))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	body := map[string]any{
		"file_name": name, "pdir_fid": parent, "size": size, "format_type": contentType,
		"l_created_at": modTime.UnixMilli(), "l_updated_at": modTime.UnixMilli(),
		"agent_id": oauthAgentID, "device_id": auth.DeviceID,
		"parallel_upload": true, "hash_update": !small, "sha1": "",
	}
	var parts []oauthUploadPart
	if small {
		if digest == nil {
			var err error
			digest, err = hashLocalFile(ctx, file)
			if err != nil {
				return "", err
			}
		}
		if digest.size != size || digest.sha1 == nil || digest.md5 == nil {
			return "", errors.New("上传校验信息与文件大小不符")
		}
		state, err := digest.oauthCheckpoint(0)
		if err != nil {
			return "", err
		}
		parts = []oauthUploadPart{{Number: 1, Size: size, Checkpoint: state}}
		body["part_info_list"] = parts
		body["sha1"] = hex.EncodeToString(digest.sha1.Sum(nil))
		body["md5"] = hex.EncodeToString(digest.md5.Sum(nil))
	}
	preBody := oauthUploadBody(func(signature string) (map[string]any, error) {
		return body, addUploadSamples(body, file, size, auth.UserID, signature)
	})
	var pre oauthUploadReply
	if err := c.openAPI(ctx, http.MethodPost, "/open/v1/file/upload_pre", nil, preBody, &pre); err != nil {
		return "", err
	}
	if pre.Finish {
		return c.uploadFinalFID(ctx, parent, name, pre.FID)
	}
	if pre.TaskID == "" {
		return "", errors.New("上传预处理未返回任务编号")
	}
	updateHash := func() (oauthUploadReply, error) {
		payload := map[string]string{"task_id": pre.TaskID, "sha1": hex.EncodeToString(digest.sha1.Sum(nil)), "md5": hex.EncodeToString(digest.md5.Sum(nil))}
		var result oauthUploadReply
		err := c.openAPI(ctx, http.MethodPost, "/open/v1/file/update/hash", nil, payload, &result)
		return result, err
	}
	if !small {
		var err error
		parts, digest, err = oauthUploadParts(ctx, file, size, pre.PartSize)
		if err != nil {
			return "", err
		}
		result, err := updateHash()
		if err != nil {
			return "", err
		}
		if result.Finish {
			return c.uploadFinalFID(ctx, parent, name, result.FID)
		}
	}
	type etag struct {
		Number int    `json:"part_number"`
		ETag   string `json:"etag"`
	}
	uploaded := make([]etag, 0, len(parts))
	var offset int64
	for i := 0; i < len(parts); i += 100 {
		batch := parts[i:min(i+100, len(parts))]
		urls := pre
		if !small {
			urls = oauthUploadReply{}
			query := map[string]any{"task_id": pre.TaskID, "part_info_list": batch}
			if err := c.openAPI(ctx, http.MethodPost, "/open/v1/file/get_upload_urls", nil, query, &urls); err != nil {
				return "", err
			}
			if urls.Headers == nil {
				urls.Headers = pre.Headers
			}
		}
		byNumber := make(map[int]oauthUploadURL, len(urls.URLs))
		for _, u := range urls.URLs {
			if small && u.Number == 0 {
				u.Number = 1
			}
			byNumber[u.Number] = u
		}
		for _, p := range batch {
			tag, err := c.putOAuthPart(ctx, byNumber[p.Number], urls.Headers, io.NewSectionReader(file, offset, p.Size))
			if err != nil {
				return "", fmt.Errorf("上传第 %d 片失败: %w", p.Number, err)
			}
			uploaded = append(uploaded, etag{Number: p.Number, ETag: tag})
			offset += p.Size
			if progress != nil && p.Size > 0 {
				progress(p.Size)
			}
		}
	}
	current, err := file.Stat()
	if err != nil || current.Size() != size || !current.ModTime().Equal(info.ModTime()) {
		return "", errors.New("上传期间源文件已更改")
	}
	finish := map[string]any{"task_id": pre.TaskID, "part_info_list": uploaded}
	var result oauthUploadReply
	err = c.openAPI(ctx, http.MethodPost, "/open/v1/file/upload_finish", nil, finish, &result)
	var api *APIError
	if !small && errors.As(err, &api) && api.Code == 43009 {
		// The service has not recorded the hash yet. Re-report it once.
		result, err = updateHash()
		if err == nil && !result.Finish {
			err = c.openAPI(ctx, http.MethodPost, "/open/v1/file/upload_finish", nil, finish, &result)
		}
	}
	if err != nil {
		return "", err
	}
	if !result.Finish {
		return "", errors.New("夸克未确认上传完成")
	}
	return c.uploadFinalFID(ctx, parent, name, result.FID)
}

func (c *Client) putOAuthPart(ctx context.Context, part oauthUploadURL, headers map[string]string, section *io.SectionReader) (string, error) {
	u, err := c.validateDataURL(part.URL)
	if err != nil || part.Auth.Signature == "" || (u.Scheme != "https" && !isLoopbackHost(u.Hostname())) {
		return "", errors.New("夸克返回的分片上传信息无效")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), section)
	if err != nil {
		return "", errors.New("无法创建分片上传请求")
	}
	req.ContentLength = section.Size()
	if req.ContentLength == 0 {
		req.Body = http.NoBody
	}
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "cookie", "authorization", "proxy-authorization", "host", "content-length", "transfer-encoding":
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", part.Auth.Signature)
	resp, err := c.dataClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("分片上传网络请求失败")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	tag := resp.Header.Get("ETag")
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || tag == "" {
		return "", fmt.Errorf("上传服务未确认分片 (HTTP %d)", resp.StatusCode)
	}
	return tag, nil
}
