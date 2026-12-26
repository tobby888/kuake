# macOS 逆向记录与适配说明

结论先说：原实现的传输和界面已有 macOS 分支，真正缺失的是**桌面协议身份**。它把 Windows 的 User-Agent、旧网页公共参数和旧扫码入口固化在公共客户端里，Mac 上仍以这套身份请求。当前官方 Mac 客户端使用的 UA、Drive 公共参数和扫码身份与它不同；本次先把这三层作为同一个 `macos-desktop` profile 接入。真实手机复测又证明：公开 CAS 的明文换票即使走完确认，也不能给 Go 客户端建立被网盘接受的桌面会话。因此生产 macOS 扫码改为启动隔离的**本机官方客户端原生登录桥**，让官方 native WSG 层完成取码、确认和 Cookie 下发，再交由原 Go Drive 校验；公开 CAS 仅保留作显式回退。

## 1. 被分析的样本与方法

- 官方应用：`/Applications/QuarkCloudDrive.app`，bundle id `com.quark.clouddrive.desktop`，版本 `7.7.5.841`，arm64。实际资源位于 `Contents/Frameworks/QuarkCloudDrive Framework.framework/Versions/Current/Resources`；`Current` 指向同框架的 `7.7.5.841`。
- 资源包含 `app.asar`（约 210 MB）和内嵌的 `quantum_app.asar`（约 107 KB）。原生框架是 stripped Mach-O，不能靠符号名直接还原函数；本次没有把字符串线索冒充成已还原的加密算法。
- REA 使用 `rea-agents@6.7.0`。`quantum_app.asar` 正常完成；`app.asar` 的签名后 companion 元数据与几个已安装 native 模块的字节不一致，使用 `--integrity-policy record-and-continue` 明确记录该限制后，对主进程/渲染器/清单做了 scoped 分析。两个大于分析预算的渲染器 bundle 被分析器跳过，它们的源码结论来自解包后的原始 JavaScript；原生运行结论来自实际启动后的只读观测。

REA 产出的不可变证据：

| 样本 | REA evidence id | SHA-256 |
| --- | --- | --- |
| `quantum_app.asar` | `ev_8b2d129671665f51b815c40bbcd04a300d7595d94df2b3dde0597ed63241f715` | `6722b10f10eb5f0520ec3059b8d8637526da58c280a66ae6774a97c8017d9825` |
| `app.asar`（scoped；解析 1 个 JS，跳过 2 个大 JS，652 个模块、337,601 个 AST 节点） | `ev_793c79e7751aa9c2fe3395551ef0c6ece10e559f26e9f29f32282cd7bb015400` | `0db4bb5a12881eccf488071143d80135069ab0a08345457f91041eff224daae2` |

为核对“代码里写了什么”和“装好的客户端实际发什么”，用临时 `--user-data-dir`、仅本机回环的 `--remote-debugging-port` 启动官方客户端，读取渲染器 `navigator.userAgent`、公开的原生账号 API 返回结构及已加载资源的 URL 参数。验证后关闭该进程。记录中不含账号、Cookie、token、ticket 或签名 URL；本文及仓库也不保存二维码或会话。

## 2. 可复核的差异

### 2.1 User-Agent

官方 Mac `7.7.5.841` 的浏览器进程报告 Chromium `130.0.6723.44`。主渲染器运行时读到：

```text
Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36 QuarkPC/7.7.5.841 QuarkCloudDrivePC/7.7.5.841 quark-cloud-drive/2.5.40
```

`main.js` 中打包的融合窗口函数：

```js
generateUserAgentForFusionWindow = () =>
  `${session.defaultSession.getUserAgent()} quark-cloud-drive/${app.isPackaged ? "2.5.40" : "1.0.0"} Channel/${"pckk@other_ch".replace(/^(\w+?)@/, "$1_")}`
```

**第十轮运行更正确认**：以上是 `generateUserAgentForFusionWindow()` 的静态形态，但该函数用于另建融合窗口，不等于主云盘渲染器的线上请求 UA。CDP `Network.requestWillBeSentExtraInfo` 捕获到官方主渲染器实际发往 `drive-pc.quark.cn` 的第一方 XHR，其 User-Agent 以 `quark-cloud-drive/2.5.40` 结束，**没有** `Channel/pckk_other_ch`。因此 `DefaultMacUserAgent` 改为该精确无后缀值；历史 Windows 默认 `DefaultUserAgent` 仍保留 `Channel/pckk_other_ch`。常量集中在 `pkg/quark/platform.go`，可由 `Options.UserAgent` 覆盖。

### 2.2 Drive 公共参数

官方 Mac 渲染器实际加载的请求（从 `performance` 资源条目读取参数名和值）例如 `/1/clouddrive/share/update_list`：

```text
uc_param_str=dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt
device_model=MacBook Air
pr=qk_clouddrive
fr=mac
sys=darwin
ve=7.7.5.841
```

静态代码与运行时一致：渲染器的 `ucparams` 为 `{fr: darwin ? "mac" : "win", pr: "qk_clouddrive"}`，默认 query 还带 `sys: process.platform`、`ve: getQuarkPCVersion()`，拦截器补 `device_model`。`/api/config` 首次调用时设备型号尚为空，随后 Drive 请求已变为实际营销型号，与渲染器同步/异步设备探测逻辑吻合。

原 `pkg/quark/client.go` 却无条件补 `pr=ucpro&fr=pc&uc_param_str=`，没有 `sys/ve/device_model`。现在由 profile 填默认值，调用者显式给出的单次参数优先。Mac 设备型号用 `system_profiler SPHardwareDataType -json` 的 `machine_name` 一次性探测并缓存；不可用时用官方 JS 的 `Mac` 回退值。`Options.DeviceModel` 可覆盖，测试不依赖宿主硬件。

### 2.3 扫码登录

官方渲染器 `getScanLoginCodeUrl()` 的逻辑是从 native `chrome.account.getTokenForQrcodeLogin` 取得 `data.token` 与 `data.__trace_id__`，然后构造：

```text
https://su.quark.cn/1_uNQL3
  ?uc_param_str=
  &token=<32 字符 token>
  &tid=<16 字符 trace id>
  &client_id=640
  &uc_biz_str=S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0
  &platform=mac
```

`LoginConfig.isCloudDriveClient` 为 true 时 `clientId=640`、`scanUrl=/1_uNQL3`；Windows/Mac 由 `platform` 区分。本项目原实现是 `client_id=532`、`/4_eMHBJ`、`ssb=weblogin`，没有 `platform` 或 `tid`。在 Mac 上这会让二维码仍是旧网页身份，和 Drive 请求的 UA/参数也不属于同一套身份。

本次 `StartQRLogin` 对 Mac 使用 640、`/1_uNQL3`、`platform=mac`、`tid` 和官方 `uc_biz_str`，轮询也带 640。公开 CAS 的明文 GET 能发 token，但响应没有 native 桥的 `__trace_id__`；兼容实现优先采用响应里可能出现的该字段，否则由本次一次性随机 `request_id` 派生 16 位十六进制 `tid`。这是保持二维码形状的关联值，不宣称为官方 native trace。

公开 CAS 实测（只记录状态，不输出 token）：

- `client_id=532`（Windows UA）和 `client_id=640`（Mac UA）调用 `getTokenForQrcodeLogin` 都返回 HTTP 200 / `status=2000000` / 32 字符 token。
- 用各自 Cookie 立即轮询，`getServiceTicketByQrcodeToken` 对 532 和 640 都返回 HTTP 200 / `status=50004001`（等待扫码）。所以问题**不是**取 token 首步被拒，也不能解释成“640 参数不被公开接口接受”。
- 官方 native 调用的原始封装为 `{code:0,msg:"Success",data:{data:{token,__trace_id__},status:20000,...}}`，与公开 CAS 的扁平业务响应不同。原生框架字符串含 `WirelessSecurityGuard`、签名/载荷加密、`client_info`、`request_id` 等线索，说明正式 native 通道还做签名封装；本次没有伪造该算法，也没有绕过它。

