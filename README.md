# Mihomo Lite

**轻量的 Windows 代理启动器：导入配置，点击连接，在托盘中运行。**

Mihomo Lite 将 [mihomo](https://github.com/MetaCubeX/mihomo) 内核、[Zashboard](https://github.com/Zephyruso/zashboard) 节点面板和本机管理页面整合在一起，提供配置、订阅、规则与日常连接管理。普通系统代理模式不需要管理员权限，无需自行搭建面板，无黑色 CMD 辅助窗口。

**Windows x64** · 当前版本 **v0.6.60** · [精简更新记录](<docs/CHANGELOG.md>) · [文档导航](<docs/README.md>) · [GitHub 仓库](https://github.com/orignn/Mihomo-Lite) · [Releases](https://github.com/orignn/Mihomo-Lite/releases)

> 本地正式入口与完整包的版本及 SHA-256 以 [CURRENT.json](<CURRENT.json>) 和 [发布清单](<release/current.json>) 为准。本地发布不等于 GitHub 已上传二进制，远端资产状态以 [Releases](https://github.com/orignn/Mihomo-Lite/releases) 为准。
>
> 本项目不提供代理节点或订阅服务。请使用你自己的合法配置，并遵守当地法律及服务提供方的使用条款。

---

## 功能概览

- **连接与托盘**：左键点击托盘图标打开云母迷你卡片，右键打开原生菜单（启动器页面、节点面板、连接／断开、重启连接、退出）；WebView2 不可用时左键自动回退原生菜单。支持开机自启、静默启动与 Windows 系统代理自动管理。
- **配置与订阅**：支持完整 Clash/mihomo YAML 导入、编辑、多配置切换、手动或定时更新订阅，以及服务端流量／到期摘要与只读更新对比。
- **本机分享链接导入**：支持 SS、VMess、VLESS、Trojan、Hysteria2/hy2、TUIC 常见格式，在本机直接转换，不上传至第三方服务。
- **自定义规则与统一代理**：支持规则编辑、筛选、排序、批量操作、导入导出与规则模拟；内置固定「统一代理」出口，跨订阅切换时不易因策略名不同报错。
- **配置设置**：提供日志、DNS 等简单表单，高级 YAML 覆写与只读最终配置预览默认折叠；全局与单份配置设置独立保存。
- **维护与诊断**：支持自动／固定端口、可选启动连接与限次崩溃重连、连接诊断、统一日志工作区（含级别／关键词筛选与按会话轮转）以及完整配置备份与还原。

---

## 下载与快速上手

**仓库仅提供源码；完整安装包由 GitHub Actions 在推送版本标签或手动触发时构建并上传至 [Releases](https://github.com/orignn/Mihomo-Lite/releases)。** 请勿将 GitHub 自动生成的「Source code」压缩包当作安装包；若 Releases 暂无资产，可参考下文从源码构建。

取得 Windows x64 完整包后：

1. 核对发布说明与 `SHA256SUMS.txt`，确认下载的是完整安装包。
2. 解压到一个可写的固定目录，不要在压缩包内直接运行，也不要只取出单个 EXE（完整包已内置内核、面板与公开 Geo 数据）。
3. 双击 `MihomoLite.exe` 启动，默认自动打开管理页（`http://127.0.0.1:17653/`，端口占用时自动避让）。
4. 首次使用可点击「添加订阅」「导入文件」，或在「配置管理」粘贴 YAML／分享链接；校验通过后点击「连接」。
5. 连接后可点击「打开节点面板 ↗」（Zashboard）切换节点或查看实时连接；点击「断开连接」停止内核并恢复连接前的系统代理。

> **退出程序请使用托盘菜单中的「退出」**，以停止内核并清理代理会话。关闭浏览器标签页或收起托盘卡片不会断开连接。

---

## 日常使用要点

### 配置与订阅

- 优先使用完整的 Clash/mihomo YAML 订阅；分享链接批量导入中任一条目不支持或校验失败会整批拒绝，不会静默丢弃节点或覆盖原配置。
- 定时订阅更新默认关闭，可按条设置每 6 小时、12 小时、每天或每周，仅在启动器运行期间检查到期更新。
- 「订阅下载设置」默认推荐「自动」（已连接时代理优先，临时失败再回退直连；未连接时直连），选择「当前代理」则不会回退直连。
- 系统代理模式下，连接中切换配置或更新当前订阅会自动重连；编辑 YAML 或配置设置后需手动重新连接生效。TUN 模式不自动重连。
- 订阅更新可能覆盖对原始 YAML 的手工修改：长期生效的日志／DNS 调整请放在「配置设置」，分流调整请放在「自定义规则」。

### 自定义规则与配置设置

- 启用的自定义规则按顺序排在订阅规则之前，切换配置或更新订阅后继续保留；已连接时「保存并应用」会尝试热重载。
- 跨订阅规则建议指向「统一代理」。如旧规则指向新订阅不存在的策略组，请先调整或停用后再导入／连接，不要为消除报错随意改为 `DIRECT`。
- 配置设置默认「沿用订阅」；DNS 表单仅调整服务器地址，不会自动开启原配置中关闭的 DNS。
- **最终配置预览可能包含节点密码或订阅地址，请勿截图公开或直接粘贴到 Issue。** 浏览器草稿不是正式备份，关闭页面前请确认保存。

### 运行设置

- 普通启动默认打开管理页；开机自启、`--silent` 或勾选「启动时不打开管理页」时仅驻留托盘。
- 启动连接和崩溃重连默认关闭。
- 自动端口遇占用自动避让；固定端口不可重复，遇占用会明确报错、不强杀其他程序。**修改端口保存后需从托盘退出并重新启动程序**（「重新连接」仅重启内核，不更改启动器端口）。
- 代理监听与管理 API 仅限本机回环访问，不支持局域网共享或额外入站监听。

### 备份与升级

- 升级前建议在「备份与日志 → 备份与还原」导出完整备份，并保留原安装目录作为回退。
- **备份文件不加密，可能包含节点凭据与订阅令牌，请妥善保管。** 备份覆盖配置、订阅、自定义规则、更新设置、覆写与端口偏好，不含内核、面板、浏览器草稿及 API 密钥。
- **手动升级步骤**：从托盘完全退出旧版 → 将新版完整包解压到新目录 → 启动新版并在未连接时还原配置 → 核对端口与开机自启 → 确认无误后再处理旧目录。不要同时运行两个目录中的启动器。

> 开发者本地工作区的日常入口位于 `app/MihomoLite.exe`，仅适用于已迁移的开发工作区；用户下载的便携 ZIP 解压后仍直接运行根目录 `MihomoLite.exe`。

---

## TUN 模式（可选手动试用）

默认使用 HTTP/SOCKS5 与 Windows 系统代理；**TUN 是可选的手动 IPv4 试用模式**，需以普通权限启动，在断开且空闲时切换。

- **安装与更新（v0.6.60）**：首页提供「安装／修复 TUN 组件」，可在导入配置前准备，安装后仍保持断开，上网需另点「连接 TUN」。自 v0.6.60（OPT-012 方案 A）起，应用内首次安装或重建安装器不再强制要求商业 Windows Authenticode 代码签名，但仍严格保留 Ed25519 发行组验签、固定内核校验（`mihomo v1.19.34` Windows x64，SHA-256 `5a0231811a80b27477ebdee15684b41946d01afbd2114534e9a4b256125ca147`）、受保护目录 `%ProgramFiles%\MihomoLite-TUN\` ACL、防降级、无常驻服务及 UAC 边界。校验失败不提权，不以管理员权限运行整个启动器。当前 GitHub Actions 包不含配套签名组件与公钥。
- **行为边界**：TUN 不修改 Windows 系统代理、不自动重连、不提供全局断网保护，下次启动默认回到系统代理。断开后若网卡尚未立即消失，启动器会在后台最多只读观察 30 秒并在两次连续查询确认清理后解除锁止；亦可在「连接诊断」手动触发「重新检查清理」。
- **验收状态**：支持经校验的部分 VLESS/Reality/Vision TCP、自动测速策略组和原生 MRS 资源快照；已完成合成配置与固定内核解析验证及单次本机启停验证，干净 Windows 实机首装、异常退出恢复及更多真实 TUN 流量场景仍待实机验收。
- **详细说明**：见 [TUN 安装指南](<docs/OPT-012-TUN-SETUP.md>) 与 [TUN 试用指南（源码工作区）](https://github.com/orignn/Mihomo-Lite/blob/main/docs/OPT-012-TUN-TRIAL.md)。

---

## 常见问题

- **导入订阅提示策略不存在？** 检查启用的自定义规则是否仍指向旧订阅的策略组，先停用或改为「统一代理」并保存后再导入。
- **连接失败，或系统代理未恢复？** 查看「连接诊断」与「备份与日志 → 日志」。当进程身份或系统代理归属不确定时，程序会停止自动修改，避免误覆盖其他软件的代理设置。
- **首次使用需要自行下载 Geo 数据吗？** 正式完整包已随包附带 `geosite.dat`、`geoip.dat` 与 `geoip.metadb`；源码仓库不附带这些资源。远程 provider 等订阅资源仍可能需要联网。

---

## 从源码构建

面向开发者。环境要求：Windows、Go 1.23+、PowerShell 5.1+；前端回归另需 Node.js 18+（前端为原生 HTML/CSS/JS，无需 npm 打包）。

默认受控构建禁止自动联网拉取依赖。首次克隆后，请先使用与构建脚本一致的本地缓存目录准备 Go 模块：

~~~powershell
$env:GOCACHE = "$PWD\.cache\toolchain\gobuild"
$env:GOMODCACHE = "$PWD\.cache\toolchain\gomod"
$env:GOPATH = "$PWD\.cache\toolchain\gopath"
$env:GOPROXY = "https://proxy.golang.org,direct"
$env:GOSUMDB = "sum.golang.org"
go mod download
~~~

依赖就绪后运行 [统一构建入口](<tools/build-release.ps1>)：

~~~powershell
.\tools\build-release.ps1
# 若 Node 不在 PATH 中可显式指定：
.\tools\build-release.ps1 -NodePath 'C:\path\to\node.exe'
~~~

默认构建先执行 Go 与前端回归，再将 EXE、构建清单与测试证据写入 `.cache/build/`，不覆盖日常入口，也不触碰真实系统代理。详细开发与发布规范见 [开发指南](<docs/DEVELOPMENT.md>) 与 [发布指南](<docs/RELEASE.md>)。

### 目录边界

~~~text
cmd/          Go 源码、嵌入管理页与托盘资源
assets/       源图标
tests/        可复用测试脚本
tools/        构建、检查、打包与维护脚本
docs/         核心开发、发布、许可、TUN 指南与待办清单
build.ps1     底层受控构建脚本

# 本地生成或运行态目录（不提交源码仓库）：
app/          本地开发工作区的日常安装与保护运行区
.cache/       构建、依赖、隔离测试、下载与打包暂存
archive/      历史版本包、旧入口与归档文档
release/      本地当前正式 ZIP 与清单
CURRENT.json  本地构建与发布身份清单
~~~

---

## 文档导航与反馈

提交 Issue 时请提供版本号、复现步骤、预期与实际结果，并仅附脱敏错误信息；**切勿上传原始订阅、完整 YAML、备份文件、日志或最终配置预览**。

- [文档总索引](<docs/README.md>)
- [精简更新记录](<docs/CHANGELOG.md>)
- [开发指南](<docs/DEVELOPMENT.md>)
- [发布指南](<docs/RELEASE.md>)
- [第三方许可说明](<docs/THIRD-PARTY.md>)
- [TUN 安装指南](<docs/OPT-012-TUN-SETUP.md>)
- [GitHub Issues](https://github.com/orignn/Mihomo-Lite/issues)

---

## 第三方组件与许可证

感谢 [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo) 与 [Zephyruso/zashboard](https://github.com/Zephyruso/zashboard)。第三方组件、依赖和 Geo 数据受各自许可证及使用条款约束。

本项目目前未指定主许可证，也未提供项目级 `LICENSE` 文件。源码公开不等于授予任意使用、修改或再分发授权；完整包的第三方许可、GPL 对应源码与 MaxMind GeoLite 更新义务见 [第三方许可说明](<docs/THIRD-PARTY.md>)。
