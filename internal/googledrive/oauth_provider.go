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
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

const (
	defaultAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultOAuthScope   = "https://www.googleapis.com/auth/drive"
)

type oauthProviderHandler struct{}

// NewOAuthProviderHandler 返回 Google Drive 的插件 OAuthProviderHandler 实现。
func NewOAuthProviderHandler() storage.OAuthProviderHandler {
	return oauthProviderHandler{}
}

type oauthAppSettings struct {
	ClientID     string
	ClientSecret string
	Scope        string
	RefreshToken string
	AuthorizeURL string
	TokenURL     string
}

func parseOAuthAppSettings(settings map[string]any) oauthAppSettings {
	flat := flattenSettings(settings)
	scope := strings.TrimSpace(flat["scope"])
	if scope == "" {
		scope = defaultOAuthScope
	}
	authURL := strings.TrimSpace(flat["__oauth_authorize"])
	if authURL == "" {
		authURL = defaultAuthorizeURL
	}
	tokenURL := strings.TrimSpace(firstNonEmpty(flat["__oauth_token"], flat["oauth_token_url"]))
	if tokenURL == "" {
		tokenURL = defaultOAuthToken
	}
	return oauthAppSettings{
		ClientID:     strings.TrimSpace(firstNonEmpty(flat["client_id"], flat["clientid"])),
		ClientSecret: strings.TrimSpace(firstNonEmpty(flat["client_secret"], flat["clientsecret"])),
		Scope:        scope,
		RefreshToken: strings.TrimSpace(firstNonEmpty(flat["refresh_token"], flat["refreshtoken"])),
		AuthorizeURL: authURL,
		TokenURL:     tokenURL,
	}
}

func requireOAuthApp(app oauthAppSettings) error {
	if app.ClientID == "" {
		return storage.FieldError("client_id", fmt.Errorf("%w: googledrive client_id is empty", storage.ErrInvalidRequest))
	}
	if app.ClientSecret == "" {
		return storage.FieldError("client_secret", fmt.Errorf("%w: googledrive client_secret is empty", storage.ErrInvalidRequest))
	}
	return nil
}

func (oauthProviderHandler) BuildAuthorizeURL(_ string, settings map[string]any, redirectURI, state string) (string, string, error) {
	app := parseOAuthAppSettings(settings)
	if err := requireOAuthApp(app); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(redirectURI) == "" {
		return "", "", fmt.Errorf("%w: googledrive redirect_uri is empty", storage.ErrInvalidRequest)
	}
	values := url.Values{}
	values.Set("client_id", app.ClientID)
	values.Set("redirect_uri", redirectURI)
	values.Set("response_type", "code")
	values.Set("scope", app.Scope)
	values.Set("access_type", "offline")
	values.Set("prompt", "consent")
	values.Set("state", state)
	return app.AuthorizeURL + "?" + values.Encode(), "", nil
}

func (oauthProviderHandler) ExchangeCode(_ string, settings map[string]any, code, redirectURI, _ string) (storage.TokenSnapshot, error) {
	app := parseOAuthAppSettings(settings)
	if err := requireOAuthApp(app); err != nil {
		return storage.TokenSnapshot{}, err
	}
	if strings.TrimSpace(code) == "" {
		return storage.TokenSnapshot{}, fmt.Errorf("%w: googledrive authorization code is empty", storage.ErrInvalidRequest)
	}
	if strings.TrimSpace(redirectURI) == "" {
		return storage.TokenSnapshot{}, fmt.Errorf("%w: googledrive redirect_uri is empty", storage.ErrInvalidRequest)
	}
	form := url.Values{}
	form.Set("client_id", app.ClientID)
	form.Set("client_secret", app.ClientSecret)
	form.Set("code", code)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", redirectURI)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return storage.TokenSnapshot{}, fmt.Errorf("googledrive: build exchange code request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tr := newHTTPTransport()
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 30 * time.Second, Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return storage.TokenSnapshot{}, wrapTransportError(ctx, "exchange code", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return storage.TokenSnapshot{}, wrapTransportError(ctx, "read exchange code response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return storage.TokenSnapshot{}, classifyOAuthStatus("exchange code", resp.StatusCode, body)
	}
	var parsed struct {
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return storage.TokenSnapshot{}, errors.New("googledrive: decode exchange code response failed")
	}
	if parsed.AccessToken == "" {
		return storage.TokenSnapshot{}, errors.New("googledrive: exchange response carried no access_token")
	}
	if parsed.ExpiresIn <= 0 {
		parsed.ExpiresIn = 3600
	}
	refresh := parsed.RefreshToken
	if refresh == "" {
		refresh = app.RefreshToken
	}
	return storage.TokenSnapshot{
		AccessToken:    parsed.AccessToken,
		RefreshToken:   refresh,
		ExpiresIn:      parsed.ExpiresIn,
		TokenType:      parsed.TokenType,
		AcquiredAtUnix: time.Now().Unix(),
	}, nil
}

func (oauthProviderHandler) RefreshToken(_ string, settings map[string]any, refreshToken string) (storage.TokenSnapshot, error) {
	app := parseOAuthAppSettings(settings)
	if err := requireOAuthApp(app); err != nil {
		return storage.TokenSnapshot{}, err
	}
	rt := strings.TrimSpace(refreshToken)
	if rt == "" {
		rt = app.RefreshToken
	}
	if rt == "" {
		return storage.TokenSnapshot{}, storage.FieldError("refresh_token", fmt.Errorf("%w: googledrive refresh_token is empty", storage.ErrInvalidRequest))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snap, err := refreshAccessToken(ctx, app.TokenURL, app.ClientID, app.ClientSecret, rt, 30*time.Second)
	if err != nil {
		return storage.TokenSnapshot{}, err
	}
	if snap.RefreshToken == "" {
		snap.RefreshToken = rt
	}
	return snap, nil
}
