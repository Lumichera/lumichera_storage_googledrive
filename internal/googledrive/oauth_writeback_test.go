package googledrive

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/plugintransport"
	"lumichera_storage_googledrive/internal/sdk/core/storage"
	commonv1 "lumichera_storage_googledrive/internal/sdk/proto/plugin/common/v1"
	storagev1 "lumichera_storage_googledrive/internal/sdk/proto/plugin/storage/v1"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type funcCallbackWriter struct {
	fn func(ctx context.Context, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error)
}

func (f funcCallbackWriter) PersistCallbackToken(ctx context.Context, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error) {
	return f.fn(ctx, req)
}

func TestOAuthWritebackPersistBeforePublishRetryRejectAndClear(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-2 * time.Hour).Unix()

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type":    "Bearer",
			"access_token":  "gd-new-access",
			"refresh_token": "gd-new-refresh",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	t.Run("transient failures retry with same update_id and publish only after ack", func(t *testing.T) {
		var mu sync.Mutex
		var seenIDs []string
		attempts := 0

		writer := funcCallbackWriter{fn: func(_ context.Context, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			seenIDs = append(seenIDs, req.GetUpdateId())
			if attempts < 3 {
				return nil, status.Error(codes.Unavailable, "host temporarily busy")
			}
			return &storagev1.PersistTokenResponse{Accepted: true, TokenVersion: req.GetTokenVersion() + 1}, nil
		}}

		wb := storage.NewPluginOAuthWriteback("lumichera_storage_googledrive", storage.InstanceInitRequest{
			Handle:            "h-retry",
			DriverName:        "gd-live",
			DriverType:        DriverType,
			RuntimeGeneration: 1,
			BindingGeneration: 1,
			OAuthCallback: &storage.OAuthCallbackConfig{
				URL:            "127.0.0.1:1",
				Token:          "lease-tok",
				AuthGeneration: 1,
				TokenVersion:   1,
			},
			CallbackWriter: writer,
		}, nil)

		drv, err := NewForPluginInstance("gd-live", storage.Options{
			Type: DriverType,
			Settings: map[string]any{
				"client_id":       "cid",
				"client_secret":   "csec",
				"access_token":    "gd-old-access",
				"refresh_token":   "gd-old-refresh",
				"expires_in":      60,
				"acquired_at":     past,
				oauthTokenSetting: oauthSrv.URL,
			},
		}, wb, false)
		require.NoError(t, err)

		tok, err := drv.tokProv.AccessToken(ctx)
		require.NoError(t, err)
		require.Equal(t, "gd-new-access", tok)
		require.Equal(t, 3, attempts)
		require.Len(t, seenIDs, 3)
		require.NotEmpty(t, seenIDs[0])
		require.Equal(t, seenIDs[0], seenIDs[1], "retry must reuse same update_id")
		require.Equal(t, seenIDs[0], seenIDs[2], "retry must reuse same update_id")
	})

	t.Run("explicit rejection does not retry and does not publish refreshed token", func(t *testing.T) {
		var attempts atomic.Int32
		writer := funcCallbackWriter{fn: func(_ context.Context, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error) {
			attempts.Add(1)
			return nil, status.Error(codes.FailedPrecondition, "stale_auth_generation")
		}}
		wb := storage.NewPluginOAuthWriteback("lumichera_storage_googledrive", storage.InstanceInitRequest{
			Handle:            "h-reject",
			DriverName:        "gd-live",
			DriverType:        DriverType,
			RuntimeGeneration: 1,
			BindingGeneration: 1,
			OAuthCallback: &storage.OAuthCallbackConfig{
				URL:            "127.0.0.1:1",
				Token:          "lease-tok",
				AuthGeneration: 1,
				TokenVersion:   1,
			},
			CallbackWriter: writer,
		}, nil)
		drv, err := NewForPluginInstance("gd-live", storage.Options{
			Type: DriverType,
			Settings: map[string]any{
				"client_id":       "cid",
				"client_secret":   "csec",
				"access_token":    "gd-old-access",
				"refresh_token":   "gd-old-refresh",
				"expires_in":      60,
				"acquired_at":     past,
				oauthTokenSetting: oauthSrv.URL,
			},
		}, wb, false)
		require.NoError(t, err)

		_, err = drv.tokProv.AccessToken(ctx)
		require.Error(t, err)
		require.Equal(t, int32(1), attempts.Load(), "explicit rejection must not retry")
		// 内存中仍不能发布新令牌
		drv.tokProv.mu.Lock()
		require.Equal(t, "gd-old-access", drv.tokProv.token)
		require.Equal(t, "gd-old-refresh", drv.tokProv.refresh)
		drv.tokProv.mu.Unlock()
	})
}