后续又在隔离 profile 的官方运行时里通过渲染器原生桥做了黑盒调用：`chrome.account.getTokenForQrcodeLogin()` 返回 `code=0`，内层确有 `token` 与 `__trace_id__`；`chrome.account.getServiceTicketByQrcodeToken({token})` 的 native 响应是 `{code,msg,data}`，未建立扫码状态时返回 `code=55401 / Login Status Not Found`，与公开 CAS 的 `50004001` 编号体系不同。运行时枚举还确认 preload 暴露 `quantum.wsg.sign/encrypt/decrypt`；官方正常窗口发出的 Drive 请求带 `X-U-KPS-WG`、`X-U-SIGN-WG`、`X-U-VCODE`。因此 native 的取码、轮询和换票是另一条带设备安全层的桥，不应把公开 CAS 的数值直接套到 native 接口上。

第三轮从同一官方 bundle 的渲染器 `ErrCode` 枚举（`dist__renderer__index.js` 的模块 `593684`）读到：`Success=20000`、`QRCodeNotConfirmed=55401`、`QRCodeExpired=55402`，没有单独的 native “已扫码待确认”枚举值。运行时进一步枚举出 `chrome.account.AccountLoginType` 包含 `LOGIN_TYPE_QRCODE`，并实测高层入口 `chrome.account.login("LOGIN_TYPE_QRCODE", {token})`：刚签发的有效 token 返回 `code=55401 / Login Status Not Found`（官方枚举即待确认）；隔离探测用无效 token 返回 `code=55402 / Token Not Found`（过期/无效）。这证明高层登录入口能接受 native 刚签发的 token 并进入官方策略；不能把 55401 当成错误，也不能把公开 CAS 的 50004003 当成 native 已确认。

### 2.4 换票、Cookie 与身份一致性

原实现的 `/account/info?st=...&lw=scan`、多跳 Cookie 合并、`user_login_method_info`、`auth/pc/flush` 与列表校验都是旧网页协议经验。Mac 上它们仍携带 Windows UA 和 `fr=pc&platform=pc`，与新的登录二维码不一致。

现在 Mac profile 的这些调用统一使用 Mac UA；`user_login_method_info` 和 `AccountInfo()` 用 `fr=mac&platform=mac`；flush 使用完整的 Mac Drive 参数。路径 `/1/clouddrive/auth/pc/flush` 仍保留，因为官方 `flushPuus` 也使用该路径，`pc` 在这里不是 `ucparams.fr`。换票入口本身未改成未知接口，仍是公开兼容路径，不能声称与 native 内部流程逐字节一致。

真实手机扫码后的第二轮反馈是：二维码可被手机识别并点击登录，但旧版 TUI 统一显示“操作失败，请检查网络、会话和本地磁盘空间后重试”。这不是一个可定位的服务端错误文本：旧 TUI 把未分类的轮询/换票/校验错误全部折叠成该默认文案。核对公开换票入口发现，无凭证的 `GET /account/info?st=...&lw=scan` 当前返回 `HTTP 200 {"success":true,"data":null,"code":"OK"}`（并只有访客 `ctoken`）；原 `parseAccountInfo()` 在 `data=null` 时立即报错，根本没走到之后的 flush 与 Drive 列表校验。

第二轮代码因此做了两项不降低安全门槛的修正：

1. `ExchangeTicket` 把账号资料视为可选信息：即使 `account/info` 的 `data=null`，仍继续合并后续 Cookie 并执行最小 Drive 列表校验；只有列表请求真正成功且本地存在登录 Cookie 才接受会话，昵称可以为空。它不会把访客 `ctoken` 或模拟登录当成成功。
2. 登录错误改成带阶段的 `LoginError`，保留底层 `APIError`/取消错误，传输错误剥离含一次性 token/ticket 的 URL。TUI 按阶段显示具体中文原因和稳定数字状态/HTTP 码，不再把确认后的换票或校验失败说成笼统的磁盘/网络问题。

第三轮真实复测由用户给出精确结果：`手机已确认，但新会话被网盘拒绝 (HTTP 401 / 31001)`。这说明公开 CAS 扫码、手机确认和第二轮的分阶段诊断已经工作到 `ExchangeTicket` 最后的 `ValidateSession`，但公开兼容换票得到的 Cookie 仍被 Drive 以 `HTTP 401 / code=31001` 拒绝。结合无凭证探测只有访客 `ctoken`，可以确认问题不是“再等一个资料字段”：**旧公开换票链不能替代 official native 登录链为桌面 Drive 发放可接受会话**。保留对 `data:null` 的容错仍有意义，但不再是 macOS 成功登录的主要路径。

### 2.5 隔离官方客户端原生登录桥

macOS 生产扫码现在默认调用 `Client.LoginWithOfficialQR`（[native_login_darwin.go](../pkg/quark/native_login_darwin.go)）：

1. 只启动本机已安装的 `/Applications/QuarkCloudDrive.app`，使用每次新建的 `0700` 临时 `--user-data-dir`、临时工作目录、`--no-first-run` 和仅绑定回环的随机 DevTools 端口。不读取用户日常官方 profile，不改官方应用，不启动用户已有账号会话。
2. 从该临时实例的渲染器调用官方 preload 暴露的 native API：`getTokenForQrcodeLogin()` 取 token 与真实 `__trace_id__`，按官方 `getScanLoginCodeUrl()` 的原始模板和参数顺序生成 Mac 二维码。
3. 轮询调用高层 `chrome.account.login(LOGIN_TYPE_QRCODE,{token})`，由官方 native `WirelessSecurityGuard`/QRCodeLogin 策略处理服务端通信。`55401` 是待确认，继续等待；`55402` 按官方枚举是过期，重新取码；`code=0` 才进入确认后检查。旧 CAS 状态仅用于 `--qr-mode=public` 回退，不混用。
4. 确认后按官方主进程 `dist__main__main.js` 的 User 类识别当前 macOS 会话，而不是只等旧 Web 的 `__puus`/`__pus`：`chrome.account.getUserInfo({vCode:Date.now(),requireAvatarData:false})` 必须同时给出 `uId`、`uid_wsg` 及 `kps_wg`、`sign_wg`、`vcode`；官方渲染器随后以 native `getUus` 和 `kuusManager.encryptStr` 刷新 `.quark.cn` 的 `__uus`/`__kuus`。Go 在启动时仅在内存保存访客 `__kuus`/`__uus` 基线，确认后要求两个值都实际变化才接受，绝不把访客对当作登录。旧 `__puus`/`__pus` 仍作兼容回退。
5. 确认后的 `__kuus`/`__uus`（以及同一第一方 jar 的可用 Cookie）合并到当前 `CookieStore`；`kps_wg`/`sign_wg`/`vcode` 作为 `NativeAuth` 随会话以 `0600` 保存。**渲染器路径**（本项目 Go 的 Drive 列表、资料和第一方数据请求所模仿的路径）不发送 `guid`：官方 `User.updateRequestHeaders()` 调用 `quantum.net.setInterceptBeforeSendRequestRule("clouddrive",{matchHosts:["*.quark.cn","*.alibaba-inc.com"],addonHeaders:{"X-U-KPS-WG":store.kps,"X-U-SIGN-WG":store.sign,"X-U-VCODE":store.vcode}})`，并设置 `__kuus`/`__uus` Cookie。主进程直连的 `r.net.request` 包装确实另有 `guid:getWsgEnUID()`，但那是主进程专用路径，不能混入渲染器请求。`Client` 仅对第一方渲染器式请求附加三个 `X-U-*` 头。随后仍调用 Go 自己的 `ValidateSession`，按当前官方 `sortableList()` 的完整参数请求 Drive 列表；只有服务端返回结构有效的列表才报告登录成功。昵称资料可选，失败不会打印 Cookie/token/ticket；若仍被 Drive 拒绝，使用独立的 `native_session_validation` 阶段。
6. 无论成功、超时、取消或错误，都关闭回环连接、终止该临时进程组并删除临时 profile（含 Cookie、设备 GUID）。二维码临时图片仍由 CLI 结束时删除；TUI 沿用原有临时图片清理。

