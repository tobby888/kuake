# 协议还原与实现说明

本文记录 `quarkdav` 使用的夸克网盘私有接口、登录流程、OSS 上传签名和 WebDAV 行为。夸克可能随时调整这些非公开接口。官方客户端和真实账号的观察记录来自项目原有文档。Windows 播放验证使用本地模拟网盘、PotPlayer 和 FFmpeg，未连接真实夸克账号。VLC、mpv 和 Infuse 的请求行为由测试替身覆盖。

> **2026-12-27 登录协议增量**：Windows 7.7.5.1119 的二维码取码、轮询和登录后安全材料已从 `quark.dll` 还原。默认 `auto`/`native` 改走独立 WSG 账号协议（`https://access-open.quark.cn/wsg_access`），不启动官方客户端；`official` 才使用隔离官方桥，`public` 为旧 CAS 诊断。算法、字段、地址与真实验证边界以 [原生登录逆向报告](native-login-reverse.md) 为准；下文关于默认官方桥的段落属于上一阶段记录。

## 官方 Skill OAuth 通道

OAuth 通道依据夸克网盘 `quarkclouddrive` 1.0.26 的 `references/auth.md` 和 `scripts/quark-drive.cjs` 实现。以下桌面协议章节适用于 Cookie 会话。登录时使用应用专属随机设备标识，授权页面只允许在夸克的 HTTPS 域名下打开。

1. 请求 `/agent/v1/get_authorize_page_url`，保留服务端返回的页面参数。按该版脚本的实际流程每两秒请求 `/agent/v1/oauth/get_aac_by_pagecode`。手动输入授权码时跳过这两步。
2. 通过 `/agent/v1/oauth/agent_auth_code` 换取授权，调用 `/open/v1/user/info` 核对账号。二次确认只能复用用户 ID 一致的旧授权。会话文件的 `oauth` 与 `cookie`、`native_auth` 互斥。程序不保存网页授权码或短期授权链接。
3. 令牌更新来自响应头或 `/agent/v1/oauth/access_token/rotate`。并发请求共用刷新结果，旧请求返回的轮换凭据不会覆盖已经更新的会话。认证失败只允许重试一次，已获得任务编号的改名请求按任务查询。
4. 文件列表使用开放平台游标分页。WebDAV 由本机将路径解析为文件 ID，通过开放平台获取下载地址并中转范围请求。只有受信任的下载域名会收到下载专用凭据。上传使用 Skill 的预上传和分片流程，存储服务只接收分片签名。
5. 分享详情按官方脚本路由到 Drive 分享网关，使用 OAuth 鉴权，不附带桌面 Cookie。创建私密链接、转存和任务查询走开放平台。官方 Skill 未提供删除接口，因此 WebDAV 拒绝删除和需要删除旧文件的覆盖操作。磁力链接和 302 直连也会提示改用 Cookie。

视频预缓存、下载和 WebDAV 范围读取共用 `POST /open/v1/file/get_download_url`。该接口按文件 ID 申请下载地址，成功后才向 CDN 发起 Range 请求。实测一次授权范围内的视频在取址阶段收到 HTTP 400、`errno=23018`，且 `error_info` 以 `download file size limit` 开头。客户端仅在该接口同时满足错误码与原因时返回 `ErrOAuthDownloadSizeLimit`，保留 `ErrDownloadUnsupported` 和原始状态码，丢弃可能包含文件标识的错误文本。WebDAV 在发送首字节前返回 403 和 Cookie 登录提示。具体大小上限由服务端决定。

线上手动验证覆盖临时授权、账号核对、文件列表和上述取址失败。成功预缓存、令牌轮换、滚动预读、WebDAV、上传、分享和转存使用本地模拟服务验证。运行 `go test ./... -run OAuth -count=1` 可复测，默认不访问线上授权服务。

## 1. 证据来源与还原方法

- **历史下载协议记录**来自官方桌面客户端 7.7.5.1119 的 `quark.dll` 与 `Resources/app.asar`。其中 `main.js` 的 `generateUserAgentForFusionQuantumWindow()` 给出 UA 后缀，渲染进程中的 `fileDownloadApi`、`getDownloadFileInfo`、`updateDownloadUrl`、`checkDownloadUrlExpired`、`downloadAtomicity` 与 `downloadPart` 描述取链、过期、CDN 请求和重试规则。
- **历史登录和上传记录**来自官方桌面客户端 7.7.0.1113 与网页登录脚本，覆盖 CAS 扫码、换票、Cookie 轮换、预上传、秒传和 OSS 签名。
- **macOS 原生桌面适配记录**来自本机 `/Applications/QuarkCloudDrive.app` 7.7.5.841（arm64）。用 REA 对 `quantum_app.asar` 与 `app.asar` 生成静态证据，再对解包的渲染器/主进程 JavaScript 和隔离启动后的官方客户端运行时做核对。证据编号、限制与修复说明见 [macOS 逆向与适配](macos-adaptation.md)。
- **Windows 原生桌面适配记录**来自本机官方客户端 7.7.5.1119（`D:\Quark\7.7.5.1119`），静态核对 `app.asar` 与隔离 guest 运行时 CDP。二维码配置、公共参数、浏览器首部与同构 native 接口见 [Windows 适配与逆向记录](windows-adaptation.md)。
- **当前实现与验证范围**见 §5 至 §9。媒体类型、精确区间、提前请求下一段、短读恢复和上传并发均为网关自身的策略。测试使用 `internal/testquark`、`httptest` 和自定义 HTTP 传输层模拟上游行为。

## 2. 公共约定

默认主机：

| 用途 | Base |
| --- | --- |
| Drive API | `https://drive-pc.quark.cn` |
| CAS 登录 | `https://uop.quark.cn` |
| Pan / 账号 | `https://pan.quark.cn` |
| 独立原生账号 / WSG | `https://access-open.quark.cn`（`/wsg_access`） |

`NewClient` 的零值 `PlatformAuto` 按宿主系统选择 profile：macOS 用 `darwin`（`macos-desktop`），Windows 用 `windows-desktop`（官方 7.7.5.1119 渲染器），其他系统保留原来的 `legacy-web`。`Options.Platform` 可显式设为 `darwin`、`windows-desktop` 或 `windows`（后者固定历史 `legacy-web`），`Options.UserAgent` / `Options.DeviceModel` 可覆盖平台默认值。**不要混用身份**：UA、公共 query 与登录二维码属于同一个客户端平台。

Drive 请求最终拼成 `Base + /1/clouddrive/...`，默认自动补 query。

### 2.1 三套桌面 profile

| 项目 | 历史 legacy（`legacy-web`，显式 `windows`） | Windows 当前桌面（`windows-desktop`） | macOS（`macos-desktop`） |
| --- | --- | --- | --- |
| 默认 User-Agent | 历史 Windows 7.7.5.1119，Chrome/144.0.7559.86，带 `Channel/pckk_other_ch` | 官方 7.7.5.1119 主渲染器捕获值，`Chrome/144.0.0.0` 且无 Channel 后缀 | 官方 7.7.5.841，Chromium 130.0.0.0，含 `QuarkPC` 与 `QuarkCloudDrivePC`，无 Channel 后缀 |
| `pr` | `ucpro` | `ucpro` | `qk_clouddrive` |
| `fr` | `pc` | `win` | `mac` |
| `sys` | 不发送 | `win32` | `darwin` |
| `ve` | 不发送 | `7.7.5.1119` | `7.7.5.841` |
| `uc_param_str` | 空字符串 | 完整 `dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt` | 同上完整值 |
| `device_model` | 不发送 | Windows 厂商名（如 `ASUSTeK COMPUTER INC...`），失败回退 `Windows` | 本机营销型号（如 `MacBook Air`），失败回退 `Mac` |
| 扫码 `client_id` | `532` | `533` | `640` |
| 扫码落地页 | `https://su.quark.cn/4_eMHBJ` | `https://su.quark.cn/8_iWD15` | `https://su.quark.cn/1_uNQL3` |
| 扫码 `platform` | 不发送 | `win` | `mac` |
| 渲染器头 | 无（旧 Go 头，含 Origin/Referer） | Chromium 144 Windows 客户端提示/Fetch Metadata，无 Origin/Referer | Chromium 130 macOS 客户端提示/Fetch Metadata，无 Origin/Referer |

