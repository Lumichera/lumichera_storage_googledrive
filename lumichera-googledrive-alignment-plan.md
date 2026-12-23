# Lumichera Google Drive 存储插件对齐计划

审查日期为 2026-12-23。规范基线是用户提供的指南，本地该文件最后一次提交为 `7be8e5f8e581e6c8b449b794a0998527df073249`，日期为 2026-12-23。主要采用指南 §2–3、§5–8、附录 A 和 A-2.3。项目当前插件 ID 为 `lumichera_storage_googledrive`，驱动类型为 `googledrive`，清单版本为 `1.0.0`，目标平台为 `windows/amd64`，声明的最低宿主版本为 `1.5.0`。 [插件开发与调试指南](file:///F:/git/lumichera_plugin_registry/docs/lumichera-plugin-development-debugging-guide.md) · [manifest.json](./manifest.json)

## 1. 范围与当前结论

现有插件已采用 Managed Storage v1。待完成的工作主要是修正 Google Drive 数据面的边界行为，补齐真实宿主和 OAuth 写回验收，并交付官方目录所需的发布附件。计划范围覆盖当前 Windows 制品及其宿主接入。外部 HTTP 插件接入、其他平台与 Shared Drive 功能扩展均在范围外。

| 检查项 | 当前状态与证据 |
| --- | --- |
| 清单与启动入口 | 静态对齐。`Storage`、`managed`、两个字符串版本 `"1"`、单一 `storage_type`、`grpc/1/mtls`、启动参数、`--check`、必需文件和自动启动均已声明。无旧启动参数及 `health.path`。进程入口调用仓库自带的 `RunManagedPlugin`。 [manifest.json](./manifest.json) · [main.go](./main.go) |
| 配置 Schema | 本地验证通过。文件为 UTF-8 无 BOM、LF、3,964 字节。清单列入必需文件，入口嵌入同一文件，现有 ZIP 内的 Schema 与工作区字节一致，已打包 EXE 的 `GetCapabilities` 摘要校验通过。`client_secret` 为 `secret`，六个令牌字段为 `managed: "oauth"`，`root` 声明为 `prefix`。宿主 Catalog 和 Schema API 仍待验收。 [config.schema.json](./config.schema.json) · [main_test.go](./main_test.go#L113) |
| 实例与能力 | 代码为每次构建创建实例独立的路径缓存和令牌状态，`LocalPath=false`。实现 `StreamPutter` 和 `FragmentUploader`，声明的默认分片为 2 MiB，按 256 KiB 对齐，续传凭证采用远端会话 URL。`./` 和 `.` 路径段已清理，`Stat` 保留原始逻辑 key。 [config.go](./internal/googledrive/config.go#L17) · [drive.go](./internal/googledrive/drive.go#L79) · [path.go](./internal/googledrive/path.go#L23) · [resume.go](./internal/googledrive/resume.go#L28) |
| 本地运行 | `go test -mod=vendor -count=1 ./...`、`go test -mod=vendor -race -count=1 ./internal/googledrive ./internal/sdk/core/storage` 与 `.\build.ps1` 内置的已打包 EXE 真实子进程测试全部通过，覆盖自检、启动帧、`Describe`、mTLS、健康、能力和 Schema 摘要、OAuth Provider RPC、使用真实 mTLS 回调传输的本地宿主夹具 `HostOAuth.PersistToken` 写回、双实例独立 Root、候选 TTL、跨进程续传、退出码 `1`/`2`、stdin 关闭与优雅/强制停机。以上测试中的宿主回调、Drive 和 OAuth 均使用本地夹具/替身，非真实 `lumichera_service` 宿主进程或真实 Google Drive 账号。 [main_test.go](./main_test.go) · [plugin_e2e_test.go](./internal/googledrive/plugin_e2e_test.go) · [oauth_writeback_test.go](./internal/googledrive/oauth_writeback_test.go) · [plugin_grpc_server_test.go](./internal/sdk/core/storage/plugin_grpc_server_test.go) |
| 当前制品 | `dist` 中已构建 `lumichera_storage_googledrive-1.0.0-windows-amd64.zip`（5,232,719 字节，固定条目顺序与 UTC 时间戳，双次独立构建逐字节一致）与同目录 V1 `release-assets.json`（UTF-8 无 BOM、LF，410 字节）。ZIP 根目录三项为清单、Schema 和 EXE，已校验路径安全与包内 Schema 原始字节摘要一致。EXE 构建信息显示 `CGO_ENABLED=0`、`windows/amd64` 和 `trimpath=true`。源码输入清单与 SDK 补丁已保存于 `repro/`。 [build.ps1](./build.ps1) · [release-assets.json](./dist/release-assets.json) · [实施记录](./lumichera-googledrive-alignment-implementation-record.md) |

当前候选制品完整性摘要（2026-12-23 `.\build.ps1` 确定性构建，同环境两次独立构建比对一致）：
- ZIP SHA-256：`b1d5b40882f4f127cf2729c68055a5f05fa535b6152714b16163b82c5452c83d`（大小 5,232,719 字节）
- EXE SHA-256：`f97376dc281a39c560752e0b572224930edc2c99b194d8c95096023cd04a210f`
- Schema SHA-256：`5823ca0e51395486da40196520c2f92dbe3fb50b89d7af4aa73ef585115ee1cd`（3,964 字节，UTF-8 无 BOM、LF）
- `release-assets.json` SHA-256：`f5f94fb48477478f30d2d356d8bcd96ea1062662e88849b5ccb5c00026666e48`（410 字节）
- 构建输入源码清单 [repro/source-manifest.sha256](./repro/source-manifest.sha256) SHA-256：`da198a0e60e3e060c46b4005f78909e76fd5d6d3641b100898a546c36947081c`（1,152 个文件）

（历史基线 ZIP SHA-256 为 `a8a6359647758ee018de6fae2899b942a01c82bbc8a3d1e7e9f793e6e8db683c`，已被本次对齐候选制品替换。）

## 2. 已确认的差距与处理计划

| 优先级 | 现状 | 对齐动作与验收 |
| --- | --- | --- |
| P0 · 小对象上传与 `PutStream`（A §6.1、§11） | 小对象路径使用 `uploadType=multipart`，但现有代码发送 `multipart/form-data`、用 Go `%q` 拼装元数据 JSON（非严格 RFC 8259 转义），并把完整载荷读入 `bytes.Buffer`。参数校验错误未包装 `storage.ErrInvalidRequest`。当前测试替身未实现 `POST/PATCH ?uploadType=multipart` 与 `PATCH ?uploadType=resumable`。 [upload.go](./internal/googledrive/upload.go#L46) · [fake_test.go](./internal/googledrive/fake_test.go#L48) | 按 Google Drive API 的 `multipart/related` 格式与 `json.Marshal` 组装元数据和媒体，按已知大小设置精确 `Content-Length`，并让 `Put`/`PutStream` 流式读取正文。非法 key/size/reader 映射为 `ErrInvalidRequest`。用模拟后端校验 MIME、JSON 元数据、覆盖写及正文，再用测试 Drive 对空文件、小文件、特殊字符文件名及覆盖写回读核对。 [Google Drive 上传文档](https://developers.google.com/workspace/drive/api/guides/manage-uploads#multipart) |
| P0 · 区间读取与续传成功判定（A §6.1、§6.3、§9.5） | `Get` 发出 `Range` 后会接受所有 2xx 并直接返回正文，后端忽略 Range 时会交出整对象，且未处理偏移越界或空文件区间读的 `416`。替身也没有实现 Range。`sessionUpload` 忽略 `PutFragmentRange` 返回的 `done` 与 `308` 部分确认，`AbortFragmentSession` 未兼容 Google Drive 取消续传返回的 `499`/`410`。 [drive.go](./internal/googledrive/drive.go#L219) · [fake_test.go](./internal/googledrive/fake_test.go#L207) · [upload.go](./internal/googledrive/upload.go#L114) · [resume.go](./internal/googledrive/resume.go#L139) | 校验 206 与 `Content-Range`，定义 200 回退（按 `offset` 跳过并限制 `length`）及 `416`/越界 EOF 行为。以远端 `200`/`201` 确认完成作为上传成功条件，覆盖 `308` 部分确认续发、重复段、尾段未完成拒绝、过期会话（`404`/`410`）、`499` 取消幂等与句柄或进程重建后继续同一会话。验收核对最终大小和内容。 |
| P0 · 错误详情与脱敏（A §7、§9、§10） | 多处错误拼入远端响应正文或包装含请求 URL（含续传会话 URL）的 `*url.Error`。`refreshAccessToken` 使用无超时的 `http.DefaultClient`。SDK 的消息整理仅修剪并限制长度，`plugin_oauth_provider.go` 直接透传裸错误。`classifyStatus` 除 404 外缺少权限、网关不可达等业务原因映射，`fragment_size`/`timeout`/`expires_in`/`acquired_at`/`root`/`client_id`/`client_secret` 校验缺少 `FieldError` 或 `ErrInvalidRequest`。 [client.go](./internal/googledrive/client.go#L74) · [resume.go](./internal/googledrive/resume.go#L72) · [oauth_provider.go](./internal/googledrive/oauth_provider.go#L113) · [refresh.go](./internal/googledrive/refresh.go#L124) · [plugin_protocol.go](./internal/sdk/core/storage/plugin_protocol.go#L326) | 对外返回脱敏摘要，禁止泄露响应正文、请求 URL 与凭据；保留取消与超时，分别映射 `401`/`403`、传输/网关不可达（`remote.ErrUnreachable`）、对象不存在及续传会话失效；OAuth 刷新使用带超时客户端。配置错误统一携带 `ErrInvalidRequest` 与对应 `Field`。用测试占位值检查日志、gRPC 主消息和 `PluginError` 详情，验证 `Reason`、`Stage`、`Field`、`SideEffectUncertain` 及宿主 `400 InvalidSetting`。 |
| P0 · OAuth 回写及候选隔离（A §4.4、§6.5、§10） | 正式入口使用 `NewPluginOAuthWriteback`，刷新代码先调用写回再更新内存。现有子进程测试只走 Provider RPC，现有令牌持久化测试走静态驱动回调。候选实例（`ephemeral=true`）正常由宿主过滤刷新令牌，但当前 builder 未显式禁用单独传入的刷新材料；`clear` 推送后返回裸 `ErrTokenUnavailable`，未兼顾 `ErrInstancePendingAuth` 纵深防御。 [main.go](./main.go#L36) · [main_test.go](./main_test.go#L94) · [token_test.go](./internal/googledrive/token_test.go#L18) · [refresh.go](./internal/googledrive/refresh.go#L89) | 在托管入口显式阻止候选刷新与写回，保留候选使用有效访问令牌的只读探测；`clear` 后返回同时包装 `storage.ErrInstancePendingAuth` 与 `ErrTokenUnavailable` 的错误。用真实宿主回调或会话测试夹具验证确认后才使用新令牌、瞬时失败复用 `update_id`、明确拒绝不重试、租约端点不符被拒、同代同版本不同动作返回冲突、清除后 `pending_auth` 及重启恢复。 |
| P1 · 并发、内存与取消（A §1.3、§8.3、§11） | `upload_memory_mb` 只在初始化时限制单片大小。并行 `UploadRange` 会各自累积整段，`sessionUpload` 也独立分配缓冲。目录缓存有锁，但 `ensureFolder` 查找再创建缺少同目录并发协调；`startParent` 把多级 `Root` 当作单个目录名处理。未知长度暂存与 `Materialize` 仅在 `io.Copy` 后检查上下文，`Driver.Close()` 未释放空闲连接。 [config.go](./internal/googledrive/config.go#L111) · [plugin_grpc_server.go](./internal/sdk/core/storage/plugin_grpc_server.go#L888) · [path.go](./internal/googledrive/path.go#L41) · [upload.go](./internal/googledrive/upload.go#L162) | 明确 `upload_memory_mb` 为单实例并发上传缓冲预算，在 `sessionUpload` 与 `UploadRange` 分配前计量并在结束或取消后立即释放。`ensureFolder` 增加同路径 singleflight 协调并支持多级 `Root` 逐级解析；暂存与 `Materialize` 接入上下文感知读取与幂等清理，`Close()` 释放实例独立 HTTP Transport 空闲连接。覆盖大于 20 MiB、不超过单片策略上限的有效上传。 |
| P1 · 位置契约与存量设置（A §2.3、§12.5） | `Settings.root` 优先于顶层 `Root`。`drive_id` 和 `root_folder_id` 及其别名作为宿主历史换绑守卫，驱动当前按个人网盘 `root` 启动解析。宿主把守卫参与位置比较，且要求位置签名有非空有效值。 [config.schema.json](./config.schema.json#L5) · [config.go](./internal/googledrive/config.go#L90) · [path.go](./internal/googledrive/path.go#L42) · [宿主 backend_location.go](../lumichera_service/src/service/storage/backend_location.go#L292) | 保留已有守卫和别名语义。按目标宿主验证仅顶层 `Root`、`Settings.root` 覆盖、两者为空和存量守卫值变化。验证普通实例授权及旧键兼容，确认换绑或回滚失败时原绑定和数据可用。 |
| P1 · 发布附件与目录登记（指南 §6、§8，A §12） | 脚本生成 ZIP 和摘要，未生成 V1 `release-assets.json`。本地 Registry 的 `registry/plugins` 中未发现 Google Drive 项。Registry 工作流已固定到支持 Storage 的 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d`。当前本地控制仓库 HEAD 为旧版 `29c323b`，本地也缺该固定提交对象。 [build.ps1](./build.ps1#L17) · [Registry 运维手册](file:///F:/git/lumichera_plugin_registry/docs/operations.md) | 构建阶段按清单生成同目录附件清单，记录 ZIP 文件名、`windows`、`amd64` 与最低宿主版本 `1.5.0`，无上限时省略 `max_service_version` 或写空字符串。用固定提交验包。若线上尚无登记，确认真实独立代码仓库后走 Registry 首次登记并递增 `catalog_revision`。 `homepage` 可在仓库地址确定后同步指向独立插件仓库。 |

SDK 复查采用逐文件对照。对本地宿主工作树统一换行及导入路径后，项目的传输代码、Schema 解析器及已有 proto/生成代码一致。主要差异是本项目的流式短读及 `Stage` 加固，以及本地宿主对 Managed Storage 强制要求 Schema，指南仍描述历史无 Schema 兼容。当前 Google Drive 已提供 Schema。实施时以将上线的宿主修订和行为为准，记录实际 SDK 来源，保留已验证的本地流式错误语义。宿主本地工作树包含未入库的插件相关文件，单独记录其实际验收构建，避免把 HEAD `d0efaf8` 当成这些文件的完整来源。 [SDK README](./internal/sdk/README.md) · [宿主清单约束](../lumichera_service/src/core/app/manifest.go#L532) · [宿主握手校验](../lumichera_service/src/core/storage/plugin_session_validate.go#L91)

## 3. 实施顺序与退出条件

### 阶段一 · 固定宿主与 SDK 基线

- [ ] 确定目标 `windows/amd64` 宿主的源码修订、构建版本及 `app_dir`。用宿主解析器验证当前清单与 Schema，实测声明的 `1.5.0` 门槛能否接受现有位置契约字段。最低版本只有在兼容证据变化时调整。
- [x] 记录 SDK 保留差异（已同步 `plugin_session_validate.go` 强制 Schema 校验，记录 `UploadMemoryBudgeter`、脱敏兜底与 OAuth Provider `PluginStatusError`），补上短发、超长、重复首帧、空对象首帧和 `Stage` 回归。分别验证 4 MiB 单消息上限、256 KiB 分帧与单次 `UploadRange` 的实例策略及 1 GiB 硬上限。已在 [.gitattributes](./.gitattributes) 中固定 Schema 的 LF 字节，[build.ps1](./build.ps1) 构建校验覆盖包内摘要和实际 EXE 上报摘要。

### 阶段二 · 修正驱动行为并补齐真实进程用例

- [x] 已完成小对象 `multipart/related` 流式上传、206/200/416 区间下载、续传完成与部分确认判定、错误分类与脱敏，以及并发上传缓冲预算、同目录并发创建协调、多级 `Root` 解析、取消清理与连接释放。已用本地假 Drive 验证空对象、未知长度普通 `Put`、`PutStream`、区间读、`./` 与特殊字符 key、重复删除及中途取消。
- [x] 已扩展真实子进程用例（[main_test.go](./main_test.go)），覆盖 `Describe` 身份及版本、`CreateInstance`、两个实例在独立 Root 写同一 key 互不影响、`CheckInstance`、`CloseInstance`、可选能力位和数据面。覆盖退出码 2、缺失/非法首帧退出码 1、有效与无效会话认证、运行中 stdin 关闭及强制停机。
- [x] 已通过**使用真实 mTLS 回调传输的本地宿主夹具测试**（基于 `plugintransport.CallbackServer` / `ServerSession`，非真实 `lumichera_service` 宿主进程）与子进程夹具验证候选隔离与 TTL、同名 `testconfig` 保留线上实例、租约端点校验、瞬时重试复用 `update_id`、明确拒绝不重试、同代同版本不同动作冲突、清除后 `pending_auth`、乱序推送及重启续传。对声明能力 `StreamPutter`、`FragmentUploader`（含 >20 MiB 分片）完成完整读写测试。
- [x] 退出条件达成：`go test -mod=vendor -count=1 ./...` 通过，`go test -mod=vendor -race -count=1 ./internal/googledrive ./internal/sdk/core/storage` 通过，长流和并发场景的退出及资源回收符合预期。

### 阶段三 · 构建、验包与宿主联调

- [x] 已用更新后的 [build.ps1](./build.ps1) 构建待验收制品（ZIP 与同目录 V1 `release-assets.json`），校验根目录三项、路径安全、Schema 字节与摘要、`--check` 退出码 0 及协议输出。待在固定提交 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d` 的 `lumichera_plugins_control` 仓库根目录运行 `python -m app.cli inspect` 与 `python -m app.cli verify-release --plugin-id lumichera_storage_googledrive --release-assets .\dist\release-assets.json --tag v1.0.0 --no-prerelease`。 [指南 §6.3](file:///F:/git/lumichera_plugin_registry/docs/lumichera-plugin-development-debugging-guide.md#sec-6-3)
- [ ] 将候选包解到 `<app_dir>/expand/lumichera_storage_googledrive/`，重启目标宿主，确认扫描导入并手动启用后进入 `ready`。通过 `/storage/support` 和 `/storage/schema` 核对 Catalog、磁盘 Schema、EXE 内嵌字节和握手摘要一致。验证 `ETag`、304 和隔离环境下的 Schema 摘要漂移拒绝。
- [ ] 先执行 `POST /storage/drivers/:name/testconfig`，再用 `PUT /storage/drivers/:name` 绑定 `Type=googledrive` 和 `PluginID=lumichera_storage_googledrive`，测试已保存实例并核对四维 `Diagnostics`。在隔离测试账号验证真实 OAuth、远端读写、续传、宿主重启恢复、插件升级与回滚，以及进程离线后的副本行为。记录宿主版本、插件版本、平台、ZIP 与 Schema 摘要，以及各项验收结果。

### 阶段四 · Registry 发布与安装验收

- [ ] 核实正式仓库与 Registry 登记状态，必要时提交登记并执行 Registry 的登记和修订检查。正式候选与 ZIP 及 `release-assets.json` 同版发布。若 `1.0.0` 已获批准，修复使用新版本，已批准附件保持原样。
- [ ] 候选审核确认实际 `asset_id` 与 `download_url` 核验通过。经签名发布后，验证商店刷新、按版本和摘要安装、显式启用、绑定读写、升级回滚及撤销后阻止安装或启用。阶段三和阶段四均通过后，才能将该候选标记为完成官方目录验收。 [Registry 运维手册](file:///F:/git/lumichera_plugin_registry/docs/operations.md)

本次执行已完成计划审阅修正、全部 P0/P1 本地代码对齐、SDK 与驱动/本地子进程夹具测试、确定性候选制品构建及源码输入清单/SDK 补丁留档（详见 [实施记录与发布闸门表](./lumichera-googledrive-alignment-implementation-record.md)）。当前版本处于**本地候选（Local Candidate）**状态；独立插件仓库与 `homepage` 确认（`G-01`）、固定提交 `34221bda` 的 `lumichera_plugins_control` 静态验包（`G-02`）、真实 Lumichera 宿主部署与隔离 Google Drive 测试账号联调（`G-03`/`G-04`）及线上 Registry 登记与 TUF 签名发布（`G-05`/`G-06`）须全部通过后，方可标记为正式验收完成。
