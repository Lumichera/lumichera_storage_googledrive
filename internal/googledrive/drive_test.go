package googledrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/remote"
	"lumichera_storage_googledrive/internal/sdk/core/storage"

	"github.com/stretchr/testify/require"
)

func TestFragmentSessionResumesAndReadsBack(t *testing.T) {
	driver, _ := startFake(t)
	ctx := context.Background()
	content := bytes.Repeat([]byte("ab"), 20)

	uploadURL, _, err := driver.CreateFragmentSession(ctx, "docs/a.bin")
	require.NoError(t, err)
	done, _, err := driver.PutFragmentRange(ctx, uploadURL, content[:15], 0, 14, int64(len(content)))
	require.NoError(t, err)
	require.False(t, done)

	next, _, err := driver.QueryFragmentOffset(ctx, uploadURL)
	require.NoError(t, err)
	require.Equal(t, int64(15), next)

	done, _, err = driver.PutFragmentRange(ctx, uploadURL, content[15:], 15, int64(len(content))-1, int64(len(content)))
	require.NoError(t, err)
	require.True(t, done)

	got, err := readAllClose(mustGet(t, driver, ctx, "docs/a.bin", -1, 0))
	require.NoError(t, err)
	require.Equal(t, content, got)

	_, _, err = driver.QueryFragmentOffset(ctx, uploadURL)
	require.ErrorIs(t, err, storage.ErrUploadSessionGone)
}

func TestFragmentPartSizeSkipsSmallFiles(t *testing.T) {
	driver, _ := startFake(t)
	require.Equal(t, int64(0), driver.FragmentPartSize(simpleUploadMaxSize))
	require.Equal(t, defaultFragmentSize, driver.FragmentPartSize(simpleUploadMaxSize+1))
}

