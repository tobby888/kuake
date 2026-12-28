# 夸克网盘桌面登录适配交接说明

更新时间：2026-12-27

仓库：`https://github.com/tobby888/kuake.git`（分支 `main`）

## 0. 最新增量：独立 WSG 登录（不依赖官方客户端）

2026-12-27 本轮已把 Windows 7.7.5.1119 的二维码取码、轮询与登录后材料从 `quark.dll` 还原到 Go：

- 新增 `pkg/quark/native_wsg.go`、`pkg/quark/native_account.go` 与测试；恢复 HMAC-SHA1 签名、AES-128-CBC WSG 密文、账号表单签名/百分号编码、`/wsg_access` 三阶段账号 API、`uId/uid_wsg/kps_wg/sign_wg/vcode/__kuus/__uus` 本地派生。
- `quarkdav login` / TUI 的 `auto` 默认改走 `native`（独立实现，不启动官方进程）；`official` 才显式使用隔离官方桥，`public` 为旧 CAS 诊断。
- 真实网关已验证：独立实现取到新游客 token（20000），轮询返回 55401，无效 token 返回 55402；Go 测试和捕获的官方密文逐字节一致。CLI 2 秒超时实测未新增 `quark.exe`、未写会话。
- **真实手机扫码已通过**：`quarkdav login --qr-mode native` 经用户扫码确认后退出码 0，保存真实 `__kuus`/`__uus` 与 `kps_wg`/`sign_wg`/`vcode`，全程无新增官方进程。随后独立进程 `quarkdav whoami --session ...` 返回“独立原生登录会话有效，账号：夸父0134”，`/1/clouddrive/member` 返回 `code=0/member_type=SUPER_VIP` 并下发 `ctoken`；独立 Chrome 复放得到同一账号资料。
- 真机发现并修复一处关键细节：`getUserBasicInfoByServiceTicket` 实际响应不含昵称时，native 兜底是 `夸父+uid末四位`，不是 uid 原值；`kps_wg` 与 `sign_wg` 都覆盖该昵称。
- Drive `403/14007` 已解决：官方渲染器出网 URL 额外带 `bi/ch/la/nt/nw/pf/mt/ut`，独立 Go 已补齐；短时 `__kuus/__uus` 每次请求前重算。第二次真机扫码确认随机 UTDID 仍会触发 `32009 device limit`，改为只读发现并使用本机已注册 UTDID（`QUARKDAV_NATIVE_UTDID` 可覆盖，老 `qre…` 会话自动迁移并写回），member 与文件接口均通过。
- 真实新会话最终验证（纯 Go，无新增官方进程）：递归列举 108 个目录/545 条/350 文件；12 个真实文件范围读取 12/12 成功；重建 `dist\quarkdav.exe serve --read-only` 的 WebDAV 根 PROPFIND 返回 207，递归与 `GET Range: bytes=0-31` 返回 206/32 字节。下载 CDN 只接受单独刷新的 `__kuus`，同时发 `__uus` 等完整 jar 会误判 auth expired；原生会话 CDN 请求已只附带 `__kuus`。真机只读实测，未对真实网盘做写入/改名/移动/删除。
- TUI 持久化修复：`__kuus/__uus` 按官方主进程 `loopCheckUUS()` 的 30 秒周期重算，不再每个请求触发落盘；刷新状态、账号/票据/会员类型变更和并发写入均在同一临界区串行处理，首次请求会像官方 `queryAll()` 一样立即生成新值，下载 CDN 的 401/403/412 重试会强制刷新一次。保存错误保留底层 OS 原因。原子替换最多重试 5 次，失败时保留旧文件备份并恢复。检测到低完整性终端无法创建 `%APPDATA%\quarkdav` 临时文件时（Windows MIC Access Denied，不是 ACL 权限），默认会话路径回退到 `%TEMP%\Low\quarkdav\session.json`（可用 `QUARKDAV_SESSION_FALLBACK` 指定），首次可把现有只读会话复制到低完整性临时目录。Windows 上旧 native 会话也不再启用官方 Electron bridge，避免 TUI 启动等待官方客户端。
- 详细证据、算法与剩余边界见 `docs/native-login-reverse.md`。下方第 1 节起为此前“依赖官方客户端桥”阶段的历史结论，保留作对照。

## 1. 当前结论

`quarkdav` 的 macOS 二维码登录已经按官方客户端逻辑接通，但**生产路径依赖本机安装官方客户端 `/Applications/QuarkCloudDrive.app`（本机为 7.7.5.841 arm64）**。

