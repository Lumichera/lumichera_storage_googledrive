package googledrive

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

type folderCall struct {
	done chan struct{}
	id   string
	err  error
}

// pathIndex 记住已经解析过的目录 id，并协调同目录的并发首次创建，
// 避免并发写入在 Google Drive 下产生同名重复目录。
type pathIndex struct {
	mu       sync.Mutex
	dirs     map[string]string
	inflight map[string]*folderCall
}

func newPathIndex() *pathIndex {
	return &pathIndex{
		dirs:     map[string]string{},
		inflight: map[string]*folderCall{},
	}
}

func splitKey(key string) ([]string, error) {
	key = strings.Trim(key, "/")
	if key == "" {
		return nil, nil
	}
	parts := strings.Split(key, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return nil, fmt.Errorf("%w: googledrive: invalid path segment %q", storage.ErrInvalidRequest, part)
		}
		out = append(out, part)
	}
	return out, nil
}

func (d *Driver) startParent(ctx context.Context, create bool) (string, string, error) {
	if d.cfg.Root == "" {
		return "root", "", nil
	}
	rootParts, err := splitKey(d.cfg.Root)
	if err != nil {
		return "", "", err
	}
	parentID := "root"
	cache := ""
	for _, seg := range rootParts {
		if !create {
			found, err := d.lookupFolder(ctx, parentID, seg)
			if err != nil {
				return "", "", err
			}
			parentID = found
			cache = joinCache(cache, seg)
			d.rememberDir(cache, parentID)
			continue
		}
		id, err := d.ensureFolder(ctx, parentID, cache, seg)
		if err != nil {
			return "", "", err
		}
		parentID = id
		cache = joinCache(cache, seg)
	}
	return parentID, cache, nil
}

func (d *Driver) lookupFolder(ctx context.Context, parentID, name string) (string, error) {
	children, err := d.client.listChildren(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	for _, child := range children {
		if child.Name == name && child.isFolder() {
			return child.ID, nil
		}
	}
	return "", storage.ErrNotExist
}

// ensureFolder 返回 parent 下名为 name 的目录 id，不存在就创建。
// 同一个 cacheKey+name 路径的并发首次创建会串行协调，确保目录归属稳定。
func (d *Driver) ensureFolder(ctx context.Context, parentID, cacheKey, name string) (string, error) {
	full := joinCache(cacheKey, name)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		d.paths.mu.Lock()
		if id := d.paths.dirs[full]; id != "" {
			d.paths.mu.Unlock()
			return id, nil
		}
		if call := d.paths.inflight[full]; call != nil {
			d.paths.mu.Unlock()
			select {
			case <-call.done:
				if call.err == nil && call.id != "" {
					return call.id, nil
				}
				// 领跑者失败（例如其自身 ctx 被取消）时，存活的调用方重试接管。
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		call := &folderCall{done: make(chan struct{})}
		d.paths.inflight[full] = call
		d.paths.mu.Unlock()

		id, err := d.lookupOrCreateFolder(ctx, parentID, name)

		d.paths.mu.Lock()
		if err == nil && id != "" {
			d.paths.dirs[full] = id
		}
		delete(d.paths.inflight, full)
		call.id = id
		call.err = err
		close(call.done)
		d.paths.mu.Unlock()
		return id, err
	}
}

func (d *Driver) lookupOrCreateFolder(ctx context.Context, parentID, name string) (string, error) {
	children, err := d.client.listChildren(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	for _, child := range children {
		if child.Name == name && child.isFolder() {
			return child.ID, nil
		}
	}
	var created driveFile
	body := map[string]any{
		"name":     name,
		"mimeType": folderMime,
		"parents":  []string{parentID},
	}
	if err := d.client.doJSON(ctx, http.MethodPost, d.client.apiBase+"/files", body, &created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", fmt.Errorf("googledrive: create folder returned no id")
	}
	return created.ID, nil
}

func (d *Driver) rememberDir(key, id string) {
	d.paths.mu.Lock()
	d.paths.dirs[key] = id
	d.paths.mu.Unlock()
}

func joinCache(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

// locate 找到 key 对应的文件。目录不存在时返回 ErrNotExist。
func (d *Driver) locate(ctx context.Context, key string) (driveFile, error) {
	parts, err := splitKey(key)
	if err != nil {
		return driveFile{}, err
	}
	if len(parts) == 0 {
		return driveFile{}, fmt.Errorf("%w: googledrive: key is empty", storage.ErrInvalidRequest)
	}
	parentID, _, err := d.walkParents(ctx, parts[:len(parts)-1], false)
	if err != nil {
		return driveFile{}, err
	}
	name := parts[len(parts)-1]
	children, err := d.client.listChildren(ctx, parentID, name)
	if err != nil {
		return driveFile{}, err
	}
	for _, child := range children {
		if child.Name == name && !child.isFolder() {
			return child, nil
		}
	}
	return driveFile{}, storage.ErrNotExist
}

// walkParents 走到最后一级目录。create 为真时缺少的目录会被建出来。
func (d *Driver) walkParents(ctx context.Context, dirs []string, create bool) (string, string, error) {
	parentID, cache, err := d.startParent(ctx, create)
	if err != nil {
		return "", "", err
	}
	for _, name := range dirs {
		if !create {
			found, err := d.lookupFolder(ctx, parentID, name)
			if err != nil {
				return "", "", err
			}
			parentID = found
			cache = joinCache(cache, name)
			d.rememberDir(cache, parentID)
			continue
		}
		id, err := d.ensureFolder(ctx, parentID, cache, name)
		if err != nil {
			return "", "", err
		}
		parentID = id
		cache = joinCache(cache, name)
	}
	return parentID, cache, nil
}

// prepareUpload 确保父目录存在，并查出同名文件（没有则为空）。
func (d *Driver) prepareUpload(ctx context.Context, key string) (parentID, name, existingID string, err error) {
	parts, err := splitKey(key)
	if err != nil {
		return "", "", "", err
	}
	if len(parts) == 0 {
		return "", "", "", fmt.Errorf("%w: googledrive: key is empty", storage.ErrInvalidRequest)
	}
	parentID, _, err = d.walkParents(ctx, parts[:len(parts)-1], true)
	if err != nil {
		return "", "", "", err
	}
	name = parts[len(parts)-1]
	children, err := d.client.listChildren(ctx, parentID, name)
	if err != nil {
		return "", "", "", err
	}
	for _, child := range children {
		if child.Name == name && !child.isFolder() {
			existingID = child.ID
			break
		}
	}
	return parentID, name, existingID, nil
}