func TestMultipartRelatedUploadEmptySmallSpecialOverwriteAndPutStream(t *testing.T) {
	driver, fake := startFake(t)
	ctx := context.Background()

	// 1. 空文件 Put + 读取（含越界区间 EOF）
	require.NoError(t, driver.Put(ctx, "./empty.bin", bytes.NewReader(nil), 0))
	require.True(t, strings.HasPrefix(fake.lastMultipartContentType, "multipart/related; boundary="))
	require.Greater(t, fake.lastMultipartContentLength, int64(0))
	require.Equal(t, http.MethodPost, fake.lastUploadMethod)

	got, err := readAllClose(mustGet(t, driver, ctx, "./empty.bin", -1, 0))
	require.NoError(t, err)
	require.Empty(t, got)
	gotRange, err := readAllClose(mustGet(t, driver, ctx, "./empty.bin", 0, 10))
	require.NoError(t, err)
	require.Empty(t, gotRange)

	// 2. 特殊字符文件名 + 前导 ./ 与 . 段，Stat 保留原始逻辑 key
	specialKey := `./sub/./O'Brien "quoted" & 中文 [1] \ name.txt`
	payload1 := []byte("hello special world")
	require.NoError(t, driver.PutStream(ctx, specialKey, bytes.NewReader(payload1), int64(len(payload1))))
	require.True(t, strings.HasPrefix(fake.lastMultipartContentType, "multipart/related; boundary="))
	var parsedMeta map[string]any
	require.NoError(t, json.Unmarshal([]byte(fake.lastMultipartMetaRaw), &parsedMeta))
	require.Equal(t, `O'Brien "quoted" & 中文 [1] \ name.txt`, parsedMeta["name"])

	info, err := driver.Stat(ctx, specialKey)
	require.NoError(t, err)
	require.Equal(t, specialKey, info.Key)
	require.Equal(t, int64(len(payload1)), info.Size)

	got, err = readAllClose(mustGet(t, driver, ctx, specialKey, -1, 0))
	require.NoError(t, err)
	require.Equal(t, payload1, got)

	// 3. 同 key 覆盖写走 PATCH 且不带 parents
	payload2 := []byte("overwritten content!")
	require.NoError(t, driver.Put(ctx, specialKey, bytes.NewReader(payload2), int64(len(payload2))))
	require.Equal(t, http.MethodPatch, fake.lastUploadMethod)
	got, err = readAllClose(mustGet(t, driver, ctx, specialKey, -1, 0))
	require.NoError(t, err)
	require.Equal(t, payload2, got)

	// 4. 未知长度普通 Put(-1) 暂存后上传
	payload3 := []byte("unknown-size-upload-payload")
	require.NoError(t, driver.Put(ctx, "unknown/file.txt", bytes.NewReader(payload3), -1))
	got, err = readAllClose(mustGet(t, driver, ctx, "unknown/file.txt", -1, 0))
	require.NoError(t, err)
	require.Equal(t, payload3, got)

	// 5. 重复删除幂等
	require.NoError(t, driver.Delete(ctx, specialKey))
	require.NoError(t, driver.Delete(ctx, specialKey))
	exists, err := driver.Exists(ctx, specialKey)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestRangeRead206Fallback200And416EOF(t *testing.T) {
	driver, fake := startFake(t)
	ctx := context.Background()
	content := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	require.NoError(t, driver.Put(ctx, "range/sample.bin", bytes.NewReader(content), int64(len(content))))

	// 206 Partial Content 正常区间
	got, err := readAllClose(mustGet(t, driver, ctx, "range/sample.bin", 10, 6))
	require.NoError(t, err)
	require.Equal(t, []byte("ABCDEF"), got)

	// 206 从 offset 到末尾
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", 30, 0))
	require.NoError(t, err)
	require.Equal(t, []byte("UVWXYZ"), got)

	// 206 offset < 0 + length > 0
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", -5, 5))
	require.NoError(t, err)
	require.Equal(t, []byte("01234"), got)

	// 416 offset 越界返回干净 EOF
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", int64(len(content)), 10))
	require.NoError(t, err)
	require.Empty(t, got)

	// 200 回退（远端忽略 Range 头）
	fake.ignoreRange = true
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", 10, 6))
	require.NoError(t, err)
	require.Equal(t, []byte("ABCDEF"), got)
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", 30, 0))
	require.NoError(t, err)
	require.Equal(t, []byte("UVWXYZ"), got)
	got, err = readAllClose(mustGet(t, driver, ctx, "range/sample.bin", 999, 10))
	require.NoError(t, err)
	require.Empty(t, got)
	fake.ignoreRange = false

	// 非法 206 Content-Range 必须拒绝
	fake.badContentRange = "bytes 0-35/36"
	_, err = driver.Get(ctx, "range/sample.bin", 10, 6)
	require.Error(t, err)
	fake.badContentRange = ""
}

func TestResumableUploadCompletionPartialAckDuplicateAndOverwrite(t *testing.T) {
	ctx := context.Background()

	t.Run("sessionUpload handles partial 308 ack and PATCH overwrite", func(t *testing.T) {
		driver, fake := startFake(t)
		fake.partialAckBytes = ValidFragmentMultiple // 首段 2 MiB 只确认 256 KiB，驱动须自动续传剩余部分

		large := makePatternBytes(int(simpleUploadMaxSize) + 300*1024)
		require.NoError(t, driver.PutStream(ctx, "big/video.bin", bytes.NewReader(large), int64(len(large))))
		got, err := readAllClose(mustGet(t, driver, ctx, "big/video.bin", -1, 0))
		require.NoError(t, err)
		require.Equal(t, large, got)

		// 覆盖大文件走 PATCH ?uploadType=resumable
		large2 := makePatternBytes(int(simpleUploadMaxSize) + 400*1024)
		large2[0] ^= 0xff
		fake.partialAckBytes = 0
		require.NoError(t, driver.Put(ctx, "big/video.bin", bytes.NewReader(large2), int64(len(large2))))
		require.Equal(t, http.MethodPatch, fake.lastUploadMethod)
		got, err = readAllClose(mustGet(t, driver, ctx, "big/video.bin", -1, 0))
		require.NoError(t, err)
		require.Equal(t, large2, got)
	})

	t.Run("sessionUpload and PutFragmentRange fail if final chunk returns 308", func(t *testing.T) {
		driver, fake := startFake(t)
		fake.finalStatus308 = true

		large := makePatternBytes(int(simpleUploadMaxSize) + 128*1024)
		err := driver.PutStream(ctx, "big/incomplete.bin", bytes.NewReader(large), int64(len(large)))
		require.Error(t, err)

		upURL, _, err := driver.CreateFragmentSession(ctx, "big/incomplete2.bin")
		require.NoError(t, err)
		chunk := []byte("tiny-final-chunk")
		done, _, err := driver.PutFragmentRange(ctx, upURL, chunk, 0, int64(len(chunk)-1), int64(len(chunk)))
		require.Error(t, err)
		require.False(t, done)
	})

	t.Run("PutFragmentRange rejects partial ack, allows duplicate range, and resumes across new driver instance", func(t *testing.T) {
		driver1, fake := startFake(t)
		payload := makePatternBytes(int(ValidFragmentMultiple) * 2)
		upURL, _, err := driver1.CreateFragmentSession(ctx, "resume/cross.bin")
		require.NoError(t, err)

		// 远端只部分确认前 128 KiB -> PutFragmentRange 必须报错，调用方通过 QueryFragmentOffset 续传
		fake.partialAckBytes = 128 * 1024
		_, _, err = driver1.PutFragmentRange(ctx, upURL, payload[:ValidFragmentMultiple], 0, ValidFragmentMultiple-1, int64(len(payload)))
		require.Error(t, err)
		fake.partialAckBytes = 0

		next, _, err := driver1.QueryFragmentOffset(ctx, upURL)
		require.NoError(t, err)
		require.Equal(t, int64(128*1024), next)

		// 重传重复前段（含已确认部分与未确认部分）幂等成功
		done, _, err := driver1.PutFragmentRange(ctx, upURL, payload[:ValidFragmentMultiple], 0, ValidFragmentMultiple-1, int64(len(payload)))
		require.NoError(t, err)
		require.False(t, done)

		// 构造全新 Driver 实例（模拟句柄/进程重建）继续同一会话并完成
		driver2Any, err := NewWithTokenProvider("google-2", storage.Options{
			Type: DriverType,
			Settings: map[string]any{
				apiBaseSetting:    fake.base,
				uploadBaseSetting: fake.base,
			},
		}, NewStaticTokenProvider("token", time.Hour))
		require.NoError(t, err)
		driver2 := driver2Any.(*Driver)

		next2, _, err := driver2.QueryFragmentOffset(ctx, upURL)
		require.NoError(t, err)
		require.Equal(t, ValidFragmentMultiple, next2)

		done, _, err = driver2.PutFragmentRange(ctx, upURL, payload[ValidFragmentMultiple:], ValidFragmentMultiple, int64(len(payload))-1, int64(len(payload)))
		require.NoError(t, err)
		require.True(t, done)

		got, err := readAllClose(mustGet(t, driver2, ctx, "resume/cross.bin", -1, 0))
		require.NoError(t, err)
		require.Equal(t, payload, got)
	})

	t.Run("AbortFragmentSession treats 499, 410, 404, 204 as idempotent success", func(t *testing.T) {
		for _, code := range []int{499, http.StatusGone, http.StatusNotFound, http.StatusNoContent} {
			driver, fake := startFake(t)
			fake.abortStatus = code
			upURL, _, err := driver.CreateFragmentSession(ctx, "abort/test.bin")
			require.NoError(t, err)
			require.NoError(t, driver.AbortFragmentSession(ctx, upURL))
		}
	})
}

func TestNestedRootAndConcurrentFolderCreation(t *testing.T) {
	ctx := context.Background()
	fake := newFakeDrive()
	fake.folderCreateDelay = 20 * time.Millisecond
	srv := httptest.NewServer(fake)
	defer srv.Close()
	fake.base = srv.URL

	drvAny, err := NewWithTokenProvider("nested", storage.Options{
		Type: DriverType,
		Root: "top-root",
		Settings: map[string]any{
			"root":            "./lumichera/photos/2026/",
			apiBaseSetting:    srv.URL,
			uploadBaseSetting: srv.URL,
		},
	}, NewStaticTokenProvider("tok", time.Hour))
	require.NoError(t, err)
	drv := drvAny.(*Driver)
	require.Equal(t, "lumichera/photos/2026", drv.cfg.Root)

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("album/item-%d.txt", idx)
			data := []byte(fmt.Sprintf("payload-%d", idx))
			if err := drv.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	// 验证各级目录均仅创建一次，无同名重复目录
	fake.mu.Lock()
	for k, count := range fake.folderCreates {
		require.Equal(t, 1, count, "folder %s created %d times", k, count)
	}
	require.Len(t, fake.folderCreates, 4) // lumichera, photos, 2026, album
	fake.mu.Unlock()

	for i := 0; i < workers; i++ {
		key := fmt.Sprintf("album/item-%d.txt", i)
		got, err := readAllClose(mustGet(t, drv, ctx, key, -1, 0))
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("payload-%d", i), string(got))
	}
}