type testCallbackHandler struct {
	onPersist func(ctx context.Context, ident plugintransport.Identity, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error)
}

func (h testCallbackHandler) PersistToken(ctx context.Context, ident plugintransport.Identity, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error) {
	return h.onPersist(ctx, ident, req)
}

func (h testCallbackHandler) VerifyCallback(_ context.Context, _ plugintransport.Identity, _ *storagev1.VerifyCallbackRequest) (*storagev1.VerifyCallbackResponse, error) {
	return &storagev1.VerifyCallbackResponse{Verified: true}, nil
}

func TestEphemeralCandidateIsolationAndLeaseEndpointValidation(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-2 * time.Hour).Unix()

	var refreshCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"should-never-happen","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	fake := newFakeDrive()
	apiSrv := httptest.NewServer(fake)
	defer apiSrv.Close()
	fake.base = apiSrv.URL

	// 1. 候选实例即使误传入 refresh_token，也不得触发刷新
	candExpired, err := NewForPluginInstance("gd-cand", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			"client_id":       "cid",
			"client_secret":   "csec",
			"access_token":    "expired-at",
			"refresh_token":   "should-be-stripped",
			"expires_in":      60,
			"acquired_at":     past,
			oauthTokenSetting: oauthSrv.URL,
			apiBaseSetting:    apiSrv.URL,
		},
	}, nil, true)
	require.NoError(t, err)
	err = candExpired.Health(ctx)
	require.ErrorIs(t, err, ErrTokenUnavailable)
	require.Equal(t, int32(0), refreshCalls.Load(), "ephemeral candidate must never call OAuth refresh")

	// 2. 候选实例携带有效 access_token 可完成只读探测
	candValid, err := NewForPluginInstance("gd-cand", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			"access_token": "valid-at",
			apiBaseSetting: apiSrv.URL,
		},
	}, nil, true)
	require.NoError(t, err)
	require.NoError(t, candValid.Health(ctx))

	// 3. 经真实 mTLS ServerSession 校验租约端点不匹配被拒、same-gen/same-ver 动作冲突、clear -> PENDING_AUTH
	cbServer, err := plugintransport.NewCallbackServer(testCallbackHandler{
		onPersist: func(_ context.Context, _ plugintransport.Identity, req *storagev1.PersistTokenRequest) (*storagev1.PersistTokenResponse, error) {
			return &storagev1.PersistTokenResponse{Accepted: true, TokenVersion: req.GetTokenVersion() + 1}, nil
		},
	})
	require.NoError(t, err)
	require.NoError(t, cbServer.Start())
	defer cbServer.Stop()

	pluginID := "lumichera_storage_googledrive"
	sessionID := "sess-cb-1"
	cbClientAuth, err := plugintransport.NewAuthority(1, plugintransport.DefaultRootTTL)
	require.NoError(t, err)
	cbClientLeaf, err := cbClientAuth.IssueLeaf(plugintransport.Identity{
		PluginID: pluginID, SessionID: sessionID, Role: plugintransport.RoleCallbackClient,
	}, plugintransport.DefaultLeafTTL)
	require.NoError(t, err)
	require.NoError(t, cbServer.RegisterSession(plugintransport.CallbackSession{
		PluginID:   pluginID,
		SessionID:  sessionID,
		RootPEM:    cbClientAuth.RootPEM(),
		Generation: 1,
	}))

	pluginAuth, err := plugintransport.NewAuthority(1, plugintransport.DefaultRootTTL)
	require.NoError(t, err)
	srvLeaf, err := pluginAuth.IssueLeaf(plugintransport.PluginServerIdentity(pluginID, sessionID), plugintransport.DefaultLeafTTL)
	require.NoError(t, err)
	cliLeaf, err := pluginAuth.IssueLeaf(plugintransport.HostClientIdentity(pluginID, sessionID), plugintransport.DefaultLeafTTL)
	require.NoError(t, err)

	cbEP := cbServer.CallbackEndpointFor()
	sess, err := plugintransport.NewServerSession(plugintransport.ServerSessionConfig{
		PluginID:               pluginID,
		SessionID:              sessionID,
		PluginType:             "Storage",
		PackageVersion:         "1.0.0",
		ProtocolVersion:        "1",
		StorageProtocolVersion: "1",
		Services:               []string{"lumichera.plugin.storage.v1.StorageInstance", "lumichera.plugin.storage.v1.StorageObject"},
		TransportProtocol:      "grpc",
		TransportVersion:       "1",
		TransportSecurity:      "mtls",
	}, &commonv1.BootstrapInit{
		TransportVersion:         1,
		ServerCredential:         srvLeaf.Material(pluginAuth.RootPEM()),
		SessionToken:             "sess-tok-cb",
		CallbackClientCredential: cbClientLeaf.Material(cbServer.ServerRootPEM()),
		CallbackEndpoint:         cbEP,
	})
	require.NoError(t, err)
	defer sess.Close()

	ps, err := storage.NewGRPCPluginServer(storage.GRPCPluginServerConfig{
		PluginID:    pluginID,
		Version:     "1.0.0",
		StorageType: DriverType,
		Caps:        DriverCaps,
		Builders: map[string]storage.PluginDriverBuilder{
			DriverType: func(req storage.InstanceInitRequest) (storage.PluginBuiltInstance, error) {
				wb := storage.NewPluginOAuthWriteback(pluginID, req, nil)
				d, err := NewForPluginInstance(req.DriverName, storage.Options{
					Type:     DriverType,
					Root:     req.Root,
					Settings: req.Settings,
				}, wb, req.Ephemeral)
				if err != nil {
					return storage.PluginBuiltInstance{}, err
				}
				return storage.PluginBuiltInstance{Driver: d, FragmentStrategy: d.FragmentStrategy()}, nil
			},
		},
		Session: sess,
	})
	require.NoError(t, err)
	defer ps.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = ps.GRPC().Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close()
		ps.GRPC().Stop()
	})
	conn, err := plugintransport.DialPlugin(plugintransport.HostDialOptions{
		Address:        ln.Addr().String(),
		ClientLeaf:     cliLeaf,
		ServerRootsPEM: pluginAuth.RootPEM(),
		ServerIdentity: plugintransport.PluginServerIdentity(pluginID, sessionID),
		SessionToken:   "sess-tok-cb",
	})
	require.NoError(t, err)
	defer conn.Close()

	// A. 租约端点不匹配必须被 CreateInstance 以 INVALID_ARGUMENT + BEFORE_DRIVER 拒绝
	_, err = storage.CreateInstanceGRPC(ctx, conn, "sess-tok-cb", storage.InstanceInitRequest{
		Handle:     "bad-ep-h",
		DriverName: "gd",
		DriverType: DriverType,
		OAuthCallback: &storage.OAuthCallbackConfig{
			Token: "lease-1",
			Endpoint: &commonv1.CallbackEndpoint{
				Address:        "127.0.0.1:65432",
				ServerIdentity: cbEP.GetServerIdentity(),
			},
			AuthGeneration: 1,
			TokenVersion:   1,
		},
	})
	require.Error(t, err)
	var wce *storage.WireCodedError
	require.True(t, errors.As(err, &wce))
	require.Equal(t, storage.WireErrInvalidArgument, wce.Code)
	require.Equal(t, commonv1.ExecutionStage_EXECUTION_STAGE_BEFORE_DRIVER, wce.Stage)

	// B. 临时候选实例携带 oauth_callback 必须被拒绝
	_, err = storage.CreateInstanceGRPC(ctx, conn, "sess-tok-cb", storage.InstanceInitRequest{
		Handle:     "eph-lease-h",
		DriverName: "gd",
		DriverType: DriverType,
		Ephemeral:  true,
		OAuthCallback: &storage.OAuthCallbackConfig{
			Token:          "lease-1",
			Endpoint:       cbEP,
			AuthGeneration: 1,
			TokenVersion:   1,
		},
	})
	require.Error(t, err)

	// C. 正确租约端点：创建正式实例，触发刷新 -> 经真实 mTLS HostOAuth 写回 -> 随后推送同代同版本不同动作返回 CONFLICT -> clear 后返回 PENDING_AUTH
	initResp, err := storage.CreateInstanceGRPC(ctx, conn, "sess-tok-cb", storage.InstanceInitRequest{
		Handle:            "live-h1",
		DriverName:        "gd-live",
		DriverType:        DriverType,
		RuntimeGeneration: 1,
		BindingGeneration: 1,
		Settings: map[string]any{
			"client_id":       "cid",
			"client_secret":   "csec",
			"access_token":    "old-at",
			"refresh_token":   "old-rt",
			"expires_in":      60,
			"acquired_at":     past,
			oauthTokenSetting: oauthSrv.URL,
			apiBaseSetting:    apiSrv.URL,
		},
		OAuthCallback: &storage.OAuthCallbackConfig{
			URL:            cbEP.Address,
			Token:          "lease-live",
			Endpoint:       cbEP,
			AuthGeneration: 1,
			TokenVersion:   1,
		},
	})
	require.NoError(t, err)
	client := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn:         conn,
		SessionToken: "sess-tok-cb",
		Handle:       initResp.Handle,
		DriverName:   "gd-live",
		Caps:         initResp.Caps,
		Optional:     initResp.Optional,
		Fragment:     initResp.FragmentStrategy,
	})
	// Health 触发刷新并通过真实 mTLS HostOAuth.PersistToken 确认落盘
	require.NoError(t, client.Health(ctx))
	require.Equal(t, int32(1), refreshCalls.Load())

	// 推送 (2, 1) refresh 成功
	require.NoError(t, client.PushOAuthUpdate(ctx, storage.OAuthUpdatePushRequest{
		Action:         "refresh",
		AuthGeneration: 2,
		TokenVersion:   1,
		Token:          &storage.TokenSnapshot{AccessToken: "pushed-at-2", ExpiresIn: 3600, AcquiredAtUnix: time.Now().Unix()},
	}))
	// 同代同版本不同动作 (2, 1) clear 必须返回 CONFLICT
	err = client.PushOAuthUpdate(ctx, storage.OAuthUpdatePushRequest{
		Action:         "clear",
		AuthGeneration: 2,
		TokenVersion:   1,
	})
	require.Error(t, err)
	require.True(t, errors.As(err, &wce))
	require.Equal(t, storage.WireErrConflict, wce.Code)

	// 推进版本 (2, 2) clear 后，后续读写返回 PENDING_AUTH（storage.ErrInstancePendingAuth）
	require.NoError(t, client.PushOAuthUpdate(ctx, storage.OAuthUpdatePushRequest{
		Action:         "clear",
		AuthGeneration: 2,
		TokenVersion:   2,
	}))
	err = client.Health(ctx)
	require.ErrorIs(t, err, storage.ErrInstancePendingAuth)
}
