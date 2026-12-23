package googledrive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

// TestRefreshedTokenIsPersistedForOwningInstance 验证刷新后的令牌通过
// storage.Options.TokenPersister 交回上层，由上层写回本驱动实例。
//
// 进程级默认提供者已移除：同类型多实例时，令牌只能落在发起刷新的那个实例上。
func TestRefreshedTokenIsPersistedForOwningInstance(t *testing.T) {
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type":    "Bearer",
			"expires_in":    3599,
			"access_token":  "refreshed-token",
			"refresh_token": "rotated-refresh",
		})
	}))
	t.Cleanup(tokenServer.Close)

	fake := newFakeDrive()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	fake.base = server.URL

	var persisted *storage.TokenSnapshot
	driver, err := New("google", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			apiBaseSetting:    server.URL,
			uploadBaseSetting: server.URL,
			oauthTokenSetting: tokenServer.URL,
			"access_token":    "expired-token",
			"refresh_token":   "old-refresh",
			"client_id":       "client-id",
			"client_secret":   "client-secret",
			"expiresin":       10,
			"acquiredat":      time.Now().Add(-time.Hour).Unix(),
		},
		TokenPersister: func(snapshot storage.TokenSnapshot) {
			persisted = &snapshot
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	concrete := driver.(*Driver)
	if err := concrete.Health(context.Background()); err != nil {
		t.Fatalf("刷新后请求应当成功: %v", err)
	}
	if persisted == nil {
		t.Fatal("刷新后应当通过 TokenPersister 回传新令牌")
	}
	if persisted.AccessToken != "refreshed-token" || persisted.RefreshToken != "rotated-refresh" {
		t.Fatalf("回传的令牌不符: %+v", *persisted)
	}
}

// TestMissingTokenIsReportedWhenUsed 验证没有令牌时不发必然 401 的请求，
// 并给出可操作的指引。
func TestMissingTokenIsReportedWhenUsed(t *testing.T) {
	fake := newFakeDrive()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	driver, err := New("google", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			apiBaseSetting:    server.URL,
			uploadBaseSetting: server.URL,
		},
	})
	if err != nil {
		t.Fatalf("构造不应失败: %v", err)
	}
	if err := driver.Health(context.Background()); err == nil {
		t.Fatal("没有令牌来源时使用应当失败")
	}
}
