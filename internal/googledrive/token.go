package googledrive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// TokenProvider 提供访问 Drive API 的 bearer 令牌。
//
// 驱动位于 core/ 层，不能 import service/ 或 config。
// 上层在装配时把已有的 OAuth 实现注入进来。
type TokenProvider interface {
	AccessToken(ctx context.Context) (string, error)
}

// TokenProviderFunc 让普通函数满足 TokenProvider。
type TokenProviderFunc func(ctx context.Context) (string, error)

func (f TokenProviderFunc) AccessToken(ctx context.Context) (string, error) {
	return f(ctx)
}

// ErrTokenUnavailable 表示没有配置任何令牌来源。
var ErrTokenUnavailable = errors.New("googledrive: no access token provider configured")

type staticTokenProvider struct {
	mu        sync.RWMutex
	token     string
	expiresAt time.Time
}

// NewStaticTokenProvider 用给定令牌构造一个固定提供者。
func NewStaticTokenProvider(token string, ttl time.Duration) TokenProvider {
	p := &staticTokenProvider{token: strings.TrimSpace(token)}
	if ttl > 0 {
		p.expiresAt = time.Now().Add(ttl)
	}
	return p
}

func (p *staticTokenProvider) AccessToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.mu.RLock()
	token, expiresAt := p.token, p.expiresAt
	p.mu.RUnlock()
	if token == "" {
		return "", ErrTokenUnavailable
	}
	if !expiresAt.IsZero() && time.Now().Add(30*time.Second).After(expiresAt) {
		return "", fmt.Errorf("googledrive: injected access token expired at %s", expiresAt.Format(time.RFC3339))
	}
	return token, nil
}
