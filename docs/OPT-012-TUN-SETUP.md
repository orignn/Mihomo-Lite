# OPT-012：TUN 首次安装、修复与可信引导

当前采用身份以 [CURRENT.json](<../CURRENT.json>) 为准。**v0.6.57 及旧发行版本没有独立安装向导**，须先由管理员用独立核验的可信完整包准备受保护安装器；单纯重下或启动旧版不会重建被删除的目录。

**本机 v0.6.58 选择手工管理员部署。** 已核对固定安装器与同一启动器构建的四个运行文件及权限，见[本机安装记录](<../.cache/tests/release/v658-local-manual-20261212/installed.json>)。这不启用未经可信发布者验证的自动首装，也不算自动向导或实际连接验收。日常以普通权限打开启动器，再自行选择 TUN 并确认连接的管理员提示。

在另一台没有安装过的 Windows x64 电脑上，可用[独立 TUN 首次部署工具](<OPT-012-TUN-PORTABLE-DEPLOY.md>)，直接选择原始完整 ZIP，核验后由管理员确认；不用手工复制到受保护目录。它独立于下文的应用内向导。

## 应用内安装／修复向导（v0.6.60 候选起取消商业签名门槛）

1. 解压可信来源的完整同版发布包，以普通权限打开启动器。在首页连接模式中选 TUN，保持断开，点「安装／修复 TUN 组件」。不要求先导入配置，也不需要浏览或选择安装路径。
2. 校验与当前启动器字节、版本及固定内核匹配的 Ed25519 发行组。缺材料或校验不符不发起管理员请求。若受保护安装器已经匹配，仅在运行组件仍需提交时确认一次 Windows 管理员提示；都匹配则只报告就绪。
3. **v0.6.60 起**，首装（两个目录都不存在）、误删安装器或安全迁移已知旧安装器时，不再强制要求启动器带有 Windows Authenticode 商业代码签名证书；只要通过 Ed25519 发行组校验，即可在用户主动确认 Windows 管理员提示（UAC）后准备受保护安装器。核对 Windows 管理员提示中的程序路径再决定是否同意。第一次确认准备受保护安装器；如还需重建或更新运行组，会出现第二次确认。不会直接从解压目录提升未通过 Ed25519 校验的安装器。
4. 成功显示「TUN 组件已就绪，未启动 TUN」。要使用 TUN，再导入或选择兼容配置并另点「连接 TUN」，按连接的 Windows 提示确认。安装、失败或取消都不启动内核或更改系统代理、订阅、规则。若已经批准一阶段再取消后续操作，先前完成的安全步骤不会撤销；可用同一包重试。安装期间退出会等系统确认或已批准事务结束，关闭网页不会中止已批准事务。

## 路径与恢复