Go 端没有伪造 WSG 签名算法，也没有把官方 native API 改写成 Go 请求。CDP 在实现中承担官方实例的控制、临时 Cookie 读回，以及调用同一官方 WSG 模块加密临时设备 GUID；全部连接限于 `127.0.0.1`；这是本机官方客户端的**登录桥**，不是通用网络代理。`--qr-mode=public` 或 `QUARKDAV_QR_MODE=public` 可强制旧公开 CAS；非 macOS 构建、缺官方应用、自定义测试网关或显式 Windows profile 仍走原公开流程。`internal/tui/login.go` 测试用自定义网关不会启动真实官方应用。

第四轮真实手机确认后，TUI 到达 `手机已确认，但服务没有下发登录 Cookie`。第五轮用户给出脱敏结构：native 返回 `code=0; data.status=20000; fields=none` 后仍报同一阶段。结合主进程已打包 JS 的证据，根因不是手机确认失败，而是桥仍按旧 Web/旧 native 形态寻找 `__puus`/`__pus`：当前 macOS 7.7.5.841 的账号会话由 native `getUserInfo` 字段和渲染器派生的 `__kuus`/`__uus` 组成，登录成功响应本身可以不带数据字段。

对读取层还发现并修复了确定的缺陷：

- 旧 `waitForNativeSession` 只在 CDP 读取成功时触发刷新，且从不重连 WebSocket。如果 native 登录状态变化导致渲染器 reload/DevTools 连接关闭，即使新 Cookie 已经生成，旧循环也会持续读取已关闭连接直到报“没有 Cookie”。现在 `officialBridge.call` 对幂等的 native 状态/ Cookie 读取在传输断开后重连到同一回环端口并重试一次；真实探针中主动关闭连接后再次调用取码已通过。
- 等待窗口延长到 12 秒，期间轮询 native `getUserInfo` 并请求 `chrome.account.refreshAccountInfo()`、临时实例的 `quantum.cookies.flushStore()`，再以 `Network.getAllCookies` 重读。现代会话必须同时满足：native 身份 `uId`+`uid_wsg` 非空、三个 WSG 头完整、`__kuus` 与 `__uus` 均非空且都相对访客基线已刷新；旧 `__puus`/`__pus` 仅单独识别为 legacy。
- 若重连和刷新后仍无会话，错误消息附带**仅含结构**的诊断，并把 `nativeUserInfo.code`/已填充字段名放在最前，随后是 native 数值 `code` / `data.status`、成功响应 `data` 的字段名、临时 jar 中 Cookie 的名字和域。任何字段值、Cookie 值、token、ticket、头像、昵称都不会进入该字符串；TUI 显示它，CLI 阶段错误也包含它，TUI 同时把同一安全消息以 `0600` 写入 `<UserConfigDir>/quarkdav/last-login-diagnostic.txt`，避免单行截断。真实隔离 guest 探针中 `getUserInfo` 可返回 `sign_wg`、`vcode`，因此这两个字段本身不表示已登录；需要 `uId`/`uid_wsg`。

第六轮用户用第五轮二进制完成手机确认后，TUI 到达 `native_session_validation` 的通用失败，没有带 `HTTP x / code y` 的括号。第八轮用户用第七轮构建得到了具体业务拒绝：`HTTP 403 / code=14007 / data is forbidden :[parms forbid]`。这证明 native 账号、三个 WSG 字段、刷新后的 Cookie 和 Cookie 后的纯 Go 请求都已走通到业务网关；问题在纯 Go Drive 请求的形状。重新对照官方两条不同的请求路径，确认第六至七轮的 `guid` 判断是**误归因**，并已完整撤回：

- 官方主进程 `dist__main__main.js` 的 `User.authHeaders` 确实为三个 `X-U-*` 加 `guid:getWsgEnUID()`；主进程自己的 `driveRequest` 包装用 `r.net.request` 并显式设置这四个头。第六轮只看了这一处，错误地认为渲染器列表请求也必须有 `guid`。第八轮检查同一 `updateRequestHeaders()`：它安装给 Chromium/渲染器请求的 `setInterceptBeforeSendRequestRule("clouddrive",...)` 只添加 `X-U-KPS-WG`、`X-U-SIGN-WG`、`X-U-VCODE`，并设置 `__kuus`/`__uus` 两个 Cookie；没有 `guid`。
- `dist__renderer__index.js` 中当前 `sortableList()` 走渲染器 Axios `driveRequestCatch`，不是主进程直连包装。它注入 `X-U-*` 三个头，携带渲染器 Cookie，并发送 `GET /1/clouddrive/file/sort`。因此 Go 模仿渲染器却附带自造的新设备 UUID 加密 `guid`，属于错误混用两条官方路径，业务网关以 14007 拒绝该参数；同时移除会破坏官方不变量、引入异步配置读依赖的整套 `guid` 派生（第六、七轮代码已删除）。`NativeAuth` 恢复为三个字段，会话文件不再保存 `guid`。
- 第五轮通用失败的另一个真实原因是 Go `ValidateSession` 的查询过旧、过稀。当前官方 `sortableList(e)` 解构默认值后构造：`pdir_fid`、`_page`、`_size`、`_fetch_total`、`_fetch_sub_dirs`、`_sort`（数组以逗号连接）、`cat`（默认空串）、`kkkk`（默认 1）、`fetch_all_file:1`、`fetch_risk_file_name:1`、`last_view_file_size:1`。axios base/interceptor 再自动带 `pr=qk_clouddrive`、`fr=mac`、`sys=darwin`、`ve=7.7.5.841`、完整 `uc_param_str` 和 `device_model`。第五轮只发前四个，旧版 `ListDir` 也缺 `cat`、`kkkk` 和三个 fetch 标志。第八轮新增唯一 `driveSortQuery` 构造器：验证和真实目录列表均发完整官方形状（列表 `_size=100`，验证也取合法的第一页），杜绝“验证请求成功但真正列目录仍 14007”的分叉。
- 已保留第六轮正确且必要的独立改进：`ValidateSession` 要求真实数组 `list`，对缺失/null/无 list 等响应产生脱敏的 `SessionValidationError`，TUI 显示并落盘 native 校验的 HTTP/业务码或响应形状。第七轮的 `guid` fallback 与 `deviceGuid=` 诊断类别一并移除；这些不是账号会话的必需组成。

**第九轮：本次是传输失败，不再是服务端业务拒绝。** 用户用第八轮构建完成手机确认并下发 Cookie 后，诊断文件给出：

```text
stage=native_session_validation; native login validation failed: quark GET /1/clouddrive/file/sort:
Get "https://drive-pc.quark.cn/1/clouddrive/file/sort?...": dial tcp 203.119.174.197:443:
connect: can't assign requested address
```

请求已经带第八轮的完整查询构造，错误发生在操作系统 `connect(2)` 阶段，连接尚未建立，服务器没有返回 HTTP 状态或业务码。同一时段本机不带凭证访问 Drive 的对照请求可正常得到 `HTTP/2 401`，因此不能把这次错误当成新的签名/Cookie/参数拒绝，也没有证据表明 14007 已消失或仍存在；服务端是否接受第八轮请求形状，仍缺一次成功的 HTTP 交换来判定。

第九轮处理：

- native 确认并读回会话后，先 `bridge.Close()` 停止隔离官方进程组并删除临时 profile，再开始 Go 校验；避免官方 helpers/网络套接字与刚恢复的 Go 连接竞争。`Close` 幂等，原有 `defer` 继续作为错误路径安全网；TUI 状态更新为“正在校验网盘会话”。
- `doJSON` 对幂等 GET 的**传输层失败**增加有界退避：`300ms, 600ms, 1200ms` 后每 `2s` 一次，最多 14 次尝试（约 22 秒；仍受登录上下文取消/5 分钟总时限约束）。`EADDRNOTAVAIL`（本机临时端口耗尽/瞬时地址分配失败）、连接拒绝/重置、主机/网络不可达、超时、临时 DNS 失败和意外 EOF 属于此类别；证书错误等非瞬时错误仍只用原 3 次短重试。业务 HTTP 响应（特别是 14007）不进入传输退避；测试明确断言 403/14007 仅一次调用并原样返回。
- 重试耗尽时保留原始错误链，持久失败仍报告失败，绝不把未通过 Go 权威列表校验的会话写成已登录。测试用合成 `net.OpError -> os.SyscallError -> syscall.EADDRNOTAVAIL` 验证第 3 次失败后第 4 次成功、持久失败只尝试 14 次、证书类错误只尝试 3 次、403/14007 只尝试 1 次；并跑 race、全量测试及真实隔离官方 guest 探针。Windows 交叉编译仅用于确认非 Unix 分类文件可构建。

