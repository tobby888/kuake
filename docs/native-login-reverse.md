# 夸克网盘 Windows 7.7.5.1119 登录链路逆向与独立实现

更新时间：2026-12-27

本文记录从安装的官方 Windows 客户端 `7.7.5.1119`（`quark-cloud-drive 2.5.40`）还原二维码登录及后续账号材料的过程，以及仓库内**不启动、不加载官方客户端**的实现。原始动态样本、临时 profile、游客 token 与真实账号材料均不入库；下文只引用已过期的游客向量或固定非生产测试向量。

## 0. 结论与验证边界

已经由真实网关验证（2026-12-27）：

- 独立实现直接向 `POST https://access-open.quark.cn/wsg_access` 发送 WSG 密文请求，取得 32 字符游客二维码 `token`（`status=20000`）。
- 同一实现构造新的 `request_id` 轮询，服务端对刚签发的 token 返回 `status=55401`（等待扫码）；对不存在的 token 返回 `status=55402`。
- 独立实现的 `sign=HMAC-SHA1`、AES-128-CBC 密文、签名前明文和最终 HTTP body 与官方客户端捕获逐字节一致（回归测试包含两条官方捕获向量）。
- `quarkdav login --qr-mode native` / 默认 `auto` 已能显示二维码并持续轮询；2 秒超时测试中，进程数启动前后均为 17（只有既有官方进程树），没有启动新的 `quark.exe`，未写会话文件。

已经由真实账号扫码完成端到端验证（2026-12-27）：

- `dist\quarkdav.exe login --qr-mode native` 生成实时二维码，经用户手机扫码确认后轮询由 `55401` 进入成功，终端输出“已确认，正在换取登录会话”与“登录成功”；整个登录进程前后 `quark.exe` 进程数均为 17（只有既有官方进程树），**独立登录没有启动新的官方客户端**。
- 成功会话保存了现代 Cookie `__kuus`（112 字符）、`__uus`（112 字符）与 `NativeAuth{kps_wg,sign_wg,vcode,independent=true}`；`__kuus` 解出 `ucid=<uid>&st=<32字符票据>&time=<10位秒>`，`__uus` 解出 `ucid=<uid>&time=<13位毫秒>&cdmt=SUPER_VIP&ve=7.7.5.1119&sv=release`。
- 真机首轮发现：`cas.getUserBasicInfoByServiceTicket` 的成功响应实际只含 `uid_string` 等字段，不返回 `nickname`。Native 的兜底不是 uid 原值，而是 `夸父 + uid 末 4 位`（本例 `夸父0134`）；`kps_wg` 与 `sign_wg` 都包含该昵称，填错会导致会话被拒。已按 `0x43eba30` 修正并加入回归测试。
- 用修正后独立会话重新验证：`dist\quarkdav.exe whoami --session <native-session>` 退出码 0，输出“独立原生登录会话有效，账号：夸父0134”；`/1/clouddrive/member` 返回 `status=200, code=0, data.member_type=SUPER_VIP`，并下发 `ctoken` 保存到会话。该验证同样没有新增官方进程。
- 用系统自带普通 Chrome（非夸克客户端）注入同一独立会话，`/1/clouddrive/member` 同样返回该账号真实会员资料；证明 Cookie 与 `X-U-*` 已通过服务端鉴权，不只是本地格式正确。
- Go 测试 `TestLoginWithNativeQRCompleteMockFlow` 覆盖完整成功状态机（等待 → 确认 → 两个账号 API → 派生头/Cookie → member 请求），并验证 `ValidateNativeSession`。

Drive 文件操作阻断也已解决并完成真实账号验证：

