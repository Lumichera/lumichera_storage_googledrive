package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"lumichera_storage_googledrive/internal/sdk/core/plugintransport"
	commonv1 "lumichera_storage_googledrive/internal/sdk/proto/plugin/common/v1"
	storagev1 "lumichera_storage_googledrive/internal/sdk/proto/plugin/storage/v1"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type sdkMemDriver struct {
	mu       sync.Mutex
	objects  map[string][]byte
	strategy *UploadStrategy
}

func newSDKMemDriver(strategy *UploadStrategy) *sdkMemDriver {
	return &sdkMemDriver{objects: map[string][]byte{}, strategy: strategy}
}

func (d *sdkMemDriver) Name() string               { return "mem" }
func (d *sdkMemDriver) Caps() Caps                 { return Caps{RangeRead: true} }
func (d *sdkMemDriver) Health(context.Context) error { return nil }
func (d *sdkMemDriver) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.objects[key] = data
	d.mu.Unlock()
	return nil
}
func (d *sdkMemDriver) PutStream(ctx context.Context, key string, r io.Reader, size int64) error {
	return d.Put(ctx, key, r, size)
}
func (d *sdkMemDriver) Get(_ context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	d.mu.Lock()
	data, ok := d.objects[key]
	d.mu.Unlock()
	if !ok {
		return nil, ErrNotExist
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= int64(len(data)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	slice := data[offset:]
	if length > 0 && length < int64(len(slice)) {
		slice = slice[:length]
	}
	return io.NopCloser(bytes.NewReader(slice)), nil
}
func (d *sdkMemDriver) Stat(_ context.Context, key string) (ObjectInfo, error) {
	d.mu.Lock()
	data, ok := d.objects[key]
	d.mu.Unlock()
	if !ok {
		return ObjectInfo{}, ErrNotExist
	}
	return ObjectInfo{Key: key, Size: int64(len(data))}, nil
}
func (d *sdkMemDriver) Exists(_ context.Context, key string) (bool, error) {
	d.mu.Lock()
	_, ok := d.objects[key]
	d.mu.Unlock()
	return ok, nil
}
func (d *sdkMemDriver) Delete(_ context.Context, key string) error {
	d.mu.Lock()
	delete(d.objects, key)
	d.mu.Unlock()
	return nil
}
func (d *sdkMemDriver) Materialize(context.Context, string, string) (string, func(), error) {
	return "", func() {}, ErrUnsupported
}

// FragmentUploader
func (d *sdkMemDriver) FragmentPartSize(int64) int64                                         { return 1 << 20 }
func (d *sdkMemDriver) CreateFragmentSession(context.Context, string) (string, int64, error) { return "u1", 0, nil }
func (d *sdkMemDriver) QueryFragmentOffset(context.Context, string) (int64, int64, error)    { return 0, 0, nil }
func (d *sdkMemDriver) PutFragmentRange(context.Context, string, []byte, int64, int64, int64) (bool, int64, error) {
	return true, 0, nil
}
func (d *sdkMemDriver) AbortFragmentSession(context.Context, string) error { return nil }

func startTestSDKGRPC(t *testing.T, strategy *UploadStrategy) (*grpc.ClientConn, string) {
	t.Helper()
	const pluginID, sessionID, token = "sdk-test-plugin", "sdk-sess-1", "sdk-tok-1"
	ca, err := plugintransport.NewAuthority(1, plugintransport.DefaultRootTTL)
	require.NoError(t, err)
	srvLeaf, err := ca.IssueLeaf(plugintransport.PluginServerIdentity(pluginID, sessionID), plugintransport.DefaultLeafTTL)
	require.NoError(t, err)
	cliLeaf, err := ca.IssueLeaf(plugintransport.HostClientIdentity(pluginID, sessionID), plugintransport.DefaultLeafTTL)
	require.NoError(t, err)
	sess, err := plugintransport.NewServerSession(plugintransport.ServerSessionConfig{
		PluginID: pluginID, SessionID: sessionID, PluginType: "Storage",
		PackageVersion: "1.0.0", ProtocolVersion: "1", StorageProtocolVersion: "1",
		Services: []string{"lumichera.plugin.storage.v1.StorageInstance", "lumichera.plugin.storage.v1.StorageObject"},
		TransportProtocol: "grpc", TransportVersion: "1", TransportSecurity: "mtls",
	}, &commonv1.BootstrapInit{
		TransportVersion: 1, ServerCredential: srvLeaf.Material(ca.RootPEM()), SessionToken: token,
	})
	require.NoError(t, err)
	t.Cleanup(func() { sess.Close() })

	ps, err := NewGRPCPluginServer(GRPCPluginServerConfig{
		PluginID:    pluginID,
		Version:     "1.0.0",
		StorageType: "mem",
		Caps:        Caps{RangeRead: true},
		Builders: map[string]PluginDriverBuilder{
			"mem": func(req InstanceInitRequest) (PluginBuiltInstance, error) {
				d := newSDKMemDriver(strategy)
				return PluginBuiltInstance{Driver: d, FragmentStrategy: strategy}, nil
			},
		},
		Session: sess,
	})
	require.NoError(t, err)
	t.Cleanup(ps.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = ps.GRPC().Serve(ln) }()
	t.Cleanup(func() {
		_ = ln.Close()
		ps.GRPC().Stop()
	})
	conn, err := plugintransport.DialPlugin(plugintransport.HostDialOptions{
		Address: ln.Addr().String(), ClientLeaf: cliLeaf, ServerRootsPEM: ca.RootPEM(),
		ServerIdentity: plugintransport.PluginServerIdentity(pluginID, sessionID), SessionToken: token,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn, token
}

func TestSDKStreamingFramingStageLimitsAndEmptyObject(t *testing.T) {
	ctx := context.Background()
	conn, token := startTestSDKGRPC(t, &UploadStrategy{
		Algorithm:       "test_v1",
		DefaultPartSize: 2 << 20, // 2 MiB strategy limit
	})
	_, err := CreateInstanceGRPC(ctx, conn, token, InstanceInitRequest{
		Handle: "h1", DriverName: "d1", DriverType: "mem",
	})
	require.NoError(t, err)

	callCtx := plugintransport.WithSessionToken(ctx, token)
	objClient := storagev1.NewStorageObjectClient(conn)
	frgClient := storagev1.NewStorageFragmentClient(conn)

	// 1. 空对象首帧（size=0，不发 chunk）应成功并返回空流
	t.Run("empty object header-only Put and Get", func(t *testing.T) {
		stream, err := objClient.PutObject(callCtx)
		require.NoError(t, err)
		zero := int64(0)
		require.NoError(t, stream.Send(&storagev1.PutObjectRequest{
			Frame: &storagev1.PutObjectRequest_Header{Header: &storagev1.PutObjectHeader{
				InstanceHandle: "h1", Key: "empty.bin", Mode: storagev1.PutMode_PUT_MODE_PUT, Size: &zero,
			}},
		}))
		resp, err := stream.CloseAndRecv()
		require.NoError(t, err)
		require.Equal(t, int64(0), resp.GetSize())

		getStream, err := objClient.GetObject(callCtx, &storagev1.GetObjectRequest{InstanceHandle: "h1", Key: "empty.bin"})
		require.NoError(t, err)
		first, err := getStream.Recv()
		require.NoError(t, err)
		require.NotNil(t, first.GetHeader())
		_, err = getStream.Recv()
		require.ErrorIs(t, err, io.EOF)
	})

	// 2. 零字节短发与部分短发 -> INVALID_ARGUMENT + AFTER_DRIVER + SideEffectUncertain
	for _, sent := range []int{0, 5} {
		t.Run("short send marks AFTER_DRIVER and SideEffectUncertain", func(t *testing.T) {
			stream, err := objClient.PutObject(callCtx)
			require.NoError(t, err)
			declared := int64(16)
			require.NoError(t, stream.Send(&storagev1.PutObjectRequest{
				Frame: &storagev1.PutObjectRequest_Header{Header: &storagev1.PutObjectHeader{
					InstanceHandle: "h1", Key: "short.bin", Mode: storagev1.PutMode_PUT_MODE_PUT, Size: &declared,
				}},
			}))
			if sent > 0 {
				require.NoError(t, stream.Send(&storagev1.PutObjectRequest{
					Frame: &storagev1.PutObjectRequest_Chunk{Chunk: make([]byte, sent)},
				}))
			}
			_, err = stream.CloseAndRecv()
			require.Error(t, err)
			detail, ok := PluginErrorDetail(err)
			require.True(t, ok)
			require.Equal(t, commonv1.ErrorReason_ERROR_REASON_INVALID_ARGUMENT, detail.GetReason())
			require.Equal(t, commonv1.ExecutionStage_EXECUTION_STAGE_AFTER_DRIVER, detail.GetStage())
			require.True(t, detail.GetSideEffectUncertain())
		})
	}

	// 3. 超长发送 -> INVALID_ARGUMENT + AFTER_DRIVER + SideEffectUncertain
	t.Run("oversize send marks AFTER_DRIVER and SideEffectUncertain", func(t *testing.T) {
		stream, err := objClient.PutObject(callCtx)
		require.NoError(t, err)
		declared := int64(4)
		require.NoError(t, stream.Send(&storagev1.PutObjectRequest{
			Frame: &storagev1.PutObjectRequest_Header{Header: &storagev1.PutObjectHeader{
				InstanceHandle: "h1", Key: "over.bin", Mode: storagev1.PutMode_PUT_MODE_PUT, Size: &declared,
			}},
		}))
		_ = stream.Send(&storagev1.PutObjectRequest{Frame: &storagev1.PutObjectRequest_Chunk{Chunk: []byte("12345678")}})
		_, err = stream.CloseAndRecv()
		require.Error(t, err)
		detail, ok := PluginErrorDetail(err)
		require.True(t, ok)
		require.Equal(t, commonv1.ErrorReason_ERROR_REASON_INVALID_ARGUMENT, detail.GetReason())
		require.Equal(t, commonv1.ExecutionStage_EXECUTION_STAGE_AFTER_DRIVER, detail.GetStage())
		require.True(t, detail.GetSideEffectUncertain())
	})

	// 4. 重复首帧 -> INVALID_ARGUMENT + AFTER_DRIVER + SideEffectUncertain
	t.Run("duplicate header frame marks AFTER_DRIVER and SideEffectUncertain", func(t *testing.T) {
		stream, err := objClient.PutObject(callCtx)
		require.NoError(t, err)
		hdr := &storagev1.PutObjectHeader{InstanceHandle: "h1", Key: "dup.bin", Mode: storagev1.PutMode_PUT_MODE_PUT}
		require.NoError(t, stream.Send(&storagev1.PutObjectRequest{Frame: &storagev1.PutObjectRequest_Header{Header: hdr}}))
		_ = stream.Send(&storagev1.PutObjectRequest{Frame: &storagev1.PutObjectRequest_Header{Header: hdr}})
		_, err = stream.CloseAndRecv()
		require.Error(t, err)
		detail, ok := PluginErrorDetail(err)
		require.True(t, ok)
		require.Equal(t, commonv1.ErrorReason_ERROR_REASON_INVALID_ARGUMENT, detail.GetReason())
		require.Equal(t, commonv1.ExecutionStage_EXECUTION_STAGE_AFTER_DRIVER, detail.GetStage())
		require.True(t, detail.GetSideEffectUncertain())
	})

	// 5. 4 MiB 单消息上限 vs 256 KiB 分帧上传 6 MiB 对象
	t.Run("4 MiB message limit enforced while 256 KiB chunking succeeds", func(t *testing.T) {
		// 发送 > 4 MiB 单帧被 gRPC 拒绝
		stream, err := objClient.PutObject(callCtx)
		require.NoError(t, err)
		big := int64(5 << 20)
		require.NoError(t, stream.Send(&storagev1.PutObjectRequest{
			Frame: &storagev1.PutObjectRequest_Header{Header: &storagev1.PutObjectHeader{
				InstanceHandle: "h1", Key: "too-big-msg.bin", Mode: storagev1.PutMode_PUT_MODE_PUT, Size: &big,
			}},
		}))
		sendErr := stream.Send(&storagev1.PutObjectRequest{
			Frame: &storagev1.PutObjectRequest_Chunk{Chunk: make([]byte, 5<<20)},
		})
		if sendErr == nil {
			_, sendErr = stream.CloseAndRecv()
		}
		require.Error(t, sendErr)
		require.Equal(t, codes.ResourceExhausted, status.Code(sendErr))

		// 用 256 KiB 分帧传输 6 MiB 成功
		client := NewGRPCPluginClient(GRPCPluginClientConfig{
			Conn: conn, SessionToken: token, Handle: "h1", DriverName: "d1",
			Optional: OptionalCapabilities{StreamPutter: true, FragmentUploader: true},
		})
		sixMiB := bytes.Repeat([]byte("abcd"), (6<<20)/4)
		require.NoError(t, client.PutStream(ctx, "chunked-6m.bin", bytes.NewReader(sixMiB), int64(len(sixMiB))))
	})

	// 6. UploadRange 策略上限与 1 GiB 硬上限（Field = "fragment_size"）
	t.Run("UploadRange enforces instance strategy limit and 1 GiB hard limit", func(t *testing.T) {
		stream, err := frgClient.UploadRange(callCtx)
		require.NoError(t, err)
		require.NoError(t, stream.Send(&storagev1.UploadRangeRequest{
			Frame: &storagev1.UploadRangeRequest_Header{Header: &storagev1.UploadRangeHeader{
				InstanceHandle: "h1", UploadUrl: "u1", Start: 0, End: (2 << 20), Total: (3 << 20),
			}},
		}))
		_, err = stream.CloseAndRecv()
		require.Error(t, err)
		detail, ok := PluginErrorDetail(err)
		require.True(t, ok)
		require.Equal(t, commonv1.ErrorReason_ERROR_REASON_INVALID_ARGUMENT, detail.GetReason())
		require.Equal(t, "fragment_size", detail.GetField())
		require.Equal(t, commonv1.ExecutionStage_EXECUTION_STAGE_BEFORE_DRIVER, detail.GetStage())

		// 无策略时按 1 GiB 硬上限封顶
		connHard, tokHard := startTestSDKGRPC(t, nil)
		_, err = CreateInstanceGRPC(ctx, connHard, tokHard, InstanceInitRequest{
			Handle: "h-hard", DriverName: "d-hard", DriverType: "mem",
		})
		require.NoError(t, err)
		fHard := storagev1.NewStorageFragmentClient(connHard)
		sHard, err := fHard.UploadRange(plugintransport.WithSessionToken(ctx, tokHard))
		require.NoError(t, err)
		require.NoError(t, sHard.Send(&storagev1.UploadRangeRequest{
			Frame: &storagev1.UploadRangeRequest_Header{Header: &storagev1.UploadRangeHeader{
				InstanceHandle: "h-hard", UploadUrl: "u1", Start: 0, End: MaxFragmentBytes, Total: MaxFragmentBytes + 1,
			}},
		}))
		_, err = sHard.CloseAndRecv()
		require.Error(t, err)
		detail, ok = PluginErrorDetail(err)
		require.True(t, ok)
		require.Equal(t, "fragment_size", detail.GetField())
	})
}

func TestValidateConfigSchemaCapabilitiesAndSanitizeWireMessage(t *testing.T) {
	require.ErrorIs(t, ValidateConfigSchemaCapabilities(0, "", 0, ""), ErrInvalidRequest)
	require.ErrorIs(t, ValidateConfigSchemaCapabilities(1, "abc", 1, "def"), ErrUnsupported)
	require.NoError(t, ValidateConfigSchemaCapabilities(1, "ABCDEF", 1, "abcdef"))

	redacted := sanitizeWireMessage("failed with Bearer tok123.abc and refresh_token=rt999&upload_id=up777")
	require.NotContains(t, redacted, "tok123.abc")
	require.NotContains(t, redacted, "rt999")
	require.NotContains(t, redacted, "up777")
	require.Contains(t, redacted, "Bearer [REDACTED]")
	require.Contains(t, redacted, "refresh_token=[REDACTED]")
	require.Contains(t, redacted, "upload_id=[REDACTED]")

	// 确保正常错误（例如 token_version=3）不被误伤
	normal := sanitizeWireMessage("stale oauth update (auth_gen=2, token_version=3)")
	require.Equal(t, "stale oauth update (auth_gen=2, token_version=3)", normal)
	require.False(t, errors.Is(ErrNotExist, ErrUnsupported))
}