- 安装器：`%ProgramFiles%\MihomoLite-TUN-Setup\MihomoLite-TUN-Setup.exe`。
- 运行组：`%ProgramFiles%\MihomoLite-TUN\` 内的 `MihomoLite.exe`、`mihomo.exe`、`tun-release.json`、`tun-release.sig`。`%ProgramFiles%\MihomoLite\` 不是当前 TUN 的受保护目录。
- 所有受保护对象须在可信本地卷、可信父目录，拒绝重解析点、额外文件硬链接、不可信所有者或可被普通用户写／替换的对象。向导不创建服务，不授予普通用户写权限，不关闭 UAC。Windows 信任校验只用本机已有的信任信息；不导入证书或变更验证策略。
- 安装与连接共享活动会话隔离，安装受同一全局互斥和 pending 检查约束。运行组是四个固定文件的有日志事务，不是 active 槽位切换。降级、同版不同组件、未知旧安装器，以及有待恢复日志或清理未确认时都可能拒绝。崩溃后由管理员核对并恢复，不能直接删除日志来绕过失败。兼容原有可信手工安装路径，但它不等同于向导验证了完整的签名发行组。
- [成功备份保留政策](<OPT-012-TUN-BACKUP-RETENTION-20261211.md#L5-L21>)仅裁剪成功且可重新核验的备份：本次加最近两份。旧无标记、异常、失败、占用或待恢复现场可能使磁盘目录数超过三。v0.6.57 正式包中没有启用该安装器。

## 发布材料

- 启动器构建的 `-TunReleasePublicKeyBase64` 与专用安装器的 `main.releasePublicKeyBase64` 必须使用同一独立确认的 Ed25519 公钥。普通／GitHub Actions 构建当前不嵌入配套材料；不能从包本身临时信任一个新公钥。发行私钥保存在项目外；本机管理员手工部署的清单复用原信任，由授权签名器离线签发，私钥不进工作区或包。
- `tun-update` 固定含 `MihomoLite.exe`、`mihomo.exe`、`MihomoLite-TUN-Setup.exe`、`tun-release.json`、`tun-release.sig`。使用 [发行清单签名工具](<../tools/tun-release-sign.go>) 签发绑定最终分发启动器字节及其他组件的 Ed25519 清单；若未来额外对 EXE 做 Authenticode 代码签名，须在签发 Ed25519 清单之前完成（事后对 EXE 加签会改变其 SHA-256）。
- v0.6.60 起应用内首次安装不再强制要求 Windows Authenticode 发布者签名，但仍强制校验 Ed25519 发行清单与三项载荷摘要，且运行组仍由固定受保护安装器独立验签和提交。没有真实签发材料和干净 Windows 验收时，不把隔离测试当作首装通过。具体交接和实机通过标准见[发布验收清单](<OPT-012-TUN-RELEASE-ACCEPTANCE.md>)。

## 2026-12-11 验证与未采用状态

- [候选构建清单](<../.cache/build/0.6.58-20261211T140548160Z/build.json#L1-L10>)：Windows x64，SHA-256 `47488ae8481c0e8a1ab4de5adaab11bcaa9de973f7ca24734a7c2e189e0bbc9a`。候选未发布签名，不替换日常入口。
- [非发布流水线](<../.cache/tests/build-pipeline/20261211T140540146Z-ff3c454e/pipeline.json>)通过，80.52 秒；受控构建及默认回归 65.59 秒。Go 458 个顶层、2030 个子用例通过，30 个顶层跳过；Node 290 项通过，无跳过。[日志](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/build-pipeline-final.log>)。首轮旧的前端隔离夹具缺少新状态字段，报 `ReferenceError: tunSetupBusy is not defined`；补齐夹具后复跑通过，首轮[失败记录](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/settings-target-before.log>)保留。
- [Go 专项](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/go-target.jsonl>)与首页脚本夹具区分两个目录皆缺、仅缺之一、已匹配、取消后的占用与无自动连接；验证签名门槛拒绝无签名输入、接口不接受来源路径或其他参数，以及备份导出与安装不能重叠。正向安装阶段使用隔离替身，不是实机提权验收。用独立摘要核对既有和保留版安装器，仅对 v0.6.57 发行组离线验签通过；不能用这个结果宣称 v0.6.58 已签发或安装。
- 流水线复测 [501 份受保护文件](<../.cache/tests/build-pipeline/20261211T140540146Z-ff3c454e/pipeline.json#L307-L314>)无增删改（含用户运行区、日常入口、正式包及签名组件材料）。[日常入口](<../MihomoLite.exe>)仍是 v0.6.57，SHA-256 `d67b1dbac7b128375dadddaae3fdca79224e82ee3198675a35bf8f817d393123`。两个固定 Program Files TUN 目录仍不存在。未触发真实 UAC、安装、启动 TUN、改动系统代理或清理真实备份。
- [工作区检查记录](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/workspace-check.log>)退出 1，12 项是候选 v0.6.58 与保留的正式 v0.6.57 的版本／ZIP／安装器锚差异；以实际正式版本指定 0.6.57 验证其本地 TUN 组通过。按检查器规则保留失败的[验签暂存](<../.cache/tests/release-tun-verify/run-4bf795b54a364b78ab49ce1648e8643d/>)，不当作发布通过。没有旧正式版本或用户数据归档；[旧版本资源副本](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/rsrc-0.6.57.syso>)及[未采用的 PowerShell 引导草案](<../.cache/tests/opt012/setup-wizard-20261211T135000Z/rejected-bootstrap-draft.ps1>)仅保留在隔离缓存，后者未运行且不在候选或分发材料内。