- 诊断时在隔离官方渲染器上以 CDP `Fetch.requestPaused` 查看最终出网 URL，并用独立登录得到的 Cookie/`X-U-*` 替换 guest 头；`/1/clouddrive/file/sort` 返回 `200` 与真实文件列表。最终 URL 显示官方 native 拦截器额外注入 `bi=999`、`ch=pcquark@sem_pinzhuanbingsempckk`、`la=zh-CN`、`nt=99`、`nw=0`、`pf=5001`、`mt=<UMID>`、`ut=WSG.encrypt(UTDID)`。之前纯 Go/普通 Chrome 缺的正是这些参数，而不是登录 Cookie 无效。
- 新增 `applyNativeRendererParams`：仅 Windows 桌面 profile 在 `doJSON` 请求中补齐这些公共/动态参数；`ut` 用 14100 WSG 加密持久化的 `UTDID`，`mt` 使用持久化 `UMID`。
- `NativeAuth` 持久化 `utdid`、`umid`、`machine`、`uid`、`service_ticket`、`member_type`，`NewClient` 加载时恢复。再次真机扫码取得全新会话后确认：仅持久化随机 `qre…` UTDID 仍会被 Drive 文件接口拒绝为 `HTTP 400 / code:32009 device limit`，而 member/账号接口仍正常。仅把 `UTDID` 换成本机官方客户端已注册的 UTDID、保留新登录自己的随机 UMID，纯 Go `file/sort` 即成功，说明设备限制校验的是注册 UTDID。
- 新增 `discoverNativeUTDID()`：优先读环境变量 `QUARKDAV_NATIVE_UTDID`，否则只读解析本机 `%LOCALAPPDATA%\Quark\User Data\pars_data\files\upgrade_debug_history.jsonl` 的 `request.extraInfo.utdid`；不启动或加载官方客户端进程。新设备初始化直接用该注册值；老会话若持久化的是 `qre…` 随机值，`NewClient` 会迁移，`whoami`/`serve` 保存会话时写回。没有已注册标识的机器仍回退为持久化随机 UTDID。`ut` 时用 14100 WSG 实时加密 UTDID，`mt` 用登录时生成的 UMID。
- 新增 `refreshNativeCookies()`：按官方主进程 `loopCheckUUS()` 的 30 秒节奏，在每次 Drive JSON/CDN 请求前重算短时 `__kuus`（`ucid&st&time` 秒）与 `__uus`（`ucid&time` 毫秒、`cdmt`、版本）。首次使用、`uid/service_ticket/member_type` 变更时立即重算；更新时钟保存在客户端内存中，不再解密已存 Cookie 来猜年龄，因此冷启动刷新、休眠恢复和并行预缓存不会把旧令牌继续发出去。刷新过程串行化，并在 CDN 401/403/412 重试时强制更新一次。
- 下载 CDN 的关键差异：实测同一已签名直链单独发送 `Cookie: __kuus=<值>` 返回 `206`；同时发送 `__kuus/__uus/ctoken` 等完整浏览器 jar 则回调返回 `403 RequestDeniedByCallback: require login [auth expired]`。`dataHeaders` 对独立原生会话的 CDN 请求只附带刷新的 `__kuus`，同时保留 `X-U-*`、UA、Range、`Cache-Control: no-store…`；传统会话仍发送原有 cookie jar。
- 最终真机验证（新扫码会话经 UTDID 迁移并由重建 `whoami` 写回）：全新进程纯 Go `ListDir` 递归读取 **108 个目录、545 条记录、350 个文件**；对按大小排序的 12 个真实文件逐个读取 32 字节范围，**12/12 返回成功**。重建的 `dist\quarkdav.exe serve --read-only` 启动成功，根 `PROPFIND Depth:1` 返回 `207`（10 个 response/collection）；再用 WebDAV 递归探测得到 25 个文件，对其中一个发 `GET Range: bytes=0-31` 返回 **HTTP 206、32 字节、带 Content-Range**。全程 `quark.exe` 数量保持 17，未新增官方进程。
- 新增测试覆盖 `bi/ch/la/nt/nw/pf/mt/ut`、设备标识迁移、`__kuus/__uus` 重算、以及原生 CDN 仅发送 `__kuus`。本轮真机只执行只读列举与下载，未对用户真实文件做写入、改名、移动或删除。

## 1. 原实现为什么依赖客户端

上一阶段（见 [Windows 适配记录](windows-adaptation.md)）通过隔离启动官方 Electron 客户端，在渲染器中调用 `chrome.account` 与 `quantum.wsg`，并由渲染器 XHR 发第一方请求。原因是：

