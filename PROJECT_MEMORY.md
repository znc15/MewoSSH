# MewoSSH 桌面端项目记忆

工程约束、构建命令和视图约定见 [AGENTS.md](AGENTS.md)。

## 2026-12-13 同步与账户

- 在「数据与同步」中直接切换后端。关闭保留原关联，跨后端切换和主动解除关联通过 `Store.ResetSyncTracking` 的事务保护未处理冲突。恢复快照、批量采用云端版本仍保留确认。
- 最近一次手动或自动同步的结果单独保存在 SQLite 偏好 `mewossh.sync.last_result`。仅同步完成时更新，摘要由安全的统计信息生成。合并前保护快照由 `internal/sync/merge_snapshot.go` 写入本机保险箱保护的 `workspace_snapshots`，独立于云端快照保留策略。
- 登录弹窗打开后才请求认证配置。邮箱验证码的用途为 `register` 或 `login`；发送验证码的极验挑战用途为 `send_code`。系统浏览器回调与轮询在 UI 线程共用一次性消费逻辑，关闭弹窗即取消。OAuth 复用桌面 PKCE。
- Pro 入口在「数据与同步」和「关于」。打开预览才拉取套餐配额，仅预览价格。原生场景：`settings-auth`、`settings-auth-login`、`settings-sync`、`settings-pro`。
- 桌面端使用 `assets.RegisterDesktopFonts`，旧版 `RegisterFonts` 兼容需要 SC 别名的调用方。Windows 在首帧前应用已有的 68 MiB 工作集预算，避免隐藏启动时等待渲染；多会话与重负载按 `cmd/mewossh/memory_windows.go` 调整。

## 2026-12-19 开机自启

- 「设置 → 常规 → 窗口与后台驻留」通过 `internal/ui/workspace/autostart.go` 复用 `mygo.App.OpenAtLogin` 与 `SetOpenAtLogin` 接入三平台原生开机自启，默认关闭，不加入跨设备同步白名单；`--smoke-shot` 跳过原生注册，启动与打开设置时按系统真实状态对齐。

## 2026-12-22 Android 手机版

- 移动端目标平台为 Android，入口为 `cmd/mewossh/main_android.go`（`//go:build android`），桌面入口均加上 `//go:build !android`，保持桌面端 `CGO_ENABLED=0` 与 `-tags=mygo_nowebview` 零回归。
- 界面层位于 `internal/ui/mobileapp/`，采用 MyGo 原生 `mygo/ui` + `mygo/ui/mobile` 五栏架构（主机、终端、文件、工具、设置），与桌面端共享全部核心包（`core`/`storage`/`vault`/`ssh`/`sftp`/`tunnel`/`monitor`/`sync`/`backup`/`theme`）。
- 终端渲染采用离线打包嵌入的 `xterm.js`（`internal/ui/mobileapp/termweb/`，已提交 `dist/` 产物），经 JSON-safe `mygo.BindAs("MobileTerm", reg.RPC())` 与 128 KiB 环形缓冲桥接 SSH PTY，支持吸顶 `Ctrl`/`Alt` 辅助键栏、双指缩放、终端搜索、OSC 7 CWD 跟随。
- 凭据与生物识别：`internal/vault/kek_android.go` 将默认设备 KEK 存于 Android 应用私有 FBE 沙盒 `files/device.kek`（`0600`，配合 `android:allowBackup="false"` 避免云备份与 Keystore 脱节导致的 `mygo: keystore: null`，并兼容迁移旧版可读的 `mygo.Secrets` 条目；零密文异常自动自愈，有密文时锁屏提供显式重置恢复）。同步状态共用 `mewossh.sync.last_result` 与跨后端冲突保护；手机端 MewoCloud 极验通过 `internal/ui/geetest/` 在应用内沙盒 WebView（`Untrusted: true`）直接完成并提交 Geetest v4 参数（不跳转外部浏览器），OAuth/PKCE 仍走 `mewossh://auth/callback` 深链。桌面端保持零 WebView（`-tags=mygo_nowebview`）不变。
- 打包命令：`.\scripts\build-android.ps1 -Arch arm64 -Out "bin\android-dist"`。该脚本在 `.mygo/gradle-home` 下写入无 BOM 的 `init.d/fix-sqlite-cmake-windows.gradle` 规避上游 `mygo@v0.11.1` 在 Windows 下 SQLite CMake 反斜杠转义问题、注入 `android:allowBackup="false"`，并自动透传本机代理到 `GRADLE_OPTS`。