func TestStageUnknownAndMaterializeCancelCleansUpTempFiles(t *testing.T) {
	driver, _ := startFake(t)

	// 1. 未知长度流读取中途取消：必须立刻返回 context.Canceled 且不残留临时文件
	tmpDir := storage.TempDir()
	beforeMatches, _ := filepath.Glob(filepath.Join(tmpDir, ".googledrive-upload-*"))

	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("partial-data"))
		cancel()
		_ = pw.Close()
	}()
	err := driver.Put(ctx, "cancel/unknown.bin", pr, -1)
	require.ErrorIs(t, err, context.Canceled)

	afterMatches, _ := filepath.Glob(filepath.Join(tmpDir, ".googledrive-upload-*"))
	require.Equal(t, len(beforeMatches), len(afterMatches), "cancelled stageUnknown must clean up temp file")

	// 2. Materialize 清理幂等
	require.NoError(t, driver.Put(context.Background(), "mat/ok.bin", bytes.NewReader([]byte("mat-data")), 8))
	matDir := t.TempDir()
	path, cleanup, err := driver.Materialize(context.Background(), "mat/ok.bin", matDir)
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, []byte("mat-data"), raw)
	cleanup()
	cleanup() // 幂等
	_, statErr := os.Stat(filepath.Clean(path))
	require.True(t, os.IsNotExist(statErr))
}

