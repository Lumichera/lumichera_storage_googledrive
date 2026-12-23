package googledrive

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
	"lumichera_storage_googledrive/internal/plugintest"

	"github.com/stretchr/testify/require"
)

func TestGoogleDriveConfigAliasesAndPluginE2E(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-2 * time.Hour).Unix()

	// 1. Verify expires_in / acquired_at aliases and ApplyOAuthUpdate.
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"g-at-new","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	drvTok, err := NewForPlugin("gd-1", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			"client_id":       "cid",
			"client_secret":   "csec",
			"access_token":    "g-at-old",
			"refresh_token":   "g-rt-old",
			"expires_in":      3600,
			"acquired_at":     past,
			oauthTokenSetting: oauthSrv.URL,
		},
	}, nil)
	require.NoError(t, err)
	require.Equal(t, 3600, drvTok.cfg.TokenExpiresIn)
	require.Equal(t, past, drvTok.cfg.TokenExpiresAt)

	gotTok, err := drvTok.tokProv.AccessToken(ctx)
	require.NoError(t, err)
	require.Equal(t, "g-at-new", gotTok)

	require.NoError(t, drvTok.ApplyOAuthUpdate(storage.OAuthUpdatePushRequest{
		Action:         "clear",
		AuthGeneration: 2,
		TokenVersion:   2,
	}))
	_, err = drvTok.tokProv.AccessToken(ctx)
	require.ErrorIs(t, err, ErrTokenUnavailable)

	// 2. Full Google Drive plugin E2E (Put, Range Get, FragmentUploader strategy + session abort).
	fake := newFakeDrive()
	apiSrv := httptest.NewServer(fake)
	defer apiSrv.Close()
	fake.base = apiSrv.URL

	srv := plugintest.Start(t, plugintest.Config{
		PluginID:   "lumichera_storage_googledrive",
		Version:    "1.0.0",
		Token:      "gd-tok",
		DriverCaps: map[string]storage.Caps{DriverType: DriverCaps},
		Builders: map[string]storage.PluginDriverBuilder{
			DriverType: func(req storage.InstanceInitRequest) (storage.PluginBuiltInstance, error) {
				d, err := NewForPlugin(req.DriverName, storage.Options{
					Type:     DriverType,
					Root:     req.Root,
					Settings: req.Settings,
				}, nil)
				if err != nil {
					return storage.PluginBuiltInstance{}, err
				}
				return storage.PluginBuiltInstance{
					Driver:           d,
					FragmentStrategy: d.FragmentStrategy(),
				}, nil
			},
		},
	})
	conn := srv.Dial(t)
	initResp, err := storage.CreateInstanceGRPC(context.Background(), conn, srv.Token, storage.InstanceInitRequest{
		Handle:     "gd-h1",
		DriverName: "gd",
		DriverType: DriverType,
		Root:       "lumichera",
		Settings: map[string]any{
			"access_token":    "valid-gd-tok",
			apiBaseSetting:    apiSrv.URL,
			uploadBaseSetting: apiSrv.URL,
		},
	})
	require.NoError(t, err)

	core := storage.NewPluginProxyCore(storage.PluginProxyConfig{
		DriverName:       "gd",
		DriverType:       DriverType,
		PluginID:         srv.PluginID,
		Endpoint:         storage.PluginSessionEndpoint{InstanceHandle: initResp.Handle},
		Caps:             initResp.Caps,
		Optional:         initResp.Optional,
		FragmentStrategy: initResp.FragmentStrategy,
		GRPCClient: storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
			Conn:         conn,
			SessionToken: srv.Token,
			Handle:       initResp.Handle,
			DriverName:   "gd",
			Caps:         initResp.Caps,
			Optional:     initResp.Optional,
			Multipart:    initResp.MultipartStrategy,
			Fragment:     initResp.FragmentStrategy,
		}),
	})
	drv := storage.WrapPluginProxy(core)

	fg, ok := drv.(storage.FragmentUploader)
	require.True(t, ok)
	require.Equal(t, int64(0), fg.FragmentPartSize(simpleUploadMaxSize))
	require.Equal(t, int64(defaultFragmentSize), fg.FragmentPartSize(simpleUploadMaxSize+1))

	// Exercise full resumable fragment upload + progress query + readback through plugin proxy.
	payload := bytes.Repeat([]byte("gd-plugin-chunk-"), 20480) // 320 KiB > ValidFragmentMultiple (256 KiB)
	upURL, _, err := fg.CreateFragmentSession(ctx, "files/doc.bin")
	require.NoError(t, err)
	require.NotEmpty(t, upURL)

	splitAt := int64(ValidFragmentMultiple)
	done, _, err := fg.PutFragmentRange(ctx, upURL, payload[:splitAt], 0, splitAt-1, int64(len(payload)))
	require.NoError(t, err)
	require.False(t, done)

	nextOff, _, err := fg.QueryFragmentOffset(ctx, upURL)
	require.NoError(t, err)
	require.Equal(t, splitAt, nextOff)

	done, _, err = fg.PutFragmentRange(ctx, upURL, payload[splitAt:], splitAt, int64(len(payload))-1, int64(len(payload)))
	require.NoError(t, err)
	require.True(t, done)

	rc, err := drv.Get(ctx, "files/doc.bin", 0, 0)
	require.NoError(t, err)
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	require.Equal(t, payload, got)

	// Exercise session abort through plugin proxy.
	abortURL, _, err := fg.CreateFragmentSession(ctx, "files/aborted.bin")
	require.NoError(t, err)
	require.NotEmpty(t, abortURL)
	require.NoError(t, fg.AbortFragmentSession(ctx, abortURL))
}