## 2026-12-26 图标重塑与移动端云端诊断

- 应用图标资产升级为「曜石底板 + 原铝猫头外壳 + 下沉式曜石终端视窗 + 翡翠光标」双源文件体系：`assets/mewossh_icon.svg`（桌面端与全端应用内图标）与 `assets/android_icon_foreground.svg`（Android 108dp 自适应前景层，缩放 0.76 落于 66dp 圆形安全区，配合 `#151820` 背景与启动页）。运行 `go generate ./assets` 同步生成 `mewossh_icon.png` 与 `android_icon_foreground.png`，并由 `assets/icons_test.go` 校验无不支持 SVG 特性且字节一致。
- `cmd/mewossh/main_android.go` 在 `init()` 中为 Android 14+ 补充 `/apex/com.android.conscrypt/cacerts` 到 `SSL_CERT_DIR`；`internal/sync/provider_mewocloud.go` 与 `internal/ui/mobileapp/vault_sync_actions.go` 识别 Cloudflare `Cf-Mitigated: challenge` 与 HTTP 403/5xx 状态码并给出明确错误提示。
- 手机端云端同步已与桌面端对齐无感自动密钥派生（移除全部手动「同步密钥/口令/恢复密钥」入口）：登录 MewoCloud（或保存 S3/WebDAV）时按与桌面端逐字节一致的 `HMAC-SHA256("mewossh.sync.wrap.v1\x00...")` 派生包装密钥并经本地保险箱密文持久化至 `mewossh.sync.wrap.*` 偏好，跨端自动解锁已有桌面端端到端信封；同步任务由 `syncEpoch`、`syncWorkerMu` 与 `syncVaultLocked()` 串行保护，并在坏设备保险箱重置时同步清理旧包装密钥偏好、加密冲突表与本地合并快照。

## 2026-12-27 移动端异步 PostUI 同步生命周期修复与原生自动更新