`windows-desktop` 是 Windows 官方 7.7.5.1119 的协议身份；`legacy-web` 保留给旧会话/诊断和回归测试。`PlatformAuto` 在 Windows 上不再回退 legacy，缺少官方客户端或需要旧协议时请显式使用 `PlatformWindows` 或 `--qr-mode public` 做诊断。

`legacy-web` 的 Drive 默认 query 保持不变：

```text
pr=ucpro&fr=pc&uc_param_str=
```

`windows-desktop` 的默认 query 例如：

```text
device_model=ASUSTeK+COMPUTER+INC...&fr=win&pr=ucpro&sys=win32&uc_param_str=dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt&ve=7.7.5.1119
```

`macos-desktop` 的默认 query 例如：

```text
device_model=MacBook+Air&fr=mac&pr=qk_clouddrive&sys=darwin&uc_param_str=dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt&ve=7.7.5.841
```

请求头（`legacy-web`）：

```text
Accept: application/json, text/plain, */*
Origin: https://pan.quark.cn
Referer: https://pan.quark.cn/
User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) QuarkPC/7.7.5.1119 Chrome/144.0.7559.86 Safari/537.36 quark-cloud-drive/2.5.40 Channel/pckk_other_ch
Content-Type: application/json   # 有 JSON body 时
```

默认 User-Agent 复现官方客户端 7.7.5.1119 的 Cloud Drive 渲染窗口。native UA 含 `QuarkPC/7.7.5.1119`、`Chrome/144.0.7559.86`；打包版由 `generateUserAgentForFusionQuantumWindow()` 追加：

```text
quark-cloud-drive/${isPackaged ? "2.5.40" : "1.0.0"} Channel/${"pckk@other_ch".replace(/^(\w+?)@/,"$1_")}
= quark-cloud-drive/2.5.40 Channel/pckk_other_ch
```

macOS 默认 UA 为：

```text
Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36 QuarkPC/7.7.5.841 QuarkCloudDrivePC/7.7.5.841 quark-cloud-drive/2.5.40
```

第十轮通过隔离官方 7.7.5.841 的 CDP `Network.requestWillBeSentExtraInfo` 捕获到主渲染器真实发往 `drive-pc.quark.cn` 的第一方 XHR：UA 止于 `quark-cloud-drive/2.5.40`，不带 `Channel/pckk_other_ch`；并携带 `sec-ch-ua: "Not?A_Brand";v="99", "Chromium";v="130"`、`sec-ch-ua-mobile: ?0`、`sec-ch-ua-platform: "macOS"`、`sec-fetch-site: same-site`、`sec-fetch-mode: cors`、`sec-fetch-dest: empty`、`accept-language: zh-CN,zh;q=0.9`。最终头没有 Origin/Referer，Cookie 只含域匹配的 `__kuus`、`__uus`（不发 `ctoken@pan.quark.cn` 或 `_UP_RI_@access-open.quark.cn`）。因此 Go 的 macOS `DefaultMacUserAgent` 使用该无后缀值；`generateUserAgentForFusionWindow()` 的 Channel 形态只保留在历史 `legacy-web` profile。Mac 查询串还按 axios 序列化保留 `:`/`,` 原字符。历史 Windows 下载样本的 Channel 后缀与实测说明仍见 §5。

Windows 7.7.5.1119 隔离 guest 捕获的渲染器则为 `Chrome/144.0.0.0` 无 Channel UA，`sec-ch-ua: "Not(A:Brand";v="8", "Chromium";v="144"`、`sec-ch-ua-platform: "Windows"`；同样带 `accept-encoding: gzip, deflate, br, zstd`、`priority: u=1, i`、无 Origin/Referer、Cookie 仅 `__kuus/__uus`。Go 的 `windows-desktop` 请求分支已固定这些值；详见 [Windows 适配与逆向记录](windows-adaptation.md)。

项目历史对照表明，`/1/clouddrive/file/download` 曾按桌面 UA 后缀判断大文件请求。可用 `Options.UserAgent` 覆盖 UA。历史 Windows 样本见 §5；macOS 默认 UA 未用真实账号做大文件下载复测，见 §9。

业务响应通常为：

```json
{
  "status": 200,
  "code": 0,
  "message": "ok",
  "data": {},
  "metadata": {}
}
```

`code == 0` 视为业务成功。`status` 在不同端点可能为 200、2000000 或省略。错误消息可能放在 `message` 或 `msg`。

### 错误映射

| 条件 | Go 哨兵 | 说明 |
| --- | --- | --- |
| `code` 31001 / 31004，或 HTTP 401 | `ErrAuthExpired` | 登录失效；WebDAV 层映射为权限错误并提示重新登录 |
| `code` 14013 / 21001，或 HTTP 404 | `ErrNotFound` | WebDAV 映射 `os.ErrNotExist` |
| `code` 23008 | `ErrConflict` | 同名冲突；映射 `os.ErrExist` |
| `code` 14012 | `ErrInvalidName` | 非法文件名；映射 `os.ErrInvalid` |
| `code` 32003 | `ErrQuotaExceeded` | 配额不足 |
| `code` 32004 | `ErrTooLarge` | 单文件超限 |
| `code` 429 或 HTTP 429 | `ErrRateLimited` | 被限流 |
| `code` 23018 / 38001 / 41060 / 25004 | `ErrDownloadUnsupported` | 下载被策略拒绝；官方错误表提示依次为 `文件不支持下载`、`文件不支持下载`、`版权文件不支持下载`、`文件总大小超限`（41060 标记 `breakRetry`） |

`APIError` 额外保存官方错误表的 `Tip`（如 23018 → `文件不支持下载`、23005 → `下载失败，请稍后重试`、25008 → 下载链接失效、31001 → `请重新登录`）；`APIError.Error()` 按 `code=…: <Tip>: <服务端 message>` 输出，不包含 query、Cookie、签名 URL 或原始响应体。消息会压缩空白并截断到 300 字符。

### 请求重试策略

- Drive API 的单次调用最多尝试 3 次。GET 遇到网络错误或 5xx 时，分别等待约 300 ms、600 ms 后重试。POST 遇到网络错误直接返回，以降低重复写入的风险。
- 遇到 429 时解析 `Retry-After` 给出的秒数或 HTTP 日期。缺少可用值时，首次等待 500 ms，再次等待 1 s。要求等待超过 30 秒或已用完尝试次数时返回 `ErrRateLimited`。
- 如果 401 响应触发 Cookie 更新，允许额外校验一次，仍受总次数限制。
- 默认 HTTP 客户端关闭自动跳转。需要跟随的登录和 CDN 请求逐跳校验目标。
- 下载 CDN 和上传 OSS 有各自的重试策略，分别见 §5.1 和 §6.5。

## 3. 登录

### 3.0 macOS / Windows：隔离官方客户端的 native 登录桥

真实手机复测证明公开 CAS 明文链在 Mac 上不能建立可用桌面会话：二维码可扫、手机可确认，但换票后用 Go 请求 Drive 列表得到 HTTP 401 / `code/31001`。因此 macOS 与 Windows 当前桌面 profile 的扫码优先走 `Client.LoginWithOfficialQR`（共享实现在 `darwin || windows` 构建），旧公开流程只作为自定义网关、显式 legacy `windows` profile、缺少官方客户端或显式 `--qr-mode=public` / `QUARKDAV_QR_MODE=public` 的回退。Windows 真实手机确认尚未复测。

官方桌面客户端的 native 登录路径由本机已安装的官方客户端在隔离 profile 中完成：

1. 临时 `--user-data-dir`、临时工作目录和回环随机 CDP 端口启动官方客户端；macOS 路径为 `/Applications/QuarkCloudDrive.app/Contents/MacOS/QuarkCloudDrive`，Windows 从卸载注册表或 `QUARKDAV_OFFICIAL_QUARK_EXE` 解析并优先选择最高完整版本目录下的 `quark.exe`。不读取用户日常 profile。
2. 调用 `chrome.account.getTokenForQrcodeLogin()`，得到 `code=0` 的 `data.token` 与真实 `data.__trace_id__`，按官方渲染器模板生成二维码并回调界面。
3. 每 2 秒调用高层 `chrome.account.login(chrome.account.AccountLoginType.LOGIN_TYPE_QRCODE,{token})`。官方 `ErrCode` 枚举写的是 `Success=20000`、`QRCodeNotConfirmed=55401`、`QRCodeExpired=55402`；运行时有效新 token 返回外层 `code=55401`（待确认），无效 token 返回 `code=55402`（过期/无效）。外层 `code=0`（或官方成功码）才视为确认；55402 重新取码，未知码如实报错，不把待确认当失败或把旧 CAS 的 `50004003` 套给 native。
4. 确认后只从该临时 profile 经回环 CDP `Network.getAllCookies` 读回 `.quark.cn` 的第一方 Cookie，必须出现非空的 `__puus` 或 `__pus` 才导出；`ctoken` 访客值和 native-only `__kuus`/`__uus` 不足以构成会话，后者也不导入 Go。
5. 合并导出的 Cookie 到 Go `CookieStore`，随后执行本项目的 `ValidateSession()` 真实 Drive 列表校验；成功才返回并保存。账号昵称仍为可选资料。
6. 成功、失败、取消、超时统一关闭 WebSocket、终止临时官方进程组/进程树、清理临时 profile（含 Cookie）。错误用 `LoginError{official_bridge}` 等阶段表示，不包含 token、ticket 或 Cookie。

