package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	health "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	pt "lumichera_storage_googledrive/internal/sdk/core/plugintransport"
	"lumichera_storage_googledrive/internal/sdk/core/storage"
	"lumichera_storage_googledrive/internal/sdk/core/storageschema"
	common "lumichera_storage_googledrive/internal/sdk/proto/plugin/common/v1"
	api "lumichera_storage_googledrive/internal/sdk/proto/plugin/storage/v1"
	"lumichera_storage_googledrive/internal/sdk/utils/proc"
)

var binaryDir = flag.String("binary-dir", "", "directory containing the release executable")

type testManifest struct {
	ID, Version string
	StorageType string `json:"storage_type"`
	Runtime     struct {
		Command   string
		Args      []string
		CheckArgs []string `json:"check_args"`
	}
}

func platformCommandName(raw string) string {
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(strings.ToLower(raw), ".exe") {
			return raw + ".exe"
		}
		return raw
	}
	if strings.HasSuffix(strings.ToLower(raw), ".exe") {
		return raw[:len(raw)-4]
	}
	return raw
}

func readTestManifest(t *testing.T) testManifest {
	t.Helper()
	manifestPath := "manifest.json"
	if *binaryDir != "" {
		candidate := filepath.Join(*binaryDir, "manifest.json")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			manifestPath = candidate
		}
	}
	data, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	var m testManifest
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

