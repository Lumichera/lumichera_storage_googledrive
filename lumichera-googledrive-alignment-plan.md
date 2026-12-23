# Lumichera Google Drive 存储插件对齐计划

审查日期为 2026-12-23（已同步多平台支持与第 3 次复审更新）。规范基线是用户提供的指南，本地该文件最后一次提交为 `7be8e5f8e581e6c8b449b794a0998527df073249`，日期为 2026-12-23。主要采用指南 §2–3、§5–8、附录 A 和 A-2.3。项目当前插件 ID 为 `lumichera_storage_googledrive`，独立代码仓库为 `https://github.com/Lumichera/lumichera_storage_googledrive`，驱动类型为 `googledrive`，清单版本为 `1.0.0`，目标平台为 `windows/amd64`、`linux/amd64`、`linux/arm64`，声明的最低宿主版本为 `1.5.0`。 [插件开发与调试指南](file:///F:/git/lumichera_plugin_registry/docs/lumichera-plugin-development-debugging-guide.md) · [manifest.json](./manifest.json)

## 1. 范围与当前结论

现有插件已采用 Managed Storage v1，并已完成本地代码对齐与多平台（`windows/amd64`、`linux/amd64`、`linux/arm64`）构建打包支持。计划范围覆盖上述三个目标平台的制品构建、静态验包、真实宿主接入、真实 Google Drive / OAuth 端到端验收以及官方目录发布附件交付。外部 HTTP 插件接入、macOS/其他未声明平台与 Shared Drive 功能扩展均在范围外。

| 检查项 | 当前状态与证据 |
| --- | --- |
| 清单与启动入口 | 静态对齐。`Storage`、`managed`、两个字符串版本 `"1"`、单一 `storage_type`、`grpc/1/mtls`、启动参数、`--check`、必需文件和自动启动均已声明；无旧启动参数及 `health.path`。根目录 [manifest.json](./manifest.json) 作为多平台模板声明 `os: ["windows", "linux"]`、`arch: ["amd64", "arm64"]` 与独立仓库 `homepage`；打包器 [cmd/pack/main.go](./cmd/pack/main.go) 为每个目标包生成精确单平台 `manifest.json`（Windows 为 `.exe`，Linux 为无后缀）。进程入口调用仓库自带的 `RunManagedPlugin`。 [manifest.json](./manifest.json) · [main.go](./main.go) |
| 配置 Schema | 本地验证通过。文件为 UTF-8 无 BOM、LF、3,964 字节。清单列入必需文件，入口嵌入同一文件，三份平台 ZIP 内的 Schema 与工作区字节完全一致，Windows 已打包二进制的 `GetCapabilities` 摘要校验通过（Linux 真机 `GetCapabilities` 待 `G-03` 实测）。`client_secret` 为 `secret`，六个令牌字段为 `managed: "oauth"`，`root` 声明为 `prefix`。宿主 Catalog 和 Schema API 仍待三平台验收。 [config.schema.json](./config.schema.json) · [main_test.go](./main_test.go) |
| 实例与能力 | 代码为每次构建创建实例独立的路径缓存和令牌状态，`LocalPath=false`。实现 `StreamPutter` 和 `FragmentUploader`，声明的默认分片为 2 MiB，按 256 KiB 对齐，续传凭证采用远端会话 URL。`./` 和 `.` 路径段已清理，`Stat` 保留原始逻辑 key。 [config.go](./internal/googledrive/config.go) · [drive.go](./internal/googledrive/drive.go) · [path.go](./internal/googledrive/path.go) · [resume.go](./internal/googledrive/resume.go) |
| 本地运行 | `go test -mod=vendor -count=1 ./...`、`go test -mod=vendor -race -count=1 ./internal/googledrive ./internal/sdk/core/storage ./cmd/pack` 与 `.\build.ps1` 内置的 Windows 已打包二进制真实子进程测试全部通过；Linux `amd64`/`arm64` 测试包（含 [main_unix_test.go](./main_unix_test.go) 中的 `SIGTERM` 优雅停机与进程组隔离测试）交叉编译通过。测试覆盖自检、启动帧、`Describe`、mTLS、健康、能力和 Schema 摘要、OAuth Provider RPC、使用真实 mTLS 回调传输的本地宿主夹具 `HostOAuth.PersistToken` 写回、双实例独立 Root、候选 TTL、跨进程续传、退出码 `1`/`2`、stdin 关闭与优雅/强制停机。以上测试中的宿主回调、Drive 和 OAuth 均使用本地夹具/替身，非真实 `lumichera_service` 宿主进程、真实 Linux 真机运行或真实 Google Drive 账号。 [main_test.go](./main_test.go) · [main_unix_test.go](./main_unix_test.go) · [plugin_e2e_test.go](./internal/googledrive/plugin_e2e_test.go) · [oauth_writeback_test.go](./internal/googledrive/oauth_writeback_test.go) · [plugin_grpc_server_test.go](./internal/sdk/core/storage/plugin_grpc_server_test.go) |
| 当前制品 | `dist` 中已通过 Go 标准库 `archive/zip`（[cmd/pack/main.go](./cmd/pack/main.go)）在固定提交 `990fb14026449e9ff3168cdfba34dd0406bd42fb` 干净工作树构建并校验 `windows/amd64`、`linux/amd64`、`linux/arm64` 三份确定性 ZIP（固定条目顺序与 UTC 时间戳，Linux 二进制写入 `CreatorVersion=Unix` 与 `0755` 权限位，双次独立干净构建逐字节一致 `REPRO_MISMATCH=0`）与同目录 V1 `release-assets.json`（UTF-8 无 BOM、LF，639 字节）。三份二进制构建信息均显示 `CGO_ENABLED=0`、`-trimpath=true`、`vcs.revision=990fb14026449e9ff3168cdfba34dd0406bd42fb`、`vcs.modified=false`。源码输入清单与 SDK 补丁已保存于 `repro/`。 [build.ps1](./build.ps1) · [build.sh](./build.sh) · [release-assets.json](./dist/release-assets.json) · [实施记录](./lumichera-googledrive-alignment-implementation-record.md) |

当前三平台候选制品完整性摘要（2026-12-23，固定提交 `990fb14026449e9ff3168cdfba34dd0406bd42fb` 干净工作树 `.\build.ps1` 两次独立构建比对一致，`REPRO_MISMATCH=0`，`vcs.modified=false`）：
- `windows/amd64` ZIP SHA-256：`a5933d23bf04bb60ace0dbeef860c44952bedd9d232934b64fa9a3f6b782edc5`（`5,381,667` 字节；二进制 `5d75c72f03f27b53c08a6849944eec6932daa8e541afeacfae7e994a26960261`）
- `linux/amd64` ZIP SHA-256：`fe8363fb33c2299c73bcf268a89f535d163706202160f1ac298bb5a0cfcbd3e9`（`5,224,475` 字节；二进制 `bb6f6b9db4d3e9fadfee4f9d5626acea10d47a36d27d35036b7d35067d769ce5`）
- `linux/arm64` ZIP SHA-256：`6c222bdc829e6c6e6348d7b11ef72478513012ffa3d266047b595dff93d3d382`（`4,750,110` 字节；二进制 `e70b265d7b75b4f527f26a8cbf07b8d2b1767ff3561b77d3897545084bed8c08`）
- `config.schema.json` SHA-256：`5823ca0e51395486da40196520c2f92dbe3fb50b89d7af4aa73ef585115ee1cd`（`3,964` 字节，UTF-8 无 BOM、LF）
- `release-assets.json` SHA-256：`a8ed1a830abab7d8894f5d5ad83e922abfd857439bc7e3332afa227dae18bf30`（`639` 字节，UTF-8 无 BOM、LF）
- 构建输入源码清单 [repro/source-manifest.sha256](./repro/source-manifest.sha256) SHA-256：`62411049e6f8c18a8faa3b36c9de784e406a4a950a5745cda435ee57b4a82d02`（**1,156** 个文件）

## 2. 已确认的差距与处理计划

| 优先级 | 现状 | 对齐动作与验收 |
| --- | --- | --- |
| P0 · 小对象上传与 `PutStream`（A §6.1、§11） | 小对象路径原使用 `multipart/form-data`、Go `%q` 拼装 JSON 并整包缓存在 `bytes.Buffer`。 [upload.go](./internal/googledrive/upload.go) · [fake_test.go](./internal/googledrive/fake_test.go) | 已改为 `multipart/related` + `json.Marshal` 流式上传、精确 `Content-Length` 与 `ErrInvalidRequest` 包装；本地模拟后端校验通过，待真实 Drive 回读核对。 |
| P0 · 区间读取与续传成功判定（A §6.1、§6.3、§9.5） | 原实现未校验 206 `Content-Range`、未处理 200 回退与 416，且忽略 `308` 部分确认及 `499`/`410` 取消。 [drive.go](./internal/googledrive/drive.go) · [resume.go](./internal/googledrive/resume.go) | 已补齐 206/200/416 区间读、`308` 部分确认续发与尾段拒绝、`499`/`410` 幂等取消及跨进程续传；待真实 Drive 核对最终大小与内容。 |
| P0 · 错误详情与脱敏（A §7、§9、§10） | 原实现存在裸响应正文、`*url.Error` 泄露、无超时 OAuth 客户端与缺少 `FieldError` 问题。 [client.go](./internal/googledrive/client.go) · [refresh.go](./internal/googledrive/refresh.go) · [oauth_provider.go](./internal/googledrive/oauth_provider.go) | 已统一脱敏与状态码分类（含 `remote.ErrUnreachable`）、补齐独立带超时客户端与全字段 `FieldError`；待宿主 `400 InvalidSetting` 与脱敏实测。 |
| P0 · OAuth 回写及候选隔离（A §4.4、§6.5、§10） | 需确保候选实例禁止刷新与写回、`clear` 后纵深返回 `PENDING_AUTH`、写回遵循先落盘后发布。 [main.go](./main.go) · [refresh.go](./internal/googledrive/refresh.go) · [oauth_writeback_test.go](./internal/googledrive/oauth_writeback_test.go) | 已在托管入口显式隔离 `ephemeral=true` 并补齐 `PENDING_AUTH`；已通过本地 mTLS 宿主夹具验证，待真实宿主与真实 Google Drive OAuth 验收。 |
| P1 · 并发、内存与取消（A §1.3、§8.3、§11） | 原实现未对并发上传缓冲做字节级计量、缺少同目录 singleflight 与多级 `Root` 解析。 [memory_budget.go](./internal/googledrive/memory_budget.go) · [path.go](./internal/googledrive/path.go) · [plugin_grpc_server.go](./internal/sdk/core/storage/plugin_grpc_server.go) | 已补齐 `uploadMemoryBudget`、`UploadMemoryBudgeter`、目录 singleflight、多级 `Root`、上下文中断与连接释放，并通过 >20 MiB 分片与 `-race` 测试。 |
| P1 · 位置契约与存量设置（A §2.3、§12.5） | 保留 `Settings.root` 覆盖、`drive_id` / `root_folder_id` 及其别名守卫语义。 [config.schema.json](./config.schema.json) · [config.go](./internal/googledrive/config.go) | 在真实宿主按平台矩阵验证仅顶层 `Root`、`Settings.root` 覆盖、两者为空与存量守卫变化，确认换绑/回滚失败时原绑定与数据可用。 |
| P1 · 多平台构建、发布附件与目录登记（指南 §6、§8，A §12） | 已建立独立仓库 `Lumichera/lumichera_storage_googledrive`，补齐 `cmd/pack`、`build.ps1`、`build.sh` 与三平台 V1 `release-assets.json`，并将 `homepage` 指向独立仓库。 [cmd/pack/main.go](./cmd/pack/main.go) · [build.ps1](./build.ps1) · [build.sh](./build.sh) | 提交封板并在干净工作树重构建后，用固定提交 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d` 的 `lumichera_plugins_control` 分别对 `windows/amd64`、`linux/amd64`、`linux/arm64` 执行 `inspect` 与整版 `verify-release`，再走 Registry 首次登记并递增 `catalog_revision`。 |

SDK 复查采用逐文件对照。对本地宿主工作树统一换行及导入路径后，项目的传输代码、Schema 解析器及已有 proto/生成代码一致。主要差异是本项目的流式短读及 `Stage` 加固、`UploadMemoryBudgeter`、凭据脱敏兜底与 OAuth Provider `PluginStatusError`，以及与本地宿主对齐的 Schema 强制校验。完整补丁保存于 [repro/sdk-local-changes.patch](./repro/sdk-local-changes.patch)。 [SDK README](./internal/sdk/README.md)

## 3. 实施顺序与退出条件

### 阶段一 · 固定宿主、仓库提交与 SDK 基线

- [ ] 确定目标 `windows/amd64`、`linux/amd64`、`linux/arm64` 宿主的源码修订、构建版本及 `app_dir`。用宿主解析器验证三平台清单与 Schema，实测声明的 `1.5.0` 门槛能否接受现有位置契约字段。（独立仓库 `homepage` 与干净树封板构建 `G-01` 已在提交 `990fb14026449e9ff3168cdfba34dd0406bd42fb` 完成，`vcs.modified=false`。）
- [x] 已记录 SDK 保留差异与补丁，完成流式短读/超长/重复首帧/空对象首帧、`Stage`、4 MiB 单消息与 256 KiB 分帧、Schema 强制校验及 `sanitizeWireMessage` 回归；已在 [.gitattributes](./.gitattributes) 中固定 `config.schema.json`、`manifest.json` 与 `build.sh` 的 LF 换行，[cmd/pack/main.go](./cmd/pack/main.go) 校验所有平台包内 Schema 原始字节摘要与 Unix `0755` 权限位。

### 阶段二 · 修正驱动行为并补齐跨平台进程用例

- [x] 已完成小对象 `multipart/related` 流式上传、206/200/416 区间下载、续传完成与部分确认判定、错误分类与脱敏，以及并发上传缓冲预算、同目录并发创建协调、多级 `Root` 解析、取消清理与连接释放。
- [x] 已扩展跨平台真实子进程用例（[main_test.go](./main_test.go) 与 [main_unix_test.go](./main_unix_test.go)），覆盖 `Describe`、多实例隔离、可选能力位、退出码 `1`/`2`、无效令牌拒绝、stdin 关闭、`Shutdown(force=true)` 以及 Linux/Unix 下的 `SIGTERM` 优雅停机与进程组隔离。
- [x] 已通过**使用真实 mTLS 回调传输的本地宿主夹具测试**验证候选隔离与 TTL、同名 `testconfig` 保留线上实例、租约端点校验、瞬时重试复用 `update_id`、明确拒绝不重试、同代同版本不同动作冲突、清除后 `pending_auth`、乱序推送及重启续传。
- [x] 本地退出条件达成：`go test -mod=vendor -count=1 ./...` 通过，`go test -mod=vendor -race -count=1 ./internal/googledrive ./internal/sdk/core/storage ./cmd/pack` 通过，Linux `amd64`/`arm64` 测试交叉编译通过。

### 阶段三 · 多平台构建、验包与真实宿主联调

- [x] 已用 [build.ps1](./build.ps1) + [cmd/pack/main.go](./cmd/pack/main.go) 构建并校验三平台待验收制品（三份 ZIP 与同目录 V1 `release-assets.json`），完成双次干净构建确定性验证（`REPRO_MISMATCH=0`）。
- [ ] **静态验包（`G-02`）**：在固定提交 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d` 的 `lumichera_plugins_control` 仓库根目录，依次执行：
  - `python -m app.cli inspect .\dist\lumichera_storage_googledrive-1.0.0-windows-amd64.zip --os windows`
  - `python -m app.cli inspect .\dist\lumichera_storage_googledrive-1.0.0-linux-amd64.zip --os linux`
  - `python -m app.cli inspect .\dist\lumichera_storage_googledrive-1.0.0-linux-arm64.zip --os linux`
  - `python -m app.cli verify-release --plugin-id lumichera_storage_googledrive --release-assets .\dist\release-assets.json --tag v1.0.0 --no-prerelease`
- [ ] **三平台真实宿主接入（`G-03`）**：在 `linux/amd64` 与 `linux/arm64` 真机运行 `./build.sh`（覆盖 `--check`、`SIGTERM` 与进程组回收）；在 `windows/amd64`、`linux/amd64`、`linux/arm64` 三个目标平台分别将对应 ZIP 解包到 `<app_dir>/expand/lumichera_storage_googledrive/`，重启目标宿主，确认扫描导入并手动启用后进入 `ready`，核对 `/storage/support`、`/storage/schema`（`ETag`/304/摘要漂移拒绝）与 mTLS 正反向校验。
- [ ] **真实 Google Drive / OAuth 端到端验收（`G-04`）**：按[实施记录 §6.1](./lumichera-googledrive-alignment-implementation-record.md#61-g-04-真实-google-drive-验收平台覆盖矩阵与通过标准) 平台矩阵执行——`windows/amd64` 与 `linux/amd64` 执行完整全项（`testconfig`、保存绑定、四维 `Diagnostics`、真实 OAuth 授权/刷新/写回/清除、空/小/特殊字符/大文件 >20 MiB 续传、位置契约换绑与回滚、宿主重启恢复、插件升级回滚与进程离线副本行为）；`linux/arm64` 执行架构回归集（`testconfig`、保存绑定、四维 `Diagnostics`、上传/下载/删除回读与断点续传一次）。

### 阶段四 · Registry 发布与安装验收

- [ ] **登记与 Release 审核（`G-05`）**：在 `lumichera_plugin_registry` 提交 `registry/plugins/lumichera_storage_googledrive.yaml` 绑定 `Lumichera/lumichera_storage_googledrive` 并递增 `catalog_revision`；在独立仓库发布 `v1.0.0` 正式 Release 并上传三平台 ZIP + `release-assets.json`；候选 PR 审核日志确认全部三份附件的 `asset_id` 与 `download_url` 核验通过（无降级/跳过告警）。
- [ ] **签名发布与多平台终端安装/撤销验收（`G-06`）**：经 `sign-publish` 上线后，在 `windows/amd64` 与至少一个 Linux 目标宿主上验证商店刷新、按平台自动选包与摘要安装、显式启用、绑定读写、升级回滚，以及撤销规则阻止安装/启用且宿主重启后仍保持阻断。

### 3.1 多平台外部验收矩阵总览

| 目标平台 | `G-02` 静态验包 | `G-03` 真机自检与宿主启动 | `G-04` 真实 Drive / OAuth 验收 | `G-06` 商店安装与撤销 |
| --- | --- | --- | --- | --- |
| `windows/amd64` | `inspect --os windows` + `verify-release` | 宿主解包、扫描启用 `ready`、Schema/mTLS 校验 | **全项 E2E**（含 OAuth、大文件续传、换绑/回滚、升级/离线副本） | 必验 |
| `linux/amd64` | `inspect --os linux` + `verify-release` | `./build.sh`（`--check`/`SIGTERM`/进程组）+ 宿主解包、启用 `ready`、Schema/mTLS 校验 | **全项 E2E**（与 Windows 同口径全项） | 必验（与 arm64 二选一或全验） |
| `linux/arm64` | `inspect --os linux` + `verify-release` | `./build.sh`（`--check`/`SIGTERM`/进程组）+ 宿主解包、启用 `ready`、Schema/mTLS 校验 | **架构回归集**（`testconfig`、绑定、`Diagnostics`、读写删与续传一次） | 可选（若 `linux/amd64` 已验） |

本次执行已完成全部 P0/P1 本地代码对齐、Linux（`linux/amd64`、`linux/arm64`）多平台支持、独立仓库 `homepage` 封板与干净树构建（`G-01 PASS`，固定提交 `990fb14026449e9ff3168cdfba34dd0406bd42fb`、`vcs.modified=false`）及第 3 次复审意见闭环（详见 [实施记录与发布闸门表](./lumichera-googledrive-alignment-implementation-record.md)）。当前版本仍处于**本地候选（Local Candidate）**状态；须完成 `G-02`–`G-06` 全部外部验收并留存证据后，方可标记为正式验收完成。
