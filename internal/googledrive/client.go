package googledrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/remote"
	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

const (
	defaultAPIBase    = "https://www.googleapis.com/drive/v3"
	defaultUploadBase = "https://www.googleapis.com/upload/drive/v3"
	defaultOAuthToken = "https://oauth2.googleapis.com/token"
	defaultTimeout    = 60 * time.Second
)

type driveClient struct {
	apiBase    string
	uploadBase string
	oauthToken string
	transport  *http.Transport
	http       *http.Client
	tokens     TokenProvider
}

func newHTTPTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		return base.Clone()
	}
	return &http.Transport{}
}

func newDriveClient(cfg Config, tokens TokenProvider, apiBase, uploadBase, oauthToken string) *driveClient {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = defaultAPIBase
	}
	if strings.TrimSpace(uploadBase) == "" {
		uploadBase = defaultUploadBase
	}
	if strings.TrimSpace(oauthToken) == "" {
		oauthToken = defaultOAuthToken
	}
	timeout := defaultTimeout
	if cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
	}
	tr := newHTTPTransport()
	return &driveClient{
		apiBase:    strings.TrimRight(apiBase, "/"),
		uploadBase: strings.TrimRight(uploadBase, "/"),
		oauthToken: oauthToken,
		transport:  tr,
		http:       &http.Client{Timeout: timeout, Transport: tr},
		tokens:     tokens,
	}
}