CDP 只连接本机回环的临时官方实例，用于控制与 Cookie 读回。Go 不实现、不伪造 native `quantum.wsg.sign/encrypt/decrypt`；这一层由官方应用自己完成。macOS 与 Windows 之外的构建，`OfficialLoginAvailable()` 恒为 false，`LoginWithOfficialQR` 返回 `ErrOfficialLoginUnavailable`。Windows 目标选择器只接受 `/clouddrive/renderer/index.html`，排除同一实例里更早出现、也暴露 `chrome.account` 的 Qwen 子渲染器。Windows 的二维码模板与 macOS 不同（`8_iWD15 / 533 / platform=win` 对 `1_uNQL3 / 640 / platform=mac`）。真实账号确认后的 native 会话到已登录 API/传输的衔接边界见 §9。

### 3.1 公开 CAS 兼容流程（回退）

公开回退按 §2 的 profile 发送**整套平台身份**。官方 macOS 7.7.5.841 与 Windows 7.7.5.1119 的 JS 都不再直接拼旧网页登录 URL：它们调用 native `chrome.account.getTokenForQrcodeLogin`，拿到 `token` 与 `__trace_id__`，再拼当前桌面客户端的扫码 URL。下表是本项目公开 CAS 流程与官方桌面行为的对应关系：

| 项目 | macOS profile | Windows 桌面 profile | `legacy-web` |
| --- | --- | --- | --- |
| 取 token / 轮询的公开 CAS query | `client_id=640&v=1.2&request_id=<uuid>&token=...` | `client_id=533&v=1.2&request_id=<uuid>&token=...` | 原样 `client_id=532&v=1.2&...` |
| 二维码 URL 前缀 | `https://su.quark.cn/1_uNQL3` | `https://su.quark.cn/8_iWD15` | `https://su.quark.cn/4_eMHBJ` |
| 二维码 `platform` | `mac` | `win` | 不发送 |
| 二维码 `tid` | 官方响应有 `__trace_id__` 时用其值；公开 CAS 不返回时用请求 UUID 派生的 16 位十六进制关联值 | 同上 | 不发送 |
| 二维码 `ssb` | 不发送 | 不发送 | `weblogin` |

桌面二维码均使用 `uc_biz_str=S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0`。官方原生桥在取 token 时还有签名/加密层；Go 用公开 CAS 的明文 GET 换取同一类 token，并未复刻 native 的 WirelessSecurityGuard。Windows 的 `8_iWD15/533` 配置来自本机 7.7.5.1119 的 `common-4eac9a.entry.js` 静态 `LoginConfig`（`isCloudDriveClient` 构建标记为空串），尚未用手机扫码验证该公开回退。验证边界见 §9。

### 3.2 二维码 token

`legacy-web`：

```http
GET https://uop.quark.cn/cas/ajax/getTokenForQrcodeLogin?client_id=532&v=1.2&request_id=<uuid-v4>
```

`macos-desktop` 使用相同的公开端点和 `v=1.2`，但 `client_id=640`：

```http
GET https://uop.quark.cn/cas/ajax/getTokenForQrcodeLogin?client_id=640&v=1.2&request_id=<uuid-v4>
```

成功响应：

```json
{"status":2000000,"data":{"members":{"token":"<short-lived-qr-token>"}}}
```

必须合并响应上的 `Set-Cookie`（例如 `_UP_SESSION`），随后轮询会带上它。

`legacy-web` 二维码内容：

```text
https://su.quark.cn/4_eMHBJ?<url.Values.Encode()>
```

参数：

```text
token=<qr-token>
client_id=532
ssb=weblogin
uc_param_str=
uc_biz_str=S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0
```

`macos-desktop` 二维码内容（参数由 `url.Values.Encode()` 编码，值均为脱敏占位）：

```text
https://su.quark.cn/1_uNQL3?client_id=640&platform=mac&tid=<trace-or-local-16-hex>&token=<qr-token>&uc_biz_str=S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400&uc_param_str=
```

官方渲染器从 native 结果取得 `tid=<__trace_id__>`；Go 的公开 CAS JSON 只有 `status/message/data.members.token`，没有该字段，因此用同一个一次性 `request_id` 去掉连字符后的前 16 个十六进制字符填充，仅作为二维码关联值。若兼容响应提供 `data.__trace_id__` 或 `data.members.__trace_id__`，Go 优先使用响应值。不要把这个兼容层描述为 native 签名接口。

### 3.3 轮询

```http
GET https://uop.quark.cn/cas/ajax/getServiceTicketByQrcodeToken?client_id=<profile-id>&v=1.2&request_id=<uuid>&token=<qr-token>
```

`profile-id` 在 macOS 桌面为 640、Windows 桌面为 533、在 `legacy-web` 为 532；取 token 与轮询必须使用同一个 id 和同一客户端的 CookieStore。

每 2 秒一次；总超时由 CLI `--timeout` 控制（默认 5 分钟）。状态：

| `status` | 含义 | 客户端动作 |
| --- | --- | --- |
| `2000000` | 已确认 | 读取 `data.members.service_ticket` 换票 |
| `50004001` | 等待扫码 | 继续轮询；状态变化时提示一次 |
| `50004003` | 已扫码，等待手机确认 | 提示用户确认；继续轮询 |
| `50004002` | 二维码过期 | 提示并自动申请新 token/二维码（默认最多 3 次刷新） |
| `50004004` | 手机取消 | 终止并报错 |
| 其他 | 失败 | 报错，保留截断后的 service message |

短暂的网络错误最多连续容忍 3 次；上下文取消/超时立即结束。CLI 只打印状态变化，不打印 token 或 ticket。

### 3.4 票据换 Cookie

```http
GET https://pan.quark.cn/account/info?st=<service_ticket>&lw=scan
```

**关键点**：该请求可能先返回 302，且在 302 响应上 `Set-Cookie`（例如 `__pus`）。因此必须手动逐跳跟随（最多 8 跳），每一跳都合并 `Set-Cookie`，并校验下一跳的目标是可信夸克/UC 主机（或配置的 API Base；测试模式允许回环 HTTP）。最终 JSON 可能是：

```json
{"success":true,"data":{"nickname":"..."}}
```

或：

```json
{"status":200,"code":0,"data":{"nickname":"..."}}
```

随后进行 best-effort 补充调用（忽略单个失败，最终以列表验证为准）：

- `GET https://pan.quark.cn/account/user_login_method_info?fr=pc&platform=pc`
- `GET https://drive-pc.quark.cn/1/clouddrive/auth/pc/flush?pr=ucpro&fr=pc&uc_param_str=`
- `GET https://pan.quark.cn/` 与 `https://uop.quark.cn/`

macOS profile 的 `user_login_method_info` 与账号资料 query 使用 `fr=mac&platform=mac`，flush 使用 §2.1 的完整 Drive 公共参数（路径仍为 `/1/clouddrive/auth/pc/flush`，其中 `pc` 是官方沿用的路径名，不代表平台为 Windows）。`AccountInfo()` 也使用当前 profile 的账号 query。换票入口仍是公开的 `/account/info?st=...&lw=scan`，这一点是兼容实现，不等同于 native 客户端内部换票。

换票响应兼容两类契约：正常的 `data` 账号对象可取昵称/UID/头像；现代接口也可能返回 `{"success":true,"data":null,"code":"OK"}`。后者不直接丢弃会话，而是继续收集 Cookie、flush 和最小列表校验；只有校验成功且存在 `__puus`/`__pus`/`ctoken` 登录 Cookie 才返回成功，账号资料可为空。访客 `ctoken` 不能使 Drive 列表通过。登录失败以 `LoginError` 的 `qr_token` / `qr_poll` / `qr_status` / `ticket_exchange` / `account_profile` / `session_validation` / `session_cookie` / `official_bridge` / `native_session_validation` 阶段分类，底层 `APIError` 保留；错误文本不包含服务票据或二维码令牌。`native_session_validation` 只在官方桥已导出 `__puus`/`__pus` 后仍被纯 Go Drive 请求拒绝时出现。