func TestGoogleDrivePluginRejectsOutOfOrderOAuthUpdates(t *testing.T) {
	ctx := context.Background()
	future := time.Now().Unix()

	wb := storage.NewPluginOAuthWriteback("lumichera_storage_googledrive", storage.InstanceInitRequest{
		Handle:            "gd-ooo-h1",
		DriverName:        "gd-ooo",
		DriverType:        DriverType,
		RuntimeGeneration: 1,
		BindingGeneration: 1,
		OAuthCallback: &storage.OAuthCallbackConfig{
			URL:            "http://127.0.0.1:1/unused",
			Token:          "cb-tok",
			AuthGeneration: 1,
			TokenVersion:   1,
		},
	}, nil)

	drv, err := NewForPlugin("gd-ooo", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			"client_id":     "gcid",
			"client_secret": "gcsec",
			"access_token":  "gat-init",
			"refresh_token": "grt-init",
			"expires_in":    3600,
			"acquired_at":   future,
		},
	}, wb)
	require.NoError(t, err)

	// 1. 清除与重授权反序到达：先应用较新重授权 (3, 4)，再收到较旧清除 (2, 3) 必须拒绝并保留新令牌。
	require.NoError(t, drv.ApplyOAuthUpdate(storage.OAuthUpdatePushRequest{
		Action:         "refresh",
		AuthGeneration: 3,
		TokenVersion:   4,
		Token: &storage.TokenSnapshot{
			AccessToken:    "gat-reauth-3",
			RefreshToken:   "grt-reauth-3",
			ExpiresIn:      3600,
			AcquiredAtUnix: time.Now().Unix(),
		},
	}))
	err = drv.ApplyOAuthUpdate(storage.OAuthUpdatePushRequest{
		Action:         "clear",
		AuthGeneration: 2,
		TokenVersion:   3,
	})
	require.Error(t, err)
	tok, err := drv.tokProv.AccessToken(ctx)
	require.NoError(t, err)
	require.Equal(t, "gat-reauth-3", tok)

	// 2. 连续重授权反序到达：先应用 (5, 6)，再收到 (4, 5) 必须拒绝并保留较新令牌。
	require.NoError(t, drv.ApplyOAuthUpdate(storage.OAuthUpdatePushRequest{
		Action:         "refresh",
		AuthGeneration: 5,
		TokenVersion:   6,
		Token: &storage.TokenSnapshot{
			AccessToken:    "gat-reauth-5",
			RefreshToken:   "grt-reauth-5",
			ExpiresIn:      3600,
			AcquiredAtUnix: time.Now().Unix(),
		},
	}))
	err = drv.ApplyOAuthUpdate(storage.OAuthUpdatePushRequest{
		Action:         "refresh",
		AuthGeneration: 4,
		TokenVersion:   5,
		Token: &storage.TokenSnapshot{
			AccessToken:    "gat-stale-4",
			RefreshToken:   "grt-stale-4",
			ExpiresIn:      3600,
			AcquiredAtUnix: time.Now().Unix(),
		},
	})
	require.Error(t, err)
	tok, err = drv.tokProv.AccessToken(ctx)
	require.NoError(t, err)
	require.Equal(t, "gat-reauth-5", tok)
}