func TestErrorClassificationSanitizationAndFieldErrors(t *testing.T) {
	const (
		secretAccess = "CANARY_ACCESS_TOKEN_999"
		secretBody   = "CANARY_RAW_UPSTREAM_BODY_888"
		secretUpID   = "CANARY_UPLOAD_SESSION_ID_777"
	)

	// 1. 配置字段校验统一返回 ErrInvalidRequest + FieldError
	fieldCases := []struct {
		name     string
		opts     storage.Options
		wantFld  string
	}{
		{"bad root traversal", storage.Options{Root: "../escape"}, "root"},
		{"bad fragment_size parse", storage.Options{Settings: map[string]any{"fragment_size": "abc"}}, "fragment_size"},
		{"bad fragment_size multiple", storage.Options{Settings: map[string]any{"fragment_size": int64(300000)}}, "fragment_size"},
		{"bad timeout", storage.Options{Settings: map[string]any{"timeout": -5}}, "timeout"},
		{"bad expires_in", storage.Options{Settings: map[string]any{"expires_in": "nan"}}, "expires_in"},
		{"bad acquired_at", storage.Options{Settings: map[string]any{"acquired_at": -1}}, "acquired_at"},
	}
	for _, tc := range fieldCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig(tc.opts)
			require.ErrorIs(t, err, storage.ErrInvalidRequest)
			var fe *storage.PluginFieldError
			require.True(t, errors.As(err, &fe))
			require.Equal(t, tc.wantFld, fe.Field)
		})
	}

	// 2. HTTP 状态映射与脱敏（禁止回显原始响应正文与请求 URL）
	var statusCode int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = fmt.Fprintf(w, `{"error":{"status":"FORBIDDEN_CODE","message":"leaked %s and %s"}}`, secretBody, secretAccess)
	}))
	defer srv.Close()

	drvAny, err := NewWithTokenProvider("err-test", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			apiBaseSetting:    srv.URL,
			uploadBaseSetting: srv.URL,
		},
	}, NewStaticTokenProvider(secretAccess, time.Hour))
	require.NoError(t, err)
	drv := drvAny.(*Driver)

	statusCode = http.StatusUnauthorized
	err = drv.Health(context.Background())
	require.Error(t, err)
	var wce *storage.WireCodedError
	require.True(t, errors.As(err, &wce))
	require.Equal(t, storage.WireErrUnauthorized, wce.Code)
	require.NoError(t, assertNoSecretLeak(err.Error(), secretAccess, secretBody, srv.URL))

	statusCode = http.StatusForbidden
	err = drv.Health(context.Background())
	require.Error(t, err)
	require.True(t, errors.As(err, &wce))
	require.Equal(t, storage.WireErrPermissionDenied, wce.Code)
	require.NoError(t, assertNoSecretLeak(err.Error(), secretAccess, secretBody, srv.URL))

	statusCode = http.StatusServiceUnavailable
	err = drv.Health(context.Background())
	require.ErrorIs(t, err, remote.ErrUnreachable)
	require.NoError(t, assertNoSecretLeak(err.Error(), secretAccess, secretBody, srv.URL))

	// 3. 传输失败（连接被拒）映射为 remote.ErrUnreachable 且不泄露含 upload_id 的 URL
	closedSrv := httptest.NewServer(http.NotFoundHandler())
	closedURL := closedSrv.URL
	closedSrv.Close()
	_, _, err = drv.QueryFragmentOffset(context.Background(), closedURL+"/upload/session?upload_id="+secretUpID)
	require.ErrorIs(t, err, remote.ErrUnreachable)
	require.NoError(t, assertNoSecretLeak(err.Error(), secretUpID, closedURL, secretAccess))
}

func mustGet(t *testing.T, d *Driver, ctx context.Context, key string, offset, length int64) io.ReadCloser {
	t.Helper()
	rc, err := d.Get(ctx, key, offset, length)
	require.NoError(t, err)
	return rc
}
