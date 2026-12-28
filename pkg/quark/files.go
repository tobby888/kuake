package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	rootFID       = "0"
	listPageSize  = 100
	maxListPages  = 10000
	seekCacheTTL  = 30 * time.Second
	taskPollEvery = 500 * time.Millisecond
	taskMaxPolls  = 600 // five minutes for very large folder operations
)

// driveSortQuery mirrors the current official renderer's sortableList()
// request. The modern Drive gateway validates these list-shape parameters:
// older clients only sent pdir_fid/_page/_size/_fetch_total and the server
// rejects that sparse request with 14007 "[parms forbid]". Keep validation and
// actual directory listings on this single official-shaped query builder.
func driveSortQuery(dirFID string, page, size, total int, sort string) url.Values {
	q := url.Values{}
	q.Set("pdir_fid", dirFID)
	q.Set("_page", strconv.Itoa(page))
	q.Set("_size", strconv.Itoa(size))
	q.Set("_fetch_total", strconv.Itoa(total))
	q.Set("_fetch_sub_dirs", "0")
	q.Set("_sort", sort)
	q.Set("cat", "")
	q.Set("kkkk", "1")
	q.Set("fetch_all_file", "1")
	q.Set("fetch_risk_file_name", "1")
	q.Set("last_view_file_size", "1")
	return q
}

// ValidateName checks a name that will become a single remote path segment.
func ValidateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: control character in name", ErrInvalidName)
	}
	return nil
}

// ListDir returns all children of a directory, fetching pages until the server
// reports the end. Results are cached briefly to keep WebDAV PROPFIND cheap;
// every write performed by this package invalidates the cache.
func (c *Client) ListDir(ctx context.Context, dirFID string) ([]FileItem, error) {
	dir, err := c.loadDir(ctx, dirFID)
	if err != nil {
		return nil, err
	}
	return append([]FileItem(nil), dir.items...), nil
}

type dirSnapshot struct {
	items  []FileItem
	byName map[string]int
}

// CachedDownloadItem reuses the path of a signed download across short seeks.
// Check the existing directory indexes so a refresh or InvalidateCache takes
// effect immediately. Never extend the lifetime of the listings themselves.
func (c *Client) CachedDownloadItem(segments []string) (FileItem, bool) {
	if len(segments) == 0 || c.opts.CacheTTL != defaultCacheTTL {
		return FileItem{}, false
	}
	now := time.Now()
	parent := rootFID
	var item FileItem
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	for i, name := range segments {
		entry := c.dirCache[parent]
		if entry == nil || entry.done != nil || now.Sub(entry.loaded) >= seekCacheTTL {
			return FileItem{}, false
		}
		index, ok := entry.dir.byName[name]
		if !ok {
			return FileItem{}, false
		}
		item = entry.dir.items[index]
		if item.IsDir() != (i < len(segments)-1) {
			return FileItem{}, false
		}
		parent = item.FID
	}
	c.dlMu.Lock()
	link, ok := c.dlCache[item.FID]
	c.dlMu.Unlock()
	return item, ok && !c.downloadURLExpiring(link.URL, now)
}

// Share a listing across concurrent HEAD, Range and PROPFIND requests. Only
// ListDir copies the snapshot, since its callers may reorder the returned slice.
func (c *Client) loadDir(ctx context.Context, dirFID string) (*dirSnapshot, error) {
	dirFID = strings.TrimSpace(dirFID)
	if dirFID == "" {
		dirFID = rootFID
	}
	if c.opts.CacheTTL <= 0 {
		return c.fetchDirPages(ctx, dirFID)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.cacheMu.Lock()
		entry := c.dirCache[dirFID]
		if entry != nil && entry.done == nil && time.Since(entry.loaded) < c.opts.CacheTTL {
			c.cacheMu.Unlock()
			return entry.dir, nil
		}
		if entry != nil && entry.done != nil {
			done := entry.done
			c.cacheMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				if isContextError(entry.err) {
					continue // a seek canceled the original request
				}
				return entry.dir, entry.err
			}
		}
		entry = &dirCacheEntry{done: make(chan struct{})}
		c.dirCache[dirFID] = entry
		c.cacheMu.Unlock()

		dir, err := c.fetchDirPages(ctx, dirFID)
		c.cacheMu.Lock()
		entry.dir, entry.err = dir, err
		// InvalidateCache may have detached this entry during the fetch.
		if entry.err == nil {
			entry.loaded = time.Now()
		} else if c.dirCache[dirFID] == entry {
			delete(c.dirCache, dirFID)
		}
		close(entry.done)
		entry.done = nil
		if err == nil && c.dirCache[dirFID] == entry {
			c.trimDirCache(entry.loaded)
		}
		c.cacheMu.Unlock()
		return entry.dir, entry.err
	}
}