func (c *driveClient) closeIdleConnections() {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

type apiResponse struct {
	status int
	header http.Header
	body   []byte
}

func (c *driveClient) authorize(ctx context.Context, req *http.Request) error {
	if c.tokens == nil {
		return ErrTokenUnavailable
	}
	token, err := c.tokens.AccessToken(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func (c *driveClient) do(ctx context.Context, method, rawURL string, body io.Reader, contentType string) (*apiResponse, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("googledrive: build request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if err := c.authorize(ctx, req); err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, wrapTransportError(ctx, "api request", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, wrapTransportError(ctx, "read response", err)
	}
	return &apiResponse{status: resp.StatusCode, header: resp.Header.Clone(), body: payload}, nil
}

func (c *driveClient) doJSON(ctx context.Context, method, rawURL string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("googledrive: encode request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	resp, err := c.do(ctx, method, rawURL, reader, "application/json")
	if err != nil {
		return err
	}
	if err := classifyStatus(resp); err != nil {
		return err
	}
	if out == nil || len(resp.body) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.body, out); err != nil {
		return errors.New("googledrive: decode api response failed")
	}
	return nil
}

// wrapTransportError 对网络与传输错误做脱敏和协议语义分类：
// 严格剥离 *url.Error 中的完整请求 URL（可能含续传会话凭证或查询参数），
// 同时保留 context.Canceled、context.DeadlineExceeded 与确认的远端不可达（remote.ErrUnreachable）。
func wrapTransportError(ctx context.Context, op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return fmt.Errorf("googledrive: %s: %w", op, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("googledrive: %s: %w", op, context.DeadlineExceeded)
	}
	if remote.IsTransportFailure(err) {
		cause := "connection failed"
		var dnsErr *net.DNSError
		var netErr net.Error
		if errors.As(err, &dnsErr) {
			cause = "dns lookup failed"
		} else if errors.As(err, &netErr) && netErr.Timeout() {
			cause = "network timeout"
		}
		return fmt.Errorf("googledrive: %s: %w (%s)", op, remote.ErrUnreachable, cause)
	}
	return fmt.Errorf("googledrive: %s failed", op)
}

// classifyStatus 将 Google Drive API 非 2xx 响应映射为脱敏且带协议原因的错误，
// 不拼入原始响应正文或自由文本，防止远端或代理回显令牌、密钥或签名 URL。
func classifyStatus(resp *apiResponse) error {
	if resp.status >= 200 && resp.status < 300 {
		return nil
	}
	if resp.status == http.StatusNotFound {
		return storage.ErrNotExist
	}
	reason := extractSafeAPIReason(resp.body)
	switch {
	case resp.status == http.StatusUnauthorized:
		return &storage.WireCodedError{
			Code:    storage.WireErrUnauthorized,
			Message: formatSafeError("googledrive: unauthorized", resp.status, reason),
		}
	case resp.status == http.StatusForbidden:
		return &storage.WireCodedError{
			Code:    storage.WireErrPermissionDenied,
			Message: formatSafeError("googledrive: permission denied", resp.status, reason),
		}
	case resp.status == http.StatusBadRequest:
		return &storage.WireCodedError{
			Code:    storage.WireErrInvalidArgument,
			Message: formatSafeError("googledrive: invalid request", resp.status, reason),
		}
	case resp.status == http.StatusConflict || resp.status == http.StatusPreconditionFailed:
		return &storage.WireCodedError{
			Code:    storage.WireErrConflict,
			Message: formatSafeError("googledrive: conflict", resp.status, reason),
		}
	case remote.IsGatewayStatus(resp.status):
		return fmt.Errorf("%w: %s", remote.ErrUnreachable, formatSafeError("googledrive: backend unavailable", resp.status, reason))
	default:
		return errors.New(formatSafeError("googledrive: api request failed", resp.status, reason))
	}
}

// classifyOAuthStatus 将 Google OAuth 令牌端点的非 2xx 响应映射为脱敏错误，
// 仅保留校验过的标准 OAuth error 标识符（如 invalid_grant），不回显响应正文。
func classifyOAuthStatus(op string, statusCode int, body []byte) error {
	var parsed struct {
		Error string `json:"error"`
	}
	reason := ""
	if json.Unmarshal(body, &parsed) == nil {
		reason = safeErrorToken(parsed.Error)
	}
	switch {
	case statusCode == http.StatusUnauthorized ||
		(statusCode == http.StatusBadRequest && (reason == "invalid_grant" || reason == "invalid_client" || reason == "unauthorized_client")):
		return &storage.WireCodedError{
			Code:    storage.WireErrUnauthorized,
			Message: formatSafeError("googledrive: "+op+" unauthorized", statusCode, reason),
		}
	case statusCode == http.StatusForbidden:
		return &storage.WireCodedError{
			Code:    storage.WireErrPermissionDenied,
			Message: formatSafeError("googledrive: "+op+" permission denied", statusCode, reason),
		}
	case statusCode == http.StatusBadRequest:
		return &storage.WireCodedError{
			Code:    storage.WireErrInvalidArgument,
			Message: formatSafeError("googledrive: "+op+" invalid request", statusCode, reason),
		}
	case remote.IsGatewayStatus(statusCode):
		return fmt.Errorf("%w: %s", remote.ErrUnreachable, formatSafeError("googledrive: "+op+" backend unavailable", statusCode, reason))
	default:
		return errors.New(formatSafeError("googledrive: "+op+" failed", statusCode, reason))
	}
}

func extractSafeAPIReason(body []byte) string {
	var parsed struct {
		Error struct {
			Status string `json:"status"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	if tok := safeErrorToken(parsed.Error.Status); tok != "" {
		return tok
	}
	if len(parsed.Error.Errors) > 0 {
		return safeErrorToken(parsed.Error.Errors[0].Reason)
	}
	return ""
}

func safeErrorToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '_' && c != '-' && c != '.' {
			return ""
		}
	}
	return s
}

func formatSafeError(prefix string, statusCode int, reason string) string {
	if reason != "" {
		return fmt.Sprintf("%s (status %d, code %s)", prefix, statusCode, reason)
	}
	return fmt.Sprintf("%s (status %d)", prefix, statusCode)
}

func escapeQuery(name string) string {
	name = strings.ReplaceAll(name, `\`, `\\`)
	return strings.ReplaceAll(name, `'`, `\'`)
}

type byteCount int64

func (n *byteCount) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	text := strings.Trim(string(data), `"`)
	if text == "" {
		return nil
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return err
	}
	*n = byteCount(value)
	return nil
}

type driveFile struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	MimeType     string    `json:"mimeType"`
	Size         byteCount `json:"size"`
	MD5          string    `json:"md5Checksum"`
	ModifiedTime string    `json:"modifiedTime"`
	Thumbnail    string    `json:"thumbnailLink"`
	WebLink      string    `json:"webContentLink"`
}

func (f driveFile) isFolder() bool {
	return f.MimeType == folderMime
}

func (f driveFile) modTimeUnix() int64 {
	if f.ModifiedTime == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339, f.ModifiedTime)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339Nano, f.ModifiedTime)
		if err != nil {
			return 0
		}
	}
	return parsed.Unix()
}

type fileList struct {
	NextPageToken string      `json:"nextPageToken"`
	Files         []driveFile `json:"files"`
}

func (c *driveClient) listChildren(ctx context.Context, parentID, namePrefix string) ([]driveFile, error) {
	query := fmt.Sprintf("'%s' in parents and trashed = false", escapeQuery(parentID))
	if namePrefix != "" {
		query += fmt.Sprintf(" and name = '%s'", escapeQuery(namePrefix))
	}
	var out []driveFile
	pageToken := ""
	for {
		values := url.Values{}
		values.Set("q", query)
		values.Set("fields", "nextPageToken,files(id,name,mimeType,size,md5Checksum,modifiedTime,thumbnailLink,webContentLink)")
		values.Set("pageSize", "100")
		if pageToken != "" {
			values.Set("pageToken", pageToken)
		}
		var page fileList
		if err := c.doJSON(ctx, http.MethodGet, c.apiBase+"/files?"+values.Encode(), nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Files...)
		if page.NextPageToken == "" {
			return out, nil
		}
		pageToken = page.NextPageToken
	}
}