关键变化：

- 不再试图用 Go/tls-client 伪造 TLS、HTTP/2、请求头来硬过网关。
- 二维码在隔离启动的官方 Electron 客户端中完成扫码、确认和 native 会话签发。
- 登录后的第一方 macOS API 请求（`ValidateSession`、目录、上传/下载取链、账号资料等）通过官方 Electron 渲染器的 XHR 执行。
- Go 仍然负责：二维码 URL 生成、轮询驱动、查询参数构造、响应结构校验、错误处理、Cookie 同步、重试、业务逻辑和 WebDAV。
- `client.Close()` 负责关闭由该 Client 拥有的官方子进程并删除临时 profile。

限制：**未安装官方客户端的 Mac 目前不能完成可用登录**。纯 Go 直连 Drive 在真机上即使按官方请求头/TLS/HTTP2 抓包逐项对齐，仍被服务端拒绝为 `HTTP 403 / 14007: data is forbidden :[parms forbid]`；而同一登录态下官方 Electron 渲染器的 XHR 返回 `HTTP 200 / code=0`。

**2026-12-27 Windows 增量（历史官方桥阶段，已由第 0 节独立 native 路径取代）**：本机官方 Windows 7.7.5.1119 的主渲染器保留同构 `chrome.account`/`quantum.wsg`/`chrome.quarkBizPrivate` native 接口。本阶段已把官方桥抽成共享 `official_bridge.go`（`darwin || windows`），新增 Windows 桌面 profile、进程树/临时 profile 清理、版本化官方客户端定位，以及 Windows 二维码模板。Windows 当前默认 profile 为 `windows-desktop`；`PlatformWindows` 仍可显式固定旧的 `legacy-web`。Windows 的默认登录和后续 API 已改走纯 Go native，见 `docs/native-login-reverse.md`；`docs/windows-adaptation.md` 保留官方桥阶段记录。

## 2. 已验证与未验证边界

### 已验证

- 真实公开 CAS 扫码旧链路：手机确认后换票，Drive 请求返回 `HTTP 401 / 31001`，不可作为可用登录路径。
- 隔离官方客户端 QR 登录：可以取码、轮询、手机确认、读取 native 会话。
- 官方 native 会话字段：`uId`、`uid_wsg`、`kps_wg`、`sign_wg`、`vcode`、`service_ticket`；现代会话 Cookie `__kuus`、`__uus`。
- 官方渲染器真实请求：HTTP/2 请求头、客户端提示头、`Accept-Encoding`、`Priority`、WSG 三头、Cookie 作用域、查询编码和 TLS/HTTP2 指纹均已抓包并分析。
- 官方渲染器对验证 URL 的 XHR：真实网络（`cache=none`）返回 `HTTP 200`、gzip JSON、业务 `code=0`。
- Go 用官方渲染器作为浏览器 transport 的路径：
  - `ValidateSession` 可以由桥接的官方渲染器返回并校验列表；
  - `serve`/`whoami` 路径可以懒启动全新临时 profile 的官方客户端，通过 CDP 注入保存的 Cookie/X-U 头后发起 XHR；
  - 测试、`go vet`、相关 race、Windows 交叉编译、隔离官方 guest 测试通过；
  - 测试后无官方进程或临时 profile 残留。
- Windows 7.7.5.1119 隔离 guest（2026-12-27）：
  - 真实启动全新临时 profile 的官方客户端，确认 `getTokenForQrcodeLogin` 返回外层 `code=0`、token/trace 结构，`login(LOGIN_TYPE_QRCODE,{token})` 返回 `code=55401` 待确认，访客 `getUserInfo` 的 `uId/uid_wsg/kps_wg` 为空；
  - 确认 `quantum.wsg.sign/encrypt/decrypt` 与 `chrome.quarkBizPrivate.encryptOrDecrypt` 存在并可往返；
  - 捕获 Windows 主渲染器真实 UA（`Chrome/144.0.0.0 ... quark-cloud-drive/2.5.40`，无 Channel 后缀）、客户端提示头、`pr=ucpro&fr=win&sys=win32&ve=7.7.5.1119`、完整 `uc_param_str`、`__kuus/__uus` Cookie 作用域；
  - 修复目标选择：同名 Qwen 子渲染器也含 `/renderer/index.html` 且暴露 `chrome.account`，桥必须只选 `/clouddrive/renderer/index.html`；
  - guest sort XHR 经 clouddrive 主渲染器真实网络返回 `HTTP 401 / code=31001`；Go live 探针通过并确认无 `quark` 进程与临时 profile 残留；
  - `go test ./... -count=1`、`go vet ./...`、Windows 构建、Darwin/Linux 交叉构建通过。