最后发起最小列表请求验证：

```http
GET /1/clouddrive/file/sort?pdir_fid=0&_page=1&_size=1&_fetch_total=1&<当前 profile 的 Drive 默认参数>
```

即使前面没有拿到 `__puus`，该请求也可能在响应中下发它；`doJSON` 会合并 Set-Cookie。验证成功后要求 Cookie 存储中至少存在 `__puus`、`__pus`、`ctoken` 之一，否则报错。

### 3.5 会话存储

`Session` JSON：

```json
{
  "cookie": "name=value; name2=value2",
  "nickname": "可选",
  "saved_at": "2026-01-01T00:00:00Z"
}
```

- 默认路径：`os.UserConfigDir()/quarkdav/session.json`（Windows 通常在 `%AppData%\quarkdav\session.json`；macOS 为 `~/Library/Application Support/quarkdav/session.json`）。
- 写入：同目录临时文件、`0600`、`Sync`、重命名原子替换；Windows 重命名失败时移除旧文件后重试一次。
- `serve` 启动校验成功后会把可能轮换的 Cookie 回写；运行中通过 `CookieStore.SetOnChange` 串行化回写。
- `QUARK_COOKIE` 环境变量覆盖会话文件时不回写；`whoami` 从会话文件读取且账号接口返回昵称时会更新缓存昵称。

## 4. 目录与文件操作

### 4.1 列表

```http
GET /1/clouddrive/file/sort?pdir_fid=<fid>&_page=<n>&_size=100&_fetch_total=1&_fetch_sub_dirs=0&_sort=file_type:asc,updated_at:desc
```

响应 `data.list[]` 条目字段（项目使用的子集）：

```text
fid, file_name, pdir_fid, size, dir, file, md5, sha1, updated_at, l_updated_at, created_at, ...
```

- 分页：从 `_page=1` 开始，直到空页、达到 metadata `_total`、`_count` 表明末页、无 metadata 时不足请求页大小，或检测到重复页签名。最多 10000 页。
- `file_name` 可能含 HTML 实体，使用 `html.UnescapeString`；空名、`.`、`..`、含 `/` 或 NUL 的条目被跳过。
- 同 FID 去重；同名条目只保留首个（WebDAV 路径不能表示两个同名资源）。
- 目录列表缓存默认 5 秒，按 FID 存；`InvalidateCache`/写操作后清空，下载链接有独立缓存。

### 4.2 创建目录

```http
POST /1/clouddrive/file
Content-Type: application/json

{"pdir_fid":"<parent-fid>","file_name":"<name>","dir_path":"","dir_init_lock":false}
```

响应 `data.fid`；若缺失则强制刷新列表按名称查找。业务冲突码 23008 映射为 `ErrConflict`。

### 4.3 改名

```http
POST /1/clouddrive/file/rename

{"fid":"<fid>","file_name":"<new-name>"}
```

### 4.4 移动

```http
POST /1/clouddrive/file/move

{"action_type":1,"to_pdir_fid":"<parent-fid>","filelist":["<fid>"],"exclude_fids":[]}
```

响应可能为 `{task_id, finish}`。若 `task_id` 非空且未完成，轮询任务直到成功/失败。

### 4.5 删除（递归）

```http
POST /1/clouddrive/file/delete

{"action_type":2,"filelist":["<fid>"],"exclude_fids":[]}
```

同样可能返回任务。项目把目录删除交给服务端递归处理。

### 4.6 异步任务

```http
GET /1/clouddrive/task?task_id=<id>&retry_index=<0-based>
```

`data.status == 2` 或 `data.finish == true` 或 `data.finished == true` 视为完成；`status == 3` 或 `< 0` 失败；其他状态每 500ms 重试，最多 600 次。失败消息取 `data.message` 或 `data.msg`。

## 5. 下载

网关沿用历史记录中的取链字段与 Cookie 发送范围，使用面向顺序读取和随机定位的流式传输策略。

### 5.0 取链请求

```http
POST /1/clouddrive/file/download
User-Agent: <§2 的历史 Windows 官方桌面 UA，含 quark-cloud-drive/2.5.40 Channel/pckk_other_ch；macOS 默认以 §2 macOS 段捕获的无后缀 UA 为准>
Content-Type: application/json

{"fids":["<fid>"],"support_error_code":["41060"]}
```

官方 renderer 的 `getDownloadFileInfo()` / `fileDownloadApi()` / `updateDownloadUrl()` 都以 `fids` 数组取链，并带 `support_error_code: ["41060"]`，让版权受限文件以业务码 41060 显式返回（错误表标记 `breakRetry: true`，提示 `版权文件不支持下载`）。官方在隐私空间或加速下载时还可能附加 `token`、`parse_mode`、`speedup_session`、`fids_token`/`pwd_id`/`stoken` 等字段，并带 `X-U-Drive-Secret-Auth`（来自 native 隐私服务，普通网盘文件为空）；本项目的 WebDAV 挂载不使用这些场景，只发送最小字段。

正常直接响应形态：

```json
{"status":200,"code":0,"data":[{"fid":"...","download_url":"https://dl-pc-zb.drive.quark.cn/...","size":6025958076,"range_size":20485760,"md5":"..."}]}
```

官方按 `data[0]` 取 `download_url`、`size` 与 `range_size`；`data` 为空数组时报 `NO_FILE_INFO`。

**历史 UA 对照**使用一个 6,025,958,076 字节的 MP4 文件。使用普通 Chrome UA 或只带 `QuarkPC/7.7.5.1119` 的 UA 时得到 HTTP 400 和 `code=23018`，加入桌面后缀后得到 HTTP 200 和 `code=0`。官方错误表将 23018 映射为“文件不支持下载”。

为兼容历史上出现过的异步/嵌套形态，本项目保留递归查找与 `task_id` 轮询作为回退：

- `data.download_url`
- `data.task_resp.data[].download_url`
- `data.list[].download_url`
- `data.data[].download_url`

项目递归查找 `download_url`，并在对象自身取 `size`/`file_size`。

### 5.1 CDN 请求

```text
GET <download_url>
Cache-Control: no-store, no-cache, must-revalidate, proxy-revalidate, max-age=0
Cookie: <账号 Cookie>
Referer: https://pan.quark.cn/
Origin: https://pan.quark.cn
User-Agent: <§2 的官方桌面 UA>
Accept: */*
Accept-Encoding: identity
Range: bytes=<start>-<end>   # 或 bytes=<start>-
```

- `Range` 使用闭区间，末字节为内部排他上界减一。生产环境只接受 HTTPS，拒绝空主机和含用户信息的 URL。测试可显式启用 `AllowInsecure`。
- 服务端最多手动跟随 6 次 CDN 重定向。每一跳重新验证 URL，仅向 `quark.cn`、`uc.cn` 及其子域附带账号 Cookie。测试模式额外允许回环地址。这与 WebDAV 客户端收到 302 的交付模式互相独立。
- 每个客户端按 FID 缓存最多 1024 个签名链接。先提取 `auth_key=(\d+)`，匹配不到再尝试 `Expires=(\d+)`。当前时间距该 Unix 秒值不足或等于 1800 秒即刷新。两者均无数字时，等待 CDN 拒绝后再刷新。
- 同一 FID 同时取链时共享一次请求。等待者可独立取消。发起者的请求因拖动播放位置被取消时，仍在等待的请求可重新取链。迟到的拒绝响应只能逐出它使用的旧链接。
- 每段最多尝试 3 次，间隔 400 ms。打开连接时的网络错误、401/403/412、5xx 和意外的 416 与读取途中的中断共用该次数。401/403/412 会触发重新取链。404、429 和其他不可重试的 4xx 立即返回，取消后停止等待。
- 原生桌面会话的 `__kuus` 在每次 Drive API 或 CDN 请求前检查：客户端首次使用时立即生成，之后按官方主进程 `loopCheckUUS()` 的 30 秒周期更新；`uid`、`service_ticket` 或 `member_type` 变化时立即重算。比较、生成和写回由同一把锁串行化，防止预缓存并行 Range 请求各自轮换或发送不同版本。官方 `KuusManager.encryptStr` 的 60 秒 getter 只是循环未运行时的兜底，30 秒循环决定线上 Cookie 的最长年龄。CDN 的 401/403/412 重试会强制刷新一次原生 Cookie；下载 CDN 仍只携带 `__kuus`。
- 206 应带合法的 `Content-Range`。校验起止偏移、已知总大小和响应长度，拒绝非 `identity` 的内容编码。416 在请求起点已到达已知文件末尾时视为 EOF。
- CDN 忽略 Range 返回 200 时，若起点在前 4 MiB 内，允许丢弃前缀。请求终点超过 4 MiB 时复用同一条完整响应流，限制到客户端所需的末尾。若起点已超过 4 MiB，立即报错，避免拖动时从头下载数 GiB 数据。
- 失败响应仅从 `application/xml` 提取最长 64 个字符的字母数字、下划线或连字符组成的 `<Code>`。其余响应只报告 HTTP 状态。连接或跳转失败时省略含签名参数的完整 URL。

