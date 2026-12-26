# 夸克网盘 macOS 登录适配交接说明

更新时间：2026-12-27

仓库：`https://github.com/tobby888/kuake.git`（分支 `main`）

## 1. 当前结论

`quarkdav` 的 macOS 二维码登录已经按官方客户端逻辑接通，但**生产路径依赖本机安装官方客户端 `/Applications/QuarkCloudDrive.app`（本机为 7.7.5.841 arm64）**。

关键变化：

- 不再试图用 Go/tls-client 伪造 TLS、HTTP/2、请求头来硬过网关。
- 二维码在隔离启动的官方 Electron 客户端中完成扫码、确认和 native 会话签发。
- 登录后的第一方 macOS API 请求（`ValidateSession`、目录、上传/下载取链、账号资料等）通过官方 Electron 渲染器的 XHR 执行。
- Go 仍然负责：二维码 URL 生成、轮询驱动、查询参数构造、响应结构校验、错误处理、Cookie 同步、重试、业务逻辑和 WebDAV。
- `client.Close()` 负责关闭由该 Client 拥有的官方子进程并删除临时 profile。

限制：**未安装官方客户端的 Mac 目前不能完成可用登录**。纯 Go 直连 Drive 在真机上即使按官方请求头/TLS/HTTP2 抓包逐项对齐，仍被服务端拒绝为 `HTTP 403 / 14007: data is forbidden :[parms forbid]`；而同一登录态下官方 Electron 渲染器的 XHR 返回 `HTTP 200 / code=0`。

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

### 仍待真机最终确认

- 浏览器桥接架构下，真实手机扫码 → Go `ValidateSession` 成功 → TUI 后续文件操作成功的完整端到端复测。
- `serve`/`whoami` 从已保存现代会话冷启动官方 bridge 的真实账号验证（guest 注入路径已验证，真实认证尚未由用户复测）。

## 3. 当前实现结构

主要文件：

- `pkg/quark/native_login_darwin.go`
  - 隔离启动官方 macOS 客户端（临时 profile、回环 CDP、进程组清理）。
  - `LoginWithOfficialQR`：QR token/poll、确认后等待 native 会话、Cookie 过期判断。
  - `runOfficialRendererSortProbe`：通过官方渲染器 XHR 发 goenc/axraw 两种查询，缓存禁用、读取业务码，仅输出安全标签。
  - `configureInjectedSession`：全新 guest 官方实例注入 `.quark.cn` Cookie 和 `X-U-KPS-WG/X-U-SIGN-WG/X-U-VCODE`。
  - `fetchXHR`：在官方渲染器里执行 GET/POST XHR；处理 `X-U-Content-Encoding: wg` 解密（官方 `chrome.quarkBizPrivate.encryptOrDecrypt`）。
  - `syncCookies`：把 Chromium jar 最新 `__kuus/__uus` 同步回 Go `CookieStore`。
- `pkg/quark/browser_bridge.go` / `browser_bridge_other.go`
  - `browserBridge` 接口和 `browserBridgeFactory`；非 Darwin 为 `ErrOfficialLoginUnavailable` stub。
- `pkg/quark/chrome_transport.go`
  - `firstPartyChromeTransport`：
    - 浏览器 bridge 模式（生产 macOS 首选）；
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
- `pkg/quark/diagnostic.go`
  - 登录诊断文件安全写入（0600，只包含阶段、数值码、固定标签、结构信息）。
- `internal/tui/login.go`、`internal/tui/model.go`
  - 登录生命周期、`Client.Close()` 清理、错误阶段提示。
- `cmd/quarkdav/main.go`
  - CLI `login/serve/whoami` 均 `defer client.Close()`。
- `docs/macos-adaptation.md`
  - 逐轮 REA 证据、失败路径、抓包记录与实现细节，优先阅读。
- `README.md`、`docs/protocol.md`
  - 用户文档和协议说明，已同步当前架构与限制。

测试文件：

- `pkg/quark/native_login_darwin_test.go`：QR 模板、native 字段映射、现代/legacy Cookie、模拟 Drive、真实 guest bridge 探针。
- `pkg/quark/chrome_transport_test.go`：TLS profile 形状、头序、fake bridge、POST body、`Client.Close`。
- `pkg/quark/chrome_transport_live_test.go`：生产 guest 浏览器 bridge 真实启动/XHR/清理（需环境变量）。
- `pkg/quark/content_encoding_test.go`：响应解压、编码回退。
- `pkg/quark/session_native_test.go`、`validation_error_test.go`、`auth_errors_test.go` 等。

## 4. 构建与验证命令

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

本次交接时最近构建：

- 文件：`dist/quarkdav-darwin-arm64`（`dist/` 被 `.gitignore` 忽略）
- SHA-256：`35f15e1d93abe071f1799fd45b7795456996893b7f0c7691737e09d0e27375cf`
- 大小：约 12M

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

## 7. 安全与协作约定

- 不把 `session.json`、Cookie、token、QR PNG、临时 profile、真实诊断值提交到仓库。
- 真实启动官方客户端必须使用全新临时 profile，并清理进程组和目录。
- 不要在日志、测试快照或 handoff 中写入真实凭证；探针只输出固定标签和数值码。
- 修改后至少运行 `go test ./...`、`go vet ./...`、相关 race 和隔离 guest live 测试。
- `dist/` 不提交；发布包由构建命令生成。