### 历史官方桥阶段的待确认项（Windows 默认路径已由第 0 节独立 native 方案取代）

- 浏览器桥接架构下，真实手机扫码 → Go `ValidateSession` 成功 → TUI 后续文件操作成功的完整端到端复测。
- `serve`/`whoami` 从已保存现代会话冷启动官方 bridge 的真实账号验证（guest 注入路径已验证，真实认证尚未由用户复测）。
- Windows 7.7.5.1119：真实手机扫码 → native 确认/会话 Cookie → Go `ValidateSession` → TUI 文件操作/上传/下载的完整端到端复测；Windows `serve`/`whoami` 冷启动注入真实会话的验证同样未完成。

## 3. 当前实现结构

主要文件：

- `pkg/quark/official_bridge.go`（由 `native_login_darwin.go` 重命名并共享）
  - 隔离启动官方桌面客户端（临时 profile、回环 CDP、目标选择、平台清理钩子）；`darwin || windows`。
  - `LoginWithOfficialQR`：QR token/poll、确认后等待 native 会话、Cookie 过期判断。
  - `runOfficialRendererSortProbe`：通过官方渲染器 XHR 发 goenc/axraw 两种查询，缓存禁用、读取业务码，仅输出安全标签。
  - `configureInjectedSession`：全新 guest 官方实例注入 `.quark.cn` Cookie 和 `X-U-KPS-WG/X-U-SIGN-WG/X-U-VCODE`。
  - `fetchXHR`：在官方渲染器里执行 GET/POST XHR；处理 `X-U-Content-Encoding: wg` 解密（官方 `chrome.quarkBizPrivate.encryptOrDecrypt`）。
  - `syncCookies`：把 Chromium jar 最新 `__kuus/__uus` 同步回 Go `CookieStore`。
  - `officialQRURLFor(profile, token, traceID)`：macOS `1_uNQL3/640/mac` 与 Windows `8_iWD15/533/win` 的官方二维码模板。
- `pkg/quark/official_platform_darwin.go`
  - macOS 可执行路径、进程组启动与 SIGTERM/SIGKILL 清理。
- `pkg/quark/official_platform_windows.go`
  - 卸载注册表/常见目录/`QUARKDAV_OFFICIAL_QUARK_EXE` 解析，选择最高完整 `7.x.x.x\quark.exe`；`taskkill /PID /T /F` 清理进程树。
- `pkg/quark/browser_bridge.go` / `browser_bridge_other.go`
  - `browserBridge` 接口和 `browserBridgeFactory`；`!darwin && !windows` 为 `ErrOfficialLoginUnavailable` stub。
- `pkg/quark/chrome_transport.go`
  - `firstPartyChromeTransport`：
    - 浏览器 bridge 模式（生产 macOS/Windows 首选）；
    - Windows 无桥时使用 tls-client `Chrome_133` 近似（官方为 Chromium 144，仅作 fallback，不作为成功路径）；
    - TLS/HTTP2 指纹回退模式（用于 legacy、public 和自定义 Transport/测试）。
  - 自定义 Electron Chrome 130 TLS ClientHello 近似 profile、HTTP/2 HEADERS priority 参数（官方抓包 `Exclusive=true, StreamDep=0, Weight=219`）、GET/POST 精确头序。
- `pkg/quark/content_encoding.go`
  - Go 回退路径的 gzip/x-gzip/deflate/br/zstd 解码，带解压上限。
- `pkg/quark/query_encoding.go`
  - axios 风格查询编码（保留 `:`、`,`、`$`、`[`、`]`）。
- `pkg/quark/transport_retry*.go`
  - 幂等 GET 的瞬时网络错误有界退避，避免 403/14007 业务错误被重试掩盖。
- `pkg/quark/platform.go`
  - macOS profile：`pr=qk_clouddrive`、`fr=mac`、`sys=darwin`、`ve=7.7.5.841`、完整 `uc_param_str`、设备型号、UI 包络。
  - Windows desktop profile：`pr=ucpro`、`fr=win`、`sys=win32`、`ve=7.7.5.1119`、完整 `uc_param_str`、Windows 厂商名、无 Channel 后缀渲染器 UA/头；`platform_windows.go` 读取 BIOS 厂商名，`platform_other.go` 为非 Windows 测试提供回退。