**第十轮：14007 的剩余差异来自浏览器请求信封，而不是查询字段。** 第九轮已把 Go 推进到真实 HTTP 响应；用户复测得到 `HTTP 403 / code=14007 / data is forbidden :[parms forbid]`。前几轮已验证查询参数、`pr/fr/sys/ve/uc_param_str/device_model`、三个 `X-U-*` 和 `guid` 移除；本轮改用官方自己的线上流量取证：隔离启动官方 7.7.5.841，经 CDP 启用 `Network`，读取官方渲染器自己发出的第一方请求及探测 XHR 的 `requestWillBeSentExtraInfo` 最终请求头。

实际捕获到的官方第一方 API 请求（`https://drive-pc.quark.cn/1/clouddrive/behavior/recent/guest/list_categories`，以及同目标上的 `/1/clouddrive/file/sort` 探测）具有以下最终头：

- `User-Agent: Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36 QuarkPC/7.7.5.841 QuarkCloudDrivePC/7.7.5.841 quark-cloud-drive/2.5.40` —— 无 `Channel/...` 后缀。
- `sec-ch-ua: "Not?A_Brand";v="99", "Chromium";v="130"`、`sec-ch-ua-mobile: ?0`、`sec-ch-ua-platform: "macOS"`。
- `sec-fetch-site: same-site`、`sec-fetch-mode: cors`、`sec-fetch-dest: empty`、`accept-language: zh-CN,zh;q=0.9`、`accept: application/json, text/plain, */*`（官方 axios 请求）。
- `cookie` 仅含 `__kuus`、`__uus` 两个名字；同 jar 的 `ctoken@pan.quark.cn`、`_UP_RI_@access-open.quark.cn` 因域不匹配不会被 Chromium 发往 `drive-pc.quark.cn`。
- 最终 extra-info 里没有 `origin`，也没有实际 `referer` 值；存在 `x-u-kps-wg`、`x-u-sign-wg`、`x-u-vcode`（访客的 kps 为空，sign/vcode 有值；登录态三者由 native 签发）。

与 Go 旧请求逐项比较，发现并修正了五个确定的协议身份偏差：

1. `DefaultMacUserAgent` 旧值额外带 `Channel/pckk_other_ch`；改为捕获的官方渲染器无后缀 UA。Windows 历史默认值不变。
2. Go 旧 `setAPIHeaders` 主动发送 `Origin: https://pan.quark.cn` 和 `Referer: https://pan.quark.cn/`；官方渲染器 XHR 不发这两个头。Mac 取消它们，Windows 保留旧行为。
3. Go 缺少 Chromium client hints 与 Fetch Metadata（`sec-ch-ua*`、`sec-fetch-*`、`Accept-Language`）；Mac 请求现在逐值使用捕获值。
4. 旧 `nativeCookieHeader(modern)` 把所有 `.quark.cn` 域的 Cookie 拍平塞进 Drive 请求，连 `pan.quark.cn`/`access-open.quark.cn` 的访客 Cookie 也发给 `drive-pc.quark.cn`。现代 native 会话现在按 Domain/Path 匹配 `drive-pc.quark.cn`，只保存/发送官方会发送的 `__kuus`、`__uus`。
5. Go `url.Values.Encode()` 把 `_sort=file_type:asc,updated_at:desc` 编为 `%3A/%2C`；官方 axios 默认序列器保留 `:` `,` 原始字符。Mac `doJSON` 改用 `encodeQueryAxios`（空格仍为 `+`），完整 URL 现在与官方线上格式一致。

相同浏览器信封也应用于 Mac 的 `AccountInfo` 第一方请求与带 Cookie 的 `dataHeaders`；OSS/CDN 和 Windows 历史路径不改。第九轮的“先关闭官方实例、再校验、幂等 GET 传输退避”继续保留。

**第十轮在线 A/B 诊断**：手机确认后、关闭临时官方实例前，`officialRendererSortProbe` 通过 CDP 在官方渲染器内用 XHR 发送与 Go 校验相同的 URL 两次：一次 Go 编码、一次 axios 原始编码，只记录 HTTP 状态码与数值业务码，写入失败的 `LoginError.Message` 与诊断文件（`rendererCompare[goenc=http.../code... axraw=http.../code...]`）。注意合成 XHR 可能拿不到 native 注入的 X-U 值（guest 探针里观察到空值，官方自身 axios 请求则有 sign/vcode），所以该探针若返回 401/31001 只能作辅助，不能推翻官方自身请求的头部证据；若返回 200/0 而 Go 仍失败，则直接说明纯 Go 与 Chromium 传输仍有差距。未把它做成功降级，Go `ValidateSession` 仍是唯一权威。

**第十一轮：官方渲染器 XHR 得到 HTTP 200，Go 仍 14007；补齐最后的自动请求头并让探针读取真相。**

第十轮构建的真机诊断为：

```text
stage=native_session_validation; native login validation failed: quark API /1/clouddrive/file/sort (HTTP 403): code=14007: data is forbidden :[parms forbid] | rendererCompare[goenc=http200/codenone axraw=http200/codenone]
```

这给出两点新证据：

- 同一确认态、同一 URL 的官方渲染器 XHR 返回 HTTP 200，而 Go 请求仍被 HTTP 403 / 14007 拒绝，说明浏览器信封还不够完整。
- 旧探针没有解密响应，也没有区分空 body、HTML、压缩或 `X-U-Content-Encoding: wg`，所以 `codenone` 不能证明业务成功。第十一轮先把探针改为只读 `x-u-content-encoding`、`content-type`、`content-encoding`、解压后长度和（必要时经官方 native 解密后的）数值业务码，不写入 body 或密钥。

再次检查同一份 CDP `requestWillBeSentExtraInfo` 最终头，官方 Chromium 比上一轮 Go 多出两个自动头，也是唯一剩余差异：

```text
accept-encoding: gzip, deflate, br, zstd
priority: u=1, i
```

第十一轮修改：Mac `setAPIHeaders` 现在发送 `Accept-Encoding` 和 `Priority` 的上述精确值。Go 的 `net/http` 在显式设置 `Accept-Encoding` 后不会自动解压，因此 `doJSON` 与 `followLoginGET` 读取响应后统一解码：gzip/x-gzip、zlib/raw deflate、zstd 使用随 Go 1.26 标准库 `internal/zstd` 拷入 `pkg/quark/internal/zstd` 的纯 Go 解码器（附 BSD 许可）；若服务器选择 Brotli，GET 请求会去掉 `br` 再重试一次（`gzip, deflate, zstd`），避免引入大型外部依赖。所有解码受原始响应大小上限约束。`AccountInfo` 与第一方数据请求共用同一浏览器信封，CDN 下载仍显式覆盖 `Accept-Encoding: identity`。

探针也增加了 `x.setRequestHeader("Accept","application/json, text/plain, */*")`，与 axios 实际请求一致；并在 `X-U-Content-Encoding: wg` 时调用官方 `chrome.quarkBizPrivate.encryptOrDecrypt` 后再解析数值 `code`。仍只上报固定标签（`http/len/enc/ct/ce/code/dec`），不泄露正文、Cookie 或 X-U 值。离线单测覆盖 gzip、zlib deflate、raw deflate、zstd（真值 fixture）、响应上限、Brotli 回退和全部 Mac 头；隔离官方 guest 探针确认格式为 `http401/len=117/enc=none/ct=json/ce=none/code=31001/dec=skipped`。真实账号下若官方 XHR 解密后 `code=0`，则说明只剩 Chromium TLS/HTTP2 传输指纹差异；若 `code=14007`，则需继续按同一渲染器路径排查会话头或参数。Go `ValidateSession` 仍是唯一接受条件。

**第十二轮：官方 XHR 解密确认 `code=0`、Go 仍 14007，剩余差异锁定在 TLS/HTTP2 传输指纹。**

第十一轮构建的真机诊断：