// A library scan can visit thousands of distinct directories without ever
// refreshing one. Bound completed listings, keeping even a large current
// folder usable for seeks. In-flight requests must remain shareable.
func (c *Client) trimDirCache(now time.Time) {
	ttl := c.opts.CacheTTL
	if ttl == defaultCacheTTL {
		ttl = seekCacheTTL
	}
	for {
		count, items := 0, 0
		var oldest *dirCacheEntry
		var key string
		for fid, e := range c.dirCache {
			if e.done != nil {
				continue
			}
			if now.Sub(e.loaded) >= ttl {
				delete(c.dirCache, fid)
				continue
			}
			count++
			items += len(e.dir.items)
			if oldest == nil || e.loaded.Before(oldest.loaded) {
				key, oldest = fid, e
			}
		}
		if count <= 1 || count <= 64 && items <= 16384 {
			return
		}
		delete(c.dirCache, key)
	}
}

// Both list APIs sort newest first. A WebDAV path can only address the
// first occurrence of a particular name, even across page boundaries.
func (d *dirSnapshot) add(dirFID string, item FileItem, seenFID map[string]struct{}) {
	name := CleanFileName(item.FileName)
	if name == "" || item.FID == "" {
		return
	}
	if _, dup := seenFID[item.FID]; dup {
		return
	}
	if _, dup := d.byName[name]; dup {
		return
	}
	item.FileName = name
	if item.PdirFID == "" {
		item.PdirFID = dirFID
	}
	seenFID[item.FID] = struct{}{}
	d.byName[name] = len(d.items)
	d.items = append(d.items, item)
}

func (c *Client) fetchDirPages(ctx context.Context, dirFID string) (*dirSnapshot, error) {
	if c.IsOAuth() {
		return c.fetchOAuthDirPages(ctx, dirFID)
	}
	dir := &dirSnapshot{byName: make(map[string]int)}
	seenFID := make(map[string]struct{})
	fetched := 0
	lastSignature := ""
	for page := 1; page <= maxListPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := driveSortQuery(dirFID, page, listPageSize, 1, "file_type:asc,updated_at:desc")
		env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/file/sort", q, nil)
		if err != nil {
			return nil, fmt.Errorf("list folder %s page %d: %w", dirFID, page, err)
		}
		if len(env.Data) == 0 || string(env.Data) == "null" {
			return nil, fmt.Errorf("list folder %s page %d: response has no data", dirFID, page)
		}
		var data struct {
			List json.RawMessage `json:"list"`
		}
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return nil, fmt.Errorf("decode folder %s page %d: %w", dirFID, page, err)
		}
		pageItems, err := decodeFileItems(data.List)
		if err != nil {
			return nil, fmt.Errorf("decode folder %s page %d list: %w", dirFID, page, err)
		}
		meta := decodeListMetadata(env.Metadata)
		before := len(dir.items)
		for _, item := range pageItems {
			dir.add(dirFID, item, seenFID)
		}
		fetched += len(pageItems)
		if len(pageItems) == 0 {
			break
		}
		if meta.Total > 0 && int64(fetched) >= meta.Total {
			break
		}
		// The server may cap a page below our requested _size. Prefer its
		// reported page count; without metadata, the requested size is the
		// only signal available.
		if meta.Count > 0 {
			if int64(len(pageItems)) < meta.Count {
				break
			}
		} else if len(pageItems) < listPageSize {
			break
		}
		// Defensive guard against a server that ignores _page and repeats the
		// same page forever. Do not use "no new unique entries" here: a real
		// page can consist solely of duplicate names that the API still counts
		// toward _total.
		signature := pageItems[0].FID + "|" + pageItems[len(pageItems)-1].FID + "|" + strconv.Itoa(len(pageItems))
		if signature == lastSignature && len(dir.items) == before {
			break
		}
		lastSignature = signature
		if page == maxListPages {
			return nil, fmt.Errorf("list folder %s exceeded %d pages", dirFID, maxListPages)
		}
	}
	return dir, nil
}