- `pkg/quark/diagnostic.go`
  - 登录诊断文件安全写入（0600，只包含阶段、数值码、固定标签、结构信息）。
- `internal/tui/login.go`、`internal/tui/model.go`
  - 登录生命周期、`Client.Close()` 清理、错误阶段提示。
- `cmd/quarkdav/main.go`
  - CLI `login/serve/whoami` 均 `defer client.Close()`。
- `docs/macos-adaptation.md`
  - 逐轮 REA 证据、失败路径、抓包记录与实现细节，优先阅读。
- `docs/windows-adaptation.md`
  - Windows 7.7.5.1119 样本哈希、静态/运行时证据、profile 表、桥接实现与未验证边界。
- `README.md`、`docs/protocol.md`
  - 用户文档和协议说明，已同步当前架构与限制。

测试文件：

- `pkg/quark/official_bridge_test.go`：QR 模板（macOS/Windows）、native 字段映射、现代/legacy Cookie、模拟 Drive、目标选择回归、真实 guest bridge 探针。
- `pkg/quark/official_platform_windows_test.go`：Windows 版本目录选择与可执行路径覆盖测试。
- `pkg/quark/windows_desktop_test.go`：Windows 7.7.5.1119 渲染器头、完整 query 与 axios 原始分隔符测试。
- `pkg/quark/chrome_transport_test.go`：TLS profile 形状、头序、fake bridge、POST body、`Client.Close`。
- `pkg/quark/chrome_transport_live_test.go`：生产 guest 浏览器 bridge 真实启动/XHR/清理（需环境变量）。
- `pkg/quark/content_encoding_test.go`：响应解压、编码回退。
- `pkg/quark/session_native_test.go`、`validation_error_test.go`、`auth_errors_test.go` 等。

## 4. 构建与验证命令

### Windows（当前工作机，Go 1.25.5）

```powershell
go test ./... -count=1
go vet ./...
go build -trimpath -ldflags "-s -w" -o dist\quarkdav.exe ./cmd\quarkdav

# Windows guest 浏览器 bridge：全新临时 profile 启动官方 7.7.5.1119
$env:QUARKDAV_LIVE_CHROME_TRANSPORT = '1'
go test ./pkg/quark -run '^TestLiveWindowsChromeTransportGuest$' -count=1 -v -timeout 90s
Remove-Item Env:\QUARKDAV_LIVE_CHROME_TRANSPORT

# 官方 native bridge guest 探针（取码/待确认/访客账号/重连/渲染器探针）
$env:QUARKDAV_LIVE_NATIVE_HELPER = '1'
go test ./pkg/quark -run '^TestLiveOfficial(NativeBridge|RendererSortProbe)$' -count=1 -v -timeout 120s
Remove-Item Env:\QUARKDAV_LIVE_NATIVE_HELPER
```

本阶段实测：全量 `go test ./... -count=1` 通过；`go vet ./...` 通过；相关 `-race` 通过；`GOOS=darwin GOARCH=arm64 go build ./...` 与 `GOOS=linux GOARCH=amd64 go build ./...` 通过；Windows live guest 探针全部通过，结束后无 `quark` 进程或临时 profile 残留。`go run ./cmd/quarkdav login --timeout ...` 在 Windows 上进入 native 桥取码并在超时后退出，未写会话、未留二维码/临时 profile/官方进程。直接运行本工作区的 `dist\quarkdav.exe` 时，本次 DSH 本地沙箱不允许该新 exe 在 `%TEMP%`/`%LOCALAPPDATA%`/`%APPDATA%` 新建目录：桥接已加入“可执行文件所在目录”的回退，能越过建目录失败；但沙箱仍会阻止这个工作区 exe 启动的官方子进程完成初始化（只写出 Crashpad，无 `DevToolsActivePort`）。因此失败信息会明确指出 `restricted directory` 并提示复制到 `%TEMP%`；把同一个 exe 复制到 `%TEMP%` 后已验证可正常取码，超时退出且无残留。`dist/quarkdav.exe` 已由本次源码重建（见下）。

本次构建（`dist/` 被忽略）：