### 5.2 `DownloadReader`

1. `OpenReader` 创建惰性流，首次读取时取链。默认每段 4 MiB。`serve` 和 `tui` 可用 `--segment-mib` 选择 1 至 32 MiB，对应 `Options.DownloadSegmentSize`。
2. 已知大小时，分段终点取本段上界、文件末尾和 `SetReadLimit` 给出的排他上界三者中的最小值。播放器探测 `bytes=0-1` 时只向支持 Range 的 CDN 请求两个字节。设置 `-1` 可恢复完整读取范围，不影响 `SeekEnd` 的文件大小。
3. 普通下载读到本段一半时预开下一段。WebDAV 的 `video/*` 响应启用 `EnableVideoPrefetch`，非零位置起读的前 4 MiB 按每段最多 2 MiB 读取。文件开头读到 1 MiB、其他段读到 256 KiB 时启动后两段预读，短段最迟在读到一半时启动。每段按需分配 16 KiB 的缓冲块，含正在填充和交付的块在内，每段上限为 1 MiB。当前段与后两段共用一个最多保留 1 MiB 空闲块的复用池。队列不写入磁盘，读取器关闭后释放复用池引用。使用 `--no-prefetch` 或 `Options.DisablePrefetch` 可关闭预取和跳转分段调整。
4. 在本段预期终点之前遇到 EOF 或读取错误时，关闭响应，从第一个缺失字节重新请求到原分段末尾。已交付字节不会重复发送。连续短读耗尽尝试次数后返回 `io.ErrUnexpectedEOF`。请求被取消时返回上下文错误。
5. `Seek` 关闭当前流并取消待用请求。下一次读取从新偏移开始。负位置、未知文件大小下的 `SeekEnd` 或非法定位方式会报错。`Close` 可重复调用，并能取消正在等待的读取。关闭后读取返回 `os.ErrClosed`。

#### 视频滚动缓存

从 TUI 在 Windows 上调用 PotPlayer、VLC、mpv 或在 macOS 上调用 Infuse 时，等待片头缓存达到前看目标与 8 MiB 中较小的一项。播放器读过片头后才扩大窗口。若本机临时文件操作失败，可继续启动播放器，WebDAV 读取时回退至普通 Range 中转。

直接连接 WebDAV 时，各平台均识别 User-Agent 中的 `Infuse` 或 `Firecore`。Windows 还识别独立的 `PotPlayer`、`PotPlayer64`、`PotPlayerMini`、`PotPlayerMini64`、`VLC`、`LibVLC` 和 `mpv` 产品标识。通用浏览器、空标识和 `Lavf` 不会自行建立滚动缓存，仍能复用同一视频已有的缓存。

识别到播放器的视频 GET 时，单个非后缀范围或全文件读取长度达到 1 MiB 就能启动缓存。从片头打开时，数据写入后即可返回，不等待片头完整下载。PotPlayer 可能反复从零打开同一 URL。命中前 1 MiB 时直接返回已有数据，保留已经扩大的滚动窗口。从非零位置起读时，若片头还未读完，先按每段最多 2 MiB 直接中转，片头就绪后在段末切入滚动缓存。短探测、后缀、多段请求及从最后 4 MiB 内非零位置起读的请求不会移动缓存窗口。设置 `--no-prefetch` 可关闭下载预取及滚动缓存。

跳转位置未缓存时，服务取消过时的预取，从请求的精确字节开始下载，不主动回填跳过的前缀。通常先给目标位置 256 KiB 的下载优先权，再并行预取后续分块。若距块尾不超过 512 KiB，立即并行请求下一块。旧连接若仍在读取已移出的分块，最多等 250 毫秒再单独取数，给播放器留出关闭旧连接的时间。

先从前 32 KiB 解析 Matroska/WebM 的 Info 或 MP4/MOV 的前置 moov，必要时检查前 1 MiB。前看目标按平均码率估算一分钟，最多 64 MiB。缺少时长时取文件大小的十分之一，上限 32 MiB。目标至少 1 MiB，始终受文件大小限制。按最新读取的分块移动窗口，后方保留已下载的内容，最多为前看目标与 16 MiB 中较小的一项。实际覆盖时间受播放器自身预读和码率波动影响。

每个服务保留一部影片的分块，按 FID、大小、摘要与修改时间匹配。最多 4 个滚动下载任务，每块最多 4 MiB，读取中的请求共用相同分块。窗口外的在途请求会取消，已完成的块立即关闭。Windows 使用 `FILE_FLAG_DELETE_ON_CLOSE`，系统在关闭句柄时删除临时分块。macOS 和 Linux 在创建后立即解除文件名关联，关闭时回收空间。闲置约 2 分钟后清理，正在等待读取的请求不会触发闲置清理。换片、手动清除或停止服务也会释放缓存。

TUI 直接下载文件也使用该读取器。文件先写入目标目录的 `.quarkdav-*.part` 临时文件，按写入字节数计进度。完成时核对总长度和列表提供的摘要，优先 MD5，其次 SHA1。校验通过后才发布目标文件，不覆盖同名文件。失败或取消会清理本次新建的临时文件。当前仅在单次传输中恢复短读，不保存跨进程续传记录。

### 5.3 与桌面客户端的差异

历史记录中的官方客户端会同时下载多个分片并写入 `.qkdownloading` 文件。除视频滚动缓存外，网关只在当前请求区间内预取。普通网盘文件取链不包含 `parse_mode`、`speedup_session` 或隐私空间令牌。

### 5.4 下载交付方式

- **中转模式 `relay`** 是默认值，也是回环监听和 TUI 唯一支持的模式。网关处理夸克 Cookie、签名、Range 和重试。Infuse、PotPlayer 等客户端只连接 WebDAV，无需掌握夸克 Cookie。
- **显式重定向模式 `redirect` / `302`** 仅供手动监听具体私有 IP 并启用认证的 `serve` 使用。非空普通文件的 GET 和 HEAD 会触发取链，通过 `Location` 交给客户端，同时设置 `Cache-Control: no-store` 和 `Referrer-Policy: no-referrer`。空文件、目录和内部 COPY 沿用常规 WebDAV 路径。签名链接是敏感信息，不能放进普通日志。
- **历史账号对照**显示，`dl-pc-zb.drive.quark.cn` 在缺少 Cookie 时曾返回 412，`dl-pc-zb.pds.quark.cn` 曾返回 403 和 `RequestDeniedByCallback`。有效 Cookie 加 Range 的样本返回 206。仅提供签名链接无法保证播放器可以直连 CDN。

## 6. 上传

### 6.1 本地准备

1. WebDAV PUT 和 COPY 目标写入权限为 `0600` 的本地临时文件。`UploadHasher` 只对成功写入的字节同步计算 MD5 和 SHA1。顺序写入时，`UploadStagedFile` 复用这两个摘要，省去对暂存文件的额外完整读取。
2. `Close` 先检查本地写入错误。PUT 请求体还必须无错误地读到 EOF，且已知的 `Content-Length` 必须与接收字节数一致。随后同步并关闭临时文件。任一步失败都跳过远端提交，并清理临时文件。
3. 写入中移动文件指针会使增量摘要失效。此时与 TUI 直接上传本地文件相同，从头顺序读取文件，用 256 KiB 缓冲区同时计算两个摘要。每轮读取前检查任务是否取消。摘要覆盖的字节数必须与文件大小相符。
4. TUI 上传直接访问网盘 API，开始前刷新目标目录并检查同名冲突。它与面向播放器的只读 WebDAV 服务分开运行。

