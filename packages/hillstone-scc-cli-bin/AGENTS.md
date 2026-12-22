# hillstone-scc-cli-bin 维护说明

通用流程见仓库根目录 [AGENTS.md](../../AGENTS.md)。本文件只记录此包的打包方式；当前版本、架构、依赖以 [PKGBUILD](PKGBUILD) 和 [.SRCINFO](.SRCINFO) 为准，启用状态与上游配置以 [packages.json](../../packages.json) 为准。

## 职责划分

- Rust CLI 的编译、测试、Cargo 缓存和 Release 发布全部由 `GoldBro233/hillstone-scc-cli` 自己的 `.github/workflows/release.yml` 完成。本仓库只下载 Release 产物打包，不加入 `rust` 依赖或编译步骤，也不在本仓库的工作流里添加 Cargo 缓存。
- 该 workflow 只在 `main` 推送时保存缓存，tag 构建恢复它（GitHub 不允许 tag 之间共享缓存）。发布 CLI 时先推 `main` 并等待构建完成，再推 tag。
- 厂商专有核心服务不放入 CLI 的 Release，仍由本包从山石官方 `.run` 静态提取。

## 版本与更新

- `pkgver` 为 `<山石版本>_<CLI 版本>`，任一方发布新版都会自动更新 `pkgver` 并将 `pkgrel` 重置为 `1`。`_core_ver` 和 `_cli_ver` 从 `pkgver` 拆分得出，不要改成独立赋值。
- 山石版本由 `packages.json` 的 `upstream_url` + `version_regex` 跟踪，更新时同步改写 `_upstream_url`；CLI 版本由 `component_repo` + `component_tag_prefix` 跟踪最新 GitHub Release。两部分分别比较，都不会降级。
- 只修改配方时递增 `pkgrel`。CLI 归档的校验和可与 Release 的 `SHA256SUMS` 核对。
- CLI 归档根目录包含 `hillstone-scc-cli`、`LICENSE`、`README.md` 和 `config.example.toml`；本地下载名包含版本，避免固定附件名导致缓存串版。

## 打包约束

- 提供并冲突于源码包 `hillstone-scc-cli`；程序、服务、资源和文档路径均使用不带 `-bin` 的名称，CLI 和 systemd unit 依赖这些固定路径。许可证位于 `/usr/share/licenses/hillstone-scc-cli-bin/`。
- [extract-hillstone-core.py](extract-hillstone-core.py) 与 [hillstone-scc.service](hillstone-scc.service) 和[源码包](../hillstone-scc-cli/AGENTS.md)中的同名文件保持一致，修改时两处同步。脚本只做静态解析，不执行厂商安装器。
- 保留 `!strip`，避免改动厂商预编译二进制。

## 验证重点

- 包内不得包含 `HillstoneSecureConnect` GUI、Qt5/ICU 库或插件。
- 运行包内 `hillstone-scc-cli --version`，应与 `_cli_ver` 一致；用 `ldd` 检查动态依赖。
- 山石升级大版本时，按源码包说明核对 IPC 协议兼容性。未连接真实网关时，不能声称已验证建链。
