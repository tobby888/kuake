# Windows 官方客户端适配与逆向记录

更新：2026-12-27。样本是本机安装的 Windows 夸克客户端 **7.7.5.1119**。本文件只记录静态证据、隔离 guest 运行时结果和当前实现边界，不包含真实账号 Cookie、token、签名或二维码。

## 1. 本阶段结论

Windows 7.7.5.1119 的主渲染器保留了与 macOS 同构的官方 native 接口：

- `chrome.account.getTokenForQrcodeLogin`、`chrome.account.login`、`chrome.account.getUserInfo`、`chrome.account.getUus`；
- `quantum.wsg.sign`、`quantum.wsg.encrypt`、`quantum.wsg.decrypt`；
- `chrome.quarkBizPrivate.encryptOrDecrypt`；
- `quantum.net.setInterceptBeforeSendRequestRule`、`quantum.cookies.flushStore`。

因此本阶段先把 macOS 的**隔离官方客户端桥接**抽成共享实现，并新增 Windows 桌面 profile 与 Windows 进程生命周期实现。Windows 默认（`PlatformAuto`）现在选择 `windows-desktop`，扫码优先走隔离官方客户端；`PlatformWindows` 仍显式固定旧的 `legacy-web` 协议用于回退和回归。

当前仍然是**依赖已安装官方客户端**的桥接，不是纯 Go 复现 WSG。真实 Windows 手机扫码、确认后的 Cookie 下发以及已登录 API/传输尚未由真实账号复测，详见 §6。

## 2. 样本与证据

本机安装位置（由卸载注册表 `InstallLocation=D:\Quark` 解析）：

| 样本 | 大小 | SHA-256 |
| --- | ---: | --- |
| `D:\Quark\7.7.5.1119\resources\app.asar` | 277,296,815 | `d8ac8bb8aebe1f1c1197343f9c4cca584444ac2a20da2211cb40abb3a87f29d9` |
| `D:\Quark\7.7.5.1119\resources\quantum_app.asar` | 110,676 | `a80a82aa4893b81dbe900b0b6ab0ca5becb0669f1f182d55c71f0c4f0ace7db5` |
| `D:\Quark\7.7.5.1119\quark.dll` | 351,232,048 | `84cf2e796ea63e05a4cb4704974bfd7e8a3605e38eff39d54cca24d2b6040815` |
| `D:\Quark\7.7.5.1119\Resources\app.asar.unpacked\node_modules\@ali\xdrive\build\Release\xdrive.node` | 1,033,728 | `ecff2dba1d44edb17d610a5b855ad3f274a236fb7fda79fbec687f32b2605354` |

静态核对（仅在临时目录解包，不入库）：

- `app.asar` 的 `dist/main/main.js` 存在 `quantum.wsg.sign/encrypt/decrypt`、`getWsgEnUID()`、`setInterceptBeforeSendRequestRule("clouddrive", ...)` 和 `chrome.quarkBizPrivate.encryptOrDecrypt` 调用点。渲染器拦截规则只加 `X-U-KPS-WG`、`X-U-SIGN-WG`、`X-U-VCODE`；主进程直连路径才另有 `guid:getWsgEnUID()`，不要混用。
- `quark.dll` 的字符串/导出周围出现 `QuarkQRCodeLoginStrategy`、`GenPayloadForGetTokenForQrcodeLogin`、`quark_account_manager_request_handler.cc`、`quarkWirelessSecurityGuardPrivate.sign`、`quarkBizPrivate.encryptOrDecrypt`、`X-U-Content-Encoding`。本阶段没有直接调用或还原这些 native 函数。
- `dist/renderer/common-4eac9a.entry.js` 的 `LoginConfig`：`isCloudDriveClient = "" === 'true'`，因此该 Windows 构建的主渲染器使用 `scanUrl=https://su.quark.cn/8_iWD15`、`clientId="533"`；渲染器 `getScanLoginCodeUrl()` 的 `platform` 为 `win`。macOS 7.7.5.841 的 Cloud Drive 构建则用 `1_uNQL3 / 640 / platform=mac`，两者不能互套。
- `xdrive.node` 是 N-API 便携设备/传输相关模块，不是上述 WSG/账号接口的直接实现；其导出仅为 `napi_register_module_v1`。

完全复现证据可参考本仓库 `docs/macos-adaptation.md` 的 REA/静态记录；Windows ASAR 解包、选择版本目录和 guest 探针命令见 §7。

## 3. Windows 桌面 profile（7.7.5.1119）

隔离启动官方客户端（全新 `--user-data-dir`、回环随机 DevTools 端口），选中 clouddrive 主渲染器后读取到：

