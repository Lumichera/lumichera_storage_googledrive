# Google Drive 对齐实施记录复审意见

- **初审日期**：2026-12-23
- **复审日期**：2026-12-23（第 3 次）
- **审阅对象**：[lumichera-googledrive-alignment-implementation-record.md](./lumichera-googledrive-alignment-implementation-record.md)
- **参考材料**：[实施计划](./lumichera-googledrive-alignment-plan.md)、[构建脚本](./build.ps1)、[本地 SDK 快照说明](./internal/sdk/README.md)、[源码输入清单](./repro/source-manifest.sha256)、[SDK 本地补丁](./repro/sdk-local-changes.patch)

## 本轮复审结论

候选已从 Windows-only 扩展到 Windows/amd64、Linux/amd64、Linux/arm64；三份 ZIP、`release-assets.json` 与三平台 staging 二进制当前摘要均能对应。工作区也已进入独立插件 Git 仓库，当前 `master` 干净并跟踪 `origin/master`，HEAD 为 `92e4ceb15c652da5b56d8609cd9d6ab5c227e863`。

**当前仍为 Local Candidate。** 真实宿主和账号验收、固定 Control CLI 检查及 Registry/TUF 发布仍待完成。更急需修正的是流程文档中的旧数据：发布闸门仍有过期 ZIP 摘要，计划仍声明 Windows-only，实施记录重复段落仍称无 Git 且写着 1,152 个源文件。

## 本轮发现

### P1：发布闸门引用了上一版候选摘要

当前三平台制品摘要为：Windows/amd64 `696c3a6d6c4e5fd3592c191061ede71c7d050e0d9734c6e103701decb04c3690`、Linux/amd64 `6346adfba77632a864c157da8ad88e565756f7e931216761f4c3dfc40dc33026`、Linux/arm64 `63ae4bdecc5e9ffb7bb445c2d54e692d2da3d423c7b36ed39d7d75aa5a56db77`。`G-02` 已列出三项摘要，但 `G-01`、`G-04`、`G-05`、`G-06` 仍引用旧 Windows-only 摘要 `b1d5b408...`。硬闸门要求验收和发布附件摘要一致，这些行会让证据指向过期候选。

**建议**：在所有闸门使用同一套三平台完整摘要，并同时记录 `release-assets.json` 摘要；`G-03` 的“同上”应指向明确的候选摘要集合。若 `G-01` 变更主页后重建，再统一刷新全部摘要。

### P1：计划仍限定 Windows，和当前支持范围冲突

[对齐计划](./lumichera-googledrive-alignment-plan.md) 仍声明目标仅为 `windows/amd64`、其他平台在范围外，并列出旧 Windows ZIP、旧 `release-assets.json` 大小与 1,152 文件清单。当前 [manifest.json](./manifest.json)、构建脚本和实施记录已声明/生成三个目标，且 `G-03` 也要求 Linux 宿主验收。

**建议**：同步更新计划范围、构建/验证命令、制品摘要和外部验收矩阵，明确三个目标各自需要的静态验包、宿主启动及端到端测试证据。

### P1：实施记录中的源码基线信息过期

本次确认工作区有 `.git`，远端为 `https://github.com/Lumichera/lumichera_storage_googledrive.git`，本地 `master` 干净并跟踪 `origin/master`。但实施记录 §1.2、§2.1 仍称无 `.git`、仓库和提交号为 TBD；§1.2 仍称源码清单有 1,152 项。当前清单实际为 1,156 项，摘要 `b1847a8a99096450ef56618ae1cf031eb4d45f83b8cc9938c8c60560d3602338`。

**建议**：将固定提交 `92e4ceb15c652da5b56d8609cd9d6ab5c227e863`、远端仓库和 1,156 项清单信息同步到所有重复说明及 `G-01`。`G-01` 可继续保持 `PENDING`，直到主页确认并留下远端/登记证据。

### P1：独立仓库已建立，但 `homepage` 仍指向服务仓库

`origin` 指向独立插件仓库，而当前 [manifest.json](./manifest.json) 的 `homepage` 仍是 `https://github.com/Lumichera/lumichera_service`，实施记录也将其标为待确认。该字段属于登记元数据，不能因仓库已建立就推定已闭环。

**建议**：确认插件仓库是否应作为 `homepage`。若是，修改后重建三个 ZIP 与 `release-assets.json`，并更新全部闸门摘要；若保留服务仓库，应记录决策和理由。

### P2：构建环境说明与当前打包实现冲突

实施记录 §2.2 一处称 ZIP 使用 Go 标准库 `archive/zip` 且不依赖 .NET；同一表又把 `.NET Framework` 标为“ZIP 打包运行时”。当前 [cmd/pack/main.go](./cmd/pack/main.go) 确实使用 `archive/zip` 的 `zip.NewWriter`。

**建议**：保留 Go 工具链和 Go 打包器版本作为构建输入；将 .NET/CLR 版本移出 ZIP 打包运行时字段，除非另有实际依赖它的步骤。

### P2：真实 Drive 验收尚未注明平台覆盖策略

`G-03` 已列三个平台，但 `G-04` 的真实 Drive/OAuth 端到端项没有说明是否每个平台都执行，还是选取代表平台执行。

**建议**：在 `G-04` 写明平台矩阵和每个平台的通过标准；若采用代表平台策略，说明理由，并确保另外两平台的差异由独立测试覆盖。

## 已核实事项

- `repro/source-manifest.sha256` 为 1,156 项，摘要为 `b1847a8a…`；逐项核对结果：缺失 0、摘要不符 0、格式错误 0。
- 三个 ZIP 均与实施记录的 §5 大小和 SHA-256 一致：Windows/amd64 5,381,536 字节，Linux/amd64 5,224,332 字节，Linux/arm64 4,749,469 字节。
- `release-assets.json` 为 639 字节，SHA-256 为 `a8ed1a830abab7d8894f5d5ad83e922abfd857439bc7e3332afa227dae18bf30`；三个 staging 二进制摘要也与 §5 一致。
- `G-02` 至 `G-06` 仍标为 `PENDING`；本轮未将其视为已通过。没有重跑测试套件或重新构建。

## 审阅范围说明

本次复审覆盖修订后的实施记录、计划、manifest、Windows/Linux 构建脚本、`cmd/pack` 和当前源码/制品摘要。它是对流程与证据的复核，不是对全部 Go 实现的代码审查，也不替代真实宿主、Google Drive 账号或 Registry 的外部验收。