```text
stage=native_session_validation; native login validation failed: quark API /1/clouddrive/file/sort (HTTP 403): code=14007: data is forbidden :[parms forbid] | rendererCompare[goenc=http200/len=10502/enc=none/ct=json/ce=gzip/code=0/dec=skipped axraw=http200/len=10502/enc=none/ct=json/ce=gzip/code=0/dec=skipped]
```

这证明：同一登录态、同一会话 Cookie/X-U 值、同一完整查询与浏览器请求头下，官方 Chromium 渲染器发出的两种编码查询都返回 HTTP 200、gzip JSON、业务 `code=0` 且不是加密响应（`enc=none`）。因此参数、编码、Cookie、三个 X-U 值及显式头值均已足够；Go 仍在业务网关收到 403/14007，剩余差异是 Go 与 Chromium 的传输层指纹（TLS ClientHello/JA3、ALPS/GREASE/密钥共享、HTTP/2 SETTINGS/WINDOW_UPDATE、伪头顺序等），而不是二维码或登录状态。

第十二轮实现：默认 macOS profile 且未配置自定义 `Transport` 时，生产第一方 HTTPS 请求（`*.quark.cn`、`*.uc.cn`）经 `firstPartyChromeTransport` 转发，使用 `github.com/bogdanfinn/tls-client v1.9.2` 的 `profiles.Chrome_131`（tls-client 内最接近官方 Chrome 130 的非 PSK profile），启用随机 TLS 扩展顺序，并使用 Chromium 的 HTTP/2 SETTINGS/WINDOW_UPDATE/伪头顺序。请求普通头同时按 CDP 捕获的官方精确顺序（`accept, accept-encoding, accept-language, cookie, priority, sec-ch-ua*, sec-fetch-*, user-agent, x-u-*`）排列。httptest/localhost、http URL、非 quark/uc 域名、自定义 `Transport` 继续走原 Go transport；CDN/OSS/下载字节流不经 Chrome transport。Cookie、X-U 头生成、查询编码、gzip/br/zstd 响应解码、重试、校验和错误分类仍由 Go 客户端负责。

依赖与解码同步简化：Brotli 与 zstd 解码使用已随 tls-client 传递引入的 `github.com/andybalholm/brotli`、`github.com/klauspost/compress/zstd`，移除第十一轮的本地 zstd 拷贝与 Brotli GET 回退分支。真实生产 guest 测试（无任何凭证）通过 Chrome transport 到达 `drive-pc.quark.cn` 并得到预期 `HTTP 401 / 31001`；全量测试、race、vet、Windows 交叉编译及隔离官方 guest 探针均通过。修正后的真实账号仍在下一轮复测，不能仅凭 guest 请求宣称登录成功。

**第十三轮：标准 Chrome_131 指纹仍不等于 Electron/Chromium 130；自定义 ClientHello，并直接采用成功官方请求的头。**

第十二轮构建（tls-client 股票 `Chrome_131` profile + 头顺序）在真机仍返回 `HTTP 403 / 14007`，而同一登录态的官方 XHR 仍为 `http200/len=10502/ct=json/ce=gzip/code=0`。为了排除“头值/ Cookie 与我们假设不同”，并校正 TLS 指纹，第十三轮做了两项实测：

1. **抓取官方 Electron 的真实 TLS ClientHello**：隔离启动官方客户端（全新临时 profile），通过 `--proxy-server` 指向回环 CONNECT 日志代理，只读取 `CONNECT drive-pc.quark.cn:443` 后的第一段 TLS ClientHello（不解密、不读任何账号数据）。多次握手显示官方 Electron Chrome 130 的扩展顺序每次随机，但扩展集合固定：
   - cipher suites：GREASE + `1301 1302 1303 c02b c02f c02c c030 cca9 cca8 c013 c014 009c 009d 002f 0035`；
   - ALPN 为 `http/1.1` 再 `h2`（顺序与股票 Chrome profile 相反）；
   - **没有** certificate compression（ext 27），**没有** ML-KEM/Kyber key share；
   - groups：GREASE、X25519、P256、P384；key share：GREASE、X25519；
   - 含 GREASE ECH（65037）、ALPS 17513、SNI、SCT、renegotiation_info、ec_point_formats、EMS、psk_modes、supported_versions、sigalgs、status_request、session_ticket，共 15 个标准扩展 + 2 个 GREASE 扩展；
   - 股票 `Chrome_131` profile 实际发送 cert_compression + ML-KEM 768、ALPN `h2,http/1.1`，与官方 Electron 130 的 JA3/JA4 扩展集合明显不同。

   第十三轮新增 `electronChrome130Profile()`：按上述实测重建 uTLS ClientHelloSpec，仍启用随机扩展顺序，并复用 Chrome 的 HTTP/2 SETTINGS/WINDOW_UPDATE/伪头顺序。用同一回环代理复测新 profile，扩展集合、cipher、groups、key_share、ALPN 顺序均与官方握手一致（仅 GREASE/ECH 随机内容变化）。该自定义 profile 已用于生产 macOS 第一方 HTTPS transport。

2. **捕获成功官方探针请求的真实头值并安全采用**：开启 CDP `Network`，在官方 XHR 返回 `code=0` 时，从 `requestWillBeSentExtraInfo` 读取实际发送的 `cookie`、`x-u-kps-wg`、`x-u-sign-wg`、`x-u-vcode`、`user-agent`（只在内存中，不写日志）。信息只以固定标签写入诊断：
   - `compare[ck=match|diff|rotated|none xu=match|diff|none ua=match|diff]`；
   - 若与 Go 侧不同，安全采用官方实际值（含 UA）用于 `ValidateSession`；若探针响应轮换了 Cookie，则使用探针后重新 `getAllCookies` 得到的新 jar，而不回退到响应前快照；
   - 捕获头长度/字符校验，CRLF 或超长值拒绝；真机失败诊断仍只输出数值码、固定标签、长度和布尔匹配，不输出任何 Cookie/X-U 值。

   探针后新增一次 `bridge.allCookies` 读取并重新验收现代会话，以覆盖成功探针自身刷新 Cookie 的情况。新增单测验证捕获头被采用、比对状态、轮换时不回退，以及自定义 Electron profile 的 hello 形状；生产 guest 测试验证新 TLS profile 可连接 `drive-pc.quark.cn` 并得到预期 401/31001。全量测试、race、vet、Windows 交叉编译和隔离官方 guest 探针均通过；真实账号仍需下一轮确认。

**第十四轮：HTTP/2 HEADERS 帧的 priority 权重仍与官方 Electron 不同。**

第十三轮真机诊断：

```text
quark API /1/clouddrive/file/sort (HTTP 403): code=14007 | rendererCompare[... code=0 ...] compare[ck=match xu=diff ua=match]
```

这说明：
- Cookie 头与 UA 已完全一致；
- 探针捕获到官方渲染器实际发出的 X-U 值与 `getUserInfo` 的对应值不同（`xu=diff`），Go 已采用捕获值发送校验，但仍是 14007；
- 因而还有非明文头差异。继续用隔离官方客户端加临时 `--ignore-certificate-errors` 与本地 CONNECT 代理做 HTTP/2 帧级抓包（全新临时 profile，只观察握手与首个请求帧，不触碰任何账号数据），得到官方 Electron 的真实 HTTP/2 指纹：

```text
SETTINGS [1=65536, 2=0, 4=6291456, 6=262144]
WINDOW_UPDATE stream=0 increment=15663105
HEADERS stream=1 flags=PRIORITY|END_HEADERS (0x24)
  priority: Exclusive=true, StreamDep=0, Weight=219 (wire dep 0x80000000)
```

而 tls-client 的 Chrome_131 profile 的 `HeaderPriority` 为 nil，fhttp 的默认值是 `Exclusive=true, StreamDep=0, Weight=255`（权重字段编码为 255，即实际 256）。这是可被 Akamai 类 HTTP/2 指纹识别的差异，也解释了为什么补齐 TLS 扩展集合、Cookie、X-U 和普通头顺序后仍被 14007 拒绝。

