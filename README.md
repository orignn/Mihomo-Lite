# Mihomo Lite

**轻量的 Windows 代理启动器：导入配置，点击连接，在托盘中运行。**

Mihomo Lite 将 [mihomo](https://github.com/MetaCubeX/mihomo) 内核、[Zashboard](https://github.com/Zephyruso/zashboard) 节点面板和本机管理页面整合在一起，提供配置、订阅、节点切换、规则与日常连接管理。普通系统代理模式不需要管理员权限，无需自行搭建面板，无黑色 CMD 窗口。

**Windows x64** · 当前源码版本 **v0.6.72** · [更新记录](<docs/CHANGELOG.md>) · [开发指南](<docs/DEVELOPMENT.md>) · [发布指南](<docs/RELEASE.md>) · [Releases](https://github.com/orignn/Mihomo-Lite/releases)

> 本项目不提供代理节点或订阅服务。请使用你自己的合法配置，并遵守当地法律及服务提供方的使用条款。

---

## 功能概览

- **连接与托盘**：左键托盘图标打开快捷卡片（WebView2 不可用时自动回退原生菜单），右键打开托盘菜单；支持开机自启、静默启动与 Windows 系统代理自动管理。
- **节点与连接**：内置节点切换、关键词筛选、单节点／整组测速、实时连接排查、实时日志与规则列表，并保留完整 Zashboard 面板入口。
- **配置与订阅**：支持 Clash/mihomo YAML 导入、编辑、多配置切换、手动或定时更新订阅，以及流量／到期摘要与更新对比。
- **本机分享链接导入**：支持 SS、VMess、VLESS、Trojan、Hysteria2/hy2、TUIC 常见格式，在本机直接转换，不上传至第三方服务。
- **自定义规则与配置设置**：支持规则编辑、筛选、排序、批量操作与规则模拟，内置固定「统一代理」出口；提供日志、DNS 等表单与折叠式高级 YAML 覆写。
- **维护与诊断**：支持自动／固定端口、可选启动连接与限次崩溃重连、连接诊断、统一日志工作区以及完整配置备份与还原。

---

## 下载与快速上手

完整安装包由 GitHub Actions 在推送版本标签或手动触发时构建并上传至 [Releases](https://github.com/orignn/Mihomo-Lite/releases)（请勿将 GitHub 自动生成的「Source code」压缩包当作安装包）。

取得 Windows x64 完整包后：

1. 核对发布说明与 `SHA256SUMS.txt`，确认下载的是完整安装包。
2. 解压到可写的固定目录，不要在压缩包内直接运行，也不要只取出单个 EXE（完整包已内置内核、面板与公开 Geo 数据）。
3. 双击 `MihomoLite.exe` 启动，默认自动打开管理页（`http://127.0.0.1:17653/`，端口占用时自动避让）。
4. 首次使用点击「添加订阅」「导入文件」，或在「配置管理」粘贴 YAML／分享链接；校验通过后点击「连接」。
5. 连接后可在第 2 个页签「节点与连接」（节点切换／连接排查／实时日志／规则列表）或完整 Zashboard 面板切换节点与排查问题；点击「断开连接」停止内核并恢复原系统代理。主导航顺序为「连接与配置 → 节点与连接 → 自定义规则 → 配置设置 → 运行设置 → 备份与日志」。

> **退出程序请使用托盘菜单中的「退出」**，以停止内核并清理代理会话。关闭浏览器标签页或收起托盘卡片不会断开连接。

---

## 使用要点

- **配置与订阅**：优先使用完整 YAML 订阅；订阅更新会覆盖对原始 YAML 的手工修改，长期生效的日志／DNS 请放在「配置设置」，分流请放在「自定义规则」。
- **自定义规则**：启用的规则排在订阅规则之前，切换配置后保留；跨订阅规则建议指向「统一代理」。
- **端口与自启**：代理监听与管理 API 仅限本机回环；修改端口保存后需从托盘退出并重启程序生效。开机自启或 `--silent` 时默认静默驻留托盘。
- **备份与隐私**：升级前建议先导出完整备份，退出旧版后解压新版到新目录再还原。**备份文件与最终配置预览可能包含节点密码或订阅令牌，请妥善保管、切勿公开分享。**

---

## TUN 模式（可选手动试用）

默认使用 HTTP/SOCKS5 与 Windows 系统代理；**TUN 是可选的手动 IPv4 试用模式**，需以普通权限启动并在断开空闲时切换。

- **安装与权限**：在首页或托盘快捷卡片切换到 TUN 模式后，点击「安装／修复 TUN 组件」通过 UAC 准备受保护组件（主启动器无需管理员权限、无常驻服务）；若点击「连接 TUN」时缺少或不匹配组件，界面会高亮提示引导安装。安装后保持断开，上网需另点「连接 TUN」。当前 GitHub Actions 构建包暂不含配套签名 TUN 组件。
- **行为边界**：不修改 Windows 系统代理、不自动重连、不提供全局断网保护，下次启动默认回到系统代理；断开后会在后台确认网卡清理，也可在「连接诊断」手动复查。

---

## 常见问题

- **导入订阅提示策略不存在？** 检查启用的自定义规则是否仍指向旧订阅的策略组，先停用或改为「统一代理」并保存后再导入。
- **连接失败，或系统代理未恢复？** 查看「连接诊断」与「备份与日志 → 日志」。当进程身份或系统代理归属不确定时，程序会停止自动修改，避免误覆盖其他软件的代理设置。
- **首次使用需要自行下载 Geo 数据吗？** 正式完整包已随包附带 `geosite.dat`、`geoip.dat` 与 `geoip.metadb`；源码仓库不附带这些资源。

---

## 从源码构建

面向开发者。环境要求：Windows、Go 1.23+、PowerShell 5.1+；前端回归另需 Node.js 18+（原生 HTML/CSS/JS，无需 npm 打包）。

默认受控构建离线执行，首次克隆后先准备本地 Go 模块缓存：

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

详细开发与发布规范见 [开发指南](<docs/DEVELOPMENT.md>) 与 [发布指南](<docs/RELEASE.md>)。

---

## 第三方组件与许可证

感谢 [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo) 与 [Zephyruso/zashboard](https://github.com/Zephyruso/zashboard)。第三方组件、依赖和 Geo 数据受各自许可证及使用条款约束，详情见 [第三方许可说明](<docs/THIRD-PARTY.md>)。

本项目目前未指定主许可证，也未提供项目级 `LICENSE` 文件。