- `dist/quarkdav.exe`：13,325,824 字节，SHA-256 `38ACB30A62A16B31C6C897BAA5E634A9D92D3F481A41563CE6E1C464474C67E4`
- `dist/quarkdav-darwin-arm64`：12,081,058 字节，SHA-256 `3A1C453BD51219D7F8DCA68597246E2E5A3027C8FFCD307A8B73C4D96C159AD0`（交叉编译，未实机复测）
- `dist/quarkdav-darwin-amd64`：13,130,224 字节，SHA-256 `2AA50653DECBE6ED712DC4649B8C022A11977413110F8B5FC7C42DE59F327229`（交叉编译，未实机复测）

### macOS

```sh
cd /Users/jerry/Documents/kuake
go test ./... -count=1
go vet ./...
go test -race ./pkg/quark ./internal/tui \
  -run 'TestValidateSession|TestModernNative|TestLegacyNative|TestInvalidNative|TestSessionPersists|TestNative|TestOfficial|TestLoginReason|TestDriveRetries|TestEncodeQueryAxios|TestDecodeContentEncoding|TestDoJSON|TestChromeEligible|TestMacChromeHeaderOrder|TestElectronChrome130|TestCapturedOfficialHeaders|TestAttachedBrowserBridge|TestBrowserBridgePreserves|TestCapturedHeaderRejection' \
  -count=1

# 生产 guest 浏览器 bridge live 测试（会启动并清理隔离官方客户端）
QUARKDAV_LIVE_CHROME_TRANSPORT=1 go test ./pkg/quark \
  -run '^TestLiveMacChromeTransportGuest$' -count=1 -v -timeout 60s

# 官方 native bridge guest 探针
QUARKDAV_LIVE_NATIVE_HELPER=1 go test ./pkg/quark \
  -run '^TestLiveOfficial(NativeBridge|RendererSortProbe)$' -count=1 -v -timeout 90s

# macOS arm64 构建
go build -trimpath -ldflags '-s -w' -o dist/quarkdav-darwin-arm64 ./cmd/quarkdav
```

macOS 交接时最近构建（本轮只做交叉编译验证，未在 Mac 真机重测）：

- 文件：`dist/quarkdav-darwin-arm64`（`dist/` 被 `.gitignore` 忽略）
- SHA-256：`3a1c453bd51219d7f8dca68597246e2e5a3027c8ffcd307a8b73c4d96c159ad0`
- 大小：约 12M（12,081,058 字节）

运行登录：

```sh
./dist/quarkdav-darwin-arm64 tui
```

诊断文件：

```text
~/Library/Application Support/quarkdav/last-login-diagnostic.txt
```

诊断设计上不包含 Cookie/X-U/Token 值；如用户粘贴，仍可安全用于定位阶段、HTTP 状态、业务码、探针匹配标签。

## 5. 关键调试历史（避免重复走弯路）

完整过程见 `docs/macos-adaptation.md`，结论摘要：

1. 旧公开 CAS QR 登录在手机确认后换到的新会话被 Drive 拒绝（401/31001）。
2. 官方现代客户端登录成功后不再发放旧 `__puus/__pus`，改为 `uId/uid_wsg`、WSG 三字段、`__kuus/__uus`。
3. 官方主进程直连请求与渲染器请求是两条路径：主进程有 `guid`，渲染器拦截规则只有三个 `X-U-*`；不要给渲染器式请求加 `guid`。
4. 官方当前 `sortableList()` 需要完整列表查询参数；Go 旧实现过旧，已修复。
5. 浏览器请求头集合、Cookie 作用域、axios 查询编码、`Accept-Encoding`/`Priority`、解压都对齐后才能进入业务层。
6. TLS ClientHello 与 HTTP/2 HEADERS 指纹差异：官方 Electron 130 没有 cert compression/ML-KEM，ALPN 顺序 `http/1.1,h2`，HEADERS priority 权重 219，且头字段顺序**不是字母序**；相关抓包都在 macOS adaptation 文档。
7. 即便以上全部对齐，Go 直连真实账号仍返回 14007，而官方 Chromium XHR 返回 `code=0`，因此最终改用官方渲染器作为生产 macOS API transport。

## 6. 下一步：真正脱离客户端需要的 native RE

当前只是“通过安装的官方客户端完成登录与 API”，并未复现 native 登录算法。若目标是完全不安装官方客户端，需要继续逆 native 层：

1. 定位 native binding：
   - `chrome.account.getTokenForQrcodeLogin` / 轮询 / `getUserInfo`；
   - `quantum.wsg.encrypt/decrypt`、`getWsgEnUID`；
   - `chrome.quarkBizPrivate.encryptOrDecrypt`。