- 公开 CAS 扫码旧链路（`/cas/ajax/getTokenForQrcodeLogin`）换到的旧会话被 Drive 拒绝为 `401/31001`。
- 官方现代登录需要账号网关的 WSG 请求体、`X-U-KPS-WG`、`X-U-SIGN-WG`、`X-U-VCODE` 与 `__kuus`/`__uus`。
- `quarkWirelessSecurityGuardPrivate.sign`、`quantum.wsg.*`、`chrome.quarkBizPrivate.encryptOrDecrypt` 原来只在 native 中可用。

本次把这条链路拆成三部分：WSG 原语、账号 HTTP 表单、登录后本地派生。

## 2. 样本与静态定位

主样本：`quark.dll`，PE32+ x64，ImageBase `0x180000000`，SHA-256 `84cf2e796ea63e05a4cb4704974bfd7e8a3605e38eff39d54cca24d2b6040815`。

API 注册表中：

- `quarkWirelessSecurityGuardPrivate.sign`：分发表名称槽 RVA `0x132fd74c`，工厂 `0x64b0a10`，vtable `0x122834b8`，执行方法 RVA `0x3aab690`。
- `quarkBizPrivate.encryptOrDecrypt`：工厂 RVA `0x64aece0`，vtable `0x122a04a8`，执行方法 RVA `0x3a10c60`。

核心 native 函数（均为 RVA）：

| RVA | 作用 |
| --- | --- |
| `0x6211190` | WSG 单例/密钥表初始化；5 条记录写入 0x35e8、0x35e9、0x3714、0x3777、0xffff |
| `0x62112a0` | 解密并派生一条 WSG 表项，插入 map |
| `0x6211f00` | WSG 签名：查找密钥号、HMAC-SHA1、输出 4+40 位小写 hex |
| `0x62115f0` | WSG 加密包装：调用 raw 后做标准 Base64 |
| `0x62116f0` | WSG 加密 raw：2 字节大端密钥号 + AES-128-CBC/PKCS#7 |
| `0x6211b20` / `0x6211c00` | WSG 解密包装 / raw |
| `0x43ff370` | `GenPayloadForGetTokenForQrcodeLogin` |
| `0x4400220` | `GenPayloadForGetServiceTicketByQrcodeToken` |
| `0x43fce60` | 账号表单签名 helper |
| `0x43fd5d0` | 加密序列化（排序、逐值百分号编码、`&` 连接） |
| `0x43fb7c0` | `BuildClientInfo` |
| `0x8d89550` | 原生百分号编码；安全字符位图 RVA `0x12f6c8c8` |
| `0x43fa2a0` | `ParseServerResponseFromWsg` 响应解密解析 |
| `0x43f3040` | `QuarkAccountManager::Init`，默认网关 `https://access-open.quark.cn/wsg_access` |
| `0x441eaa0` | 账号请求发送：POST + `Content-Type: text/plain` |

`0x62112a0` 先以 AES-128-CBC 解密嵌入式 48 字节记录，key 与 IV 均为 ASCII `d0fa89f19af4fe4c`；解出 5 个 ASCII seed，再计算 `md5(seed)` 的小写 32 位 hex，把该 hex 字符串的**前 16 个 ASCII 字节**作为后续数据加密的 AES key 和 IV。

## 3. WSG 原语

### 3.1 密钥表

| 密钥号 | 用途 | 解码后的 seed（ASCII） |
| --- | --- | --- |
| `0x35e8` (13800) | 通用 WSG | `0C354DA4-BF4C-4B56-B083-5FA1DF5C51F3` |
| `0x35e9` (13801) | 通用 WSG | `C88EAC2B-F07C-4FE2-ABDF-C8F049C46C7B` |
| `0x3714` (14100) | 账号/`__kuus`/`__uus`/登录后头 | `64b6dab569294b3e99ad04e140b66302` |
| `0x3777` (14199) | Daily/备用 | `b16c390a130e4b91b68b96fdadf92922` |
| `0xffff` | 通用 WSG | `87f85107d1152d7f5c4ba01a8c27e106` |

数据 AES key = IV = `lower_hex(md5(seed_ascii))[:16]`（ASCII）。例：`0x3714` 的 `md5(seed)` 为 `e21247a68938d36f31ea22997d49899f`，AES key/IV 是 16 字节 ASCII `e21247a68938d36f`，不是 raw MD5 的 16 字节。

### 3.2 签名

```text
sign(number, data) = hex_be16(number) + lower_hex(HMAC-SHA1(seed_ascii, data))
```

