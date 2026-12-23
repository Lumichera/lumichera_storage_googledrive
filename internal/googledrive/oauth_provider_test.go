package googledrive

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"lumichera_storage_googledrive/internal/sdk/core/storage"

	"github.com/stretchr/testify/require"
)

func TestOAuthProviderHandler(t *testing.T) {
	h := NewOAuthProviderHandler()

	t.Run("BuildAuthorizeURL includes offline and consent", func(t *testing.T) {
		rawURL, providerState, err := h.BuildAuthorizeURL("googledrive", map[string]any{
			"client_id":     "gcid-1",
			"client_secret": "gsec-1",
		}, "http://localhost:8080/storage/oauth/callback", "gst-1")
		require.NoError(t, err)
		require.Empty(t, providerState)
		parsed, err := url.Parse(rawURL)
		require.NoError(t, err)
		q := parsed.Query()
		require.Equal(t, "gcid-1", q.Get("client_id"))
		require.Equal(t, "offline", q.Get("access_type"))
		require.Equal(t, "consent", q.Get("prompt"))
		require.Equal(t, "gst-1", q.Get("state"))
		require.Equal(t, defaultOAuthScope, q.Get("scope"))
	})

	t.Run("missing client_id or client_secret returns FieldError", func(t *testing.T) {
		_, _, err := h.BuildAuthorizeURL("googledrive", map[string]any{"client_secret": "sec"}, "http://localhost/cb", "s1")
		require.ErrorIs(t, err, storage.ErrInvalidRequest)
		var fe *storage.PluginFieldError
		require.True(t, errors.As(err, &fe))
		require.Equal(t, "client_id", fe.Field)

		_, _, err = h.BuildAuthorizeURL("googledrive", map[string]any{"client_id": "cid"}, "http://localhost/cb", "s1")
		require.ErrorIs(t, err, storage.ErrInvalidRequest)
		require.True(t, errors.As(err, &fe))
		require.Equal(t, "client_secret", fe.Field)
	})

	t.Run("ExchangeCode and RefreshToken roundtrip and sanitize error bodies", func(t *testing.T) {
		const canarySecret = "CANARY_OAUTH_SECRET_123"
		var failMode bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, r.ParseForm())
			w.Header().Set("Content-Type", "application/json")
			if failMode {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":"invalid_grant","error_description":"raw %s leaked"}`, canarySecret)
				return
			}
			if r.PostForm.Get("grant_type") == "authorization_code" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token_type":    "Bearer",
					"access_token":  "g-access-1",
					"refresh_token": "g-refresh-1",
					"expires_in":    3600,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":   "Bearer",
				"access_token": "g-access-2",
				"expires_in":   1800,
			})
		}))
		defer srv.Close()

		settings := map[string]any{
			"client_id":     "gcid-2",
			"client_secret": canarySecret,
			"__oauth_token": srv.URL,
		}
		tok, err := h.ExchangeCode("googledrive", settings, "gcode-1", "http://localhost/cb", "")
		require.NoError(t, err)
		require.Equal(t, "g-access-1", tok.AccessToken)
		require.Equal(t, "g-refresh-1", tok.RefreshToken)
		require.Positive(t, tok.AcquiredAtUnix)

		refreshed, err := h.RefreshToken("googledrive", settings, "g-refresh-keep")
		require.NoError(t, err)
		require.Equal(t, "g-access-2", refreshed.AccessToken)
		require.Equal(t, "g-refresh-keep", refreshed.RefreshToken)
		require.Equal(t, 1800, refreshed.ExpiresIn)

		failMode = true
		_, err = h.ExchangeCode("googledrive", settings, "gcode-bad", "http://localhost/cb", "")
		require.Error(t, err)
		var wce *storage.WireCodedError
		require.True(t, errors.As(err, &wce))
		require.Equal(t, storage.WireErrUnauthorized, wce.Code)
		require.NoError(t, assertNoSecretLeak(err.Error(), canarySecret, srv.URL))
	})
}
