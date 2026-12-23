// Package googledrive 为存储抽象层提供 Google 云盘驱动。
//
// 基于 Drive API v3。对象按逻辑路径落在配置的根目录下，
// 目录不存在时会在上传过程中创建。
//
// 与 OneDrive 驱动的对应关系：
//   - 令牌由上层注入，驱动自己不读配置文件；
//   - 小文件走单次上传，大文件走可恢复上传；
//   - 区间读使用 HTTP Range，不会把整个对象拉下来。
package googledrive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

// Driver 是 Google 云盘存储驱动。
type Driver struct {
	name      string
	cfg       Config
	client    *driveClient
	paths     *pathIndex
	budget    *uploadMemoryBudget
	tokProv   *configTokenProvider
	writeback *storage.PluginOAuthWriteback
}

func init() {
	storage.RegisterDriver(DriverType, New)
	storage.RegisterDriverCaps(DriverType, DriverCaps)
}

const (
	tokenProviderSetting = "__token_provider"
	apiBaseSetting       = "__api_base"
	uploadBaseSetting    = "__upload_base"
	oauthTokenSetting    = "__oauth_token"
)

// New 由存储注册表调用。
func New(name string, opts storage.Options) (storage.Storage, error) {
	if name == "" {
		name = DriverType
	}
	cfg, err := parseConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("storage %s: %w", name, err)
	}
	if opts.TokenPersister != nil {
		cfg.onTokenRefreshed = func(snapshot TokenSnapshot) {
			opts.TokenPersister(storage.TokenSnapshot(snapshot))
		}
	}
	var injected TokenProvider
	apiBase, uploadBase, oauthToken := "", "", ""
	if opts.Settings != nil {
		injected, _ = opts.Settings[tokenProviderSetting].(TokenProvider)
		apiBase, _ = opts.Settings[apiBaseSetting].(string)
		uploadBase, _ = opts.Settings[uploadBaseSetting].(string)
		oauthToken, _ = opts.Settings[oauthTokenSetting].(string)
	}
	return &Driver{
		name:   name,
		cfg:    cfg,
		paths:  newPathIndex(),
		budget: newUploadMemoryBudget(cfg.UploadMemoryBudget),
		client: newDriveClient(cfg, newDriverTokenSource(cfg, injected), apiBase, uploadBase, oauthToken),
	}, nil
}

// NewForPlugin 供托管 Google Drive 存储插件使用，挂载先宿主落盘再发布的 OAuth 写回协调与推送更新入口。
func NewForPlugin(name string, opts storage.Options, writeback *storage.PluginOAuthWriteback) (*Driver, error) {
	return NewForPluginInstance(name, opts, writeback, false)
}

// NewForPluginInstance 构造托管插件实例；当 ephemeral=true（候选探测）时显式禁用令牌刷新与写回，
// 仅允许使用有效 access_token 执行只读探测。
func NewForPluginInstance(name string, opts storage.Options, writeback *storage.PluginOAuthWriteback, ephemeral bool) (*Driver, error) {
	if name == "" {
		name = DriverType
	}
	cfg, err := parseConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("storage %s: %w", name, err)
	}
	if ephemeral {
		writeback = nil
		cfg.DisableRefresh = true
		cfg.RefreshToken = ""
		cfg.onTokenRefreshed = nil
		cfg.onTokenPersist = nil
	} else if writeback != nil {
		cfg.onTokenPersist = writeback.PersistBeforePublish
	}
	var injected TokenProvider
	apiBase, uploadBase, oauthToken := "", "", ""
	if opts.Settings != nil {
		injected, _ = opts.Settings[tokenProviderSetting].(TokenProvider)
		apiBase, _ = opts.Settings[apiBaseSetting].(string)
		uploadBase, _ = opts.Settings[uploadBaseSetting].(string)
		oauthToken, _ = opts.Settings[oauthTokenSetting].(string)
	}
	if oauthToken != "" {
		cfg.OAuthToken = oauthToken
	}

	var ctp *configTokenProvider
	var src TokenProvider
	if injected != nil {
		src = injected
	} else {
		ctp = newConfigTokenProvider(cfg)
		src = ctp
	}
	return &Driver{
		name:      name,
		cfg:       cfg,
		paths:     newPathIndex(),
		budget:    newUploadMemoryBudget(cfg.UploadMemoryBudget),
		client:    newDriveClient(cfg, src, apiBase, uploadBase, oauthToken),
		tokProv:   ctp,
		writeback: writeback,
	}, nil
}

// AcquireUploadBuffer 实现 storage.UploadMemoryBudgeter，为并发上传缓冲按单实例预算计量。
func (d *Driver) AcquireUploadBuffer(ctx context.Context, bytes int64) (func(), error) {
	return d.budget.Acquire(ctx, bytes)
}