// SplitPath normalizes a slash-separated remote path into non-empty segments.
func SplitPath(name string) []string {
	cleaned := path.Clean("/" + strings.ReplaceAll(name, "\\", "/"))
	if cleaned == "/" || cleaned == "." {
		return nil
	}
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" {
		return nil
	}
	return strings.Split(cleaned, "/")
}

// StatPath resolves a remote path to its entry by walking directory listings.
func (c *Client) StatPath(ctx context.Context, remotePath string) (FileItem, error) {
	segments := SplitPath(remotePath)
	if len(segments) == 0 {
		return FileItem{FID: rootFID, Dir: true, File: boolPtr(false)}, nil
	}
	parentFID := rootFID
	for i, seg := range segments {
		items, err := c.ListDir(ctx, parentFID)
		if err != nil {
			return FileItem{}, err
		}
		found := false
		for _, item := range items {
			name := CleanFileName(item.FileName)
			if name == "" || name != seg {
				continue
			}
			if i == len(segments)-1 {
				item.FileName = name
				return item, nil
			}
			if !item.IsDir() {
				return FileItem{}, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
			}
			parentFID = item.FID
			found = true
			break
		}
		if !found {
			return FileItem{}, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
	}
	return FileItem{}, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
}

// FindChild returns the named child of parentFID, or ErrNotFound.
func (c *Client) FindChild(ctx context.Context, parentFID, name string) (FileItem, error) {
	dir, err := c.loadDir(ctx, parentFID)
	if err != nil {
		return FileItem{}, err
	}
	if i, ok := dir.byName[name]; ok {
		return dir.items[i], nil
	}
	return FileItem{}, fmt.Errorf("%w: %s", ErrNotFound, path.Join("/", name))
}

// CreateFolder creates one folder below parentFID and returns its FID.
func (c *Client) CreateFolder(ctx context.Context, parentFID, name string) (string, error) {
	if parentFID == "" {
		parentFID = rootFID
	}
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if c.IsOAuth() {
		return c.createOAuthFolder(ctx, parentFID, name)
	}
	payload := map[string]any{
		"pdir_fid":      parentFID,
		"file_name":     name,
		"dir_path":      "",
		"dir_init_lock": false,
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file", nil, payload)
	c.invalidateAll()
	if err != nil {
		return "", fmt.Errorf("create folder %q: %w", name, err)
	}
	var data struct {
		FID string `json:"fid"`
	}
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return "", fmt.Errorf("decode create folder response: %w", err)
		}
	}
	if data.FID != "" {
		return data.FID, nil
	}
	// Some responses omit fid; resolve it from a fresh listing.
	if item, err := c.FindChild(ctx, parentFID, name); err == nil {
		return item.FID, nil
	}
	return "", errors.New("create folder response missing fid")
}

// RenameFID changes the display name of a file or folder in place.
func (c *Client) RenameFID(ctx context.Context, fid, newName string) error {
	if strings.TrimSpace(fid) == "" {
		return errors.New("rename requires fid")
	}
	if err := ValidateName(newName); err != nil {
		return err
	}
	if c.IsOAuth() {
		return c.renameOAuthFile(ctx, fid, newName)
	}
	payload := map[string]any{"fid": fid, "file_name": newName}
	_, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/rename", nil, payload)
	c.invalidateAll()
	if err != nil {
		return fmt.Errorf("rename %s: %w", fid, err)
	}
	return nil
}

