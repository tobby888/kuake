package quark_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
)

func oauthUploadClient(t *testing.T, transport uploadTransport) *quark.Client {
	t.Helper()
	c := quark.NewClient(quark.NewCookieStore("legacy=private"), quark.Options{
		OAuth:     &quark.OAuthSession{AccessToken: "test-token", UserID: "user", DeviceID: "device"},
		Transport: transport,
	})
	t.Cleanup(c.Close)
	return c
}

func oauthUploadResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

// Verify upload_pre, transfer to a separate object store, and completion
// as a single flow. Only the request-scoped part signature can reach OSS.
func TestOAuthUpload(t *testing.T) {
	const partSize = 5 << 20
	for _, tc := range []struct {
		name  string
		size  int
		parts int
	}{
		{"small", 257, 1},
		{"multipart", 2*partSize + 43, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := patternData(tc.size)
			src := uploadTempFile(t, "data.bin", data)
			wantMD5, wantSHA1 := md5Hex(data), fmt.Sprintf("%x", sha1.Sum(data))
			token := "test-token"
			var pre, hashes, urls, puts, finishes int
			large := tc.parts > 1
			client := oauthUploadClient(t, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if r.Header.Get("Cookie") != "" {
					t.Fatal("cookie leaked to upload")
				}
				if r.URL.Host == "storage.example" {
					puts++
					if r.Method != "PUT" || r.URL.Path != fmt.Sprintf("/%d", puts) ||
						r.Header.Get("Authorization") != fmt.Sprintf("part-%d", puts) ||
						r.Header.Get("X-Oss-Test") != "custom" || r.Header.Get("X-Pan-Token") != "" ||
						r.Header.Get("Proxy-Authorization") != "" || r.URL.Query().Has("access_token") {
						t.Fatal("unexpected credentials or part signature at object store")
					}
					block, err := io.ReadAll(r.Body)
					start := (puts - 1) * partSize
					want := data[start:min(start+partSize, len(data))]
					if err != nil || r.ContentLength != int64(len(want)) || !bytes.Equal(block, want) {
						t.Fatalf("incorrect payload for part %d", puts)
					}
					resp := oauthUploadResponse("")
					resp.Header.Set("ETag", fmt.Sprintf("tag-%d", puts))
					return resp, nil
				}
				sig := r.Header.Get("X-Pan-Token")
				if r.URL.Host != "open-api-drive.quark.cn" || r.Method != "POST" || sig == "" ||
					r.Header.Get("Authorization") != "Bearer "+token || r.URL.Query().Get("access_token") != token ||
					r.URL.Query().Get("device_id") != "device" {
					t.Fatal("incorrect OAuth API routing or authentication")
				}
				var b struct {
					Task         string `json:"task_id"`
					Name         string `json:"file_name"`
					Parent       string `json:"pdir_fid"`
					Size         int    `json:"size"`
					HashUpdate   bool   `json:"hash_update"`
					MD5          string `json:"md5"`
					SHA1         string `json:"sha1"`
					ProofVersion string `json:"proof_version"`
					Seed         string `json:"proof_seed1"`
					Sample       string `json:"proof_code1"`
					Parts        []struct {
						Number     int    `json:"part_number"`
						Size       int    `json:"part_size"`
						ETag       string `json:"etag"`
						Checkpoint *struct {
							Offset int      `json:"part_offset"`
							H      []uint32 `json:"h"`
						} `json:"parallel_sha1_ctx"`
					} `json:"part_info_list"`
				}
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Fatal(err)
				}
				if r.URL.Path != "/open/v1/file/upload_pre" && b.Task != "task" {
					t.Fatal("missing task ID")
				}
				switch r.URL.Path {
				case "/open/v1/file/upload_pre":
					pre++
					seed := md5Hex([]byte(md5Hex([]byte("user" + sig))))
					n, _ := strconv.ParseUint(seed[:16], 16, 64)
					start := int(n % uint64(tc.size))
					sample := base64.StdEncoding.EncodeToString(data[start:min(start+8, tc.size)])
					if b.Name != "data.bin" || b.Parent != "folder" || b.Size != tc.size || b.HashUpdate != large ||
						b.ProofVersion != "v1" || b.Seed != seed || b.Sample != sample {
						t.Fatal("upload metadata or request-bound file sample is incorrect")
					}
					if large {
						if b.SHA1 != "" || len(b.Parts) != 0 {
							t.Fatal("unexpected multipart precomputed hashes")
						}
						return oauthUploadResponse(fmt.Sprintf(`{"status":0,"data":{"task_id":"task","part_size":%d,"common_headers":{"X-Oss-Test":"custom"}}}`, partSize)), nil
					}
					if b.MD5 != wantMD5 || b.SHA1 != wantSHA1 || len(b.Parts) != 1 || b.Parts[0].Size != tc.size ||
						b.Parts[0].Checkpoint == nil || b.Parts[0].Checkpoint.Offset != 0 || len(b.Parts[0].Checkpoint.H) != 5 {
						t.Fatal("invalid small-file hashes or part metadata")
					}
					if pre == 1 {
						token = "rotated"
						resp := oauthUploadResponse(`{"status":-1,"errno":11017}`)
						resp.Header.Set("X-New-Access-Token", token)
						return resp, nil
					}
					return oauthUploadResponse(`{"status":0,"data":{"task_id":"task","common_headers":{"X-Oss-Test":"custom","Cookie":"private","Proxy-Authorization":"private","Authorization":"invalid"},"upload_urls":[{"upload_url":"https://storage.example/1","signature_info":{"signature":"part-1"}}]}}`), nil
				case "/open/v1/file/update/hash":
					hashes++
					if b.MD5 != wantMD5 || b.SHA1 != wantSHA1 {
						t.Fatal("multipart checksum mismatch")
					}
					return oauthUploadResponse(`{"status":0,"data":{"finish":false}}`), nil
				case "/open/v1/file/get_upload_urls":
					urls++
					if len(b.Parts) != tc.parts {
						t.Fatal("incorrect part count")
					}
					var entries []string
					for i := len(b.Parts) - 1; i >= 0; i-- {
						p := b.Parts[i]
						if p.Number != i+1 || p.Size != min(partSize, tc.size-i*partSize) ||
							(i == 0 && p.Checkpoint != nil) || (i > 0 && (p.Checkpoint == nil || p.Checkpoint.Offset != i*partSize || len(p.Checkpoint.H) != 5)) {
							t.Fatalf("invalid part metadata for part %d", i+1)
						}
						// Return URLs out of order to check part-number matching.
						entries = append(entries, fmt.Sprintf(`{"part_number":%[1]d,"upload_url":"https://storage.example/%[1]d","signature_info":{"signature":"part-%[1]d"}}`, p.Number))
					}
					return oauthUploadResponse(`{"status":0,"data":{"upload_urls":[` + strings.Join(entries, ",") + `]}}`), nil
				case "/open/v1/file/upload_finish":
					finishes++
					if puts != tc.parts || len(b.Parts) != tc.parts {
						t.Fatal("upload finalized before all PUTs")
					}
					for i, p := range b.Parts {
						if p.Number != i+1 || p.ETag != fmt.Sprintf("tag-%d", i+1) {
							t.Fatal("invalid completion etags")
						}
					}
					if large && finishes == 1 {
						return oauthUploadResponse(`{"status":-1,"errno":43009}`), nil
					}
					return oauthUploadResponse(`{"status":0,"data":{"finish":true,"fid":"new"}}`), nil
				default:
					t.Fatalf("unexpected upload path %s", r.URL.Path)
					return nil, nil
				}
			})
			var total int64
			var progress int
			fid, err := client.UploadLocalFileWithProgress(context.Background(), "folder", "data.bin", src, time.Time{}, func(n int64) {
				total += n
				progress++
			})
			if err != nil || fid != "new" || total != int64(tc.size) || progress != tc.parts || puts != tc.parts {
				t.Fatalf("fid=%q err=%v total=%d progress=%d puts=%d", fid, err, total, progress, puts)
			}
			if large && (pre != 1 || hashes != 2 || urls != 1 || finishes != 2) ||
				!large && (pre != 2 || hashes != 0 || urls != 0 || finishes != 1) {
				t.Fatalf("pre=%d hashes=%d urls=%d finishes=%d", pre, hashes, urls, finishes)
			}
		})
	}
}