```text
navigator.userAgent:
Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36 QuarkPC/7.7.5.1119 quark-cloud-drive/2.5.40
```

与 `drive-pc.quark.cn` 第一方 XHR 的 `Network.requestWillBeSentExtraInfo` 观察：

- `sec-ch-ua: "Not(A:Brand";v="8", "Chromium";v="144"`、`sec-ch-ua-mobile: ?0`、`sec-ch-ua-platform: "Windows"`；
- `accept-language: zh-CN,zh;q=0.9`、`accept-encoding: gzip, deflate, br, zstd`、`priority: u=1, i`；
- `sec-fetch-site: same-site`、`sec-fetch-mode: cors`、`sec-fetch-dest: empty`；无 `origin`/`referer`；
- `cookie` 只有域匹配的 `__kuus`、`__uus`，不含 `ctoken@pan.quark.cn`；
- 访客态有 `x-u-kps-wg`（空）、`x-u-sign-wg`（68 字符）、`x-u-vcode`（13 字符）；登录态由官方 native 填充。

渲染器默认参数：

```text
pr=ucpro
fr=win
sys=win32
ve=7.7.5.1119
uc_param_str=dsdnfrpfbivesscpgimibtbmnijblauputogpintnwktprchmt
```

`pr=ucpro`、`fr=win`、`sys=win32`、`ve=7.7.5.1119` 已在运行时抓包与静态 `ucparams`/`getQuarkPCVersion()` 对齐。`device_model` 由 `systemInfo.getDeviceInfo()` 的 Windows 厂商名生成（本机为 `ASUSTeK COMPUTER INC...`）；Go 的桌面 profile 从 `HKLM\HARDWARE\DESCRIPTION\System\BIOS\SystemManufacturer` 读取并做相同截断，失败回退 `Windows`，也可用 `Options.DeviceModel` 覆盖。

本地全量测试中 Windows profile 断言位于 `pkg/quark/platform_test.go` 与 `pkg/quark/windows_desktop_test.go`。

## 4. 隔离官方桥实现

- `pkg/quark/official_bridge.go`：共享的 `officialBridge`（原 `native_login_darwin.go` 主体），构建标签为 `darwin || windows`。仍由官方渲染器执行 XHR；支持 CDP 断线重连、X-U 头注入/捕获、modern/legacy Cookie 判定、`X-U-Content-Encoding: wg` 解密、`Client.Close` 清理。
- `pkg/quark/official_platform_darwin.go`：macOS 可执行路径、进程组启动与清理（仍为 `/Applications/QuarkCloudDrive.app/...`）。
- `pkg/quark/official_platform_windows.go`：从卸载注册表/常见目录定位官方安装根，选择**最高完整版本目录**下的 `quark.exe`（要求同目录 `resources\app.asar` 存在；避免启动根目录的旧 bootstrap），可用 `QUARKDAV_OFFICIAL_QUARK_EXE` 覆盖；`stopOfficialProcess` 使用 `taskkill /PID <pid> /T /F` 清理 Chromium 子进程树，随后重试删除临时 profile。
- `createOfficialProfileDir`：优先系统临时目录，其次用户缓存/配置目录，均不可写时回退到可执行文件所在目录；所有路径仍以私有权限创建并在 `Close` 删除。受限工作区 exe 即便能建目录，也可能被沙箱限制其启动的官方子进程；此时错误会带 `restricted directory` 并提示把 `quarkdav.exe` 复制到 `%TEMP%` 后运行副本。
- `pkg/quark/officialQRURLFor(profile, token, traceID)`：按平台生成官方模板。Windows 生成 `8_iWD15?uc_param_str=&token=...&tid=...&client_id=533&uc_biz_str=...&platform=win`。
- Windows 启动时 `/json/list` 会先出现 Qwen 语音子渲染器，URL 也含 `/renderer/index.html`，并同样暴露 `chrome.account`。桥接选择器已收紧为仅接受 `/clouddrive/renderer/index.html`；否则 Drive XHR 会变成跨源失败。回归测试见 `TestOfficialRendererTargetSelectionExcludesChildVoicePages`。

`PlatformAuto`：macOS 走 `darwin`，Windows 走 `windows-desktop`，其他系统保持 `legacy-web`。`PlatformWindows` 仍可显式固定旧 UA/`fr=pc`/旧二维码，以免破坏旧会话和回归测试。

## 5. 已验证（仅隔离 guest，不含真实账号）

Windows + Go 1.25.5 上：

```powershell
go test ./... -count=1
go vet ./...
go build -trimpath -ldflags "-s -w" -o dist\quarkdav.exe ./cmd\quarkdav
```

全部通过。

真实隔离官方 guest 探针（每次全新临时 profile，结束清理进程树与目录）：