- 账号 API 签名固定 44 字符，以 `3714` 开头；未填充。
- `quantum.wsg.sign({number,value_to_sign})` native 只签 `value_to_sign`，忽略额外 `salt` 字段。
- `chrome.quarkWirelessSecurityGuardPrivate.sign(value,salt)` 先把两个参数**直接拼接**得到 `value+salt`，再调用同一 HMAC-SHA1；生产用 `0x3714`，Daily 用 `0x3777`。

### 3.3 加密/解密

```text
cipher_b64 = base64( be16(number) || AES-128-CBC-PKCS7(key=iv=derived_key, plain) )
```

空明文在 native 原语中合法（加密出单个填充块）；JS 的 `quantum.wsg.encrypt`/`decrypt` 包装层会先拒绝空 `plain`。`quantum.wsg.decrypt` 从明文前 2 字节取回密钥号并返回 `{number, plain}`；`quarkBizPrivate.encryptOrDecrypt` 同样使用该格式，传入的 `wsgNum` 不能覆盖密文前缀中的密钥号。

动态隔离客户端共核对 25 条 sign、40 条 wsg.encrypt、45 条 biz.encrypt、7 条 wireless.sign 向量；全部与独立实现一致。代表向量：

| 操作 | 输入 | 输出 |
| --- | --- | --- |
| sign `0x3714` | `abc` | `3714eed8f4b35d8a46e40612417d2407554a13ee23ba` |
| sign `0x35e8` | `abc` | `35e82f379f962dcbccc565d47a1382bdc5e6ab821b88` |
| wireless.sign | `abc`, `def` | `371495211701b7f0b52a56d00f8efb67831333b8d13e` |
| encrypt `0x3714` | `abc` | `NxQiqwJwEZe28G5SzW5kaUlv` |
| encrypt `0x3714` | `0123456789abcdef` | `NxQfK0WWuzo2Ehkq7AP56fSvH/uuwaeDPhS+s7TC2wwh1A==` |
| encrypt `0x3714` | 空串 | `NxSridj2T67Hm37Gg4shXa//` |

`SecurityGuardSDK64.dll` 的 29 个 hook 探针流量命中 0；这些原语实现在 `quark.dll` 内部（BoringSSL AES/HMAC/MD5 与自有包装），不是调用 SecurityGuardSDK 导出。

## 4. 游客二维码取码与轮询

### 4.1 HTTP

```http
POST /wsg_access HTTP/1.1
Host: access-open.quark.cn
Content-Type: text/plain
User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36 QuarkPC/7.7.5.1119

<WSG base64 payload>
```

请求体不是 JSON，也不是表单明文；解密后是排序后的表单串。响应也是 `text/plain` 的 WSG base64，解密后是 JSON。标准 Python `requests` 与 Go `net/http` 均可直接访问该端点，无需官方客户端 TLS 指纹。

### 4.2 取码

解密后的官方请求（`request_id` 每次新 UUIDv4）：

```text
client_id=533&client_info=<...>&method=cas.getTokenForQrcodeLogin&request_id=<uuid>&sign=<44hex>&v=1.2
```

`client_info` 原始值（签名前，反引号分隔、固定字段顺序）：