2. 在 macOS 上通过 LLDB/Frida 动态 hook，记录二维码登录流程的 native 输入输出、返回值长度/结构、随机数来源和签名输入（不要提交真实凭证）。
3. 反汇编 `QuarkCloudDrive Framework`（7.7.5.841 约 218MB）、`app.asar`（约 210MB）、`xdrive.node`、`libunet.dylib` 等；必要时结合 Windows 官方客户端（更容易用 x64dbg/Frida 调试）提取共用 WSG/登录协议，再回填 macOS 实现。
4. 用独立 Go/helper 复现 native account 签发与 WSG 逻辑，在干净环境验证二维码登录、会话校验和服务端 200。
5. 若最终要做 Windows 版客户端，需要切到 Windows profile（Windows 官方客户端/UA/平台参数），不能直接套用 macOS profile。

注意：服务端可能仍依赖官方 Chromium 的完整 TLS/HTTP2/完整性指纹；如果逆出算法但服务端仍拒绝直连，独立实现可能仍需携带精简 Chromium/Electron 运行时，而不是纯 Go HTTP。

### Windows 后续优先级（2026-12-27 后）

1. 在 Windows 用新构建执行 `quarkdav login`（默认 auto 会启动隔离 Windows 官方客户端）并用真实手机扫码，记录失败阶段；不要提交二维码/token/Cookie。
2. 若确认后仍报 Cookie 未刷新，检查 `getUserInfo` 的 `uId/uid_wsg/kps_wg` 与 `Network.getAllCookies` 的 `__kuus/__uus`；检查 `getUus` 参数和 flush 时机。
3. 真机验证 Windows 的目录列表、上传/下载取链与 CDN Range；特别验证无 Channel 后缀的渲染器 UA 是否影响大文件 `/file/download`。
4. 纯 Go 脱离客户端仍需继续逆 `quark.dll`/相关 native 模块的 WSG 登录与加解密算法；本阶段只完成绑定定位和隔离桥接入。

## 7. 安全与协作约定

- 不把 `session.json`、Cookie、token、QR PNG、临时 profile、真实诊断值提交到仓库。
- 真实启动官方客户端必须使用全新临时 profile，并清理进程组和目录。
- 不要在日志、测试快照或 handoff 中写入真实凭证；探针只输出固定标签和数值码。
- 修改后至少运行 `go test ./...`、`go vet ./...`、相关 race 和隔离 guest live 测试。
- `dist/` 不提交；发布包由构建命令生成。

## 8. 本次 Windows 构建与变更摘要（2026-12-27）

- 共享桥：`pkg/quark/official_bridge.go`（自 `native_login_darwin.go` 重命名，构建标签 `darwin || windows`）；`official_platform_darwin.go` / `official_platform_windows.go` 提供平台启动与清理钩子。
- 目标选择修复：仅连接 `/clouddrive/renderer/index.html`，排除 Windows 官方客户端中更早出现、同样暴露 `chrome.account` 的 Qwen 子渲染器。
- Windows profile：`platform.go` 新增 `PlatformWindowsDesktop` 与 `DefaultWindowsDesktopUserAgent`；`PlatformAuto` 在 Windows 选桌面 profile，`PlatformWindows` 仍固定 legacy；`platform_windows.go` 读取 Windows BIOS 厂商名；新增 `winSecCHUA*` 环境与 client hints 分支。
- Windows 官方路径：`official_platform_windows.go` 读取卸载注册表定位安装根并选择最高完整版本 `quark.exe`；`QUARKDAV_OFFICIAL_QUARK_EXE` 可覆盖；进程树通过 `taskkill /T /F` 清理并重试删除临时 profile。
- 二维码：`officialQRURLFor` 按 profile 生成；Windows 为 `https://su.quark.cn/8_iWD15?...&client_id=533&...&platform=win`。
- 测试：`official_bridge_test.go` 在 Windows 编译运行并新增 Windows URL/目标选择断言；新增 `official_platform_windows_test.go`、`windows_desktop_test.go`；修复 `session_native_test.go` 在 Windows 对 POSIX `0600` 的错误断言（Windows 仅校验内容与持久化，权限依赖用户目录 ACL）。
- 文档：新增 `docs/windows-adaptation.md`；同步 `README.md`、`docs/protocol.md` 与本案。未改动/提交任何真实凭证或官方二进制到仓库。