```powershell
$env:QUARKDAV_LIVE_NATIVE_HELPER = '1'
go test ./pkg/quark -run '^TestLiveOfficial(NativeBridge|RendererSortProbe)$' -count=1 -v -timeout 120s
Remove-Item Env:\QUARKDAV_LIVE_NATIVE_HELPER

$env:QUARKDAV_LIVE_CHROME_TRANSPORT = '1'
go test ./pkg/quark -run '^TestLiveWindowsChromeTransportGuest$' -count=1 -v -timeout 90s
Remove-Item Env:\QUARKDAV_LIVE_CHROME_TRANSPORT
```

已验证事实：

- native token 外层 `code=0`、`data.status=20000`，`token` 长度 32、`__trace_id__` 长度 16；
- 用刚签发 token 调用 `chrome.account.login(chrome.account.AccountLoginType.LOGIN_TYPE_QRCODE,{token})` 返回外层 `code=55401`（待确认），与 macOS 一致；
- 访客 `getUserInfo` 外层 `code=0`，`uId/uid_wsg/kps_wg/service_ticket` 为空，`sign_wg/vcode` 非空；不能把访客签名字段当作已登录；
- `quantum.wsg.sign` 返回 `{sign}`；`quantum.wsg.encrypt/decrypt` 与 `chrome.quarkBizPrivate.encryptOrDecrypt` 对 probe 明文可往返；`getUus({})` 在未登录时返回 `uid or type empty`（真实登录后参数格式仍需实测）；
- 通过 clouddrive 主渲染器发送完整 Windows sort 查询的 guest XHR：`HTTP 401 / code=31001`（真实网络、缓存禁用），说明 Web 请求到达 Drive 且被按未登录处理；此前连到 Qwen 子渲染器时探针为 `xhr-error`；
- 探针结束后系统无 `quark` 进程、临时 profile 已删除。
- 受限工作区直接运行 `dist\quarkdav.exe` 时新增明确诊断；将同一个 exe 复制到 `%TEMP%` 后可正常启动隔离官方桥并显示二维码/超时退出。

## 6. 未验证与下一步

1. **真实手机扫码 → Windows native 确认 → Cookie 下发 → `ValidateSession` 成功**尚未复测。需要用户在 Windows 运行新构建，手机确认后再检查 `last-login-diagnostic.txt`（只含阶段、数值码、字段名/名字与长度，不含凭证）。
2. 真实登录后确认 `chrome.account.getUserInfo` 的 `uId`、`uid_wsg`、`kps_wg` 与渲染器 Cookie `__kuus/__uus` 是否同时刷新；若不同，检查 `getUus` 参数、`refreshAccountInfo`/flush 时机和临时 profile Cookie 域。
3. 真实登录后的目录列表、上传/下载取链、账号资料是否全部可由 Windows 官方渲染器 XHR 完成；特别是大文件 `/file/download` 的 UA 需求（历史 Go 请求要求 `Channel/pckk_other_ch`，而当前渲染器 UA 无该后缀）需要用真实账号单独验证。
4. `Windows` 的 TLS fallback 当前使用 tls-client `Chrome_133` 作为近似（官方为 Chromium 144）；它只在无 NativeAuth/未挂桥时使用，不应把该 fallback 的成功当成官方桥成功。
5. 真正脱离客户端仍要逆 native `quark.dll`/相关模块中的 WSG 签发与加密算法；本阶段只完成绑定定位和隔离桥接入，没有伪造算法。
6. 如需在 macOS 复测本阶段改动，应重新在 Mac 上构建并执行 `docs/macos-adaptation.md` 的原命令；本机只做了 macOS/Linux 交叉编译。

## 7. 可复现辅助步骤

- ASAR 是标准 Electron 格式；本项目探针临时脚本和解包产物放在系统临时目录，本次已清理，不写入版本库。可用任意 ASAR 工具或自写 header parser 解出 `dist/main/main.js`、`dist/renderer/index.js`、`dist/renderer/common-4eac9a.entry.js`、`package.json` 做静态检索。
- 手动隔离运行官方客户端做 guest 探测时：使用全新 `--user-data-dir=<临时目录> --remote-debugging-port=0 --remote-allow-origins=* --no-first-run`，只连接 `127.0.0.1:<DevToolsActivePort>`，只评估只读/取码接口，结束后 `taskkill /PID <根进程> /T /F` 并删除临时目录。不要使用用户日常 profile，不要把 token/Cookie/签名值写入日志。
- `official_platform_windows_test.go` 用临时目录验证版本目录选择/覆盖路径；`windows_desktop_test.go` 用 `httptest` 验证 Windows profile 的浏览器头与完整 query。