### 6.2 预上传

```http
POST /1/clouddrive/file/upload/pre

{
  "ccp_hash_update": true,
  "dir_name": "",
  "file_name": "<name>",
  "format_type": "<mime>",
  "l_created_at": 1234567890000,
  "l_updated_at": 1234567890000,
  "pdir_fid": "<parent-fid>",
  "size": 123
}
```

`format_type` 优先由扩展名经 `mime.TypeByExtension` 得到，再解析为无参数的媒体类型；未知扩展名用 `application/octet-stream`。`l_created_at`/`l_updated_at` 使用文件修改时间（毫秒）；无效时用当前时间。

响应 `data` 字段：

```text
task_id, fid, upload_id, obj_key, upload_url, bucket, auth_info, callback, format_type, finish
metadata.part_size
```

- `auth_info` 可能是对象或字符串，项目以 `json.RawMessage` 原样回传。
- `callback` 也保留为原始 JSON 字节，提交 OSS 时按原样 Base64。
- 分片大小优先使用 `metadata.part_size`，非正值或缺失时用 10 MiB。必要时增大分片以满足最多 10,000 片的限制，单片上限 5 GiB。超出可表示容量时返回 `ErrTooLarge`。
- 如果 `data.finish == true`，直接视为完成并返回 `fid`。
- 若秒传未命中且缺少 `upload_id`、`obj_key`、`upload_url` 或 `bucket`，返回不支持的上传响应布局错误。

### 6.3 秒传检查

```http
POST /1/clouddrive/file/update/hash

{"task_id":"<id>","md5":"<lower-hex>","sha1":"<lower-hex>"}
```

`data.finish == true` 则秒传完成，返回 `data.fid`（缺失则用 pre 的 `fid`），不再调用 OSS 或 `upload/finish`。否则继续分片上传。

### 6.4 OSS 授权规范化

对每个 OSS 请求，客户端构造 `auth_meta` 并调用：

```http
POST /1/clouddrive/file/upload/auth

{"task_id":"<id>","auth_info":<原样>,"auth_meta":"<canonical string>"}
```

响应 `data.auth_key`（必填）与可选 `data.upload_url`（覆盖 pre 的 URL）。`auth_key` 每次请求重新申请，不记录、不打印。签名日期使用当前 UTC 时间，格式：

```text
Mon, 02 Jan 2006 15:04:05 GMT
```

OSS 用户代理常量：

```text
aliyun-sdk-js/6.6.1 Chrome 98.0.4758.80 on Windows 10 64-bit
```

#### 分片 PUT 的 `auth_meta`

```text
PUT\n
\n
<Content-Type>\n
<date>\n
x-oss-date:<date>\n
x-oss-user-agent:<oss-ua>\n
/<bucket>/<obj_key>?partNumber=<n>&uploadId=<id>
```

合并为单行：

```text
PUT\n\n<Content-Type>\n<date>\nx-oss-date:<date>\nx-oss-user-agent:<oss-ua>\n/<bucket>/<obj_key>?partNumber=<n>&uploadId=<id>
```

#### 完成分片的 `auth_meta`

按 `x-oss-*` 头名称字典序排序。有 callback 时：

```text
POST\n<Content-MD5>\napplication/xml\n<date>\nx-oss-callback:<base64(callback-json)>\nx-oss-date:<date>\nx-oss-user-agent:<oss-ua>\n/<bucket>/<obj_key>?uploadId=<id>
```

没有 callback（pre 返回 `null`、空、`{}` 或 `""`）时省略 `x-oss-callback:` 行：

```text
POST\n<Content-MD5>\napplication/xml\n<date>\nx-oss-date:<date>\nx-oss-user-agent:<oss-ua>\n/<bucket>/<obj_key>?uploadId=<id>
```

`Content-MD5` 是完整提交 XML 的 MD5 的 Base64，不是某个分片。

`auth_info`、`auth_meta` 与随后实际发送的 OSS 请求头/路径必须完全一致；测试替身会逐项重算并比较。

### 6.5 OSS URL 构造

- `obj_key` 作为对象键；去掉前导 `/`。规范化资源字符串使用**原始未转义 key**：`/<bucket>/<obj_key>`。
- 正式非回环 host：如果 host 未以 `<bucket>.` 开头，则前缀 bucket，使用 virtual-hosted 风格 `https://<bucket>.<host>/<escaped key>?<query>`。
- 回环 host 或 IP（测试/本地 mock）：若 `upload_url` 带路径，使用 `<path>/<escaped key>`；否则 path-style `/<bucket>/<escaped key>`。
- Query 使用排序编码：分片为 `partNumber=<n>&uploadId=<id>`，提交为 `uploadId=<id>`。
- URL 中路径按段转义，资源 canonical 中保持原始 key。

分片 PUT 请求：

```text
PUT <oss-url>
Authorization: <auth_key>
Content-Type: <mime>
X-Oss-Date: <date>
X-Oss-User-Agent: <oss-ua>
Referer: https://pan.quark.cn/
Origin: https://pan.quark.cn
（不携带 Cookie）
```

- 每个文件最多 3 个并行上传任务。文件小于 1 MiB 时只用 1 个。每次尝试都用 `io.NewSectionReader` 从同一文件描述符读取独立区间，显式设置 `Content-Length`，无需将整个分片载入内存。
- 2xx 且未检测到 OSS 错误码才视为成功。优先取响应 `ETag`，缺失时重读该片并用带双引号的 MD5 十六进制值替代。零字节文件提交一个空分片。
- 网络错误和 HTTP 403、429、5xx 最多尝试 3 次。每次重新签名并从同一片的起点读取，重试等待约为 300 ms、600 ms。429 如果要求更长的 `Retry-After` 则按它等待，超过 30 秒直接返回错误。任一分片最终失败会取消其余任务，等待全部任务退出后再返回。
- `UploadLocalFileWithProgress` 在非空分片成功后按该片长度报告增量。回调可能并发执行，重试的重复流量不计入进度。零字节和秒传文件不触发分片回调。进度达到文件大小后仍需提交和收尾，调用成功返回才代表上传完成。

### 6.6 CompleteMultipartUpload

所有分片成功后，先复核源文件大小与修改时间。若有变化，终止提交。各分片的 ETag 按片号存入固定位置，即使乱序完成也能生成升序 XML。

```xml
<?xml version="1.0" encoding="UTF-8"?>
<CompleteMultipartUpload>
  <Part><PartNumber>1</PartNumber><ETag>"..."</ETag></Part>
  ...
</CompleteMultipartUpload>
```

请求：

```text
POST <oss-url>?uploadId=<id>
Authorization: <auth_key>
Content-MD5: <base64(md5(full XML bytes))>
Content-Type: application/xml
X-Oss-Date: <date>
X-Oss-User-Agent: <oss-ua>
X-Oss-Callback: <base64(raw callback JSON)>   # 仅当 pre 给了非空 callback
Referer: https://pan.quark.cn/
Origin: https://pan.quark.cn
```

- 2xx 且响应中没有可解析的 XML `<Code>` 视为成功。启用 callback 时响应也可能是 JSON。
- 403、429、5xx、连接错误或 2xx 中带有 OSS 错误码时最多尝试 3 次，每次重新申请签名，XML 与 `Content-MD5` 保持不变。错误信息提供状态码和 OSS 错误码。

### 6.7 收尾

```http
POST /1/clouddrive/file/upload/finish

{"obj_key":"<key>","task_id":"<id>"}
```

优先使用 `data.fid`，缺失时回退到预上传的 `fid`。清空目录缓存后，若仍无 FID，按父 FID 和文件名查找。

## 7. WebDAV 映射

使用 `golang.org/x/net/webdav` v0.43.0 的 `Handler`，`FileSystem` 适配器把路径解析为 FID。锁使用 `webdav.NewMemLS()`。

