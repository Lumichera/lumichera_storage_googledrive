# 本地 SDK 快照

- 来源宿主：`lumichera_service`（工作区 `C:\Users\Mazel\OneDrive\lumichera_service`）
- 宿主版本：`1.5.0`
- 宿主源码修订：`d0efaf88bb57542250f035024adc14a1b4bdba30`（2026-12-10）
- 同步日期：2026-12-20

## 同步清单

- `core/storage/`：`plugin_errors.go`、`plugin_grpc_server.go`、`plugin_protocol.go`、`plugin_runner.go`、`plugin_server.go`、`plugin_session_validate.go`、`plugin_oauth_provider.go`、`registry.go`、`token.go` 及其余无实质差异文件；已同步配置 Schema 握手、`WireCodedError.Field` 映射，以及单值 `StorageType` / `Caps` / `OAuthProvider` 能力握手和 `TokenSnapshot.Extra`。
- `core/storageschema/`：仅保留纯解析与校验实现 `schema.go`（仅依赖 Go 标准库），未引入宿主内置驱动 Schema，避免与根目录 `config.schema.json` 形成双源。
- `core/plugintransport/`、`core/remote/`、`proto/`、`utils/proc/`：与宿主一致（仅本地化导入路径）；`HostSessionConfig` 使用 `ExpectedStorageType`。
- 本地 `internal/plugintest/plugintest.go` 为测试替身扩展，透传 `ConfigSchemaRaw`。
- 本地协议加固：`plugin_grpc_server.go` 的 `putObjectReader` / `uploadPartReader` 在客户端提前结束且字节数少于声明长度时直接返回 `ErrInvalidRequest`，使流式短发按 `INVALID_ARGUMENT` 分类并保留副作用语义；有对应插件协议测试覆盖。
- 本地协议加固（2026-12-19）：驱动已调用后，即使尚未交付字节（零字节短发或正文前重复 header），reader 产生的流帧违约也标记 `ErrPostCommit` + `ErrSideEffectUncertain`，按 `AFTER_DRIVER` + `side_effect_uncertain=true` 保守返回；宿主 1.5.0 快照在该零字节分支仅按 `count > 0` 判定。
- 本地安全与内存预算加固（2026-12-23）：
  - `plugin_session_validate.go` 已与本地宿主工作树对齐，强制要求 `config_schema_version > 0`；
  - `plugin_grpc_server.go` 新增可选内部接口 `UploadMemoryBudgeter`，使 `UploadRange` 在累积整段内存前纳入驱动实例上传缓冲预算并在结束或取消后释放；
  - `plugin_protocol.go` 的 `sanitizeWireMessage` 增加 Bearer 与常见凭据键值脱敏兜底；
  - `plugin_oauth_provider.go` 服务端统一经 `PluginStatusError` 返回带 `PluginError` 详情与 `Field` 定位的状态错误；
  - 新增本地协议回归测试 `core/storage/plugin_grpc_server_test.go`。

## 本地差异补丁与文件完整性摘要（2026-12-23）

完整差异补丁保存于 [repro/sdk-local-changes.patch](../../repro/sdk-local-changes.patch)（SHA-256：`1458e811a2243841f875abe2161c19ef53eedf2681d6344ae524ed9e75f24428`），以下为全部相对宿主基线有本地改动或新增的 SDK 文件摘要：

| 文件 | SHA-256 |
| --- | --- |
| `internal/sdk/core/storage/plugin_grpc_server.go` | `704455751723b6cf85ab6f5fb5f6b8c0c691d25ddd66c174bca2b550b5634048` |
| `internal/sdk/core/storage/plugin_protocol.go` | `67d1d9494268e1eb756f2092561b7d2cc4f0bea1eafdd08d7390bea92b294ed9` |
| `internal/sdk/core/storage/plugin_oauth_provider.go` | `6754bdcd4653bd79c560752e0b572224930edc2c99b194d8c95096023cd04a210f` |
| `internal/sdk/core/storage/plugin_session_validate.go` | `70924da5b76a4bbaddde77bd955802f0a48e3fde89c4d61806495f25fe510898` |
| `internal/sdk/core/storage/plugin_grpc_server_test.go` | `e8fde715f3548e42db652fa205cf030933210ca80f2415c459c53d655c019a90` |

## 同步约定

1. 以宿主 git 修订与版本为基线逐文件对照，不整体覆盖本地导入路径与测试扩展；
2. 协议 `.proto` 与生成代码必须成套检查；
3. 同步后执行 `go test -mod=vendor -count=1 ./...` 与 `.\build.ps1`，确认离线构建与 Schema 摘要握手一致。
