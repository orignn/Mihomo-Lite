# 发布指南

[项目首页](<../README.md>) · [开发指南](<DEVELOPMENT.md>) · [精简更新记录](<CHANGELOG.md>)

项目仓库：[orignn/Mihomo-Lite](https://github.com/orignn/Mihomo-Lite)；完整包发布位置：[Releases](https://github.com/orignn/Mihomo-Lite/releases)。**当前仓库提供源码；完整安装包由 GitHub Actions 在推送版本标签或手动运行时构建，只有成功发布后才会出现在 Releases 中。**

本文对应 **v0.6.58**（OPT-012：TUN 安装／修复；本机手工管理员部署，不包含干净 Windows 自动首装验收）。本地完整包包含绑定本次启动器摘要的签名 TUN 组件和配套公钥；GitHub Actions 当前不提供这组签名材料，因此其 ZIP 不包含 `tun-update/`，也不能自动准备 TUN 组件。安装包内的 TUN 基本约束见 [项目首页常见问题](<../README.md#常见问题>)。版本常量见 [types.go](https://github.com/orignn/Mihomo-Lite/blob/main/cmd/mihomolite/types.go)，本地正式入口及完整包的身份以完成校验后的 [根清单](<../CURRENT.json>) 和 [发布清单](<../release/current.json>) 为准。源码升版、本地采用与 GitHub Release 分别管理。相同语义版本可能对应不同构建，须用 SHA-256 区分；不能仅凭版本号认定两个 EXE 或 ZIP 相同。

**本地采用与打包不会安装、更新或启用受保护的 TUN 组件。** 普通构建、采用、打包和 CI 不发起 UAC 试用，不改变主机路由。系统代理仍为默认模式；手动 IPv4 TUN 是可选试用功能，最低使用约束见 [项目首页](<../README.md#常见问题>)。如要试用，受保护辅助程序须与实际运行的启动器逐字节一致，只认同一构建的 SHA-256，不沿用不匹配的旧辅助程序，不放宽权限或关闭 UAC。准备要求、停试条件和待验收场景见 [源码工作区试用指南（不随包分发）](https://github.com/orignn/Mihomo-Lite/blob/main/docs/OPT-012-TUN-TRIAL.md)。

本机自用的 v0.6.58/v0.6.59 选择管理员手工准备受保护安装器，使用独立核验的三份成功备份保留安装器和同一启动器摘要的 Ed25519 组件组；本机安装核验不等于自动向导验收。自 v0.6.60 候选起，应用内「安装／修复 TUN 组件」向导不再强制要求 Windows Authenticode 商业代码签名证书，只需通过 Ed25519 发行组校验并由用户确认 Windows UAC 即可准备受保护安装器（仍须在授权的干净 Windows 上验收首装、取消、误删恢复与独立连接）。Ed25519 不验证 Windows 发布者，也不消除 SmartScreen 提示；默认未配置发布公钥的构建仍拒绝自动安装。见 [TUN 准备指南](<OPT-012-TUN-SETUP.md>)。

## 1. 区分源码构建与正式工作区

| 场景 | 命令 | 影响 |
| --- | --- | --- |
| 干净源码克隆，已安装 Go/Node 并准备依赖缓存 | `.\tools\build-release.ps1` | 默认回归与缓存构建；不需要运行组件或 Geo，不更新正式入口 |
| 已准备完整公开资源的正式工作区，明确采用新构建 | `.\tools\build-release.ps1 -Publish` | 进程/本地 Geo 预检、回归、构建、提升正式入口、白名单打包及集中检查 |
| 已采用并有完整受控构建身份的正式入口，只打包 | `.\tools\build-release.ps1 -PackageOnly` | 不重复构建/回归；从正式入口打包并核验 |

已迁移的本地工作区从 `app/` 读取日常入口及其白名单资源；根清单仍是 `CURRENT.json`。`app/release/current.json` 只用于日常入口识别受控发布，不含 ZIP、不入包。独立 CI 准备区与便携 ZIP 的内部布局不变。`-Publish` 是本地维护操作，**不会创建 GitHub Release，也不会提交、推送或上传文件**。不要把它当作干净克隆的一键安装命令；缺少运行组件、公开数据库或完整发布输入时，不能生成完整包。

正式包应在与日常安装分开的专用工作区准备。不得复制用户配置、订阅或私有数据库来补齐输入，也不应在日常运行区执行资源准备。Go 与 Node 的安装、离线依赖缓存准备详见 [开发指南](<DEVELOPMENT.md>)。

## 2. GitHub Actions 自动发布（推荐）

仓库已包含 [完整包发布工作流](<../.github/workflows/release.yml>)，在 GitHub 托管 Windows 环境中从固定官方资源自动准备组件、执行默认回归、打包并创建 Release。

触发方式：

| 操作 | 行为 |
| --- | --- |
| 推送 v0.6.18 这类版本标签 | 验证、构建并在全部检查通过后发布正式 Release |
| 手动运行工作流（Run workflow） | 默认生成 **draft** Release 供检查；可关闭发布只保留 Actions artifact |
| 推送 main | 只构建和校验，回传 Actions artifact，不创建 Release |

流程要点：

1. Actions 固定到具体提交版本，构建阶段只有只读权限；发布阶段才临时具有本仓库 contents:write。
2. 优先恢复与资源准备脚本、依赖锁和项目许可证匹配的公开资源缓存，复用 Geo 双 DAT、官方内核/面板/MetaDB、第三方许可材料及固定提交源码归档；缓存缺失或手动勾选 `refresh_resources` 时才显式刷新。命中后仍校验来源、摘要、许可输入和全部载荷，不接受任意 URL。
3. 执行完整默认回归与受控构建；打包脚本按白名单组装 ZIP，拒绝私有路径，并把 THIRD_PARTY_NOTICES.md、LICENSES 全文与索引写入包内。
4. 构建产物只保留 ZIP、摘要清单、发布清单、Release 说明、Release 摘要与固定提交的上游源码归档。
5. 发布阶段再次校验每个资产哈希、ZIP 全部载荷、许可索引和摘要清单；已存在同标签 Release 时直接失败，不覆盖、不自动重试。
6. 不做真实节点、系统代理、重启/断电或原生窗口验收；默认回归中的 SKIP 如实写入发布说明。

发布新版本的标准步骤：

~~~powershell
# 1. 在源码中提升版本并同步文档（应用功能变化才升版本）
# 2. 提交并推送
git add -A
git commit -m "Release v0.6.19"
git push origin main
# 3. 创建并推送标签，触发正式发布
git tag v0.6.19
git push origin v0.6.19
~~~

标签必须与源码版本常量完全一致，不能只改标签冒充新版。发布后核对 Release 资产与 RELEASE_SHA256SUMS.txt；失败时先看 draft 与 Actions 日志，不重复推送同标签。

### 独立发布目录复用资源

[独立发布入口](<../tools/build-ci-release.ps1>) 不再把实际构建与每次联网刷新绑在一起。无开关仍只预检；已有资源缓存时使用 `-Build`，首次准备或主动更新时使用 `-Refresh`。

~~~powershell
# 首次在干净发布目录准备资源并构建，保存公开资源缓存
.\tools\build-ci-release.ps1 -WorkspaceRoot 'C:\release\source-a' -ResourceCacheRoot 'C:\release\.cache\downloads\release-resource-cache' -Refresh
# 下次用新的干净源码目录构建，复用同一缓存
.\tools\build-ci-release.ps1 -WorkspaceRoot 'C:\release\source-b' -ResourceCacheRoot 'C:\release\.cache\downloads\release-resource-cache' -Build
~~~

默认缓存位于所调用脚本所在工作区的 `.cache/downloads/release-resource-cache`；跨目录复用时建议明确指定同一个绝对 `-ResourceCacheRoot`，且它必须在 `.cache/downloads/` 内。只缓存白名单公开资源，不读取日常安装的数据、订阅、日志或设置。资源准备成功后、编译前即保存不可变批次，因此编译失败不会导致资源准备结果丢失；重试仍用新的干净发布目录。

缓存键不包含启动器版本、应用源码或界面，因此只修改应用不会重复下载或研究许可证；资源准备脚本、Go 依赖锁或项目 LICENSE 变化则要求重新准备。缓存缺失会明确提示运行一次 `-Refresh`，不会偷偷联网；摘要损坏、路径异常或许可输入不匹配直接失败。现有普通构建、打包入口仍不联网。Go 模块按原锁定下载/核验流程准备，Actions 单独缓存模块下载；资源命中不承诺全流程零网络。

GitHub Actions 自动持久化上述公开资源与 Go 模块缓存；手动运行默认关闭 `refresh_resources`，需要更新数据库、组件或许可快照时才勾选。缓存保留不代表数据库永远最新，维护者仍须按实际发布需求更新；缓存不是免除上游更新义务的依据。

Geo 数据更新频率较高，GeoLite 还要求新版发布后 30 天内淘汰旧库。建议每次正式发布前确认使用的是当前批次，并让旧版本安装包随新版本发布而下架或仅保留源码说明；具体义务见 [第三方许可说明](<THIRD-PARTY.md>)。

## 3. 正式包资源白名单

只使用可核验的官方公开资源，记录上游仓库、固定发布版本/ID、资产名、大小及 SHA-256；下载失败、缺少可信摘要、摘要不符或资源来源不清时停止发布。

| 资源 | 官方来源 | 专用正式工作区中的输入 |
| --- | --- | --- |
| 启动器 | 本仓库源码，经 [build.ps1](<../build.ps1>) 受控构建与提升 | `MihomoLite.exe` |
| Windows x64 mihomo 内核 | [MetaCubeX/mihomo Releases](https://github.com/MetaCubeX/mihomo/releases) | `runtime/mihomo.exe` |
| Zashboard 静态分发 | [Zephyruso/zashboard Releases](https://github.com/Zephyruso/zashboard/releases) | `data/ui/`，须有 `index.html` |
| MetaDB | [MetaCubeX/meta-rules-dat Releases](https://github.com/MetaCubeX/meta-rules-dat/releases) 的兼容公开资产 | `data/geoip.metadb` |
| GeoSite / GeoIP 双 DAT | 同一 [MetaCubeX/meta-rules-dat Release](https://github.com/MetaCubeX/meta-rules-dat/releases) 及同批校验资产 | `.cache/downloads/` 内已核验的公开批次 |
| 示例与公开说明 | 本仓库已审核内容 | [example.yaml](<../example.yaml>)、[README](<../README.md>) 和本目录三份公开指南/更新记录 |

现有 [package.ps1](<../tools/package.ps1>) 从指定工作区读取内核、面板和 MetaDB，再将经校验下载批次中的双 DAT 放入包内。这只是输入路径约定，不代表这些路径里的任意旧文件都可公开：**不得从用户运行区、旧包解压目录或私有测试环境取数据库**。面板目录也只能放官方静态分发，不能混入日志、缓存或个人资料。

## 4. 双 DAT 本地批次

新完整包必须同时包含非空的 `data/geosite.dat` 和 `data/geoip.dat`，并保留 `data/geoip.metadb`；MetaDB 不能替代任一 DAT。

[Geo 准备入口](<../tools/prepare-geodata.ps1>) 默认只选择并核验本地资源，不联网：

~~~powershell
.\tools\prepare-geodata.ps1
~~~

只有需要首次准备或更新资源时，才明确联网：

~~~powershell
.\tools\prepare-geodata.ps1 -Refresh
~~~

`-Refresh` 从固定官方上游下载同一 Release 的四份资产：

~~~text
geosite.dat
geosite.dat.sha256sum
geoip.dat
geoip.dat.sha256sum
~~~

脚本检查 Release/资产身份、API SHA-256 digest、文件大小及两份 sidecar 摘要，下载后复查固定 Release 的资产是否变化，成功后记录公开来源并生成新的独占批次；失败不覆盖历史有效批次，也不更新用户运行数据库。

[本地选择库](<../tools/release-geodata.ps1>) 在自动选择时要求公开上游来源记录：优先有效的 `release-geodata`，其次最近有效的 `release-geodata-*` 批次，每次重新核验摘要。文件不跨批次拼接，日期旧不触发自动联网。

`-GeoDataRoot` 可显式指定工作区相对下载批次；指定无效时直接失败，不自动换源。显式路径仍须由维护者准备为官方可核验的公开批次，不能用自造 sidecar 代替公开来源证据。普通构建、打包和本地选择均不联网；无有效本地资源时先单独准备，不自动退回用户运行区。

## 5. 本地采用与打包

仅在正式工作区资源齐备、源码和版本资源一致、明确需要采用新构建时操作。先从托盘正常退出启动器，并确认启动器/内核都已退出；不强杀进程、不覆盖运行文件。

~~~powershell
# 本地默认回归、构建、采用、打包和集中核验：
.\tools\build-release.ps1 -Publish
# 如 Node 不在 PATH：
# .\tools\build-release.ps1 -Publish -NodePath 'C:\path\to\node.exe'
~~~

该流程重新受控构建，不直接提升隔离测试 EXE。默认回归失败、跳过整套测试或构建元信息不符时不能提升；旧入口和旧发布产物按受控流程保留，禁止覆盖同名不同来源的包。

提升会先把旧启动器和旧根清单保存在 `archive/promotions/<事务标识>/`，再切换并校验两者的摘要。若自动回滚受文件占用等原因阻断，先释放占用、保留归档与 `archive/promotions/pending.json`，然后重试同一条 `-Publish` 命令恢复前态。存在待恢复事务时，单独打包会拒绝执行；完成提升不等于完成打包。

如正式入口已采用，且源码、工具与构建身份未变化，只需打包一次：

~~~powershell
.\tools\build-release.ps1 -PackageOnly
~~~

这不是补做应用验收，不能把“打包检查通过”写成“应用测试通过”。若维护脚本已变化使旧构建来源校验不符，重新执行受控构建，不改旧清单来绕过检查。

包名格式：`MihomoLite-v<version>-<启动器SHA-256前12位>-win-x64.zip`。同版本的包仍按摘要区分；禁止直接压缩整个工作区或整个运行数据目录。

## 6. 核验与 GitHub 公开边界

统一发布/只打包入口会集中执行 [只读约束检查器](<../tools/check-workspace.ps1>)；如需要独立检查，运行：

~~~powershell
.\tools\check-workspace.ps1 -RequireGeoData -VerifyPayload
~~~

检查正式入口、源码版本资源、本地根/发布清单、ZIP 内启动器及载荷 SHA-256、摘要清单与双 DAT 规则。缺文件、空数据库、摘要不一致或载荷超出白名单时停止，不靠语义版本相同放行；不要手工删改 ZIP 后继续沿用旧摘要。源码已有较新候选、仅核验既有正式部署时，可运行 `.\tools\check-workspace.ps1 -VerifyAdoptedRelease -RequireGeoData -VerifyPayload`。该模式仍验证 EXE 版本、哈希、发布清单与全部载荷，但不证明候选已采用，不能用于发布新包。

发布前还需单独审核：

- 源码与 ZIP 是不同公开对象。源码提交不包含运行组件、用户数据、缓存、归档或本地构建身份；完整包只上传审核后的白名单资产及其摘要。
- 包内说明采用 [README](<../README.md>)、[开发指南](<DEVELOPMENT.md>)、[发布指南](<RELEASE.md>)、[精简更新记录](<CHANGELOG.md>)，公开文档相互链接应可用；原本地维护/采用/诊断历史不进入公开包。源码导航链接在 GitHub 仓库中查看，完整包不必附带源码。
- 不包含真实订阅 URL、完整用户 YAML、配置列表、自定义规则、API 密钥、代理恢复记录、备份、日志、浏览器资料或私有数据库。
- 发布说明列出启动器/组件版本、资产 SHA-256、实际执行的测试与跳过项。`sourceVerified` 只表示受控构建对应源码，不表示所有真实节点、Windows 系统代理、重启/断电及原生窗口场景已验收，也不证明手动 TUN 的 UAC、驱动或路由已验收。
- 当前本地已有的历史包不会因文档或流程维护而自动重打；历史身份记录不追溯改写。本地打包与 GitHub 上传是两件事：正式资产由 Actions 工作流在通过全部校验后上传，维护者不手工覆盖已有 Release。

**本地核验成功不等于完成 GitHub 发布。** 只有工作流发布成功后，完整安装包才会出现在 [Releases](https://github.com/orignn/Mihomo-Lite/releases)；在此之前用户只能获取源码，不应把 GitHub 自动生成的 Source code 压缩包当作安装包。未配置完整包资源或第三方许可材料不齐时，工作流会失败关闭，不生成安装包。

## 7. 许可证

本项目未指定主许可证，未提供项目级 LICENSE；不擅自假定 MIT、GPL 或其他许可。第三方内核、面板、依赖和 Geo 数据按各自条款使用，完整包分发时保留所需的第三方许可材料。源码公开本身不授予任意再分发授权。完整包的归属、更新义务与限制见 [第三方许可说明](<THIRD-PARTY.md>)，首页摘要见 [README 许可证部分](<../README.md#第三方组件与许可证>)。