// FragmentStrategy 返回 Google Drive 可恢复上传策略参数（供插件握手回传宿主纯内存计算）。
func (d *Driver) FragmentStrategy() *storage.UploadStrategy {
	return &storage.UploadStrategy{
		Algorithm:           "googledrive_v1",
		SimpleUploadMaxSize: simpleUploadMaxSize,
		DefaultPartSize:     d.fragmentSize(),
		Alignment:           ValidFragmentMultiple,
	}
}

// ApplyOAuthUpdate 实现 storage.PluginOAuthUpdater，响应宿主主动重新授权或清除凭据。
func (d *Driver) ApplyOAuthUpdate(req storage.OAuthUpdatePushRequest) error {
	if d.tokProv != nil {
		return d.tokProv.applyPushUpdate(req, d.writeback)
	}
	if d.writeback != nil && !d.writeback.TryAdvanceFromHostPush(req.AuthGeneration, req.TokenVersion) {
		return &storage.WireCodedError{
			Code:    storage.WireErrConflict,
			Message: fmt.Sprintf("stale oauth update (auth_gen=%d, token_version=%d)", req.AuthGeneration, req.TokenVersion),
		}
	}
	return nil
}

// NewWithTokenProvider 直接注入令牌提供者构造驱动。
func NewWithTokenProvider(name string, opts storage.Options, provider TokenProvider) (storage.Storage, error) {
	if provider == nil {
		return nil, ErrTokenUnavailable
	}
	if opts.Settings == nil {
		opts.Settings = map[string]any{}
	}
	opts.Settings[tokenProviderSetting] = provider
	return New(name, opts)
}

// driverTokenSource 按优先级解析令牌来源。
//
// 优先级：
//  1. 构造时显式注入的提供者；
//  2. 本实例 settings 里配置的委托令牌（含刷新能力）。
//
// 刻意不提供进程级默认提供者：同一类型可以配置多个实例，
// 类型级的默认令牌会把授权结果串到别的实例上。
type driverTokenSource struct {
	cfg      Config
	injected TokenProvider
	mu       sync.Mutex
	fallback *configTokenProvider
}

func newDriverTokenSource(cfg Config, injected TokenProvider) *driverTokenSource {
	return &driverTokenSource{cfg: cfg, injected: injected}
}

func (s *driverTokenSource) AccessToken(ctx context.Context) (string, error) {
	if s.injected != nil {
		return s.injected.AccessToken(ctx)
	}
	// 判据是「有可用的令牌材料」而不是「有 access_token」：
	// 只配 refresh_token 时同样应当走刷新路径。
	if s.cfg.hasTokenMaterial() {
		s.mu.Lock()
		if s.fallback == nil {
			s.fallback = newConfigTokenProvider(s.cfg)
		}
		provider := s.fallback
		s.mu.Unlock()
		return provider.AccessToken(ctx)
	}
	return "", fmt.Errorf("%w; authorize this driver through its oauth endpoint "+
		"(settings.access_token), or pass a provider via NewWithTokenProvider", ErrTokenUnavailable)
}

func (d *Driver) Name() string { return d.name }

func (d *Driver) Caps() storage.Caps {
	return DriverCaps
}

func (d *Driver) Health(ctx context.Context) error {
	var about struct {
		User struct {
			Email string `json:"emailAddress"`
		} `json:"user"`
	}
	if err := d.client.doJSON(ctx, http.MethodGet, d.client.apiBase+"/about?fields=user", nil, &about); err != nil {
		return fmt.Errorf("googledrive: health check: %w", err)
	}
	return nil
}

func (d *Driver) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%w: googledrive: put key is empty", storage.ErrInvalidRequest)
	}
	if r == nil {
		return fmt.Errorf("%w: googledrive: put source is nil", storage.ErrInvalidRequest)
	}
	return d.uploadObject(ctx, key, r, size)
}