func testPluginExecutable(t *testing.T, m testManifest) string {
	t.Helper()
	cmdName := platformCommandName(m.Runtime.Command)
	dir := *binaryDir
	if dir == "" {
		dir = t.TempDir()
		cmd := exec.Command("go", "build", "-mod=vendor", "-o", filepath.Join(dir, cmdName), ".")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	exe := filepath.Join(dir, cmdName)
	info, err := os.Stat(exe)
	require.NoError(t, err)
	require.False(t, info.IsDir())
	if runtime.GOOS != "windows" {
		require.NotZero(t, info.Mode().Perm()&0o111, "unix plugin executable must have exec permission bits")
	}
	return exe
}

type procFakeDrive struct {
	mu      sync.Mutex
	files   map[string]*procFakeFile
	uploads map[string]*procFakeUpload
	nextID  int
	base    string
}

type procFakeFile struct {
	id, name, parent string
	folder           bool
	content          []byte
}

type procFakeUpload struct {
	parent, name, fileID string
	content              []byte
}

func newProcFakeDrive() *procFakeDrive {
	return &procFakeDrive{files: map[string]*procFakeFile{}, uploads: map[string]*procFakeUpload{}}
}

func (f *procFakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		http.Error(w, `{"error":{"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/about":
		_, _ = w.Write([]byte(`{"user":{"emailAddress":"proc@example.com"}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/files":
		q := r.URL.Query().Get("q")
		parent := procBetween(q, "'", "' in parents")
		name := procBetween(q, "name = '", "'")
		f.mu.Lock()
		var list []map[string]any
		for _, item := range f.files {
			if item.parent != parent || (name != "" && item.name != name) {
				continue
			}
			m := map[string]any{"id": item.id, "name": item.name}
			if item.folder {
				m["mimeType"] = "application/vnd.google-apps.folder"
			} else {
				m["mimeType"] = "application/octet-stream"
				m["size"] = strconv.Itoa(len(item.content))
			}
			list = append(list, m)
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"files": list})
	case r.Method == http.MethodPost && r.URL.Path == "/files" && r.URL.Query().Get("uploadType") == "multipart":
		f.handleMultipart(w, r, "")
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/files/") && r.URL.Query().Get("uploadType") == "multipart":
		f.handleMultipart(w, r, strings.TrimPrefix(r.URL.Path, "/files/"))
	case r.Method == http.MethodPost && r.URL.Path == "/files" && r.URL.Query().Get("uploadType") == "resumable":
		f.startResumable(w, r, "")
	case r.Method == http.MethodPost && r.URL.Path == "/files":
		var body struct {
			Name    string   `json:"name"`
			Parents []string `json:"parents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		parent := "root"
		if len(body.Parents) > 0 {
			parent = body.Parents[0]
		}
		f.mu.Lock()
		f.nextID++
		id := fmt.Sprintf("dir-%d", f.nextID)
		f.files[id] = &procFakeFile{id: id, name: body.Name, parent: parent, folder: true}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": body.Name, "mimeType": "application/vnd.google-apps.folder"})
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/session/"):
		f.putChunk(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/upload/session/"):
		f.mu.Lock()
		delete(f.uploads, strings.TrimPrefix(r.URL.Path, "/upload/session/"))
		f.mu.Unlock()
		w.WriteHeader(499)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/") && r.URL.Query().Get("alt") == "media":
		id := strings.TrimPrefix(r.URL.Path, "/files/")
		f.mu.Lock()
		item := f.files[id]
		f.mu.Unlock()
		if item == nil || item.folder {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(item.content)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/files/"):
		f.mu.Lock()
		delete(f.files, strings.TrimPrefix(r.URL.Path, "/files/"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (f *procFakeDrive) handleMultipart(w http.ResponseWriter, r *http.Request, existing string) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/related" {
		http.Error(w, "bad ct", http.StatusBadRequest)
		return
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	p1, err := mr.NextPart()
	if err != nil {
		http.Error(w, "no meta", http.StatusBadRequest)
		return
	}
	var meta struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(p1).Decode(&meta)
	p2, err := mr.NextPart()
	if err != nil {
		http.Error(w, "no body", http.StatusBadRequest)
		return
	}
	data, _ := io.ReadAll(p2)
	f.mu.Lock()
	parent := "root"
	if len(meta.Parents) > 0 {
		parent = meta.Parents[0]
	}
	id := existing
	if id != "" {
		if old := f.files[id]; old != nil {
			parent = old.parent
		}
	} else {
		f.nextID++
		id = fmt.Sprintf("f-%d", f.nextID)
	}
	f.files[id] = &procFakeFile{id: id, name: meta.Name, parent: parent, content: data}
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": meta.Name, "size": strconv.Itoa(len(data))})
}

func (f *procFakeDrive) startResumable(w http.ResponseWriter, r *http.Request, existing string) {
	var body struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	parent := "root"
	if len(body.Parents) > 0 {
		parent = body.Parents[0]
	}
	f.mu.Lock()
	f.nextID++
	id := fmt.Sprintf("up-%d", f.nextID)
	f.uploads[id] = &procFakeUpload{parent: parent, name: body.Name, fileID: existing}
	base := f.base
	f.mu.Unlock()
	w.Header().Set("Location", strings.TrimRight(base, "/")+"/upload/session/"+id)
	w.WriteHeader(http.StatusOK)
}

func (f *procFakeDrive) putChunk(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/upload/session/")
	f.mu.Lock()
	up := f.uploads[id]
	f.mu.Unlock()
	if up == nil {
		http.NotFound(w, r)
		return
	}
	cr := r.Header.Get("Content-Range")
	if cr == "bytes */*" {
		f.mu.Lock()
		n := len(up.content)
		f.mu.Unlock()
		if n > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", n-1))
		}
		w.WriteHeader(308)
		return
	}
	cr = strings.TrimPrefix(cr, "bytes ")
	lr, totStr, _ := strings.Cut(cr, "/")
	sStr, eStr, _ := strings.Cut(lr, "-")
	start, _ := strconv.ParseInt(sStr, 10, 64)
	end, _ := strconv.ParseInt(eStr, 10, 64)
	total, _ := strconv.ParseInt(totStr, 10, 64)
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	if end+1 > int64(len(up.content)) {
		up.content = append(up.content, body[int64(len(up.content))-start:]...)
	}
	got := int64(len(up.content))
	if got < total {
		f.mu.Unlock()
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", got-1))
		w.WriteHeader(308)
		return
	}
	f.nextID++
	fid := up.fileID
	if fid == "" {
		fid = fmt.Sprintf("f-%d", f.nextID)
	}
	f.files[fid] = &procFakeFile{id: fid, name: up.name, parent: up.parent, content: append([]byte(nil), up.content...)}
	delete(f.uploads, id)
	f.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": fid})
}

func procBetween(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	j := strings.Index(s, b)
	if j < 0 {
		return ""
	}
	return s[:j]
}

type procCallbackHandler struct {
	onPersist func(ctx context.Context, ident pt.Identity, req *api.PersistTokenRequest) (*api.PersistTokenResponse, error)
}

func (h procCallbackHandler) PersistToken(ctx context.Context, ident pt.Identity, req *api.PersistTokenRequest) (*api.PersistTokenResponse, error) {
	return h.onPersist(ctx, ident, req)
}

func (h procCallbackHandler) VerifyCallback(_ context.Context, _ pt.Identity, _ *api.VerifyCallbackRequest) (*api.VerifyCallbackResponse, error) {
	return &api.VerifyCallbackResponse{Verified: true}, nil
}

type startedPluginProc struct {
	process  *pt.ManagedProcess
	conn     *grpc.ClientConn
	addr     string
	ca       *pt.Authority
	client   *pt.Leaf
	identity pt.Identity
	token    string
	cbEP     *common.CallbackEndpoint
}

func launchPluginSubprocess(t *testing.T, m testManifest, exe, session, token string, cbServer *pt.CallbackServer) *startedPluginProc {
	t.Helper()
	ca, err := pt.NewAuthority(1, pt.DefaultRootTTL)
	require.NoError(t, err)
	identity := pt.PluginServerIdentity(m.ID, session)
	server, err := ca.IssueLeaf(identity, pt.DefaultLeafTTL)
	require.NoError(t, err)
	client, err := ca.IssueLeaf(pt.HostClientIdentity(m.ID, session), pt.DefaultLeafTTL)
	require.NoError(t, err)
	job, err := proc.NewKillOnCloseJob()
	require.NoError(t, err)
	t.Cleanup(func() { _ = job.Close() })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	require.NoError(t, ln.Close())

	initPayload := &common.BootstrapInit{
		TransportVersion: 1,
		ServerCredential: server.Material(ca.RootPEM()),
		SessionToken:     token,
	}
	var cbEP *common.CallbackEndpoint
	if cbServer != nil {
		cbClientAuth, err := pt.NewAuthority(1, pt.DefaultRootTTL)
		require.NoError(t, err)
		cbLeaf, err := cbClientAuth.IssueLeaf(pt.Identity{
			PluginID: m.ID, SessionID: session, Role: pt.RoleCallbackClient,
		}, pt.DefaultLeafTTL)
		require.NoError(t, err)
		require.NoError(t, cbServer.RegisterSession(pt.CallbackSession{
			PluginID:   m.ID,
			SessionID:  session,
			RootPEM:    cbClientAuth.RootPEM(),
			Generation: 1,
		}))
		cbEP = cbServer.CallbackEndpointFor()
		initPayload.CallbackClientCredential = cbLeaf.Material(cbServer.ServerRootPEM())
		initPayload.CallbackEndpoint = cbEP
	}

	args := make([]string, len(m.Runtime.Args))
	for i, arg := range m.Runtime.Args {
		args[i] = strings.ReplaceAll(arg, "${PORT}", port)
	}
	process, err := pt.StartWithBootstrap(pt.ProcessStartOptions{
		Command: exe, Args: args, Job: job, Stderr: os.Stderr, WriteTimeout: 10 * time.Second,
		Bootstrap: &common.BootstrapEnvelope{
			Version: pt.BootstrapVersion, Action: common.BootstrapAction_BOOTSTRAP_ACTION_INIT,
			PluginId: m.ID, SessionId: session, Init: initPayload,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = process.Terminate() })

	conn, err := pt.DialPlugin(pt.HostDialOptions{
		Address: addr, ClientLeaf: client, ServerRootsPEM: ca.RootPEM(), ServerIdentity: identity, SessionToken: token,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return &startedPluginProc{
		process: process, conn: conn, addr: addr, ca: ca, client: client,
		identity: identity, token: token, cbEP: cbEP,
	}
}

func TestManagedGoogleDrive(t *testing.T) {
	m := readTestManifest(t)
	exe := testPluginExecutable(t, m)
	out, err := exec.Command(exe, m.Runtime.CheckArgs...).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Equal(t, "ok plugin="+m.ID+" version="+m.Version+" storage_protocol=1 transport=grpc/1/mtls config_schema_version=1", strings.TrimSpace(string(out)))

	// 1. 宿主真实 HostOAuth mTLS 回调服务
	var persistCount atomic.Int32
	var lastPersistedToken string
	var persistMu sync.Mutex
	cbServer, err := pt.NewCallbackServer(procCallbackHandler{
		onPersist: func(_ context.Context, ident pt.Identity, req *api.PersistTokenRequest) (*api.PersistTokenResponse, error) {
			if ident.PluginID != m.ID || req.GetCallbackToken() != "real-lease-tok" {
				return nil, status.Error(codes.Unauthenticated, "invalid_token")
			}
			persistCount.Add(1)
			persistMu.Lock()
			lastPersistedToken = req.GetToken().GetAccessToken()
			persistMu.Unlock()
			return &api.PersistTokenResponse{Accepted: true, TokenVersion: req.GetTokenVersion() + 1}, nil
		},
	})
	require.NoError(t, err)
	require.NoError(t, cbServer.Start())
	defer cbServer.Stop()

	// 2. 启动真实插件子进程
	p1 := launchPluginSubprocess(t, m, exe, "gd-test-session", "gd-test-token", cbServer)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 健康检查 + Describe 身份与服务清单
	healthStatus, err := health.NewHealthClient(p1.conn).Check(ctx, &health.HealthCheckRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)
	require.Equal(t, health.HealthCheckResponse_SERVING, healthStatus.Status)

	desc, err := common.NewPluginControlClient(p1.conn).Describe(ctx, &common.DescribeRequest{})
	require.NoError(t, err)
	require.Equal(t, m.ID, desc.GetPluginId())
	require.Equal(t, "Storage", desc.GetPluginType())
	require.Equal(t, m.Version, desc.GetPackageVersion())
	require.Equal(t, "1", desc.GetProtocolVersion())
	require.Equal(t, "1", desc.GetStorageProtocolVersion())
	require.Equal(t, "grpc", desc.GetTransportProtocol())
	require.Equal(t, "1", desc.GetTransportVersion())
	require.Equal(t, "mtls", desc.GetTransportSecurity())
	require.Contains(t, desc.GetServices(), "lumichera.plugin.storage.v1.StorageInstance")
	require.Contains(t, desc.GetServices(), "lumichera.plugin.storage.v1.StorageObject")
	require.Contains(t, desc.GetServices(), "lumichera.plugin.common.v1.PluginControl")
	require.Contains(t, desc.GetServices(), "grpc.health.v1.Health")

	// 无效会话令牌必须被拒绝
	badConn, err := pt.DialPlugin(pt.HostDialOptions{
		Address: p1.addr, ClientLeaf: p1.client, ServerRootsPEM: p1.ca.RootPEM(),
		ServerIdentity: p1.identity, SessionToken: "wrong-session-token",
	})
	require.NoError(t, err)
	defer badConn.Close()
	_, err = api.NewStorageInstanceClient(badConn).GetCapabilities(ctx, &api.GetCapabilitiesRequest{})
	require.Error(t, err)
	require.Equal(t, codes.Unauthenticated, status.Code(err))

	// GetCapabilities + Schema 双向摘要校验
	caps, err := api.NewStorageInstanceClient(p1.conn).GetCapabilities(ctx, &api.GetCapabilitiesRequest{})
	require.NoError(t, err)
	require.Equal(t, m.StorageType, caps.GetStorageType())
	require.True(t, caps.GetOauthProvider())

	schemaRaw, err := os.ReadFile("config.schema.json")
	require.NoError(t, err)
	require.Equal(t, configSchemaRaw, schemaRaw)
	require.NotContains(t, string(schemaRaw), "\r")
	compiled, err := storageschema.Parse(schemaRaw, m.StorageType)
	require.NoError(t, err)
	wantSHA := fmt.Sprintf("%x", sha256.Sum256(schemaRaw))
	require.Equal(t, compiled.SHA256, wantSHA)
	require.NoError(t, storage.ValidateSessionCapabilitiesWithSchema(ctx, p1.conn, p1.token, "1", m.StorageType, 1, wantSHA))

	// OAuth Provider RPC
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") == "authorization_code" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":    "Bearer",
				"access_token":  "gd-grpc-access-1",
				"refresh_token": "gd-grpc-refresh-1",
				"expires_in":    3600,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type":   "Bearer",
			"access_token": "gd-grpc-access-2",
			"expires_in":   1800,
		})
	}))
	defer oauthSrv.Close()

	settings := map[string]any{
		"client_id":     "gcid-grpc",
		"client_secret": "gsec-grpc",
		"__oauth_token": oauthSrv.URL,
	}
	authURL, providerState, err := storage.BuildAuthorizeURLGRPC(ctx, p1.conn, p1.token, "googledrive", settings, "http://localhost:8080/storage/oauth/callback", "gd-st-1")
	require.NoError(t, err)
	require.Empty(t, providerState)
	require.Contains(t, authURL, "client_id=gcid-grpc")
	require.Contains(t, authURL, "state=gd-st-1")

	exchanged, err := storage.ExchangeCodeGRPC(ctx, p1.conn, p1.token, "googledrive", settings, "gd-code-1", "http://localhost:8080/storage/oauth/callback", "")
	require.NoError(t, err)
	require.Equal(t, "gd-grpc-access-1", exchanged.AccessToken)
	require.Equal(t, "gd-grpc-refresh-1", exchanged.RefreshToken)

	refreshed, err := storage.RefreshTokenGRPC(ctx, p1.conn, p1.token, "googledrive", settings, "gd-grpc-refresh-1")
	require.NoError(t, err)
	require.Equal(t, "gd-grpc-access-2", refreshed.AccessToken)
	require.Equal(t, "gd-grpc-refresh-1", refreshed.RefreshToken)

	// 3. 真实子进程数据面：双实例独立 Root 隔离、testconfig 候选不替换线上、StreamPutter、FragmentUploader、真实 HostOAuth 写回、跨进程续传
	fake := newProcFakeDrive()
	driveSrv := httptest.NewServer(fake)
	defer driveSrv.Close()
	fake.base = driveSrv.URL

	past := time.Now().Add(-2 * time.Hour).Unix()
	initA, err := storage.CreateInstanceGRPC(ctx, p1.conn, p1.token, storage.InstanceInitRequest{
		Handle: "h-inst-a", DriverName: "gd-a", DriverType: "googledrive", Root: "root-a",
		RuntimeGeneration: 1, BindingGeneration: 1,
		Settings: map[string]any{
			"client_id":     "gcid-grpc",
			"client_secret": "gsec-grpc",
			"access_token":  "expired-a",
			"refresh_token": "rt-a",
			"expires_in":    60,
			"acquired_at":   past,
			"__oauth_token": oauthSrv.URL,
			"__api_base":    driveSrv.URL,
			"__upload_base": driveSrv.URL,
		},
		OAuthCallback: &storage.OAuthCallbackConfig{
			URL: p1.cbEP.Address, Token: "real-lease-tok", Endpoint: p1.cbEP,
			AuthGeneration: 1, TokenVersion: 1,
		},
	})
	require.NoError(t, err)
	require.True(t, initA.Optional.StreamPutter)
	require.True(t, initA.Optional.FragmentUploader)

	initB, err := storage.CreateInstanceGRPC(ctx, p1.conn, p1.token, storage.InstanceInitRequest{
		Handle: "h-inst-b", DriverName: "gd-b", DriverType: "googledrive", Root: "root-b",
		Settings: map[string]any{
			"access_token":  "valid-b",
			"__api_base":    driveSrv.URL,
			"__upload_base": driveSrv.URL,
		},
	})
	require.NoError(t, err)

	cliA := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn: p1.conn, SessionToken: p1.token, Handle: initA.Handle, DriverName: "gd-a",
		Caps: initA.Caps, Optional: initA.Optional, Fragment: initA.FragmentStrategy,
	})
	cliB := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn: p1.conn, SessionToken: p1.token, Handle: initB.Handle, DriverName: "gd-b",
		Caps: initB.Caps, Optional: initB.Optional, Fragment: initB.FragmentStrategy,
	})

	// CheckInstance(A) 触发真实子进程 -> 宿主 mTLS HostOAuth.PersistToken 写回
	require.NoError(t, cliA.Health(ctx))
	require.Equal(t, int32(1), persistCount.Load())
	persistMu.Lock()
	require.Equal(t, "gd-grpc-access-2", lastPersistedToken)
	persistMu.Unlock()

	// 同名 testconfig 临时候选实例（TTL=1s）不得影响线上实例 gd-a
	initCand, err := storage.CreateInstanceGRPC(ctx, p1.conn, p1.token, storage.InstanceInitRequest{
		Handle: "h-cand-a", DriverName: "gd-a", DriverType: "googledrive", Root: "root-a",
		Ephemeral: true, TTLSeconds: 1,
		Settings: map[string]any{
			"access_token":  "valid-cand",
			"__api_base":    driveSrv.URL,
			"__upload_base": driveSrv.URL,
		},
	})
	require.NoError(t, err)
	cliCand := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn: p1.conn, SessionToken: p1.token, Handle: initCand.Handle, DriverName: "gd-a",
		Caps: initCand.Caps, Optional: initCand.Optional, Fragment: initCand.FragmentStrategy,
	})
	require.NoError(t, cliCand.Health(ctx))

	// 等待候选实例 TTL 到期，确认候选自动过期返回 ErrInstanceNotFound，而同名线上实例 gd-a 仍保持可用
	time.Sleep(1200 * time.Millisecond)
	err = cliCand.Health(ctx)
	require.ErrorIs(t, err, storage.ErrInstanceNotFound)
	require.NoError(t, cliA.Health(ctx))

	// 两个实例在独立 Root 下写入相同 key 互不影响（走 PutStream）
	require.NoError(t, cliA.PutStream(ctx, "shared/doc.txt", bytes.NewReader([]byte("from-A")), 6))
	require.NoError(t, cliB.PutStream(ctx, "shared/doc.txt", bytes.NewReader([]byte("from-B-longer")), 13))

	rcA, err := cliA.Get(ctx, "shared/doc.txt", -1, 0)
	require.NoError(t, err)
	dataA, err := io.ReadAll(rcA)
	require.NoError(t, err)
	require.NoError(t, rcA.Close())
	require.Equal(t, []byte("from-A"), dataA)

	rcB, err := cliB.Get(ctx, "shared/doc.txt", -1, 0)
	require.NoError(t, err)
	dataB, err := io.ReadAll(rcB)
	require.NoError(t, err)
	require.NoError(t, rcB.Close())
	require.Equal(t, []byte("from-B-longer"), dataB)

	// FragmentUploader 开始上传第一段，随后关闭进程并重启新子进程继续同一 uploadURL 完成上传
	fragPayload := bytes.Repeat([]byte("R"), 512*1024)
	upURL, _, err := cliB.CreateFragmentSession(ctx, "resume/across-proc.bin")
	require.NoError(t, err)
	done, _, err := cliB.PutFragmentRange(ctx, upURL, fragPayload[:256*1024], 0, 256*1024-1, int64(len(fragPayload)))
	require.NoError(t, err)
	require.False(t, done)

	// CloseInstance 幂等且关闭后再访问返回 ErrInstanceNotFound + BEFORE_DRIVER
	require.NoError(t, cliB.CloseInstance(ctx))
	require.NoError(t, cliB.CloseInstance(ctx))
	err = cliB.Health(ctx)
	require.ErrorIs(t, err, storage.ErrInstanceNotFound)
	var wce *storage.WireCodedError
	require.True(t, errors.As(err, &wce))
	require.Equal(t, common.ExecutionStage_EXECUTION_STAGE_BEFORE_DRIVER, wce.Stage)

	// 优雅停机 p1
	_, err = common.NewPluginControlClient(p1.conn).Shutdown(ctx, &common.ShutdownRequest{Force: false})
	require.NoError(t, err)
	require.NoError(t, p1.process.WaitTimeout(10*time.Second))

	// 重启新子进程 p2，续传未完成的 uploadURL 并校验完整内容
	p2 := launchPluginSubprocess(t, m, exe, "gd-test-session-2", "gd-test-token-2", nil)
	h2, err := health.NewHealthClient(p2.conn).Check(ctx, &health.HealthCheckRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)
	require.Equal(t, health.HealthCheckResponse_SERVING, h2.Status)
	initB2, err := storage.CreateInstanceGRPC(ctx, p2.conn, p2.token, storage.InstanceInitRequest{
		Handle: "h-inst-b2", DriverName: "gd-b", DriverType: "googledrive", Root: "root-b",
		Settings: map[string]any{
			"access_token":  "valid-b",
			"__api_base":    driveSrv.URL,
			"__upload_base": driveSrv.URL,
		},
	})
	require.NoError(t, err)
	cliB2 := storage.NewGRPCPluginClient(storage.GRPCPluginClientConfig{
		Conn: p2.conn, SessionToken: p2.token, Handle: initB2.Handle, DriverName: "gd-b",
		Caps: initB2.Caps, Optional: initB2.Optional, Fragment: initB2.FragmentStrategy,
	})
	nextOff, _, err := cliB2.QueryFragmentOffset(ctx, upURL)
	require.NoError(t, err)
	require.Equal(t, int64(256*1024), nextOff)
	done, _, err = cliB2.PutFragmentRange(ctx, upURL, fragPayload[256*1024:], 256*1024, int64(len(fragPayload))-1, int64(len(fragPayload)))
	require.NoError(t, err)
	require.True(t, done)

	rcResumed, err := cliB2.Get(ctx, "resume/across-proc.bin", -1, 0)
	require.NoError(t, err)
	gotResumed, err := io.ReadAll(rcResumed)
	require.NoError(t, err)
	require.NoError(t, rcResumed.Close())
	require.Equal(t, fragPayload, gotResumed)

	// 强制停机 Shutdown(force=true) 正常退出
	_, err = common.NewPluginControlClient(p2.conn).Shutdown(ctx, &common.ShutdownRequest{Force: true})
	require.NoError(t, err)
	require.NoError(t, p2.process.WaitTimeout(10*time.Second))
}

func TestManagedSubprocessExitCodesAndStdinClose(t *testing.T) {
	m := readTestManifest(t)
	exe := testPluginExecutable(t, m)

	// 1. 缺少 --bootstrap-stdin -> 退出码 2
	cmd := exec.Command(exe, "--port", "18080")
	err := cmd.Run()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 2, exitErr.ExitCode())

	// 2. 缺失/提前关闭 stdin 首帧 -> 退出码 1
	cmd = exec.Command(exe, "--port", "18080", "--bootstrap-stdin")
	cmd.Stdin = bytes.NewReader(nil)
	err = cmd.Run()
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 1, exitErr.ExitCode())

	// 3. 非法首帧 -> 退出码 1
	cmd = exec.Command(exe, "--port", "18080", "--bootstrap-stdin")
	cmd.Stdin = bytes.NewReader([]byte{0, 0, 0, 3, 0xff, 0xff, 0xff})
	err = cmd.Run()
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 1, exitErr.ExitCode())

	// 4. 运行中关闭 stdin 管道 -> 触发插件优雅退出（退出码 0）
	p := launchPluginSubprocess(t, m, exe, "gd-stdin-close", "gd-stdin-tok", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err = health.NewHealthClient(p.conn).Check(ctx, &health.HealthCheckRequest{}, grpc.WaitForReady(true))
	require.NoError(t, err)

	require.NoError(t, p.process.CloseStdin())
	require.NoError(t, p.process.WaitTimeout(10*time.Second))
}