第十四轮修改：自定义 `electronChrome130Profile()` 通过 `profiles.NewClientProfile` 显式设置 `headerPriority = &http2.PriorityParam{Exclusive:true, StreamDep:0, Weight:219}`，使首个 HEADERS 帧（`END_HEADERS|PRIORITY`）与官方 Electron 完全一致。SETTINGS 顺序与值、WINDOW_UPDATE 15663105、伪头顺序 `:method :authority :scheme :path` 已与抓包一致；注册优先级仍足够。回归测试固定断言该 HeaderPriority。同时在探针前调用 `Network.clearBrowserCache`，确保 code=0 来自真实网络交换而不是临时 profile 的缓存命中；并设置 `DisableKeepAlives=true`，使每个 Go API 请求都是新 HTTP/2 连接的首个流，从而固定匹配抓到的 Chrome 首流 `HEADERS(END_STREAM|END_HEADERS|PRIORITY, dep=0, weight=219)`（Chrome 的 GET 首流正是 flags=0x25；POST 才拆 DATA 帧）。

说明：抓包也观察到官方后续流的 HEADERS priority 会依赖前一流的链式关系（stream 3 dep=1），而 fhttp 当前所有流都固定 dep=0；单次校验请求的第一个流只用到 dep=0/Weight=219，因此先精确匹配首流指纹。若修正后仍 14007，再评估拦截器代理方案。

**第十五轮：HPACK 解码揭示 Chromium 的头字段顺序并非字母序，修正 GET/POST 两个精确头序。**

第十四轮构建真机仍返回 403/14007；`compare[ck=match xu=diff ua=match]` 未变，说明 Cookie/UA/X-U 不是最后差异。继续把官方 Electron 经 MITM 抓到的 HTTP/2 HEADERS 帧做 HPACK 解码（临时 `--ignore-certificate-errors` profile，只读包结构），得到 Chromium 真实头序：

GET（无 body，`flags=0x25`，如 `/file/sort`）：

```text
:method :authority :scheme :path
sec-ch-ua-platform user-agent accept sec-ch-ua sec-ch-ua-mobile
x-u-kps-wg x-u-sign-wg x-u-vcode
sec-fetch-site sec-fetch-mode sec-fetch-dest
accept-encoding accept-language cookie cookie priority
```

POST（带 JSON body，`flags=0x24` 后接 DATA）：

```text
:method :authority :scheme :path content-length sec-ch-ua-platform user-agent
accept sec-ch-ua content-type sec-ch-ua-mobile x-u-kps-wg x-u-sign-wg x-u-vcode
sec-fetch-site sec-fetch-mode sec-fetch-dest accept-encoding accept-language cookie cookie priority
```

此前从 CDP `requestWillBeSentExtraInfo` 的 headers 对象得到的是 map，日志排序后误以为头序是字母序，导致 Go 请求虽然集合/值一致，但 HTTP/2 头顺序与官方完全不同（官方 cookie 也按 fhttp 一样拆为两个 `cookie` 字段）。

第十五轮修改：`macChromeHeaderOrder` 改为抓到的精确 GET 顺序；新增 `macChromePostHeaderOrder`（content-length 紧跟 `:path`、content-type 紧跟 `sec-ch-ua`）；`firstPartyChromeTransport` 根据是否存在 Content-Type 选择对应顺序。回归测试更新并固定 GET/POST 两个数组；离线 raw HTTP/2 测试确认实际发出头序与官方一致。至此已匹配：连接序（SETTINGS/WINDOW_UPDATE）、首流 HEADERS priority(Excl/dep0/weight219)、伪头顺序、普通头顺序与值、Cookie 拆分、TLS ClientHello 扩展集合、查询编码、Cookie/X-U 值。真实账号仍待复测。

**第十六轮：防止缓存/错误捕获污染探针头，并增加原始 native 头的自动回退。**

第十五轮真机仍 403/14007。复核探针路径后发现两个健壮性风险：
- `Network.clearBrowserCache` 之后官方主界面可能再次刷新缓存；若探测 XHR 命中缓存，`code=0` 不能证明真实网络请求成功，而捕获的 headers 可能来自另一条网络请求。
- 探针捕获的 X-U 值被采用后若仍 403/14007，没有回退到 `getUserInfo` 的原始三字段。

第十六轮：
- 探针在 `Network.enable` 后调用 `Network.setCacheDisabled({cacheDisabled:true})` 与 `Network.setBypassServiceWorker({bypass:true})`；监听 `Network.requestServedFromCache` 和 `Network.responseReceived` 的 `fromDiskCache/fromPrefetchCache/fromServiceWorker`。诊断增加 `cache=none|hit`；只有 `HTTP 200 + code=0 + cache=none` 才把 `Success` 置真、才捕获/采用头值。
- 保存 `getUserInfo` 的原始 `NativeAuth`。若采用探针 X-U 后的 Go `ValidateSession` 仍为 HTTP 403/14007，自动用原始三字段重试一次；诊断追加 `retry=orig-ok|orig-fail`（成功时不再报错，失败保留）。
- 单测新增“先捕获头被 403/14007 拒绝、回退原始头成功”的场景，验证两次请求顺序及最终保存的认证字段。

此轮还有：探针后若官方探针响应轮换 Cookie，使用最新 `getAllCookies` 值；此前已匹配的 TLS/HTTP2/头序/priority 保持不变。真实账号仍待复测。

**第十七轮（架构切换）：不再用 Go 模拟官方网络指纹，生产 API 请求直接由官方 Chromium 渲染器执行。**

第十六轮真机诊断：

```text
rendererCompare[goenc=http200/len=10502/enc=none/ct=json/ce=gzip/code=0/dec=skipped/cache=none
                 axraw=http200/len=10502/enc=none/ct=json/ce=gzip/code=0/dec=skipped/cache=none]
compare[ck=match xu=diff ua=match] retry=orig-fail
```

这已经排除了缓存、Cookie、UA、X-U、TLS/HTTP2 首流指纹与请求头序等所有可观测差异：同一进程内官方 Chromium XHR 真实网络返回 code=0，Go 用两套原生头都仍被网关 403/14007。继续在 Go 侧“猜”指纹不会有确定结果，因此第十七轮按官方客户端自身逻辑实现：

- `firstPartyChromeTransport` 增加 `browserBridge` 模式。生产 macOS 第一方 HTTPS JSON 请求（`*.quark.cn/*.uc.cn`）不再由 Go/tls-client 发出，而是通过回环 CDP 在官方 Electron 渲染器内执行 `XMLHttpRequest`。Chromium 自己提供 TLS、HTTP/2、HPACK、UA/Client Hints、Cookie jar、X-U 原生拦截与压缩解码，服务端看到的路径与官方客户端相同。
- 二维码确认后**不关闭**已登录的隔离官方实例；`LoginWithOfficialQR` 将其所有权交给 `Client`，Go `ValidateSession` 与之后 TUI 的目录/上传/下载链接/账号资料等所有 `doJSON`/AccountInfo 请求都由这个已登录渲染器执行。若会话校验失败则 detach，由登录函数原 defer 清理。
- `serve`、`whoami`、TUI 读取已保存会话时，`firstPartyChromeTransport` 在第一次第一方请求时懒启动一个全新临时 profile 的官方实例，并通过 CDP 注入会话：
  - `Network.setCookie` 把保存的 Cookie 安装到 `.quark.cn`；
  - `Network.setExtraHTTPHeaders` 注入保存的 `X-U-KPS-WG/X-U-SIGN-WG/X-U-VCODE`，覆盖访客主进程拦截值（隔离 guest 实测捕获到 TEST 头值与原 Cookie 均出现在线上）；
  - 之后 XHR 使用 Chromium 自己的网络栈与 Cookie jar。该注入路径已用 guest 实测（返回 401/31001，说明请求确实到达 Drive）。
- bridge XHR 通过 `chrome.quarkBizPrivate.encryptOrDecrypt` 处理 `X-U-Content-Encoding: wg`，HTTP gzip/br/zstd 由 Chromium 自动解压；返回给 Go 的伪 `http.Response` 不再带 Content-Encoding，避免重复解码。
- 每次 bridge 响应后通过 `Network.getAllCookies` 把最新 `__kuus/__uus` 同步回 Go `CookieStore`（`syncCookies`），并内部标记 cookie 轮换以保留 401 重试语义；登录成功后再次从已登录 bridge 同步最新 Cookie 再保存会话。保存的 `NativeAuth` 是探针捕获的主进程实际三字段。
- `Client.Close()` 关闭其拥有的官方进程组并删除临时 profile；TUI 在退出、切换账号、登录失败时关闭旧/失败 client 的 bridge；CLI `login/serve/whoami` 全部 `defer client.Close()`。无官方残留。
- 保存会话/兼容模式（无 NativeAuth 的 legacy/public）或自定义 `Transport` 继续走原 Go/tls-client 路径；对现代 macOS native 会话，浏览器 bridge 是默认第一方 transport。