func (d *Driver) Get(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	file, err := d.locate(ctx, key)
	if err != nil {
		return nil, err
	}
	start := offset
	if start < 0 {
		start = 0
	}
	wantRange := start > 0 || length > 0

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.client.apiBase+"/files/"+file.ID+"?alt=media", nil)
	if err != nil {
		return nil, fmt.Errorf("googledrive: build download request: %w", err)
	}
	if wantRange {
		req.Header.Set("Range", buildRangeHeader(start, length))
	}
	if err := d.client.authorize(ctx, req); err != nil {
		return nil, err
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		return nil, wrapTransportError(ctx, "download", err)
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, storage.ErrNotExist
	case http.StatusRequestedRangeNotSatisfiable:
		_ = resp.Body.Close()
		if total, ok := parseUnsatisfiableContentRange(resp.Header.Get("Content-Range")); ok && start >= total {
			return io.NopCloser(bytes.NewReader(nil)), nil
		}
		if start >= int64(file.Size) {
			return io.NopCloser(bytes.NewReader(nil)), nil
		}
		return nil, fmt.Errorf("googledrive: download range not satisfiable (status 416)")
	case http.StatusPartialContent:
		if !wantRange {
			return resp.Body, nil
		}
		rStart, rEnd, _, ok := parseContentRangeHeader(resp.Header.Get("Content-Range"))
		if !ok || rStart != start || rEnd < rStart {
			_ = resp.Body.Close()
			return nil, errors.New("googledrive: invalid Content-Range in 206 response")
		}
		gotLen := rEnd - rStart + 1
		if length > 0 && gotLen > length {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("googledrive: 206 Content-Range length %d exceeds requested %d", gotLen, length)
		}
		return &limitedReadCloser{Reader: io.LimitReader(resp.Body, gotLen), closer: resp.Body}, nil
	case http.StatusOK:
		if !wantRange {
			return resp.Body, nil
		}
		// 后端忽略 Range 返回 200 时，按请求区间在本地回退跳过 offset 并限制 length。
		if start > 0 {
			if _, err := io.CopyN(io.Discard, &ctxReader{ctx: ctx, r: resp.Body}, start); err != nil {
				_ = resp.Body.Close()
				if errors.Is(err, io.EOF) {
					return io.NopCloser(bytes.NewReader(nil)), nil
				}
				return nil, wrapTransportError(ctx, "download", err)
			}
		}
		if length > 0 {
			return &limitedReadCloser{Reader: io.LimitReader(resp.Body, length), closer: resp.Body}, nil
		}
		return resp.Body, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: body})
	}
}

func (d *Driver) Stat(ctx context.Context, key string) (storage.ObjectInfo, error) {
	file, err := d.locate(ctx, key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	return objectInfoOf(key, file), nil
}

func objectInfoOf(key string, file driveFile) storage.ObjectInfo {
	return storage.ObjectInfo{
		Key:     key,
		Size:    int64(file.Size),
		ModTime: file.modTimeUnix(),
		ETag:    file.MD5,
	}
}

func (d *Driver) Exists(ctx context.Context, key string) (bool, error) {
	_, err := d.Stat(ctx, key)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, storage.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (d *Driver) Delete(ctx context.Context, key string) error {
	file, err := d.locate(ctx, key)
	if err != nil {
		if errors.Is(err, storage.ErrNotExist) {
			return nil
		}
		return err
	}
	resp, err := d.client.do(ctx, http.MethodDelete, d.client.apiBase+"/files/"+file.ID, nil, "")
	if err != nil {
		return err
	}
	if err := classifyStatus(resp); err != nil && !errors.Is(err, storage.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Driver) Materialize(ctx context.Context, key string, tmpDir string) (string, func(), error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	rc, err := d.Get(ctx, key, -1, 0)
	if err != nil {
		return "", nil, err
	}
	defer rc.Close()
	target, err := storage.TempPath(tmpDir, path.Base(strings.Trim(key, "/")))
	if err != nil {
		return "", nil, err
	}
	out, err := os.Create(target)
	if err != nil {
		return "", nil, err
	}
	copyBuf := make([]byte, 32<<10)
	if _, err := io.CopyBuffer(out, &ctxReader{ctx: ctx, r: rc}, copyBuf); err != nil {
		_ = out.Close()
		_ = os.Remove(target)
		return "", nil, err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(target)
		return "", nil, err
	}
	var once sync.Once
	return target, func() {
		once.Do(func() {
			_ = os.Remove(target)
		})
	}, nil
}

func (d *Driver) Close() error {
	if d.client != nil {
		d.client.closeIdleConnections()
	}
	return nil
}

type limitedReadCloser struct {
	io.Reader
	closer io.Closer
}

func (l *limitedReadCloser) Close() error { return l.closer.Close() }

func buildRangeHeader(offset, length int64) string {
	if offset < 0 {
		offset = 0
	}
	if length <= 0 {
		return fmt.Sprintf("bytes=%d-", offset)
	}
	return fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
}

// parseContentRangeHeader 解析 HTTP 206 响应头 "bytes start-end/total" 或 "bytes start-end/*"。
func parseContentRangeHeader(header string) (start, end, total int64, ok bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "bytes ") {
		return 0, 0, 0, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(header, "bytes "))
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	startText, endText, found := strings.Cut(rangePart, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err error
	start, err = strconv.ParseInt(strings.TrimSpace(startText), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(strings.TrimSpace(endText), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false
	}
	totalPart = strings.TrimSpace(totalPart)
	if totalPart == "*" {
		return start, end, -1, true
	}
	total, err = strconv.ParseInt(totalPart, 10, 64)
	if err != nil || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

// parseUnsatisfiableContentRange 解析 416 响应头 "bytes */total"。
func parseUnsatisfiableContentRange(header string) (int64, bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "bytes */") {
		return 0, false
	}
	totalText := strings.TrimSpace(strings.TrimPrefix(header, "bytes */"))
	total, err := strconv.ParseInt(totalText, 10, 64)
	if err != nil || total < 0 {
		return 0, false
	}
	return total, true
}
