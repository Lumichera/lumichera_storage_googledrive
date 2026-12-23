# Lumichera Google Drive 存储插件对齐实施记录

- **实施日期**：2026-12-23（含审阅修复更新）
- **当前状态**：**本地候选（Local Candidate）** — 本地代码对齐、单元测试、竞态检测、本地子进程夹具测试与确定性构建已完成；**尚未完成**真实 Lumichera 宿主联调、真实 Google Drive 测试账号验证、固定提交 Control CLI 静态验包与官方 Registry 签名发布，**不可**作为正式发布通过凭据。
- **插件标识**：`lumichera_storage_googledrive`（`storage_type: "googledrive"`，`version: "1.0.0"`）
- **清单主页现状**：当前 [manifest.json](./manifest.json) 中 `homepage` 为 `https://github.com/Lumichera/lumichera_service`（**待确认/未闭环**，见闸门 `G-01`；若独立插件仓库正式主页变更，须更新清单后重跑 `.\build.ps1` 并用新摘要贯穿 Release、登记与签名）。
- **目标平台与宿主基线**：`windows/amd64`、`linux/amd64`、`linux/arm64`，声明最低宿主版本 `1.5.0`
- **对照文档**：[对齐计划](./lumichera-googledrive-alignment-plan.md) · [审阅意见](./lumichera-googledrive-alignment-implementation-review.md) · [插件开发与调试指南](file:///F:/git/lumichera_plugin_registry/docs/lumichera-plugin-development-debugging-guide.md)（本地提交 `7be8e5f8e581e6c8b449b794a0998527df073249`，2026-12-23）

---

## 1. 计划审阅与实施记录审阅闭环

### 1.1 实施前计划审阅补充（驱动与 SDK）

| 领域 | 审阅新增发现 | 处理结论 |
| --- | --- | --- |
| 小对象上传与参数校验 | `multipartBody` 原使用 Go `%q` 拼装 JSON 元数据（非严格 RFC 8259 转义）；`Put` / `PutStream` / `splitKey` / `QueryFragmentOffset` / `PutFragmentRange` 参数错误未包装 `storage.ErrInvalidRequest`；本地替身同时缺少 `PATCH ?uploadType=resumable`。 | 改用 `json.Marshal` 与流式 `multipart/related`；统一包装 `storage.ErrInvalidRequest`；补齐替身 `POST/PATCH` multipart 与 resumable。 |
| 区间读与续传边界 | `Get` 未处理偏移越界或空文件区间读返回的 `416`；`PutFragmentRange` 遇 `308` 部分确认时误返 `nil`；`AbortFragmentSession` 未兼容 Google Drive 取消续传返回的 `499`/`410`。 | 补齐 `416` EOF 判定、`308` 部分确认续发与尾段拒绝、以及 `499`/`410` 幂等取消。 |
| 错误脱敏与超时 | `refreshAccessToken` 原使用无超时 `http.DefaultClient`；`plugin_oauth_provider.go` 服务端直接透传裸错误；`fragment_size`/`timeout`/`expires_in`/`acquired_at`/`root`/`client_id`/`client_secret` 校验缺少 `FieldError`。 | 改用带超时独立 Transport 客户端；OAuth Provider RPC 统一经 `PluginStatusError` 返回；配置与 OAuth 参数校验全部补齐 `FieldError` + `ErrInvalidRequest`。 |
| OAuth 清除与候选隔离 | `PushTokenUpdate(action="clear")` 后仅返回 `ErrTokenUnavailable`（gRPC 映射为 `INTERNAL`），未满足附录 A §10.3 `PENDING_AUTH` 纵深防御建议。 | `clear` 后返回同时包装 `storage.ErrInstancePendingAuth` 与 `ErrTokenUnavailable` 的错误；托管入口对 `ephemeral=true` 显式剥离刷新材料并禁用刷新。 |
| 多级 Root、并发与资源释放 | `path.go` 的 `startParent` 原将多级 `Root` 当作单个目录名查找/创建；`Materialize` 缺少上下文读取检查与幂等清理；`Driver.Close()` 未关闭空闲 HTTP 连接。 | `startParent` 改为按 `splitKey` 逐级解析；`ensureFolder` 加同路径 singleflight；`Materialize` 与 `stageUnknown` 接入上下文读取和 `sync.Once` 清理；`Close()` 调用独立 Transport `CloseIdleConnections()`。 |

### 1.2 审阅意见（P1/P2）整改闭环

对照 [lumichera-googledrive-alignment-implementation-review.md](./lumichera-googledrive-alignment-implementation-review.md) 完成以下整改：

1. **P1 · 源码与 SDK 可复现来源**：补充完整构建输入文件清单 [repro/source-manifest.sha256](./repro/source-manifest.sha256)（覆盖 1,152 个构建输入文件）、相对宿主基线的 SDK 本地差异补丁 [repro/sdk-local-changes.patch](./repro/sdk-local-changes.patch) 与逐文件 SHA-256（同步写入 [internal/sdk/README.md](./internal/sdk/README.md)），并记录完整工具链版本与构建命令；同时明确当前工作区无 `.git` 元数据，正式发布前须提交到独立 Git 仓库并在闸门 `G-01`/`G-05` 记录固定 `commit_sha`。
2. **P1 · 区分“本地夹具测试”与“真实宿主验收”**：将所有基于 `plugintransport.CallbackServer` / `ServerSession` 的测试统一表述为“**使用真实 mTLS 回调传输的本地宿主夹具测试**”，并在同一位置明确注明未覆盖真实 `lumichera_service` 宿主进程、宿主配置与真实 Google Drive 测试账号。
3. **P1 · 可审计发布闸门**：在第 6 节新增结构化发布闸门与外部验收记录表（`G-01` 至 `G-06`），明确全部必需闸门 `PASS` 且附带可追溯证据前保持本地候选状态。
4. **P2 · 构建环境与确定性 ZIP 验证**：在 [build.ps1](./build.ps1) 中固定 ZIP 条目顺序与 UTC 时间戳（`2026-01-01T00:00:00Z`），完成同环境两次独立构建比对（`EXE` 与 `ZIP` 均逐字节一致），并明确区分“候选制品完整性摘要”与“同环境重复构建验证”。
5. **P2 · `manifest.json` `homepage` 闭环**：将独立插件仓库与 `homepage` 确认纳入独立前置闸门 `G-01`，明确变更后必须重构建并更新全部下游摘要。

---

## 2. 源码输入基线、SDK 补丁与构建环境

### 2.1 源码快照与 SDK 来源

| 项目 | 值 / 路径 | 说明 |
| --- | --- | --- |
| 当前工作区 VCS 状态 | 无 `.git` 目录 | 正式发布前必须入库独立 Git 仓库，并在闸门 `G-01`/`G-05` 记录固定 `commit_sha`。 |
| 构建输入文件清单 | [repro/source-manifest.sha256](./repro/source-manifest.sha256) | 共 **1,156** 个文件（根目录 `.gitattributes`、`build.ps1`、`build.sh`、`config.schema.json`、`go.mod`、`go.sum`、`main.go`、`main_test.go`、`main_unix_test.go`、`manifest.json` 及 `cmd/**`、`internal/**`、`vendor/**` 全量，UTF-8 无 BOM、LF、按路径排序）。 |
| 构建输入清单 SHA-256 | `b1847a8a99096450ef56618ae1cf031eb4d45f83b8cc9938c8c60560d3602338` | 用于在另一环境校验全部构建输入源码字节完全一致（不包含 `dist/`、本记录文档与计划文档）。 |
| SDK 宿主基线 | `lumichera_service` `1.5.0`（`d0efaf88bb57542250f035024adc14a1b4bdba30`，2026-12-10 + 本地宿主工作树 Schema 强制校验对齐） | 见 [internal/sdk/README.md](./internal/sdk/README.md)。 |
| SDK 本地差异补丁 | [repro/sdk-local-changes.patch](./repro/sdk-local-changes.patch) | SHA-256：`1458e811a2243841f875abe2161c19ef53eedf2681d6344ae524ed9e75f24428`。 |

全部相对宿主基线有本地改动或新增的 SDK 文件 SHA-256：

| SDK 文件 | SHA-256 |
| --- | --- |
| [internal/sdk/core/storage/plugin_grpc_server.go](./internal/sdk/core/storage/plugin_grpc_server.go) | `704455751723b6cf85ab6f5fb5f6b8c0c691d25ddd66c174bca2b550b5634048` |
| [internal/sdk/core/storage/plugin_protocol.go](./internal/sdk/core/storage/plugin_protocol.go) | `67d1d9494268e1eb756f2092561b7d2cc4f0bea1eafdd08d7390bea92b294ed9` |
| [internal/sdk/core/storage/plugin_oauth_provider.go](./internal/sdk/core/storage/plugin_oauth_provider.go) | `6754bdcd4653bd79c560752e0b572224930edc2c99b194d8c95096023cd04a210f` |
| [internal/sdk/core/storage/plugin_session_validate.go](./internal/sdk/core/storage/plugin_session_validate.go) | `70924da5b76a4bbaddde77bd955802f0a48e3fde89c4d61806495f25fe510898` |
| [internal/sdk/core/storage/plugin_grpc_server_test.go](./internal/sdk/core/storage/plugin_grpc_server_test.go) | `e8fde715f3548e42db652fa205cf030933210ca80f2415c459c53d655c019a90` |

### 2.2 构建环境与工具链版本

| 项 | 实际记录值 |
| --- | --- |
| 操作系统 | `Microsoft Windows NT 10.0.26300.0` |
| Go 工具链 | `go version go1.26.5 windows/amd64` |
| PowerShell | `5.1.26100.10248` |
| .NET CLR 版本 | `4.0.30319.42000`（`[System.Environment]::Version`） |
| .NET Framework 版本（ZIP 打包运行时） | `.NET Framework 4.8.10008.0`（`[System.Runtime.InteropServices.RuntimeInformation]::FrameworkDescription`，`System.IO.Compression.ZipFile`） |
| ZIP 打包器 | Go 标准库 `archive/zip`（[cmd/pack/main.go](./cmd/pack/main.go)，不依赖系统 `.NET` 或外部 `zip` 工具，Windows / Linux 跨平台一致） |
| 构建命令 | Windows：`.\build.ps1`；Linux：`./build.sh`（默认构建 `windows/amd64`、`linux/amd64`、`linux/arm64`，均启用 `CGO_ENABLED=0`、`-mod=vendor -trimpath -ldflags '-s -w'`） |
| ZIP 确定性参数 | 条目顺序固定为 `config.schema.json`（`0644`）→ `manifest.json`（`0644`）→ 目标二进制（Linux `0755` 且 `CreatorVersion=Unix`，Windows `0644`），压缩方式 `Deflate`，所有条目 `Modified` 固定为 `2026-01-01T00:00:00Z` |

---

## 3. 代码与配置变更明细

### 3.1 Google Drive 驱动核心

| 文件 | 变更内容 |
| --- | --- |
| [upload.go](./internal/googledrive/upload.go) | 小对象上传改为流式 `multipart/related`（`multipartRelatedBody` + `exactSizeReader`），用 `json.Marshal` 编码元数据并设置精确 `Content-Length`，消除整包 `bytes.Buffer` 缓冲；`sessionUpload` 接入实例内存预算、支持 `308` 部分确认自动续发未确认尾部，并要求远端 `200`/`201` 确认完成；`stageUnknown` 接入 `ctxReader` 中断拷贝并在失败/取消时立即清理临时文件。 |
| [drive.go](./internal/googledrive/drive.go) | 新增 `NewForPluginInstance(..., ephemeral)` 隔离候选实例；实现 `AcquireUploadBuffer`；重写 `Get` 响应处理，校验 `206 Content-Range`，实现后端忽略 `Range` 返回 `200` 时的本地跳过/截断回退，以及 `416`/越界 EOF 返回；`Put` 校验空 key/nil reader 为 `ErrInvalidRequest`；`Materialize` 接入上下文感知读取与幂等清理；`Close()` 释放实例空闲连接。 |
| [resume.go](./internal/googledrive/resume.go) | 拆出 `putFragmentRangeDetailed` 解析 `308` `Range` 头；`PutFragmentRange` 在尾段返回 `308` 或仅部分确认时返回错误以触发上层查偏移续传，对重复段保持幂等；`AbortFragmentSession` 附带鉴权并将 `499`/`410`/`404`/`204`/`2xx` 均按幂等成功处理；所有网络错误经 `wrapTransportError` 脱敏，禁止泄露 `uploadURL`。 |
| [client.go](./internal/googledrive/client.go) | 每个 `driveClient` 使用独立克隆的 `*http.Transport` 以便 `Close()` 回收；新增 `wrapTransportError`、`classifyStatus`、`classifyOAuthStatus` 与 `safeErrorToken`，禁止拼入原始响应正文与 `*url.Error` 请求 URL，完整映射 `401`/`403`/`404`/`400`/`409`/`412`/`502-504` 与传输失败（`remote.ErrUnreachable`），并保留 `context.Canceled` 与 `context.DeadlineExceeded`。 |
| [config.go](./internal/googledrive/config.go) | 增加 `DisableRefresh` 配置项；规范化并校验 `Root`（拒绝 `..`）；为 `root`、`fragment_size`、`upload_memory_mb`、`timeout`、`expires_in`、`acquired_at` 全部校验错误统一附加 `storage.FieldError` 与 `storage.ErrInvalidRequest`。 |
| [refresh.go](./internal/googledrive/refresh.go) | `configTokenProvider` 增加 `cleared` 状态与 `DisableRefresh` 保护：`clear` 后返回同时包装 `storage.ErrInstancePendingAuth` 和 `ErrTokenUnavailable` 的错误；候选禁用刷新时绝不调用远端令牌端点；`refreshAccessToken` 改用独立带超时 HTTP 客户端并经 `wrapTransportError` / `classifyOAuthStatus` 脱敏。 |
| [oauth_provider.go](./internal/googledrive/oauth_provider.go) | `requireOAuthApp` 为缺失 `client_id` / `client_secret` 返回带字段定位的 `FieldError` + `ErrInvalidRequest`；`ExchangeCode` 与 `RefreshToken` 使用带超时独立 Transport 客户端及脱敏错误处理。 |
| [path.go](./internal/googledrive/path.go) | `pathIndex` 新增 `inflight` singleflight 协调，防止同目录并发首次写入产生同名重复目录（领跑者取消时存活等待者自动接管）；`startParent` 支持多级 `Root` 逐级解析；`splitKey` / `locate` / `prepareUpload` 非法路径包装 `storage.ErrInvalidRequest`。 |
| [memory_budget.go](./internal/googledrive/memory_budget.go) | 新增单实例并发上传缓冲计量器 `uploadMemoryBudget`，在分配前预占并在完成或取消后幂等释放与唤醒等待协程。 |
| [main.go](./main.go) | `buildInstance` 改为调用 `googledrive.NewForPluginInstance(..., req.Ephemeral)`，在托管入口显式隔离候选实例。 |

### 3.2 本地 SDK 与构建脚本

| 文件 | 变更内容 |
| --- | --- |
| [plugin_grpc_server.go](./internal/sdk/core/storage/plugin_grpc_server.go) | 新增内部可选接口 `UploadMemoryBudgeter`，使 `UploadRange` 在累积整段内存前纳入驱动实例上传缓冲预算并在结束或取消时释放。 |
| [plugin_protocol.go](./internal/sdk/core/storage/plugin_protocol.go) | `sanitizeWireMessage` 增加 `Bearer` 与常见凭据键值脱敏兜底（不误伤 `token_version` 等正常字段）。 |
| [plugin_oauth_provider.go](./internal/sdk/core/storage/plugin_oauth_provider.go) | `BuildAuthorizeURL` / `ExchangeCode` / `RefreshToken` 服务端错误统一经 `PluginStatusError` 编码。 |
| [plugin_session_validate.go](./internal/sdk/core/storage/plugin_session_validate.go) | `ValidateConfigSchemaCapabilities` 与本地宿主工作树对齐，强制要求 `wantVersion > 0`。 |
| [.gitattributes](./.gitattributes) | 固定 `config.schema.json`、`manifest.json`、`build.sh` 为 `text eol=lf`。 |
| [manifest.json](./manifest.json) | 声明多平台模板 `compatibility.os = ["windows", "linux"]`、`compatibility.arch = ["amd64", "arm64"]` 与无后缀基础命令 `storage-plugin-googledrive`；打包阶段按目标平台生成精确的单平台 `manifest.json`。 |
| [cmd/pack/main.go](./cmd/pack/main.go) & [main_test.go](./cmd/pack/main_test.go) | 新增跨平台确定性打包与校验工具：按目标平台渲染 `manifest.json`（Windows 为 `.exe`、Linux 为无后缀）、为 Linux 二进制写入 Unix `0755` 权限位与 `CreatorVersion=Unix`、校验 ELF/PE 头部、ZIP 路径安全、包内 Schema 摘要及 `release-assets.json` V1 清单。 |
| [build.ps1](./build.ps1) & [build.sh](./build.sh) | 支持 Windows 与 Linux 双端构建（默认目标 `windows/amd64`、`linux/amd64`、`linux/arm64`），对当前宿主目标自动执行 `--check` 与子进程端到端测试，并调用 `cmd/pack` 输出确定性多平台 ZIP 与 `dist/release-assets.json`。 |
| [main_test.go](./main_test.go) & [main_unix_test.go](./main_unix_test.go) | 适配跨平台可执行文件名与 `staging` 清单读取，并在 Linux/Unix 下增加 `SIGTERM` 优雅停机与进程组隔离测试（`TestManagedSubprocessSIGTERM`）。 |

---

## 4. 本地测试覆盖与验证记录（夹具环境，非真实宿主）

> **测试边界声明**：本节全部测试均在本地隔离环境下运行，对端 Google Drive / OAuth 端点为本地 `httptest.Server` 替身，宿主 mTLS 控制面与 `HostOAuth` 回调由本地夹具（`plugintransport.CallbackServer` / `ServerSession`）扮演；**尚未覆盖真实 `lumichera_service` 宿主进程、真实宿主配置（`app.toml` / `/storage/*` API）与真实 Google Drive 测试账号**。

### 4.1 测试用例覆盖

- [fake_test.go](./internal/googledrive/fake_test.go) & [drive_test.go](./internal/googledrive/drive_test.go)：空对象、小对象 `multipart/related`、特殊字符 key（含 `./`、`.`、引号、反斜杠、中文）、`PATCH` 覆盖、未知长度普通 `Put`、重复删除、206/200/416 区间读、`308` 部分确认与尾段未完成拒绝、重复段、跨实例续传、`499`/`410`/`404`/`204` 取消、多级 `Root` 与 12 并发同目录创建归属稳定、未知长度暂存取消清理、`Materialize` 幂等清理、配置 `FieldError` 及哨兵密钥脱敏验证。
- [memory_budget_test.go](./internal/googledrive/memory_budget_test.go)：并发上传预算阻塞/取消释放，以及通过 gRPC 256 KiB 分帧上传 **24 MiB（> 20 MiB）** 单片 `UploadRange` 并回读与验证预算归零。
- [oauth_writeback_test.go](./internal/googledrive/oauth_writeback_test.go)：**使用真实 mTLS 回调传输的本地宿主夹具测试**（基于 `plugintransport.CallbackServer` 与 `ServerSession`，非真实宿主进程），验证先落盘再发布、瞬时失败复用同一 `update_id` 重试、明确拒绝不重试且不发布、候选实例即使传入刷新材料也不触发刷新、候选有效令牌只读探测、租约端点不符拒绝（`INVALID_ARGUMENT` + `BEFORE_DRIVER`）、临时实例携租约拒绝、同代同版本不同动作返回 `CONFLICT`、以及 `clear` 后返回 `PENDING_AUTH`。
- [oauth_provider_test.go](./internal/googledrive/oauth_provider_test.go)：`client_id` / `client_secret` 缺失 `FieldError` 与 OAuth 错误正文脱敏。
- [plugin_grpc_server_test.go](./internal/sdk/core/storage/plugin_grpc_server_test.go)：SDK 协议回归（空对象首帧 `Put`/`Get`、零字节与部分短发、超长发送、重复首帧的 `INVALID_ARGUMENT` + `AFTER_DRIVER` + `SideEffectUncertain=true`、4 MiB 单消息上限 vs 256 KiB 分帧 6 MiB 写入、`UploadRange` 实例策略上限与 1 GiB 硬上限、Schema 强制校验及 `sanitizeWireMessage` 脱敏）。
- [main_test.go](./main_test.go)：已打包 EXE 真实子进程测试（配合本地 mTLS 宿主夹具与本地假 Drive/OAuth），覆盖 `--check`、`PluginControl.Describe`、无效会话令牌拒绝（`Unauthenticated`）、使用真实 mTLS 回调传输的本地宿主夹具 `HostOAuth.PersistToken` 写回、双实例独立 Root 同 key 隔离、`StreamPutter`/`FragmentUploader`、同名 `testconfig` 候选 TTL 到期不干扰线上实例、`CloseInstance` 幂等与关闭后 `INSTANCE_NOT_FOUND` + `BEFORE_DRIVER`、跨子进程重启续传同一 `uploadURL`、退出码 `2` 与 `1`、stdin 关闭触发优雅退出及 `Shutdown(force=true)` 强制停机。

### 4.2 本地执行命令与结果

| 验证命令 | 结果 | 说明 |
| --- | --- | --- |
| `.\build.ps1`（两次独立构建，重建前清空 `dist/`） | **PASS**（exit 0，双次构建全部产物逐字节一致，`REPRO_MISMATCH=0`） | 通过 `internal/...`、`cmd/pack` 与 Windows 真实子进程测试，生成并校验 `windows/amd64`、`linux/amd64`、`linux/arm64` 三个 ZIP 及 `release-assets.json`。 |
| `go test -mod=vendor -race -count=1 ./internal/googledrive ./internal/sdk/core/storage ./cmd/pack` | **PASS**（exit 0） | 无数据竞争。 |
| Linux 测试交叉编译（`GOOS=linux GOARCH=amd64/arm64 go test -mod=vendor -c`） | **PASS**（exit 0） | 含 `main_unix_test.go`（`SIGTERM` 与 Unix 进程组测试）与 `cmd/pack` 均通过 Linux `amd64`/`arm64` 编译校验；真机 Linux 进程运行仍待 `G-03` 实测。 |
| `go version -m`（三目标二进制） | **PASS** | 三个目标均满足 `CGO_ENABLED=0`、`-trimpath=true` 及对应 `GOOS`/`GOARCH`。 |

---

## 5. 候选制品完整性摘要与重复构建核对

> **摘要语义说明**：下表 SHA-256 为当前候选制品的**完整性摘要**（用于确认文件未被篡改）。在相同源码输入（[repro/source-manifest.sha256](./repro/source-manifest.sha256)）与 §2.2 相同本地工具链下，已通过两次独立构建验证 `EXE` 与 `ZIP` 的 SHA-256 逐字节一致（`REPRO_BUILD=MATCH`）；跨机器/跨版本工具链重建仍依赖一致的 Go、.NET 压缩实现与源码快照。

| 候选制品 / 配套文件 | 大小（字节） | 编码 / 结构校验 | 完整性摘要（SHA-256） |
| --- | --- | --- | --- |
| [lumichera_storage_googledrive-1.0.0-windows-amd64.zip](./dist/lumichera_storage_googledrive-1.0.0-windows-amd64.zip) | `5,381,536` | 根目录仅含 `config.schema.json`、`manifest.json`（`windows`/`amd64`）、`storage-plugin-googledrive.exe`，固定时间戳，包内 Schema 摘要一致 | `696c3a6d6c4e5fd3592c191061ede71c7d050e0d9734c6e103701decb04c3690` |
| [lumichera_storage_googledrive-1.0.0-linux-amd64.zip](./dist/lumichera_storage_googledrive-1.0.0-linux-amd64.zip) | `5,224,332` | 根目录仅含 `config.schema.json`、`manifest.json`（`linux`/`amd64`）、`storage-plugin-googledrive`（ELF、`0755`、`CreatorVersion=Unix`），固定时间戳，包内 Schema 摘要一致 | `6346adfba77632a864c157da8ad88e565756f7e931216761f4c3dfc40dc33026` |
| [lumichera_storage_googledrive-1.0.0-linux-arm64.zip](./dist/lumichera_storage_googledrive-1.0.0-linux-arm64.zip) | `4,749,469` | 根目录仅含 `config.schema.json`、`manifest.json`（`linux`/`arm64`）、`storage-plugin-googledrive`（ELF、`0755`、`CreatorVersion=Unix`），固定时间戳，包内 Schema 摘要一致 | `63ae4bdecc5e9ffb7bb445c2d54e692d2da3d423c7b36ed39d7d75aa5a56db77` |
| `dist/staging/windows-amd64/storage-plugin-googledrive.exe` | — | `windows/amd64`、`CGO_ENABLED=0`、`-trimpath=true`、`--check` 返回 0 | `f97376dc281a39c560752e0b572224930edc2c99b194d8c95096023cd04a210f` |
| `dist/staging/linux-amd64/storage-plugin-googledrive` | — | `linux/amd64`、`CGO_ENABLED=0`、`-trimpath=true`、ELF 可执行文件 | `788be3e35c2e0c041c8843acc73ccfb0c643e22078ef0293f705df32ab6d1115` |
| `dist/staging/linux-arm64/storage-plugin-googledrive` | — | `linux/arm64`、`CGO_ENABLED=0`、`-trimpath=true`、ELF 可执行文件 | `2630bc43e4c3ef1d0ee0e6b8e098508c49c8331ac13bcefa7961d8f545a5ce42` |
| [config.schema.json](./config.schema.json) | `3,964` | UTF-8 无 BOM、LF、与编译期内嵌及全部 ZIP 内字节完全一致 | `5823ca0e51395486da40196520c2f92dbe3fb50b89d7af4aa73ef585115ee1cd` |
| [release-assets.json](./dist/release-assets.json) | `639` | UTF-8 无 BOM、LF，V1 格式，声明 `windows/amd64`、`linux/amd64`、`linux/arm64`（`min_service_version: "1.5.0"`、`max_service_version: ""`） | `a8ed1a830abab7d8894f5d5ad83e922abfd857439bc7e3332afa227dae18bf30` |

> 历史记录：审阅前基线 ZIP SHA-256 为 `a8a6359647758ee018de6fae2899b942a01c82bbc8a3d1e7e9f793e6e8db683c`；首次对齐构建（未固定 ZIP 时间戳）ZIP SHA-256 为 `33500863b2e184ff0908a9f2a98aece7b06aea97fe895d709602492e278028be`；本次固定 ZIP 条目顺序与时间戳后最终候选 ZIP SHA-256 为 `b1d5b40882f4f127cf2729c68055a5f05fa535b6152714b16163b82c5452c83d`（EXE 字节未变）。

---

## 6. 外部验收与发布闸门记录表（Release Gate）

> **发布退出条件（硬闸门）**：以下 `G-01` 至 `G-06` 均为正式发布**必需（Required）**项。任一闸门未达到 `PASS`、缺少可追溯证据、或所验收候选 ZIP SHA-256 与实际发布附件不一致时，本版本严格保持 **Local Candidate** 状态，不得标记为完成官方目录验收或提交正式签名发布。若 `G-01` 更新了 `manifest.json`（如 `homepage`），必须重新运行 `.\build.ps1` 并刷新本表中的候选 ZIP SHA-256 与源码 `commit_sha`。

| 闸门 | 验收项目 | 必需 | 执行日期 | 工具 / 环境基线（不含凭据） | 候选 ZIP SHA-256 | 状态 | 证据位置（日志 / 截图 / PR / Run） | 失败处置与复测结果 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `G-01` | 独立插件 Git 仓库入库与 `manifest.json` `homepage` 最终确认（变更后重构建复核 ZIP、`release-assets.json` 与 `source-manifest.sha256`） | 是 | _待执行_ | 目标仓库：`TBD`；源码 `commit_sha`：`TBD`；当前 `homepage` 仍指向 `lumichera_service` | `b1d5b408...`（如变更清单须重算） | `PENDING` | _待补充_ | _无_ |
| `G-02` | `lumichera_plugins_control` 静态验包：`inspect --os windows`、`inspect --os linux`（`amd64`/`arm64`）与 `verify-release --plugin-id lumichera_storage_googledrive --tag v1.0.0 --no-prerelease` | 是 | _待执行_ | Control CLI 固定提交：`34221bda67cca3add57b5dafe0b6e2ca7d696b0d` | win:`696c3a6d...` / lin-amd64:`6346adfb...` / lin-arm64:`63ae4bde...` | `PENDING` | _待补充（CLI 完整输出日志）_ | _无_ |
| `G-03` | 真实 `windows/amd64` 与 Linux（`linux/amd64` / `linux/arm64`）宿主接入验收：Linux 端运行 `./build.sh`（覆盖 `--check`、`SIGTERM` 与进程组回收）、解包至 `<app_dir>/expand/lumichera_storage_googledrive/`、重启扫描、手动启用 `ready`、`/storage/support` & `/storage/schema`（`ETag`/304/摘要漂移拒绝）、mTLS 正反向校验 | 是 | _待执行_ | 目标宿主版本：`TBD`（>= `1.5.0`）；宿主源码修订：`TBD`；平台：`windows/amd64`、`linux/amd64`、`linux/arm64` | 同上 | `PENDING` | _待补充（宿主日志、API 响应与截图）_ | _无_ |
| `G-04` | 真实宿主 + 隔离 Google Drive 测试账号端到端验收：`testconfig`、保存绑定、四维 `Diagnostics`、真实 OAuth 授权与回写、空/小/特殊字符/大文件续传、位置契约换绑与回滚、宿主重启恢复、插件升级回滚与进程离线副本行为 | 是 | _待执行_ | 目标宿主版本：`TBD`；隔离 Google Drive 测试账号标识：`TBD`（禁止记录凭据） | `b1d5b408...` | `PENDING` | _待补充（测试记录、回读校验与宿主日志）_ | _无_ |
| `G-05` | Registry 首次登记与 GitHub Release 审核：提交 `registry/plugins/lumichera_storage_googledrive.yaml` 并递增 `catalog_revision`、上传同版 ZIP + `release-assets.json`、候选 PR 校验日志明确通过真实 `asset_id` 与 `download_url` 核验（无降级/跳过告警） | 是 | _待执行_ | `lumichera_plugin_registry` 基线：`origin/main`；Release Tag：`v1.0.0`（非 Draft、非 Pre-release） | `b1d5b408...` | `PENDING` | _待补充（登记 PR、Release URL、候选 PR 审核日志）_ | _无_ |
| `G-06` | 受保护环境 TUF 签名发布与终端安装/撤销验收：`sign-publish` 上线、商店刷新、按版本与摘要安装、显式启用、绑定读写、撤销规则阻止安装/启用且宿主重启后仍保持阻断 | 是 | _待执行_ | `sign-publish` Run ID：`TBD`；验证宿主版本与平台：`TBD` | `b1d5b408...` | `PENDING` | _待补充（`sign-publish` Run、在线验签日志、安装与撤销验证日志）_ | _无_ |

### 外部命令参考（供执行 `G-02` 使用）

在检出提交 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d` 的 `lumichera_plugins_control` 仓库根目录运行：

```powershell
python -m app.cli inspect <path>\dist\lumichera_storage_googledrive-1.0.0-windows-amd64.zip --os windows
python -m app.cli inspect <path>\dist\lumichera_storage_googledrive-1.0.0-linux-amd64.zip --os linux
python -m app.cli inspect <path>\dist\lumichera_storage_googledrive-1.0.0-linux-arm64.zip --os linux
python -m app.cli verify-release --plugin-id lumichera_storage_googledrive --release-assets <path>\dist\release-assets.json --tag v1.0.0 --no-prerelease
```