| WebDAV 操作 | 实现 | 成功状态（库行为） | 失败/备注 |
| --- | --- | --- | --- |
| `OPTIONS` | 库自动响应 | 200 | `DAV: 1, 2` |
| `PROPFIND` | `Stat` + `Readdir`，浅层查询复用本次请求快照 | 207 Multi-Status | 缺失 404。文件 ETag 优先 MD5，其次 SHA1，最后使用修改时间和大小 |
| `GET` / `HEAD`（中转） | `ServeContent` 处理条件和 Range，`DownloadReader` 按需取链 | 200/206/304 | 前置条件不满足 412，无效或越界 Range 416。上游错误见 §7.2 |
| `MKCOL` | `CreateFolder` | 201 | 已存在 405；父不存在 409；只读 403 |
| `PUT` | 临时文件 → 完整校验 → 上传 | 201（新建和覆盖都由库返回 201） | 上游失败 502（把库的 405 改写）；不完整 body 不发布；父不存在 409；只读 403 |
| `DELETE` | `Stat` 后 `RemoveAll` | 204 | 缺失 404；根路径 405（权限错误）；只读 403 |
| `MOVE` | `Overwrite` 为 `T` 时先 `RemoveAll(dst)` 再 `Rename` | 新建目标 201；覆盖 204 | `Overwrite: F` 且目标存在 412；源缺失 403/404 按库映射；只读 403 |
| `COPY` | 库递归 `OpenFile`/`io.Copy`/`Close` | 201/204 | 目标根或目标写入权限失败由库映射；只读 403 |
| `LOCK`/`UNLOCK` | `NewMemLS` | 200/201，UNLOCK 204 | 对不存在资源加锁会让库创建一个空文件；锁仅进程内 |
| `PROPPATCH` | 未实现自定义属性 | 库的 403/不支持响应 | 只读模式统一 403 |

### 7.1 上传恢复流程

`uploadHandle` 持有请求上下文。HTTP 中间件追踪 PUT 请求体的读取字节数、EOF 与错误。`Close` 在暂存校验成功后取得写锁，再更新远端目录。

1. 确认请求完整；否则删除临时文件并返回错误，不调用任何夸克上传接口。
2. 使目录缓存失效并重新列出父目录。
3. 目标不存在时调用 `UploadStagedFile`。若调用失败，尝试按名称清理可能已创建的新条目。
4. 目标存在且是文件：旧条目改名为 `.quarkdav-bak-<随机hex>`；上传新内容。
   - 上传失败：删除可能已出现的新目标，把旧 FID 改回原名；恢复失败时返回错误并附备份名。
   - 上传返回的 FID 恰好是旧 FID（服务端对相同内容去重）：把旧条目改回原名，不删除。
   - 上传成功：删除旧备份；删除失败返回错误并提示备份名。
5. 目标存在且是目录：返回错误，避免用文件覆盖目录。

删除/移动/复制等写操作由 `writeMu` 串行化。`Rename` 对“跨父目录且改名”使用 `Rename(oldBase→tmp) → Move → Rename(tmp→newBase)`，并在后两步失败时尝试回滚；拒绝把目录移动到自身子树。

### 7.2 媒体库扫描、播放和状态码

**媒体库扫描。** `Depth: 0` 或 `Depth: 1` 的 PROPFIND 会建立请求内路径快照，复用 `Readdir` 的子项元数据，避免为每个子项再拷贝、遍历整个目录。递归列举时不缓存整棵目录树。`fileInfo.ContentType` 统一提供 DAV 属性和 HTTP 响应中的 MIME 类型，优先匹配常见媒体扩展名，再查询系统类型表、网盘返回的合法音视频类型，最后使用 `application/octet-stream`。例如 MKV 为 `video/x-matroska`、TS 为 `video/mp2t`、SRT 为 `application/x-subrip`，均无需读取文件头判断类型。

**中转请求。** `withDownloadResponse` 为 GET、HEAD 建立请求状态。只读元数据就能处理 HEAD、PROPFIND、304、412 和 416，无需调用 `/file/download` 或 CDN。HEAD 返回长度、ETag、MIME 和 `Accept-Ranges: bytes` 等元数据，无法仅凭 HEAD 判断账号是否有下载权限。内部 COPY 读取非空源文件时仍预先调用 `PrepareDownload`。

**拖动和探测。** `ServeContent` 先处理条件头和区间合法性。在确定返回 206 后，单段请求根据归一化的 `Content-Range` 限制读取区间。多段请求按照 `multipart/byteranges` 返回顺序依次设置上界，跳过越界起点。支持后缀区间和开放终点。若 `If-Range` 已过期，按完整 200 响应传输，不沿用旧区间上界。

**提交响应。** `deferredResponseWriter` 暂存状态码和最多 4 KiB 的分段 MIME 前导内容，等首个媒体字节时提交。`remoteFile.Read` 记录非 EOF 错误。未提交时清除旧的长度和区间等响应头，按下表返回错误。

| 错误 | HTTP 状态 |
| --- | --- |
| 下载被策略拒绝、夸克登录失效或权限不足 | 403 |
| 文件不存在 | 404 |
| `ErrRateLimited` | 429 |
| 其他上游失败或无效响应 | 502 |

响应提交后若最终恢复失败，只能中止传输并记录失败。访问日志保留实际发送的状态码、字节数、方法、路径和耗时。正常取消不输出额外错误日志。日志不记录请求参数、Cookie、Authorization、签名 URL 或请求体。

**PUT 错误。** `x/net/webdav` 在 `io.Copy`、`Stat` 或 `Close` 失败时返回 405。外层 `statusWriter` 将它改写为 502。

## 8. 安全清单

- API Base、登录 Base、Pan Base 可被 `Options` 覆盖，仅用于测试或完全可信的私有网关；生产默认全部夸克 HTTPS 主机。
- CAS/账号请求的 Cookie 传输只配合手动校验的重定向逻辑；默认 Go 自动重定向被禁用。
- `validateDataURL` 禁止 userinfo、空 host、非 HTTPS；`AllowInsecure` 仅测试用。
- CDN 重定向每跳校验并重新决定 Cookie；OSS 客户端没有 Cookie 注入器。
- 二维码 token、service ticket、Cookie、`auth_key` 均不写入日志、不放进错误信息。
- 会话文件写入 0600 且原子；不提供把 Cookie 打印到 stdout 的选项。
- `serve` 和 TUI 默认仅监听 `127.0.0.1:8080`。回环地址禁用 302，允许同时留空用户名和密码。手动启用局域网时必须绑定具体私有 IP 并同时提供用户名和密码。拒绝通配地址、公网 IP 和 `localhost` 以外的域名。
- 请求入口按实际 TCP 对端校验来源，拒绝回环和私网之外的地址。代理头无法改变此判断。不要把本地监听端口转发到公网。HTTP Basic Auth 不加密凭据，请只在可信网络使用。
- TUI 仅启动只读中转服务。HTTP 层仅允许 GET、HEAD、OPTIONS 和 PROPFIND，文件系统层也会拒绝写请求。

## 9. 测试替身与验证边界

`internal/testquark` 是仅用于测试的内存 HTTP 服务：

- 模拟 CAS token/poll 序列（可配置过期/取消/已扫码）、302 多跳 Cookie、flush 与列表下发 `__puus`、账号资料。
- 内存文件树：分页（可强制小页以测分页）、HTML 实体名、重复名、同步/异步移动删除任务、直接/异步/嵌套下载链接、CDN Range/重定向/忽略 Range/链接过期。
- 下载策略：可设置大文件门槛（要求 UA 含 `quark-cloud-drive/` 且请求体 `support_error_code` 含 `"41060"`，否则返回 HTTP 400 / `code=23018`）、要求 CDN 必须带 Cookie（否则 412）、记录是否收到官方完整 `Cache-Control`、注入 CDN 失败状态或 `/file/download` 业务错误（用于验证 WebDAV 的 403/502 响应）。
- 上传：`pre`（对象或字符串 `auth_info`、可空 callback、可配置 `part_size`）、hash 秒传、OSS 分片 PUT、Complete XML、finish；记录 `auth_meta`，对每个 OSS 请求校验 canonical、日期、UA、MD5、callback 与 ETag。
- 可注入分片 500 失败、finish 失败等。

当前回归测试还覆盖以下场景。

- `internal/dav/media_test.go` 模拟 6 GiB 媒体文件，逐字节核对文件头、超过 4 GiB 的偏移、尾部和多段 Range。另有测试要求扫描目录和条件响应产生零次取链与 CDN 请求。
- `pkg/quark/download_reader_test.go` 模拟 12 GiB 文件的两字节探测，覆盖后台请求取消、短读恢复、重试上限、签名合并及错误脱敏。
- `pkg/quark/upload_flow_test.go` 和 `internal/dav/upload_test.go` 覆盖流式分片重试与进度、失败取消、暂存大小不符等行为。