func TestOAuthUploadUnconfirmedPart(t *testing.T) {
	src := uploadTempFile(t, "data.bin", []byte("sample"))
	for _, status := range []int{http.StatusOK, http.StatusTemporaryRedirect, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var puts int
			c := oauthUploadClient(t, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				switch r.URL.Path {
				case "/open/v1/file/upload_pre":
					return oauthUploadResponse(`{"status":0,"data":{"task_id":"task","upload_urls":[{"upload_url":"https://storage.example/part?signature=private","signature_info":{"signature":"private"}}]}}`), nil
				case "/part":
					puts++
					resp := oauthUploadResponse("private upstream response")
					resp.StatusCode = status
					resp.Header.Set("Location", "https://third-party.example/leak")
					return resp, nil // intentionally no ETag
				default:
					t.Fatal("followed upload redirect or committed an unconfirmed part")
					return nil, nil
				}
			})
			fid, err := c.UploadLocalFileWithProgress(context.Background(), "", "data.bin", src, time.Time{}, func(int64) { t.Error("unconfirmed progress") })
			if err == nil || fid != "" || puts != 1 || strings.Contains(err.Error(), "private") {
				t.Fatalf("unconfirmed PUT: fid=%q err=%v puts=%d", fid, err, puts)
			}
		})
	}
}