```text
app_name:ucpro`bssid:`client_identity:533`idfa:`imei:`imsi:`ip:`mac:`machine:<hostname>`net_id:`net_type:`os:Windows`port:9001`sn:`ssid:`umid:<umid>`utdid:<utdid>`version:7.7.5.1119
```

- `machine` 取主机名；独立实现使用随机生成的稳定 `utdid`（24 字符）与 `umid`。
- 已实测把 `machine/utdid/umid` 全部换为全新任意值，服务端仍返回新 token，说明游客取码不依赖本机官方安装身份。

签名覆盖的原文（不包含 `sign`，按 key 字典序拼接，无分隔符，末尾追加固定账号 salt）：

```text
client_id=533
client_info=<未转义的原始值>
method=cas.getTokenForQrcodeLogin
request_id=<uuid>
v=1.2
+ cti30uk26JyjgDQI
```

发送时对值做 native 百分号编码（`use_plus=0`）：安全字符为 `!()*,-./0-9:A-Z_a-z~`，其余字节（含空格）转 `%XX` 大写；反引号→`%60`，冒号保持原样。加密明文字段顺序：`client_id, client_info, method, request_id, sign, v`。

服务端解密响应：

```json
{"status":20000,"message":"Success","data":{"token":"<32字符游客token>"}}
```

独立实现生成二维码 URL：

```text
https://su.quark.cn/8_iWD15?uc_param_str=&token=<token>&tid=<16字符trace>&client_id=533&uc_biz_str=S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400&platform=win
```

`tid` 为 16 字符关联串；官方原生在客户端构造，取码响应的 `data` 本身没有 `__trace_id__`。独立实现随机生成 16 位字母数字。

### 4.3 轮询

同一个加密端点，方法改为 `cas.getServiceTicketByQrcodeToken`，增加 `token` 字段并重新生成 `request_id` 和 `sign`：

```text
client_id=533&client_info=<...>&method=cas.getServiceTicketByQrcodeToken&request_id=<uuid>&token=<token>&v=1.2
```

签名原文包含 `token`，位置在 `request_id` 后、`v=1.2` 前；最终加密串按字典序，`sign` 位于 `request_id` 与 `token` 之间。

实测服务端状态：

| 服务器 `status` | 含义 |
| --- | --- |
| `20000` | 已确认；`data.service_ticket` 与 `data.uid_string` 必填 |
| `55401` | 待扫码/待确认 |
| `55402` | token 过期或不存在 |
| `50051` | service ticket 无效/过期 |

Native 把 `55401` 映射成 JS 可见外层 `code=55401`，成功映射为外层 `code=0`；JS `ScanLogin` 只把 `55401/-2/-3` 当继续等待，`55402` 终止过期。

## 5. 扫码成功后的 native 流程

### 5.1 三个账号请求

均为同一个 `POST /wsg_access`、同样的表单签名规则、`v=1.2`：

1. `method=cas.getServiceTicketByQrcodeToken`（上面轮询）→ `service_ticket`、`uid_string`。
2. `method=cas.getUserBasicInfoByServiceTicket`，额外字段 `service_ticket=<ST>`；接受 `status=20000` 或 `20002`；从 `data` 取 `uid_string`、`service_ticket`（可更新）、`nickname`、`avatar_uri`。
3. `method=account.getProfileByServiceTicket`，额外字段 `service_ticket=<ST>`；`status=20000`；仅补充 `register_time`、`display_uid`、`security_mobile`、`original_avatar_uri`、实名标志等资料字段，不参与安全头生成。

这两个 post-login 方法的实际请求形状已通过隔离官方客户端 `chrome.account.requestAccountApi` 用假 ticket 触发并由本地 TLS 代理解密确认；服务器对假 ticket 分别返回 `50051`/`51125`，没有真实凭证参与。

### 5.2 `chrome.account.getUserInfo` 的本地字段

`0x39b8da0` 调 `0x43f4b90` 拼 JSON，不访问网络。设：

- `uid = uid_string`
- `st = service_ticket`
- `nickname` 来自基本资料响应；真机响应未带该字段时，按 native `0x43eba30` 兜底为 `夸父 + uid 最后 4 个字节`（uid 不足 5 字节则接完整 uid）。实测账号 12 位 uid 的默认昵称为 `夸父0134`。
- `vcode = str(caller_vCode)`；JS 固定传 `Date.now()` 的 13 位毫秒字符串

则：

```text
uId        = uid
uid_wsg    = WSG.encrypt_b64(14100, uid)
kps_wg     = WSG.encrypt_b64(14100, "token=" + st + "&uid=" + uid + "&nickname=" + nickname)
service_ticket = st
vcode      = caller 传入的毫秒字符串
utdId      = WSG.encrypt_b64(14100, 明文 utdid)
```

`sign_wg`（`0x43f2970`）：

```text
preimage = vcode[0:5] + st + uid + nickname + vcode[-1]
md5hex   = lower_hex(md5_utf8(preimage))
sign_wg  = WSG.encrypt_b64(14100, md5hex)
```

游客态实测：传 `vCode=1700000000123` 时 `getUserInfo` 返回 `vcode="1700000000123"`，`utdId` 解出为设备 `utdid`，按上式计算的 68 字符 `sign_wg` 与 native 返回值完全一致。

### 5.3 `__kuus` / `__uus`

```text
__kuus = WSG.encrypt_b64(14100, "ucid=" + uId + "&st=" + service_ticket + "&time=" + floor(now_ms/1000))
```

`__uus` 也完全是本地计算，不发 HTTP（`AccountApi_GetUusRequest` RVA `0x488d250`）：

```text
uus_plain = "ucid=" + uid_string + "&time=" + now_ms
          + "&cdmt=" + cloudDriveMemberType
          + "&ve=" + "7.7.5.1119"
          + "&sv=" + "release"
