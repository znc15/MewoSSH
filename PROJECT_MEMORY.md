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

## 2026-12-27 移动端异步 PostUI 同步生命周期修复

- `internal/ui/mobileapp/controller.go` 提供 `postUI(fn) bool` 与测试钩子 `postUITest`（模拟真机 `mygo.Window.Update` 异步入队）；所有同步后台协程不再在工作协程内 `defer opCancel()`，而是通过 `finishSyncOp` / `posted` 在 UI 回调读取 `opCtx.Err() != nil` 之后再释放取消句柄，彻底消除真机上同步转圈结束但回调被静默丢弃的问题。
- 快照与冲突操作统一复用 `runWithPreparedSyncKey`（30s 超时 + 自动 `prepareSyncKey` 解锁），`RefreshSnapshotsAsync` 将交互式刷新错误与超时显式呈现在快照弹窗中；冷启动跳过生物识别门禁后无条件触发 `RefreshSyncStatusAsync()`。
