package googledrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

type configTokenProvider struct {
	cfg            Config
	oauthToken     string
	mu             sync.Mutex
	token          string
	refresh        string
	expiresAt      time.Time
	cleared        bool
	hasGen         bool
	authGen        uint64
	tokenVersion   uint64
	lastPushAction string
	onRefreshed    func(TokenSnapshot)
	onPersist      func(context.Context, TokenSnapshot) error
}

func newConfigTokenProvider(cfg Config) *configTokenProvider {
	expiresAt := time.Time{}
	if cfg.TokenExpiresAt > 0 && cfg.TokenExpiresIn > 0 {
		expiresAt = time.Unix(cfg.TokenExpiresAt, 0).Add(time.Duration(cfg.TokenExpiresIn) * time.Second)
	}
	oauthToken := cfg.OAuthToken
	if oauthToken == "" {
		oauthToken = defaultOAuthToken
	}
	refresh := cfg.RefreshToken
	if cfg.DisableRefresh {
		refresh = ""
	}
	return &configTokenProvider{
		cfg:         cfg,
		oauthToken:  oauthToken,
		token:       cfg.AccessToken,
		refresh:     refresh,
		expiresAt:   expiresAt,
		onRefreshed: cfg.onTokenRefreshed,
		onPersist:   cfg.onTokenPersist,
	}
}

func (p *configTokenProvider) applyPushUpdate(req storage.OAuthUpdatePushRequest, wb *storage.PluginOAuthWriteback) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if storage.IsStaleOAuthPush(p.hasGen, p.authGen, p.tokenVersion, p.lastPushAction, req) {
		return &storage.WireCodedError{
			Code:    storage.WireErrConflict,
			Message: fmt.Sprintf("stale oauth update (auth_gen=%d, token_version=%d)", req.AuthGeneration, req.TokenVersion),
		}
	}
	if wb != nil && !wb.TryAdvanceFromHostPush(req.AuthGeneration, req.TokenVersion) {
		return &storage.WireCodedError{
			Code:    storage.WireErrConflict,
			Message: fmt.Sprintf("stale oauth update (auth_gen=%d, token_version=%d)", req.AuthGeneration, req.TokenVersion),
		}
	}
	p.hasGen = true
	p.authGen = req.AuthGeneration
	p.tokenVersion = req.TokenVersion
	p.lastPushAction = req.Action
	if req.Action == "clear" || req.Token == nil {
		p.cleared = true
		p.token = ""
		p.refresh = ""
		p.expiresAt = time.Time{}
		return nil
	}
	p.cleared = false
	p.token = req.Token.AccessToken
	if !p.cfg.DisableRefresh && req.Token.RefreshToken != "" {
		p.refresh = req.Token.RefreshToken
	}
	if req.Token.AcquiredAtUnix > 0 && req.Token.ExpiresIn > 0 {
		p.expiresAt = time.Unix(req.Token.AcquiredAtUnix, 0).Add(time.Duration(req.Token.ExpiresIn) * time.Second)
	} else {
		p.expiresAt = time.Time{}
	}
	return nil
}

func (p *configTokenProvider) AccessToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cleared {
		return "", fmt.Errorf("%w: %w", storage.ErrInstancePendingAuth, ErrTokenUnavailable)
	}
	if p.token != "" && (p.expiresAt.IsZero() || time.Now().Add(30*time.Second).Before(p.expiresAt)) {
		return p.token, nil
	}
	if p.cfg.DisableRefresh {
		if p.token == "" {
			return "", fmt.Errorf("%w: ephemeral candidate instance requires a valid access token", ErrTokenUnavailable)
		}
		return "", fmt.Errorf("%w: access token expired and refresh is disabled for ephemeral candidate instance", ErrTokenUnavailable)
	}
	if p.refresh == "" || p.cfg.ClientID == "" || p.cfg.ClientSecret == "" {
		// 区分「完全没配」与「过期了但刷不动」：两者的排查方向完全不同。
		if p.token == "" && p.refresh == "" {
			return "", ErrTokenUnavailable
		}
		return "", fmt.Errorf("%w: access token expired and cannot refresh "+
			"(need refresh_token, client_id and client_secret)", ErrTokenUnavailable)
	}
	timeout := 30 * time.Second
	if p.cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(p.cfg.TimeoutSeconds) * time.Second
	}
	snapshot, err := refreshAccessToken(ctx, p.oauthToken, p.cfg.ClientID, p.cfg.ClientSecret, p.refresh, timeout)
	if err != nil {
		return "", err
	}
	// 插件模式下必须先经宿主确认落盘，再在内存中发布新快照。
	if p.onPersist != nil {
		if err := p.onPersist(ctx, snapshot); err != nil {
			return "", err
		}
	}
	p.token = snapshot.AccessToken
	if snapshot.RefreshToken != "" {
		p.refresh = snapshot.RefreshToken
	}
	p.expiresAt = time.Unix(snapshot.AcquiredAtUnix, 0).Add(time.Duration(snapshot.ExpiresIn) * time.Second)
	if p.onRefreshed != nil {
		p.onRefreshed(snapshot)
	}
	return p.token, nil
}

func refreshAccessToken(ctx context.Context, endpoint, clientID, clientSecret, refreshToken string, timeout time.Duration) (TokenSnapshot, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	form.Set("refresh_token", refreshToken)
	form.Set("grant_type", "refresh_token")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenSnapshot{}, fmt.Errorf("googledrive: build refresh token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tr := newHTTPTransport()
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: timeout, Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return TokenSnapshot{}, wrapTransportError(ctx, "refresh token", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return TokenSnapshot{}, wrapTransportError(ctx, "read refresh token response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return TokenSnapshot{}, classifyOAuthStatus("refresh token", resp.StatusCode, body)
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return TokenSnapshot{}, errors.New("googledrive: decode refresh token response failed")
	}
	if parsed.AccessToken == "" {
		return TokenSnapshot{}, errors.New("googledrive: refresh response carried no access_token")
	}
	if parsed.ExpiresIn <= 0 {
		parsed.ExpiresIn = 3600
	}
	return TokenSnapshot{
		AccessToken:    parsed.AccessToken,
		RefreshToken:   parsed.RefreshToken,
		ExpiresIn:      parsed.ExpiresIn,
		TokenType:      parsed.TokenType,
		AcquiredAtUnix: time.Now().Unix(),
	}, nil
}