__uus = WSG.encrypt_b64(14100, uus_plain)
```

`ve/sv` 来自运行时初始化对象：RVA `0x145093c0` 为 `7.7.5.1119`，RVA `0x145093f0` 为 `release`，通过隔离官方进程 Frida 读取确认。`cloudDriveMemberType` 是 `GET /1/clouddrive/member` 响应的 `data.member_type`。`getUus` 要求 uid 与该类型均非空，否则 native 返回 `uid or type empty`。

登录成功后 `X-U-*` 与 Cookie：

```text
X-U-KPS-WG: kps_wg
X-U-SIGN-WG: sign_wg
X-U-VCODE: vcode
Cookie: __kuus=<...>; __uus=<...>
```

`getUus` 是否还包含其他可选版本覆盖分支未完全穷举；标准账号流程的上述明文由 `0x488d250` 反编译和运行时全局值一致确认。

## 6. 仓库实现

新增：

- `pkg/quark/native_wsg.go`：密钥表、HMAC-SHA1、AES-128-CBC/PKCS#7 WSG 原语。
- `pkg/quark/native_account.go`：client_info、账号表单签名/百分号编码、`StartNativeQRLogin`、`PollNativeQRLogin`、`finishNativeLogin`、`LoginWithNativeQR`、UUS/头/Cookie 派生。
- `pkg/quark/native_account_test.go`：官方捕获的确定性向量、动态原语向量、HTTP/状态机模拟、真实网关游客探针。
- `Options.NativeAccountBaseURL`：默认 `https://access-open.quark.cn`，仅用于测试或受控网关覆盖。
- `NativeAuth.Independent`：由独立 WSG 推导的会话标记；重新加载后不会懒启动官方客户端。

登录模式：

- `--qr-mode auto`（默认）或 `native`：独立 WSG/账号协议，不启动官方客户端。
- `--qr-mode official`：保留上一阶段隔离官方桥，仅显式选择时使用。
- `--qr-mode public`：旧公开 CAS 诊断链路。
- TUI 同样读取 `QUARKDAV_QR_MODE`；默认生产主机使用 native。
- `HasAuthCookie` 识别现代 `__kuus`/`__uus`。
- `ValidateNativeSession` 对独立会话使用已鉴权的 `/1/clouddrive/member` 检查登录态；`whoami` 自动选择该检查。现在 `/file/sort` 的 `14007` 根因也已修复，`serve` 启动校验同样通过。

独立流程成功后把昵称、用户 ID、头像写入 `AccountInfo`，把 `kps_wg/sign_wg/vcode` 放入 `NativeAuth`，把 `__kuus`/`__uus` 放入 CookieStore。它不做会再次触发官方桥的 `ExchangeTicket`。

## 7. 可复现验证

```powershell
go test ./... -count=1
go vet ./...

# 原语 + 官方请求逐字节向量 + 模拟完整成功链
go test ./pkg/quark -run 'TestNative|TestLoginWithNativeQRCompleteMockFlow|TestStartAndPollNativeQR|TestPollNativeQR' -count=1 -v

# 真实网关游客探针：只取游客二维码 token 并轮询一次，不打印 token 值
$env:QUARKDAV_LIVE_NATIVE_ACCOUNT = '1'
go test ./pkg/quark -run '^TestLiveNativeQRTokenAndPoll$' -count=1 -v -timeout 60s
Remove-Item Env:\QUARKDAV_LIVE_NATIVE_ACCOUNT

# 构建
go build -trimpath -ldflags "-s -w" -o dist\quarkdav.exe ./cmd\quarkdav
```

关键测试证据：