// MoveFID moves a file or folder into another parent and waits for the task.
func (c *Client) MoveFID(ctx context.Context, fid, toParentFID string) error {
	if strings.TrimSpace(fid) == "" {
		return errors.New("move requires fid")
	}
	if toParentFID == "" {
		toParentFID = rootFID
	}
	if c.IsOAuth() {
		return c.moveOAuthFile(ctx, fid, toParentFID)
	}
	payload := map[string]any{
		"action_type":  1,
		"to_pdir_fid":  toParentFID,
		"filelist":     []string{fid},
		"exclude_fids": []string{},
	}
	err := c.runFIDTask(ctx, "/1/clouddrive/file/move", payload, []string{fid})
	c.invalidateAll()
	c.evictDownloadLink(fid)
	return err
}

// DeleteFID deletes a file or folder (recursively for folders) and waits for
// the asynchronous task to finish.
func (c *Client) DeleteFID(ctx context.Context, fid string) error {
	if strings.TrimSpace(fid) == "" {
		return errors.New("delete requires fid")
	}
	if fid == rootFID {
		return errors.New("cannot delete the drive root")
	}
	if c.IsOAuth() {
		return fmt.Errorf("delete: %w", ErrOAuthUnsupported)
	}
	payload := map[string]any{
		"action_type":  2,
		"filelist":     []string{fid},
		"exclude_fids": []string{},
	}
	err := c.runFIDTask(ctx, "/1/clouddrive/file/delete", payload, []string{fid})
	c.invalidateAll()
	for _, id := range []string{fid} {
		c.evictDownloadLink(id)
	}
	return err
}

func (c *Client) runFIDTask(ctx context.Context, endpoint string, payload any, fids []string) error {
	env, err := c.doJSON(ctx, http.MethodPost, endpoint, nil, payload)
	if err != nil {
		return err
	}
	var data struct {
		TaskID string `json:"task_id"`
		Finish bool   `json:"finish"`
	}
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return fmt.Errorf("decode task response: %w", err)
		}
	}
	if data.TaskID != "" && !data.Finish {
		if err := c.WaitTask(ctx, data.TaskID); err != nil {
			return err
		}
	}
	for _, fid := range fids {
		c.evictDownloadLink(fid)
	}
	return nil
}

// WaitTask polls /task until the async operation succeeds or fails.
func (c *Client) WaitTask(ctx context.Context, taskID string) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("task_id is empty")
	}
	if c.IsOAuth() {
		return c.waitOAuthMove(ctx, taskID)
	}
	for retryIdx := 0; retryIdx < taskMaxPolls; retryIdx++ {
		q := url.Values{}
		q.Set("task_id", taskID)
		q.Set("retry_index", strconv.Itoa(retryIdx))
		env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/task", q, nil)
		if err != nil {
			return fmt.Errorf("poll task %s: %w", taskID, err)
		}
		var st struct {
			Status   int    `json:"status"`
			Finish   bool   `json:"finish"`
			Finished bool   `json:"finished"`
			Message  string `json:"message"`
			Msg      string `json:"msg"`
		}
		if len(env.Data) > 0 {
			if err := json.Unmarshal(env.Data, &st); err != nil {
				return fmt.Errorf("decode task %s status: %w", taskID, err)
			}
		}
		if st.Status == 2 || st.Finish || st.Finished {
			return nil
		}
		if st.Status == 3 || st.Status < 0 {
			msg := st.Message
			if msg == "" {
				msg = st.Msg
			}
			return fmt.Errorf("task %s failed (status=%d): %s", taskID, st.Status, trimForError(msg, 200))
		}
		if err := sleepWithContext(ctx, taskPollEvery); err != nil {
			return err
		}
	}
	return fmt.Errorf("task %s did not finish after %d polls", taskID, taskMaxPolls)
}

func boolPtr(b bool) *bool { return &b }

// HTMLUnescape is exposed for callers that need to normalize names from older
// desktop payloads. API responses already pass through CleanFileName.
func HTMLUnescape(s string) string { return html.UnescapeString(s) }
