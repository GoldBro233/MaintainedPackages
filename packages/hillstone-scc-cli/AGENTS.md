# hillstone-scc-cli 维护说明

通用流程见仓库根目录 [AGENTS.md](../../AGENTS.md)。本文件只记录此包的打包方式；当前版本、架构、依赖以 [PKGBUILD](PKGBUILD) 和 [.SRCINFO](.SRCINFO) 为准，启用状态与上游配置以 [packages.json](../../packages.json) 为准。

本源码包已停止维护：`packages.json` 中保持停用，不要重新发布到 AUR，AUR 上的同名包改由 `hillstone-scc-cli-bin` 接替。日常发布使用 [hillstone-scc-cli-bin](../hillstone-scc-cli-bin/AGENTS.md)，其 CLI 二进制由 CLI 仓库自己的 CI 编译。

## 打包方式与布局

- 采用双组件结构：
  - `pkgver` 跟踪山石官方 Linux 客户端 `.run` 安装包版本（`packages.json` 通过 `upstream_url` + `version_regex` 对 `https://swupdate.hillstonenet.com:1338/sslvpn/download?os=linux` 发送不跟随重定向的 `HEAD` 请求，提取 302 `Location` 中的版本号与 CDN 直链，自动更新 `pkgver`、`pkgrel=1` 和 `_upstream_url`）。
  - `_cli_ver` 固定配套的开源 Rust IPC CLI（`GoldBro233/hillstone-scc-cli`）发布标签；升级 CLI 时需人工修改 `_cli_ver`、递增 `pkgrel`、运行 `updpkgsums` 并重新生成 `.SRCINFO`。
- [extract-hillstone-core.py](extract-hillstone-core.py) 以纯静态方式解析 ELF64 节尾、Qt IFW footer、RCC (`qres`) 元数据块与内嵌组件表（校验 `.sha1`），**从不执行厂商 `.run` 安装器或提取出的二进制**。
- 只提取并安装 `bin/HillstoneSecureConnectService`、`resources/` 和 `HillstoneSecureConnect/privacy.txt`（安装为 `LICENSE-Hillstone`），彻底剥离 Qt5 GUI (`HillstoneSecureConnect`)、`lib/`、`plugins/`、桌面图标与厂商安装脚本。
- 安装布局遵循 FHS：
  - `/usr/bin/hillstone-scc-cli`
  - `/usr/lib/hillstone-scc-cli/HillstoneSecureConnectService`
  - `/usr/share/hillstone-scc-cli/resources/`
  - `/usr/lib/systemd/system/hillstone-scc.service`
  - `/usr/share/doc/hillstone-scc-cli/{README.md,config.example.toml}`
  - `/usr/share/licenses/hillstone-scc-cli/{LICENSE,LICENSE-Hillstone}`

## 兼容性与选项

- 保留 `options=('!strip' '!debug' '!lto')`：避免破坏预编译厂商二进制（`HillstoneSecureConnectService` 未 strip 且含自有符号）以及避免 LTO 影响打包结果。
- `makedepends` 使用 `rust` 而非虚拟包 `cargo`，保证 CI `pacman -S --noconfirm` 可无交互安装。
- `aur_extra_files` 包含 `extract-hillstone-core.py`、`hillstone-scc.service` 与 `hillstone-scc-cli.install`。
- 核心服务二进制安装于 Arch 标准的 `/usr/lib/hillstone-scc-cli/HillstoneSecureConnectService`（已消除旧版 `/usr/libexec/` 的 `namcap E:` 报错）；厂商预编译 ELF 的 RELRO / PIE / unstripped / unused-link 提示均为已知预期。

## 验证重点

- 检查构建产物 `.pkg.tar.zst` 的文件列表，确认不包含 `HillstoneSecureConnect` GUI、Qt5/ICU `.so` 库或插件。
- 当山石升级大版本时，验证 `HillstoneSecureConnectService` 的 `SocketIPC` 帧格式、`/tmp/HillstoneSecureConnectipc` 路径、`HSCA0` 密钥/IV 以及 `CLMsgStartData` JSON 字段是否仍与当前 `_cli_ver` 兼容。
- 涉及 IPC / 连接逻辑改动时，应在真实网关环境验证 `hillstone-scc-cli ping`、建链及 `SIGINT` 优雅断开后的路由/DNS 清理。