1. `TestNativeWSGSignVectors`：5 个密钥号的动态 HMAC-SHA1 向量。
2. `TestNativeWSGEncryptVectors`：空/1/3/15/16/17/31/32 字节的加密、解密、PKCS#7 边界。
3. `TestNativeAccountPayloadMatchesCapturedOfficialVectors`：固定 `client_info`、`request_id` 时，独立实现产生的取码/轮询密文、`sign` 与官方抓包逐字节相同。
4. `TestNativeWSGDecryptsCapturedOfficialResponses`：解出官方真实响应的 `20000/Success` 与 `55401/Login Status Not Found`。
5. `TestLoginWithNativeQRCompleteMockFlow`：模拟扫码确认，断言基本资料/资料接口请求、`member_type` 请求所带 `X-U-*` 与 `__kuus`、KPS 明文、`__uus`/`__kuus` 明文。
6. `TestLiveNativeQRTokenAndPoll`：真实网关返回新游客 token 与等待态（不输出 token）。
7. 更新后的 `dist\quarkdav.exe` 实测 `login --timeout 2s`：进入“请使用夸克 App 扫描二维码”，随后超时；前后 `quark.exe` 进程数不变，未写会话。
8. **真实手机扫码实测**：`dist\quarkdav.exe login --qr-mode native --timeout 10m --session <隔离路径>` 由用户扫码确认，进程退出码 0，保存 `__kuus`、`__uus`、`kps_wg`、`sign_wg`、`vcode` 与 `independent=true`；前后 `quark.exe` 都是 17 个既有进程，没有启动官方客户端。
9. **真实会话复验**：修正昵称兜底后的新进程 `dist\quarkdav.exe whoami --session <隔离路径>` 退出码 0，输出“独立原生登录会话有效，账号：夸父0134”；`/1/clouddrive/member` 返回 `code=0` 与 `member_type=SUPER_VIP`，同时收到 `ctoken` 并写回会话。独立 Chrome 复放也返回同一账号的会员资料。

## 8. 未决项

- **真机写入操作范围**：本轮真实账号已验证递归列举/分页解析、签名直链、范围下载和 WebDAV 只读 GET；没有在用户真实网盘中执行上传、创建、改名、移动或删除。相关写入实现保留并有模拟测试，但不能把本轮只读实测扩大为所有写入接口均已真机通过。
- **设备上限与注册 UTDID**：Drive 的 `32009 device limit` 不是登录问题。本机通过只读发现已注册 UTDID 解决；若换到没有官方日志/注册标识的机器，回退的随机持久化 UTDID 在设备数已满的账号上仍可能被文件接口限流，可显式设置 `QUARKDAV_NATIVE_UTDID`。
- **`getUus` 可选数字覆盖**：`0x488d250` 有从可选参数解析自定义 WSG number 的分支，普通流程不触发；未作为标准路径实现。
- **完整资料字段**：`security_mobile`、`register_time`、实名标志、原始头像等只影响资料展示，不影响登录材料；当前 Go 结构只回填昵称/UID/头像，未持久化全部资料。

## 9. 本地研究产物

不随发布提交的原始证据与脚本位于 `.research/work/`：

- `protocol/report/protocol.md`：JS 登录、绑定、UUS/KUUS、请求头静态数据流（100 个 anchor 命中）。
- `dynamic/report.md`、`dynamic/results.json`：隔离官方客户端的 WSG 原语向量、跨进程定位、调用链。
- `native/decomp/`、`native/report.md`：选定 native 函数地址、伪代码与调用关系。
- `lead/independent_client.py`：纯 Python 独立取码/轮询实现。
- `lead/frida_capture.py`、`lead/mitm_capture.py`、`lead/probe_postlogin.py`：隔离动态抓包脚本（仅游客/假 ticket）。
- `lead/live-session.json`、`lead/live-login.log`、`lead/live-whoami-ok.log`：真实扫码成功后的本地会话与脱敏验证日志；属于敏感登录材料，已被忽略且不得入库或分享。
- `lead/mitm_capture.json`、`lead/postlogin_probe.json`：真实游客请求/响应密文与解密证据（短期游客 token，已过期）。

动态探针均只操作自有临时 profile，不读取或修改用户日常 profile，不接触现有官方进程树；运行结束核验自有进程为 0、临时目录已清理。
