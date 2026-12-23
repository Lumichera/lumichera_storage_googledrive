# 1.0.0 静态校验记录（G-02）

- 执行时间：2026-12-23T04:54:27Z（`verify-release` 的 `checked_at`）
- 插件仓库：`Lumichera/lumichera_storage_googledrive`，Tag `v1.0.0` → `990fb14026449e9ff3168cdfba34dd0406bd42fb`
- 控制侧仓库：`lumichera_plugins_control`，提交 `34221bda67cca3add57b5dafe0b6e2ca7d696b0d`
- GitHub Release：`https://github.com/Lumichera/lumichera_storage_googledrive/releases/tag/v1.0.0`（Release ID `494028295`，非 Draft、非 Pre-release）

## 候选制品

| 平台 | 文件 | 大小（字节） | SHA-256 |
| --- | --- | ---: | --- |
| Windows `amd64` | `lumichera_storage_googledrive-1.0.0-windows-amd64.zip` | 5,381,667 | `a5933d23bf04bb60ace0dbeef860c44952bedd9d232934b64fa9a3f6b782edc5` |
| Linux `amd64` | `lumichera_storage_googledrive-1.0.0-linux-amd64.zip` | 5,224,475 | `fe8363fb33c2299c73bcf268a89f535d163706202160f1ac298bb5a0cfcbd3e9` |
| Linux `arm64` | `lumichera_storage_googledrive-1.0.0-linux-arm64.zip` | 4,750,110 | `6c222bdc829e6c6e6348d7b11ef72478513012ffa3d266047b595dff93d3d382` |

- `dist/release-assets.json`：639 字节，SHA-256 `a8ed1a830abab7d8894f5d5ad83e922abfd857439bc7e3332afa227dae18bf30`
- Linux ZIP 内可执行文件的 Unix 权限位：`inspect` 输出 `command_has_unix_exec_bit: true`

## 执行命令

```powershell
python -m app inspect <dist>\lumichera_storage_googledrive-1.0.0-windows-amd64.zip --os windows --json
python -m app inspect <dist>\lumichera_storage_googledrive-1.0.0-linux-amd64.zip --os linux --json
python -m app inspect <dist>\lumichera_storage_googledrive-1.0.0-linux-arm64.zip --os linux --json
python -m app verify-release `
  --plugin-id lumichera_storage_googledrive `
  --release-assets <dist>\release-assets.json `
  --tag v1.0.0 `
  --expected-version 1.0.0 `
  --expected-type Storage `
  --expected-mode managed `
  --repo Lumichera/lumichera_storage_googledrive `
  --commit-sha 990fb14026449e9ff3168cdfba34dd0406bd42fb `
  --release-id 494028295 `
  --release-url https://github.com/Lumichera/lumichera_storage_googledrive/releases/tag/v1.0.0 `
  --no-prerelease
```

## 结果

- 三个 `inspect`：`ok: true`，`errors` 为空，`storage_type: googledrive`、`storage_protocol_version: "1"`、`transport: grpc/1/mtls`，仅含“静态检查不执行 runtime.check_args”的提示。
- `verify-release`：`ok: true`，`errors: []`，`warnings: []`，三份附件均 `ok: true`。
- 完整输出：[inspect-windows.json](inspect-windows.json)、[inspect-linux-amd64.json](inspect-linux-amd64.json)、[inspect-linux-arm64.json](inspect-linux-arm64.json)、[verify-release.json](verify-release.json)。

## 登记侧检查（G-05 已完成）

- GitHub Release `v1.0.0` 已发布（Release ID `494028295`，非 Draft、非 Pre-release），附件三平台 ZIP + `release-assets.json` 的 SHA-256 与本地一致。
- Registry 分支 `feat/register-lumichera-storage-googledrive`（基于 `origin/main@af6b752`）：
  - `python scripts\check_registration.py registry\plugins\lumichera_storage_googledrive.yaml`：通过
  - `python scripts\check_revision.py --base-ref origin/main`：通过（`catalog_revision 5 -> 6`，`revocations_revision 3 -> 3`）
  - `python -m unittest discover -s tests -p "test_registry_rules.py"`：23 项全部通过
- 登记 PR：https://github.com/Lumichera/lumichera_plugin_registry/pull/31（`validate`、`panel-tuf-tests` 通过，已合并 `717d97e`）。
- 候选 PR：https://github.com/Lumichera/lumichera_plugin_registry/pull/32（`Discover releases` Run `51257999288` 生成；`validate` 通过：4 个附件下载 OK、三份 ZIP 的 `asset_id`/`download_url` 核验通过、控制侧验包 `OK lumichera_storage_googledrive 1.0.0`，无降级/跳过告警；`panel-tuf-tests` 通过；已合并 `45786c9`）。

## 签名发布（G-06 进行中）

- `Sign and publish` Run：https://github.com/Lumichera/lumichera_plugin_registry/actions/runs/51258598383（`success`；受保护环境 `signing` 审批通过；TUF 签名、Pages 部署、线上验签与完整面板探测均通过）。
- `approved` 持久化 PR：https://github.com/Lumichera/lumichera_plugin_registry/pull/33（已合并 `9c282d9`，登记文件 `approved: true`）。
- 尚未完成：Windows/Linux 宿主按版本与摘要安装、显式启用、绑定读写及撤销规则验证。