**历史实机记录**包含对一个 6,025,958,076 字节 MP4 的取链和首尾 Range 检查，以及对一个 636,976 字节 MKV 的完整 GET。上述结果仅描述旧版本的观察。当前测试中的多 GiB 文件只按请求生成少量字节，无法据此推断真实网络吞吐量、账号限速或特定播放器的实机兼容性。

**macOS 适配的实测边界**：本机 arm64 构建的 `quarkdav login` 对真实公开 CAS 完成过取 token 和未扫码轮询，随后按 `--timeout` 退出且未写会话；公开 CAS 在对照探测中对 532/640 都返回过 token，并用 640 轮询得到过等待状态。以 macOS 参数请求未携带凭证的 `/1/clouddrive/file/sort` 返回预期的 HTTP 401 / `code=31001 require login [guest]`。用户手动实测确认：旧 TUI 最初只显示默认“操作失败”；加入分阶段诊断后，真实手机确认的公开 CAS 换票得到 `手机已确认，但新会话被网盘拒绝 (HTTP 401 / 31001)`，因此旧公开链不能作为可用登录路径。第三轮改为隔离官方 native 桥；运行时探针已验证 native 取 token/trace、高层 QR 登录入口对有效 token 返回 55401 待确认、对无效 token 返回 55402、guest profile 无登录会话且退出清理无残留。第四轮真实确认让 native 入口离开待确认，但旧读取器只认 `__puus`/`__pus`。第五轮改为验收 native `getUserInfo` 的 `uId`/`uid_wsg`/`kps_wg`/`sign_wg`/`vcode` 与刷新后的 `__kuus`/`__uus`，用户真机进入 Go Drive 校验。第六轮误加主进程直连用的 `guid`，第八轮真机得到 `HTTP 403 / code=14007 [parms forbid]` 后逐字检查渲染器路径：`setInterceptBeforeSendRequestRule` 只注入三个 `X-U-*`，`sortableList()` 还要求完整列表查询参数。现已撤回 `guid` 并统一校验/列表参数。第九轮用户真机完成确认并下发 Cookie 后，诊断给出 `dial tcp 203.119.174.197:443: connect: can't assign requested address`：请求已用完整排序查询，失败发生在本地 TCP 连接阶段，没有 HTTP 响应，不能判作新的服务端业务拒绝。第九轮改为先停止并清理隔离官方实例，再对幂等 GET 的瞬时传输失败作约 22 秒有界退避，不重试应用业务码；修正后的真实账号读写仍待复测。不能把模拟登录、未扫码轮询、native 待确认或 CDP 重连测试当作最终登录成功。 第十一轮用户真机诊断给出 `rendererCompare[goenc=http200/codenone axraw=http200/codenone]`：官方渲染器 XHR 已回 HTTP 200，旧探针因未解密而 code=none；Go 仍 403/14007。再对照 CDP 最终请求头，Go 尚缺 `accept-encoding: gzip, deflate, br, zstd` 与 `priority: u=1, i`。Go 已补齐两值并实现 gzip/deflate/zstd 响应解码（Brotli 时 GET 有界回退），探针改为对 `X-U-Content-Encoding: wg` 调用官方 native 解密后只报告数值业务码、编码/类型类别与长度。 第十二轮真机探针在登录态返回 `http200/len=10502/enc=none/ct=json/ce=gzip/code=0`（两种查询编码均如此），而 Go 仍 403/14007，确认剩余差异是 Chromium 与 Go 的 TLS/HTTP2 传输指纹。默认 macOS 生产第一方 HTTPS 请求现使用 Chromium 指纹传输（tls-client Chrome_131 近似官方 Chrome 130、Chromium HTTP/2 设置与头顺序）；localhost、非 quark/uc 域名和自定义 Transport 仍走原 Go transport。gzip/br/zstd 解码、Cookie/X-U 头、重试与校验仍由 Go 负责；修正后真实账号仍待复测。 第十三轮进一步用回环 CONNECT 代理读取官方 Electron 的真实 ClientHello：扩展集合无 cert compression/ML-KEM、ALPN 为 http/1.1→h2、groups/key_share 仅 GREASE+X25519(+P256/P384)、含 ECH GREASE 与 ALPS 17513、每次随机扩展顺序；股票 Chrome_131 与此不同。已重建自定义 Electron Chrome130 profile，并让登录探针捕获成功 XHR 的真实 Cookie/X-U/UA 安全采用（诊断只输出匹配标签）。 第十四轮真机 compare[ck=match xu=diff ua=match] 后，继续用 --ignore-certificate-errors 的隔离官方 MITM 抓 HTTP/2 帧：SETTINGS 与 WINDOW_UPDATE 匹配，但 HEADERS priority 为 Exclusive=true/StreamDep=0/Weight=219，tls-client 默认 255；已显式设置 headerPriority 为 219，Chrome transport 禁 keepalive 使每个请求成为新连接首流，并在探针前清浏览器缓存。 第十五轮对官方 Electron 的 HTTP/2 HEADERS 做 HPACK 解码，发现 Chromium 头序非字母序：GET 为 sec-ch-ua-platform→user-agent→accept→sec-ch-ua→sec-ch-ua-mobile→x-u-*→sec-fetch-*→accept-encoding→accept-language→cookie→priority；POST 在其固定位置插入 content-length/content-type。Go 已按抓包重排；修正后的真实账号仍待复测。

**Windows 7.7.5.1119 的当前验证边界**：本机隔离官方 guest 已确认 `chrome.account.getTokenForQrcodeLogin`、`login(LOGIN_TYPE_QRCODE,{token})`、`getUserInfo`、`quantum.wsg.sign/encrypt/decrypt`、`chrome.quarkBizPrivate.encryptOrDecrypt` 均存在并可调用；有效新 token 返回外层 `code=55401` 待确认，访客 `uId/uid_wsg/kps_wg` 为空。经 clouddrive 主渲染器的 cache=none guest sort XHR 返回真实网络 `HTTP 401 / code=31001`；设置 `QUARKDAV_LIVE_NATIVE_HELPER=1` 与 `QUARKDAV_LIVE_CHROME_TRANSPORT=1` 的 Go 探针通过并确认退出后无官方进程/临时 profile 残留。Windows 的真实手机确认、刷新后的 `__kuus/__uus` 读取、已登录 API、上传/下载取链和 CDP 注入真实会话均**尚未复测**；没有把这些 guest 结果当成最终登录成功。详见 [Windows 适配与逆向记录](windows-adaptation.md)。

## 10. 维护指引

若夸克接口变更，优先排查：

1. 列表 JSON 的 `data.list`、`metadata._total/_count` 与字段名；
2. 登录 CAS 状态码、账号换票重定向的 `Set-Cookie`、`flush`/列表响应头；
3. 上传 `pre` 的返回字段（尤其是否仍返回旧式 OSS 字段）、`upload/auth` 的 canonical 规则、callback 是否是原始 JSON；
4. 下载：官方桌面 UA 后缀（`quark-cloud-drive/2.5.40 Channel/pckk_other_ch`）、`support_error_code: ["41060"]`、23018/38001/41060/25004 错误码与官方 tips、`checkDownloadUrlExpired()` 的 `auth_key`/`Expires` 规则与 1800 秒提前量、CDN 是否仍要求 Cookie 和 no-store `Cache-Control`、`retryThrow(fn,2,400)` 重试节奏、非 2xx 的 XML `<Code>`/状态处理；
5. WebDAV 状态码映射与 `x/net/webdav` 版本行为（特别是 `ServeContent` 先写头后吞读错误、`Handler` 对 `OpenFile` 错误写通用 404 文本的行为，必须由 §7.2 的延迟提交层覆盖）。

本地回归使用 `go vet ./...` 和 `go test ./... -count=1`。支持竞态检测的环境可再运行 `go test -race ./... -count=1`。有已授权测试账号与播放器时，可额外检查目录扫描、HEAD、短区间、片尾定位、连续拖动和断开连接。记录文件大小、请求区间、响应码和耗时即可，避免记录账号凭据及签名链接。


**第十七轮 macOS 登录架构更新**：真机证明官方 Chromium XHR 在 cache=none 下 code=0，而 Go 用捕获头与原始 native 头均 14007。生产 macOS 第一方 JSON API 现通过隔离官方 Electron 渲染器的 XHR 执行（二维码登录复用已登录 bridge；`serve/whoami` 复制保存会话时启动临时官方实例并 CDP 注入 Cookie/X-U），Go 仍负责查询构造、响应解析与列表校验，并在 TUI/CLI 退出时通过 Client.Close 清理子进程与临时 profile。
