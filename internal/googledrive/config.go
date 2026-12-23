package googledrive

import (
	"context"
	"fmt"
	"strings"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

// DriverType 是注册到存储注册表的驱动类型名。
const DriverType = "googledrive"

// DriverCaps 是 Google Drive 驱动的能力集合。
//
// 抽成包级常量，便于管理端在不实例化驱动时展示能力矩阵。
var DriverCaps = storage.Caps{
	RangeRead:  true,
	Append:     false,
	AtomicMove: false,
	LocalPath:  false,
}

// ValidFragmentMultiple 是可恢复上传的分片硬约束。
//
// Google 要求除最后一段外，每段字节数必须是 256 KiB 的整数倍。
const ValidFragmentMultiple int64 = 256 * 1024

// defaultFragmentSize 是默认上传分片：8 个 256 KiB（2 MiB）。
const defaultFragmentSize = 8 * ValidFragmentMultiple

// simpleUploadMaxSize 是单次上传的上限。超过后必须走可恢复上传。
const simpleUploadMaxSize int64 = 5 * 1024 * 1024

const folderMime = "application/vnd.google-apps.folder"

// defaultUploadMemoryBudget 是单实例上传缓冲的默认预算（512 MiB）。
// Google Drive 允许超过 64 MiB 的 fragment_size，必须在初始化阶段按预算提前拒绝，
// 不能等到上传途中才因内存不足失败。
const defaultUploadMemoryBudget int64 = 512 << 20

// Config 是 Google 云盘驱动的配置（对应 [storage.drivers.<name>.settings]）。
type Config struct {
	// Root 是云盘内的基准目录路径。key 会落在这个目录之下。
	// 留空表示直接放在「我的云端硬盘」根目录。
	Root string
	// FragmentSize 是可恢复上传的分片大小，必须是 256 KiB 的整数倍。
	FragmentSize int64
	// UploadMemoryBudget 是单实例并发上传缓冲预算（字节）。
	UploadMemoryBudget int64
	// TimeoutSeconds 是单次 HTTP 请求超时（秒），留空用默认值。
	TimeoutSeconds int

	AccessToken    string
	RefreshToken   string
	TokenExpiresAt int64
	TokenExpiresIn int
	ClientID       string
	ClientSecret   string

	// DisableRefresh 为 true 时禁止在当前实例内刷新或写回 OAuth 令牌（用于临时候选探测实例）。
	DisableRefresh bool

	// OAuthToken 是刷新令牌的端点，默认 Google 公共端点。
	// 做成字段是为了让测试与私有化部署能指向别的地址。
	OAuthToken string

	onTokenRefreshed func(TokenSnapshot)
	onTokenPersist   func(context.Context, TokenSnapshot) error
}

// TokenSnapshot 是一次令牌刷新后的结果。
//
// 类型别名指向 core/storage 的定义，便于驱动通过 Options.TokenPersister
// 把新令牌交回上层，而不必在两处维护同一个结构。
type TokenSnapshot = storage.TokenSnapshot

func (c Config) hasStaticToken() bool {
	return strings.TrimSpace(c.AccessToken) != ""
}

// hasTokenMaterial 报告本实例是否具备取令牌所需的任意材料。
//
// 只看 access_token 是不够的：只有 refresh_token 时驱动仍能换到新令牌。
func (c Config) hasTokenMaterial() bool {
	if c.DisableRefresh {
		return c.hasStaticToken()
	}
	return c.hasStaticToken() || strings.TrimSpace(c.RefreshToken) != ""
}

func (c Config) canRefreshToken() bool {
	return !c.DisableRefresh && c.RefreshToken != "" && c.ClientID != "" && c.ClientSecret != ""
}

func parseConfig(opts storage.Options) (Config, error) {
	settings := flattenSettings(opts.Settings)
	rawRoot := strings.Trim(strings.TrimSpace(opts.Root), "/")
	if root := strings.TrimSpace(settings["root"]); root != "" {
		rawRoot = strings.Trim(root, "/")
	}
	rootParts, err := splitKey(rawRoot)
	if err != nil {
		return Config{}, storage.FieldError("root", err)
	}
	cfg := Config{Root: strings.Join(rootParts, "/")}

	fragment, err := int64Setting(settings, "fragment_size")
	if err != nil {
		return Config{}, storage.FieldError("fragment_size", fmt.Errorf("%w: %v", storage.ErrInvalidRequest, err))
	}
	if fragment > 0 {
		if fragment%ValidFragmentMultiple != 0 {
			return Config{}, storage.FieldError("fragment_size", fmt.Errorf(
				"%w: googledrive: fragment_size %d must be a multiple of %d (256 KiB)",
				storage.ErrInvalidRequest, fragment, ValidFragmentMultiple))
		}
		cfg.FragmentSize = fragment
	}
	if cfg.FragmentSize <= 0 {
		cfg.FragmentSize = defaultFragmentSize
	}

	budgetMB, err := int64Setting(settings, "upload_memory_mb")
	if err != nil {
		return Config{}, storage.FieldError("upload_memory_mb", fmt.Errorf("%w: %v", storage.ErrInvalidRequest, err))
	}
	if budgetMB > 0 {
		if budgetMB > (1<<62)>>20 {
			return Config{}, storage.FieldError("upload_memory_mb",
				fmt.Errorf("%w: upload_memory_mb %d overflows byte budget", storage.ErrInvalidRequest, budgetMB))
		}
		cfg.UploadMemoryBudget = budgetMB << 20
	}
	if cfg.UploadMemoryBudget <= 0 {
		cfg.UploadMemoryBudget = defaultUploadMemoryBudget
	}
	// 预算、驱动分片上限与协议硬上限必须在初始化阶段一次性对齐，不能推迟到上传途中失败。
	if cfg.FragmentSize > cfg.UploadMemoryBudget {
		return Config{}, storage.FieldError("fragment_size", fmt.Errorf(
			"%w: fragment_size %d exceeds upload memory budget %d (increase upload_memory_mb)",
			storage.ErrInvalidRequest, cfg.FragmentSize, cfg.UploadMemoryBudget))
	}
	if cfg.FragmentSize > storage.MaxFragmentBytes {
		return Config{}, storage.FieldError("fragment_size", fmt.Errorf(
			"%w: fragment_size %d exceeds protocol limit %d",
			storage.ErrInvalidRequest, cfg.FragmentSize, storage.MaxFragmentBytes))
	}

	timeout, err := intSetting(settings, "timeout")
	if err != nil {
		return Config{}, storage.FieldError("timeout", fmt.Errorf("%w: %v", storage.ErrInvalidRequest, err))
	}
	cfg.TimeoutSeconds = timeout
	cfg.AccessToken = strings.TrimSpace(firstNonEmpty(settings["access_token"], settings["accesstoken"]))
	cfg.RefreshToken = strings.TrimSpace(firstNonEmpty(settings["refresh_token"], settings["refreshtoken"]))
	cfg.ClientID = strings.TrimSpace(firstNonEmpty(settings["client_id"], settings["clientid"]))
	cfg.ClientSecret = strings.TrimSpace(firstNonEmpty(settings["client_secret"], settings["clientsecret"]))
	// 统一兼容历史 expiresin / expires_in 与 acquiredat / acquired_at 两种键名。
	if cfg.TokenExpiresIn, err = firstIntSetting(settings, "expires_in", "expiresin"); err != nil {
		return Config{}, storage.FieldError("expires_in", fmt.Errorf("%w: %v", storage.ErrInvalidRequest, err))
	}
	cfg.TokenExpiresAt, err = firstInt64Setting(settings, "acquired_at", "acquiredat")
	if err != nil {
		return Config{}, storage.FieldError("acquired_at", fmt.Errorf("%w: %v", storage.ErrInvalidRequest, err))
	}
	// 进程内注入的端点优先于默认值；不出现在 TOML 里。
	cfg.OAuthToken = strings.TrimSpace(settings["__oauth_token"])
	return cfg, nil
}

func firstIntSetting(settings map[string]string, keys ...string) (int, error) {
	for _, k := range keys {
		if strings.TrimSpace(settings[k]) != "" {
			return intSetting(settings, k)
		}
	}
	return 0, nil
}

func firstInt64Setting(settings map[string]string, keys ...string) (int64, error) {
	for _, k := range keys {
		if strings.TrimSpace(settings[k]) != "" {
			return int64Setting(settings, k)
		}
	}
	return 0, nil
}