新增测试：
- 单测 fake bridge 验证 `ValidateSession` 走 bridge、POST body 原样传入、`Client.Close()` 只关闭拥有的 bridge。
- 生产 guest live 测试用保存会话形态（带 NativeAuth、空 cookie）真实启动隔离官方实例、注入 CDP headers、经 Chromium XHR 访问 Drive 得到 401/31001，Close 后无进程/临时 profile 残留。
- 全量测试、`go vet`、相关 race、Windows 交叉编译、隔离官方 guest 探针通过。

真实账号的 QR 确认流程仍由用户本次复测确认；此架构不再依赖 Go 侧伪造 TLS/HTTP2 指纹去通过网关。

## 3. 根因判断与证据边界

**已证实的是代码层根因**：Mac 上原实现没有平台 profile，默认 UA 和 Drive query 写死为历史 Windows/网页身份，二维码又是更旧的 web `client_id=532` 流程。本次对照的官方 Mac 客户端在上述每一层都有明确不同的值；这不是只改一条 UA 就结束的问题。

**第二至九轮已确认的事实**：手机可以识别当前 Mac 二维码并点击登录；旧 TUI 最初折叠错误，第二轮加分阶段诊断后真实报出公开链 `HTTP 401 / 31001`。切到隔离官方 native 桥后，第四、五轮真实确认让 native 轮询进入成功后的会话阶段，但旧读取器只认 `__puus`/`__pus`。第五轮按官方主进程 User 类验收 `uId/uid_wsg`、`kps_wg/sign_wg/vcode` 与渲染器刷新的 `__kuus`/`__uus`，用户真机成功进入 Go Drive 校验；该轮通用失败未暴露细节。第六轮补校验诊断、误加 `guid`；第七轮移除该头的落盘等待后，第八轮真机得到确定的 `HTTP 403 / 14007 [parms forbid]`。逐字对照渲染器路径已确认只应发三个 `X-U-*`、且列表需要当前官方完整查询参数，故第八轮撤回 `guid` 并统一列表/验证查询。第九轮真机已经走到新请求，但操作系统在建立到 Drive IP 的 TCP 连接时返回 `EADDRNOTAVAIL`，属于传输失败而非 HTTP 业务拒绝；该轮加入先关闭官方实例、再有界重试幂等 GET 的传输退避。原生运行时已证实高层 `login(LOGIN_TYPE_QRCODE,{token})` 接受 native token、正确返回待确认/过期状态，临时 profile 的 Cookie 可通过回环 CDP 读回，主动断开后也可重连同一端口。

**仍待真实账号验证的边界**：没有自动化手机确认，因此不能仅凭模拟请求宣称第九轮修正后纯 Go Drive 列表必然成功。代码不降级成功条件：native 账号 `uId`+`uid_wsg` 与三字段完整 -> `__kuus`/`__uus` 相对访客实际刷新 -> Go 只带三个 `X-U-*` 和完整官方排序查询 -> `ValidateSession` 返回真实数组 `list`，缺一不可。第九轮若退避后仍失败，会保留原始 `dial tcp ...: can't assign requested address` 或新的 HTTP/业务码；14007 若再次出现，说明 TCP 已建立且服务端仍拒绝，应检查 cookie 域/请求自动头或参数值差异。不会写坏会话或假装登录成功。

**实现边界**：Go 自身使用 Mac UA、Mac Drive query、native 派生的 `__kuus`/`__uus` Cookie 和官方渲染器拦截规则注入的三个 WSG 字段；不发送主进程专用的 `guid`，没有自行伪造签名或解密 `__kuus`。这些账号材料在登录时由隔离官方客户端签发并保存在私有会话文件，可能随官方刷新周期过期；长期服务若之后被拒绝仍需要重新登录。若纯 Go 列表仍被拒，下一步应依据实际错误码/响应结构判断自动传输细节（如默认头、Cookie 域或 TLS/协议栈），而不是继续改二维码。

## 4. 代码改动清单

