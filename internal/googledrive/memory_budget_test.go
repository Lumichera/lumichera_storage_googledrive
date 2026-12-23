package googledrive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"lumichera_storage_googledrive/internal/plugintest"
	"lumichera_storage_googledrive/internal/sdk/core/storage"

	"github.com/stretchr/testify/require"
)

func TestFragmentSizeExceedingUploadMemoryBudgetIsRejectedAtInit(t *testing.T) {
	_, err := parseConfig(storage.Options{Settings: map[string]any{
		"fragment_size":    int64(96 << 20),
		"upload_memory_mb": int64(64),
	}})
	require.Error(t, err)
	var fieldErr *storage.PluginFieldError
	require.True(t, errors.As(err, &fieldErr))
	require.Equal(t, "fragment_size", fieldErr.Field)
}

func TestLargeFragmentWithinBudgetIsAccepted(t *testing.T) {
	// 方案要求保留 >64 MiB 的合法 Google Drive 分片配置。
	cfg, err := parseConfig(storage.Options{Settings: map[string]any{
		"fragment_size":    int64(96 << 20),
		"upload_memory_mb": int64(256),
	}})
	require.NoError(t, err)
	require.Equal(t, int64(96<<20), cfg.FragmentSize)
	require.Equal(t, int64(256<<20), cfg.UploadMemoryBudget)
}

func TestNegativeUploadMemoryBudgetIsRejected(t *testing.T) {
	_, err := parseConfig(storage.Options{Settings: map[string]any{
		"upload_memory_mb": int64(-1),
	}})
	require.Error(t, err)
	var fieldErr *storage.PluginFieldError
	require.True(t, errors.As(err, &fieldErr))
	require.Equal(t, "upload_memory_mb", fieldErr.Field)
	require.ErrorIs(t, err, storage.ErrInvalidRequest)
}

func TestFragmentSizeBeyondProtocolLimitIsRejected(t *testing.T) {
	_, err := parseConfig(storage.Options{Settings: map[string]any{
		"fragment_size":    storage.MaxFragmentBytes + 256*1024,
		"upload_memory_mb": int64(4096),
	}})
	require.Error(t, err)
	var fieldErr *storage.PluginFieldError
	require.True(t, errors.As(err, &fieldErr))
	require.Equal(t, "fragment_size", fieldErr.Field)
	require.ErrorIs(t, err, storage.ErrInvalidRequest)
}

func TestBudgetErrorIsInvalidRequest(t *testing.T) {
	_, err := parseConfig(storage.Options{Settings: map[string]any{
		"fragment_size":    int64(96 << 20),
		"upload_memory_mb": int64(64),
	}})
	require.ErrorIs(t, err, storage.ErrInvalidRequest)
}

func TestDefaultUploadMemoryBudgetCoversDefaultFragment(t *testing.T) {
	cfg, err := parseConfig(storage.Options{})
	require.NoError(t, err)
	require.Equal(t, defaultFragmentSize, cfg.FragmentSize)
	require.Equal(t, defaultUploadMemoryBudget, cfg.UploadMemoryBudget)
}

func TestUploadMemoryBudgetEnforcesConcurrencyAndReleasesOnCancel(t *testing.T) {
	b := newUploadMemoryBudget(2 << 20) // 2 MiB

	rel1, err := b.Acquire(context.Background(), 1<<20)
	require.NoError(t, err)
	rel2, err := b.Acquire(context.Background(), 1<<20)
	require.NoError(t, err)
	require.Equal(t, int64(2<<20), b.Used())

	// 第 3 次请求超过剩余预算，取消上下文时立刻返回且不泄漏占用
	ctxCancel, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = b.Acquire(ctxCancel, 1<<20)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, int64(2<<20), b.Used())

	// 释放一段后等待者顺利获得预算
	var wg sync.WaitGroup
	wg.Add(1)
	got3 := make(chan func(), 1)
	go func() {
		defer wg.Done()
		r, aerr := b.Acquire(context.Background(), 1<<20)
		require.NoError(t, aerr)
		got3 <- r
	}()
	time.Sleep(20 * time.Millisecond)
	rel1()
	rel3 := <-got3
	wg.Wait()
	rel2()
	rel3()
	rel3() // 幂等释放
	require.Equal(t, int64(0), b.Used())
}

func TestUploadRangeOver20MiBAndConcurrentBudgetThroughGRPC(t *testing.T) {
	ctx := context.Background()
	fake := newFakeDrive()
	apiSrv := httptest.NewServer(fake)
	defer apiSrv.Close()
	fake.base = apiSrv.URL

	var createdDrv *Driver
	srv := plugintest.Start(t, plugintest.Config{
		PluginID:   "lumichera_storage_googledrive",
		Version:    "1.0.0",
		Token:      "gd-big-tok",
		DriverCaps: map[string]storage.Caps{DriverType: DriverCaps},
		Builders: map[string]storage.PluginDriverBuilder{
			DriverType: func(req storage.InstanceInitRequest) (storage.PluginBuiltInstance, error) {
				d, err := NewForPluginInstance(req.DriverName, storage.Options{
					Type:     DriverType,
					Root:     req.Root,
					Settings: req.Settings,
				}, nil, req.Ephemeral)
				if err != nil {
					return storage.PluginBuiltInstance{}, err
				}
				createdDrv = d
				return storage.PluginBuiltInstance{
					Driver:           d,
					FragmentStrategy: d.FragmentStrategy(),
				}, nil
			},
		},
	})
	conn := srv.Dial(t)

	// 单片 24 MiB（> 20 MiB），预算 32 MiB，通过 256 KiB gRPC 分帧完整上传并回读
	const fragSize = int64(24 << 20)
	initResp, err := storage.CreateInstanceGRPC(ctx, conn, srv.Token, storage.InstanceInitRequest{
		Handle:     "gd-big-h1",
		DriverName: "gd-big",
		DriverType: DriverType,
		Root:       "large",
		Settings: map[string]any{
			"access_token":     "valid-big-tok",
			"fragment_size":    fragSize,
			"upload_memory_mb": int64(32),
			apiBaseSetting:     apiSrv.URL,
			uploadBaseSetting:  apiSrv.URL,
		},
	})
	require.NoError(t, err)

	client := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn:         conn,
		SessionToken: srv.Token,
		Handle:       initResp.Handle,
		DriverName:   "gd-big",
		Caps:         initResp.Caps,
		Optional:     initResp.Optional,
		Fragment:     initResp.FragmentStrategy,
	})

	payload := bytes.Repeat([]byte("0123456789abcdef"), int(fragSize)/16) // 精确 24 MiB
	upURL, _, err := client.CreateFragmentSession(ctx, "movies/clip.bin")
	require.NoError(t, err)
	done, _, err := client.PutFragmentRange(ctx, upURL, payload, 0, fragSize-1, fragSize)
	require.NoError(t, err)
	require.True(t, done)
	require.Equal(t, int64(0), createdDrv.budget.Used(), "budget must be released after UploadRange")

	rc, err := client.Get(ctx, "movies/clip.bin", fragSize-64, 64)
	require.NoError(t, err)
	tail, err := io.ReadAll(rc)
	require.NoError(t, err)
	require.NoError(t, rc.Close())
	require.Equal(t, payload[fragSize-64:], tail)
}