- `internal/ui/mobileapp/controller.go` 提供 `postUI(fn) bool` 与测试钩子 `postUITest`（模拟真机 `mygo.Window.Update` 异步入队）；所有同步与更新后台协程不再在工作协程内 `defer opCancel()`，而是通过 `finishSyncOp` / `posted` 在 UI 回调读取 `opCtx.Err() != nil` 之后再释放取消句柄，彻底消除真机上同步转圈结束但回调被静默丢弃的问题。
- 快照与冲突操作统一复用 `runWithPreparedSyncKey`（30s 超时 + 自动 `prepareSyncKey` 解锁），`RefreshSnapshotsAsync` 将交互式刷新错误与超时显式呈现在快照弹窗中；冷启动跳过生物识别门禁后无条件触发 `RefreshSyncStatusAsync()`。
- 新增 Android 应用内签名自动更新与「关于」模块：`internal/mobileupdate/` 通过 `mygo-plugin.json` + `ApkInstallerPlugin.kt` 注册原生 `apkinstaller` 插件（合并 `REQUEST_INSTALL_PACKAGES` 权限、先解析 `canonicalFile` 校验 `.apk` 后缀并严格限制于 `updates` 子目录，借由 `FileProvider` 调起系统安装器并支持未知来源权限返回自动续装）；更新清单 `update-android-<arch>.json` 与桌面端共用 `mygo.json` Ed25519 公私钥与 SHA-256 摘要验签，下载使用每轮独立 `.part` 临时文件与 60s 停滞看门狗，锁屏自动取消在途更新且浏览器降级仅放行可信更新源 HTTPS 域名；`scripts/build-android.ps1` 构建后自动调用 `scripts/gen_android_manifest.go` 产出签名清单。设置页新增「软件更新」（支持启动 6 小时节流自动检查开关、下载进度条与内嵌更新日志）与「关于」（版本、技术栈、官网/GitHub 与开源许可抽屉），底栏「设置」在无同步冲突时提示新版本圆点。
- 手机端终端字体与排版升级：`assets.EmbeddedFontsFS()` 零冗余复用已嵌入的 `JetBrainsMonoNerdFontMono-Regular.ttf`、`JetBrainsMono-Regular.ttf` 与 `HarmonyOS_Sans_SC_{Regular,Bold}.ttf`，由 `termweb.FS()` 挂载到 `/fonts/*.ttf` 并在 `init()` 中注册 `.ttf` → `font/ttf` MIME；`termweb` 默认字体为 `"JetBrainsMono Nerd Font Mono", "HarmonyOS Sans", monospace`，默认行高 `1.05`（配合 JetBrains Mono 内建 `1.320` 行高比形成约 `1.39x` 视觉行距），边距采用 `#term-root` `position: fixed` 四边偏移避开 `FitAddon` 裁切且初始背景 `transparent`，字体异步加载完成通过 `_charSizeService.measure()`、`handleDevicePixelRatioChange()` 与 `loadingdone` 重测刷新；`MobilePrefs` 扩展界面字体、终端字体/自定义逗号列表、字号（10..24）、行高（1.00..1.60）、整数像素字间距（-1..3）、画面边距（紧凑/标准/宽松）、光标样式与闪烁、回滚行数及 5 套终端配色，`SavePrefs()` 通过序列号与独立写锁合并并发落盘，在设置页「外观与界面 / 终端与排版」（带实时预览）及终端「更多 → 字体与排版」抽屉中均可实时生效。
- 手机端桌面全量对标、同款连接动画与全站动效体系（Waves 1–5）：
  - 连接一致性与动效：`connect_cat.webp` 移至共享包 `assets/connect_cat.go`（`assets.ConnectCatWebP()`），桌面端与手机端 `internal/ui/mobileapp/connect_scene.go` 复用同一插画与 30fps 网线贝塞尔信号脉冲自绘；阶段进度（`0.25/0.45/0.82/1.0`）、5 次指数退避重连（`2/4/8/16/30s`，含首次拨号瞬态错误）、取消保留会话卡片、逐秒倒计时/停止重连/编辑配置与同主机连接去重全部对齐桌面端；`motion.go` 与 `ui_primitives.go` 统一接入启动轻过渡、440ms 主题径向擦除、方向切页 `TransPage`、按压微缩放 `AnimPress`、`mAnimatedTrack` 平滑进度条、`.Clip()` 滚动数字 `mNumericText`、列表交错与 `ReduceMotion` 守卫。
  - 5 大功能模块全量对标：主机（3 级文件夹管理、表单 15s 测试连接 RTT 与保存并连接、`~/.ssh/config` 与多客户端文件/粘贴批量导入 `import_actions.go`）、终端（`termweb` `searchAddon.onDidChangeResults` 命中计数、多行粘贴确认、多会话群发广播、快捷命令历史与片段分类/收藏/多目标发送）、SFTP（路径编辑/复制、按主机持久化书签/常用/最近 `sftp_library.go`、`internal/filesearch` 远端搜索、`svc.FollowText` 实时日志 `tail -f`、编辑器 LCS 差异对比与未保存确认、上传目录选择与默认冲突策略）、监控与工具（1/5/15 分钟 GPU 自绘折线图 `history_charts.go`、8 栏服务器详情含 `monitor.LookupIPPurity` 隐私脱敏检测 `server_detail.go`、进程搜索排序分页、端口转发与代理编辑、密钥分组/256 KiB 文件导入/详情与安全 POSIX 部署命令）、设置与同步（中英文设置搜索、8 色板+Hex 自定义强调色、空闲锁定时长/保活/多行粘贴/冲突策略、前台非阻塞自动同步 SSE/Ticker 监听与自动快照 `internal/sync.Engine.SyncDelta`、冲突 `ResolveKeepBoth`、已授权设备管理与网页控制台、覆盖移动端全视图的 `locale.go` 中英文实时双语切换）。