- `pkg/quark/platform.go`：新增 `PlatformProfile`（自动/Windows/Darwin）、`DefaultMacUserAgent`、两套不可变 profile、公共参数填充、Mac 营销型号探测。
- `pkg/quark/client.go`：`Options.Platform`、`Options.DeviceModel`；`NewClient` 按运行系统选取 UA/profile；`doJSON` 改用 profile 默认参数；上传、下载和 CDN/OSS 继续沿用解析后的 `opts.UserAgent`。
- `pkg/quark/auth.go`：扫码 URL/参数/client_id 按 profile；Mac 支持响应 trace id 或本地关联 tid；轮询和补充换票请求按 profile；`AccountInfo` query 同步。
- `pkg/quark/auth.go`（第二轮）：公开交换在可选资料为空时继续做权威会话校验；新增阶段化的 `LoginError`；传输错误不再携带含登录凭据的 URL。
- `internal/tui/model.go`（第二轮）：登录失败按取码、轮询、未接受状态、换票网络、账号资料、会话校验、Cookie 下发分别提示；会话校验的 `APIError` 保留 HTTP/业务码。
- `internal/testquark/mock.go`：记录收到的请求，供外部测试断言。
- 测试：`pkg/quark/platform_test.go` 验证 profile 与覆盖优先级；`pkg/quark/macos_test.go` 在模拟服务上跑通完整 Mac 扫码、多跳换票、flush、列表校验和 Mac UA/query；`integration_test.go` 保留 Windows/web 回归并固定其 profile。
- 第二轮测试：`pkg/quark/auth_errors_test.go` 覆盖“资料为 null、Cookie 已下发且列表有效”的会话保留、访客 Cookie 被列表 401 拒绝、阶段/状态码分类、ticket 与 QR token 不出现在错误文本；`internal/tui/login_error_test.go` 覆盖中文分阶段提示和校验 API 错误优先级。
- 第三轮新增 `pkg/quark/native_login_darwin.go` / `native_login_other.go`：隔离启动官方客户端，经回环 CDP 调用 native 取码与 QR 登录、轮询状态、导出临时第一方会话 Cookie、Go 侧权威校验、进程组和临时 profile 清理；非 darwin 为不可用 stub。`LoginStageOfficialBridge` 与 `--qr-mode auto|public`（及 `QUARKDAV_QR_MODE`）供诊断/回退。
- 第三轮测试 `pkg/quark/native_login_darwin_test.go`：验证官方 QR 模板逐字符一致、官方 ErrCode 到 QR 状态的映射、只导出 `__puus`/`__pus` 且拒绝访客 profile；另一个模拟 Drive 测试确认 native 导出的 Cookie 会携带到 Mac 列表/资料请求，且只有访客 `ctoken` 时不会到达 Drive。另有需显式环境变量开启的真实官方运行时探针，确认取码、native 登录入口待确认状态、guest Cookie 和清理。
- 第四轮修改：native CDP 调用增加断线重连同一端口、幂等重试；确认后等待放宽并请求 native 刷新/落盘；Cookie 失败附带纯结构脱敏诊断；TUI 的 `session_cookie` 错误展示该诊断。测试新增诊断不泄漏任何值、TUI 展示诊断，以及真实探针在主动关闭 socket 后成功重连并再次取码。
- 第五轮修改：依据官方主进程 User 类，native 会话验收改为 `getUserInfo` 的 `uId`/`uid_wsg`/`kps_wg`/`sign_wg`/`vcode` 和刷新后的 `__kuus`/`__uus`，等待 12 秒；诊断先列 native 用户字段并落盘安全文件。`NativeAuth` 随 `Session.native_auth` 以 `0600` 保存；`Client` 对 Drive JSON、账号资料和带 Cookie 的第一方数据请求附加官方 WSG 头。旧 `__puus`/`__pus` 流程保留为兼容回退。新增现代/legacy 导出、模拟 Drive 校验头与 Cookie、私有会话持久化、非法头拒绝等测试。
- 第六至七轮（已撤回）：曾把主进程直连的 `guid` 头错误加到渲染器式请求并引入临时 UUID/原生加密与等待逻辑；其校验诊断增强仍保留。第六轮 `SessionValidationError` 要求真实数组 `list`，TUI 展示并落盘状态码或响应形状；对应缺失/null/错误列表、API 状态保留、不泄露响应值测试继续保留。
- 第八轮修正：删除 `NativeAuth.GUID`、`guid` 请求头、临时设备 UUID/WSG 加密 fallback 和相关诊断；新增 `driveSortQuery` 完整复现官方 `sortableList` 参数并同时用于 `ValidateSession` 与真实目录列表。模拟 Drive 断言只发三个 `X-U-*`、不收 `guid`，且排序查询含空 `cat`、`kkkk=1`、`fetch_all_file=1`、`fetch_risk_file_name=1`、`last_view_file_size=1`、`_fetch_sub_dirs=0` 及 Mac 公共参数。真实隔离官方 guest 探针继续验证 native 账号/重连/清理。
- 第九轮修改：确认后先关闭官方进程组并清理临时 profile，再进入 Go 校验；`client.go` 的幂等 GET 增加传输层有界退避，新增 `transport_retry*.go` 跨平台分类（Unix 包含 `EADDRNOTAVAIL`）和 `transport_retry_test.go` 四组测试。没有修改服务端 API 成功条件，也没有重试 14007 等业务拒绝。
- 第十轮修改：`platform.go` 把 Mac 默认 UA 改为捕获的无 Channel 值；新增 Mac renderer 请求头常量/开关与 `axiosEncoding`；`client.go`、`auth.go`、`transfer.go` 对 Mac 第一方请求发送 Chromium client hints、Fetch Metadata、Accept-Language 且不发 Origin/Referer；新增通用 `query_encoding.go` 复现 axios 查询编码；native Cookie 导出按 Domain/Path 作用域过滤；新诊断探针写入 TUI 与磁盘。新增/更新测试覆盖精确 UA、全部捕获头、无 Origin/Referer、仅两个 Cookie、原始 `_sort` 分隔符、探针错误透传。
- 第十一轮修改：Mac 请求补发官方 XHR 的 `Accept-Encoding: gzip, deflate, br, zstd` 与 `Priority: u=1, i`；新增 `content_encoding.go` 解码 gzip/deflate/zstd（本地纯 Go zstd，BSD）、Brotli 时 GET 回退；登录探针解密切换为读取真实业务码并记录响应类别/长度；新增 `content_encoding_test.go` 六组测试并扩展模拟 Drive 头断言。
- 第十二轮修改：新增 `chrome_transport.go`/`chrome_transport_test.go`，生产 macOS 第一方 HTTPS 请求使用 tls-client Chrome_131 TLS/HTTP2 指纹与官方头顺序，非生产/自定义 Transport 回退 Go；新增生产 guest 测试 `chrome_transport_live_test.go`；Brotli/zstd 改用依赖库并删除本地 zstd 拷贝与回退分支。
- 第十三轮修改：新增自定义 Electron Chrome130 TLS profile（依回环 CONNECT 代理抓到的官方 ClientHello 扩展集合重建）替代股票 Chrome_131；探针开启 CDP Network，安全捕获成功 XHR 的实际 Cookie/X-U/UA 并在差异时采用，探针后重读 Cookie jar 处理轮换；新增对应单测与诊断标签。
- 第十四轮修改：在 `electronChrome130Profile()` 显式设置 HTTP/2 HEADERS 优先级 `Exclusive=true, StreamDep=0, Weight=219`（与官方 Electron 抓包一致，原默认 255）；扩展回归测试；Chrome transport 设置 `DisableKeepAlives=true` 使每个请求成为新连接首流；探针加入 `Network.clearBrowserCache` 以保证 code0 来自真实网络交换。
- 第十五轮修改：HPACK 解码确认官方 XHR 头序为 Chromium 固定顺序而非字母序；更新 GET/ POST 头序数组并在 Chrome transport 中按 Content-Type 选择。
- 第十六轮修改：探针启用 cacheDisabled/serviceWorker bypass 并以 `cache=none` 作为成功/捕获头前提；`finishOfficialLoginWithProbe` 保存原始 nativeAuth，捕获头失败时回退原始头重试一次，新增回退单测。
- 第十七轮架构切换：生产 macOS 第一方 JSON API 通过 `browserBridge` 在官方 Electron 渲染器内 XHR 执行；QR 确认复用已登录隔离实例，保存会话懒启动新实例并注入 Cookie/X-U；`Client.Close` 与 TUI/CLI 生命周期清理；Cookie 同步与 WG 响应解密；fake bridge + 生产 guest live 测试。
- `README.md`、`docs/protocol.md`：macOS 构建、运行及两套协议说明。

未改 TUI 播放器探测、`open` 调用、会话原子写入等，因为它们已有正确的 darwin 分支。没有修改或替换本机原来的 WebDAV 部署/LaunchAgent，也没有提交或推送仓库。

## 5. 验证

在本机 macOS arm64、Go 1.26.2 上：

- `go test ./pkg/quark ./internal/testquark -count=1` 通过；最终的全量 `go test ./... -count=1`、`go vet ./...` 结果见交付说明。
- 第二轮修改后已重新执行全量 `go test ./... -count=1`、`go vet ./...`、`gofmt`，通过并重建 arm64 二进制；模拟服务证明分类和容错逻辑，不代表真实账号换票已经成功。
- 构建 `dist/quarkdav-darwin-arm64`（Mach-O 64-bit executable arm64，约 8.5 MB）。
- 新二进制真实运行 `login --timeout 7s --session /tmp/... --qr-out /tmp/...`：成功显示扫码提示并进入轮询，最终以“等待扫码超时”退出；未写 session，退出后未遗留二维码图片。这验证了 Mac profile 在真实服务上能取码和轮询，**没有**验证手机确认或最终登录成功。
- 用完整 Mac 参数但不带 Cookie 请求真实 `/1/clouddrive/file/sort`，返回 HTTP 401 / `code=31001 require login [guest]`，说明接口识别该请求格式，但无凭证时按预期要求登录。
- 第三轮 `QUARKDAV_LIVE_NATIVE_HELPER=1 go test ./pkg/quark -run '^TestLiveOfficialNativeBridge$' -count=1 -v` 通过：真实启动隔离官方 7.7.5.841，由 `getTokenForQrcodeLogin` 拿到 token+trace，经高层 `login(LOGIN_TYPE_QRCODE,{token})` 得到待确认 55401，临时 profile 无登录 Cookie，关闭后无官方进程/临时 profile 残留。该探针不扫码、不记录 token。
- 第三轮重建后的真实 CLI smoke 也会启动上述隔离桥，二维码生成后进入 native 轮询，`--timeout` 到期显示等待超时、不写 session、删除二维码并清理官方进程。**这些验证不等于手机确认后端到端登录成功**；那一步需用户手机再次确认。

## 6. 运行

```sh
go build -trimpath -ldflags "-s -w" -o dist/quarkdav-darwin-arm64 ./cmd/quarkdav
./dist/quarkdav-darwin-arm64 login                 # 默认 auto：隔离官方客户端 native 登录桥
./dist/quarkdav-darwin-arm64 login --qr-mode public # 仅诊断旧公开 CAS 链
# 登录后可打开 TUI；默认会话在 ~/Library/Application Support/quarkdav/session.json
./dist/quarkdav-darwin-arm64 tui
```

真实账号扫码仍需本人在夸克 App 中操作。请完全退出旧 TUI，再启动新构建的二进制；启动 native 桥约需数秒，随后才显示二维码。若仍失败，TUI 会明确停在官方登录桥、Cookie 下发或 Go Drive 校验阶段；`quarkdav login` 会显示更具体的阶段错误，其中不含 token/ticket/Cookie。可用 `QUARKDAV_QR_MODE=public ./dist/quarkdav-darwin-arm64 tui` 临时回退旧公开 CAS 作对照（它不能解决本机 401）。也可使用 `login --cookie` 验证列表和传输；不要把 Cookie、二维码、session 或未脱敏日志贴到 issue 中。
