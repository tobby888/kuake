# quarkdav

用 Go 编写的夸克网盘终端客户端和 WebDAV 网关。打开程序即可浏览网盘、上传、下载或新建目录。可以将视频完整缓存到本机离线播放，也可通过只读 WebDAV 在线播放。支持 PotPlayer、Infuse、VLC 和 mpv。

> quarkdav 是**非官方**客户端。OAuth 通道参考夸克网盘官方 Skill 1.0.26，Cookie 通道使用桌面端和网页端接口。请将会话文件、令牌和 Cookie 当作账号密码保管。

## 选择登录通道

在「1 账号」按 `o` 使用 **官方 Skill OAuth**，在浏览器确认账号和文件授权范围。程序每两秒查询授权进度，默认等待一分钟。没有自动打开浏览器时，按 `c` 复制授权链接。已经确认授权但没有自动返回时，按 `m` 粘贴一次性授权码或含 `code` 的回调地址。按 `Esc` 可取消等待。无需安装 Node.js 或运行 Skill 脚本。

在「1 账号」按 `c` 导入 **Cookie**，也可以用原有扫码方式建立 Cookie 会话。当前通道显示在账号名旁。切换前请先停止 WebDAV 并等待传输完成。程序只在新登录校验通过后替换所选会话文件，不会在授权失败或缺少功能时自动改用另一套凭据。

| 操作 | 官方 Skill OAuth | Cookie / 扫码 |
| --- | --- | --- |
| 浏览、上传新文件、新建目录、移动和改名 | 仅限授权范围 | 按当前账号权限 |
| 在线播放、缓存到本地、下载 | 需要开放平台允许下载该文件，受文件大小限制 | 按当前账号权限 |
| WebDAV 映射与分段读取 | 使用 `relay` 中转 | 支持 `relay`，符合局域网限制时可选 `302` |
| 解析和转存分享链接 | 支持 | 支持 |
| 创建带提取码的 7 天私密分享 | 文件页按 `s`，确认后创建 | 请用 OAuth 登录 |
| WebDAV 删除、覆盖已有目标、磁力链接保存 | 请切换到 Cookie 登录 | 支持 |

TUI 启动的 WebDAV 保持只读。需要上传新文件、改名或移动时，使用命令行 `serve`。OAuth 通道会在删除或覆盖前返回 HTTP 403。需要这些操作时，请先停止服务，在账号页按 `c` 导入 Cookie 后重新启动。

**OAuth 视频预缓存为 0，提示文件大小受限（23018）**

夸克会先检查整个文件的大小，再决定是否提供下载地址。减小预缓存或分段大小无法解决这个限制。文件页出现提示时，按 `Esc` 可保留 OAuth 和当前 WebDAV 服务。按 `c` 导入 Cookie 或按 `s` 扫码会先停止 WebDAV，登录成功后再选择视频播放。其他页面可用 `3` → `s` 停止运行中的服务，再按 `1` → `c` 导入 Cookie。程序不会自动切换登录通道。

## 独立原生扫码登录（不启动官方客户端）

Windows 7.7.5.1119 的二维码登录已从 `quark.dll` 还原为进程内实现：

- 默认 `login` / TUI 扫码直接向 `https://access-open.quark.cn/wsg_access` 发送原生 WSG 表单，取码、轮询、登录后 `getUserBasicInfo`/`getProfile`、`uid_wsg`、`kps_wg`、`sign_wg`、`__kuus`、`__uus` 均在 Go 内完成，**不要求安装、启动或加载官方客户端**。
- **真实手机扫码已端到端通过**：默认命令在未新增任何官方 `quark.exe` 进程的情况下取得二维码、确认登录并保存真实 `__kuus`/`__uus` 与 `X-U-*` 材料；`whoami` 用独立进程验证会话有效。Drive 的 `14007`、`32009` 与下载 CDN 鉴权均已处理：真实会话递归列举 108 个目录、读取 350 个文件元数据，12 个文件范围下载 12/12 成功，`serve` WebDAV 列举与范围 GET 返回 207/206。详见 [原生登录逆向报告](docs/native-login-reverse.md)。
- 需要回到旧的隔离官方桥时显式使用 `--qr-mode official`（TUI：`QUARKDAV_QR_MODE=official`）；旧公开 CAS 诊断链路为 `public`。原 `auto` 默认现在使用 `native`。

## 打开终端界面

在 Windows 直接运行 [dist/quarkdav.exe](dist/quarkdav.exe)，也可在 PowerShell 执行 `.\dist\quarkdav.exe tui`。在 Apple Silicon Mac 可运行本次从源码构建的 [dist/quarkdav-darwin-arm64](dist/quarkdav-darwin-arm64)：`./dist/quarkdav-darwin-arm64 tui`。建议使用 Windows Terminal 或 macOS 终端，至少 80 列、24 行。源码用户可以运行 `go run ./cmd/quarkdav tui`。

**鼠标操作**　在支持鼠标事件的终端里，单击顶部页签切换页面，点击按钮或整行设置执行操作。网盘和本机列表都支持单击选中、双击打开、滚轮滚动，点击右侧滚动条可以快速跳转。点击网盘路径中的上级目录可直接返回。双击媒体文件会尝试播放，双击其他文件会打开下载位置选择器。

上传时，选好本机文件后还要点击「上传」确认。下载时，进入目标目录后点击右下角「保存到此处」。终端未转发鼠标事件时，可以使用下面的快捷键。

若在受限工作区/沙箱里运行 `dist\quarkdav.exe` 时提示“官方客户端登录桥启动失败”且错误含 `restricted directory`，这是运行环境不允许该位置的新 exe 启动官方客户端；把同一个 exe 复制到本机临时目录后运行副本即可：

```powershell
Copy-Item .\dist\quarkdav.exe "$env:TEMP\quarkdav.exe" -Force
& "$env:TEMP\quarkdav.exe" tui
```

| 页面 | 常用操作 |
| --- | --- |
| `1 账号` | `o` 浏览器 OAuth，`m` 输入授权码，`c` 导入 Cookie，`Enter` 首次扫码，`s` 重新扫码，`r` 读取已保存的会话。扫码等待期间按 `o` 可打开二维码图片。 |
| `2 文件` | `↑↓` 选中，`Enter` 打开或播放，`z` 缓存视频到本地，`←` 返回，`v` 切换仅视频，`/` 按文件名筛选，`Esc` 清除筛选，`r` 刷新，`n` 新建目录。支持 Home、End 和翻页键。 |
| `3 服务` | 默认仅本机。用 `t` 改端口，`h` 切换本机或具体局域网 IPv4，`u` 和 `p` 设置 WebDAV 用户名和密码。按 `Enter` 启动，`s` 停止。 |
| `4 播放器` | 用 `← →` 选择本机播放器，`r` 重新检测，`e` 指定程序或安装目录，`c` 复制服务地址。服务运行时按 `Enter` 返回文件页。 |
| `5 转存` | 按 `s` 粘贴夸克分享链接，空格切换勾选，按 `Enter` 转存到文件页当前目录。使用 Cookie 登录后，可按 `m` 粘贴磁力链接，核对文件列表后按 `Enter` 转存到网盘的 BT 文件夹。 |
| `6 缓存` | 查看本地视频和占用空间，`Enter` 或双击播放，`f` 查看全名，`r` 刷新，`d` 删除选中的缓存，按 `y` 确认或 `Esc` 取消。未登录也可以使用。 |

按数字键或 `Tab` 切换页面，`q` 退出。运行服务或传输文件时，按 `q` 后需再按 `y` 确认。按 `Ctrl+C` 直接退出。服务地址、WebDAV 密码和播放器设置仅在本次运行有效。

### 上传和下载

登录后即可传输文件，无须启动 WebDAV。

- **下载** 选中文件后按 `d`，在本机目录选择器中用方向键导航，按空格保存到当前目录。下载先写入同目录临时文件，核对长度及网盘提供的 MD5 或 SHA1，再生成目标文件。
- **上传** 打开目标网盘文件夹，按 `u` 选择本机文件，再按 `Enter` 确认上传。直接读取本机源文件，传输期间请勿修改。上传开始前会检查目标目录中的同名条目。
- 在本机选择器中也可以按 `i`，粘贴完整文件或目录路径，方便跨盘选择。遇到同名文件请先改名。一次执行一个传输任务，底栏显示进度，按 `x` 取消。上传的进度在每个 OSS 分片成功后更新，初始校验阶段可能暂时显示 0%。

### 缓存视频和离线播放

1. 在「2 文件」选中视频，按 `z` 或点击「缓存到本地」。底栏显示进度和速度，按 `x` 取消。缓存和普通上传、下载共用一个传输任务。校验完成后，文件页显示「已缓存」，再按 `z` 可定位到对应的缓存。
2. 按 `6` 查看本地视频，列表按缓存时间从新到旧排列。按 `Enter`、`p` 或双击，用「4 播放器」中选择的程序直接打开本地文件。无需登录或启动 WebDAV。启动时如果正在校验已保存的会话，可按 `6` 跳过校验并进入缓存页。
3. 在「6 缓存」选中视频，按 `d` 或点击「删除缓存」，核对片名和大小后按 `y` 确认。只删除选中的本地副本，保留云端原件和通过「下载」另存的文件。文件若被播放器占用，请先关闭播放再试。

退出后缓存会保留，目录为会话文件路径加 `.video-cache`。完整视频会占用本机磁盘空间。文件名过长或含本机不支持的字符时，程序会缩短或替换本地文件名，同名视频分开保存。

| 系统 | 默认缓存目录 |
| --- | --- |
| Windows | `%APPDATA%\quarkdav\session.json.video-cache` |
| macOS | `~/Library/Application Support/quarkdav/session.json.video-cache` |

在 Mac 上，可用「访达」的「前往文件夹」打开上述目录。选择 Infuse、VLC 或 mpv 的 `.app` 后，程序会将本地视频交给所选应用打开。使用独立安装的 VLC 或 mpv 命令行程序时，程序直接传入视频路径。

使用同一会话路径的账号可看到相同的本地视频，需要分开保存时可用 `tui --session` 指定不同的会话文件。清除 WebDAV 临时缓存或使用 `--no-prefetch` 均不影响手动保存的视频。

### 连接播放器

启动时后台检测本机播放器，优先选中已找到的程序。登录前也可按 `4` 查看结果，带 `●` 的项目已有程序路径。Windows 显示 PotPlayer、VLC 和 mpv，macOS 显示 Infuse、VLC 和 mpv，Linux 显示 VLC 和 mpv。只有 macOS 版会查找和调用本机 Infuse。

安装或移动播放器后按 `r` 刷新。便携版可按 `e` 粘贴可执行文件或安装目录的绝对路径，macOS 也可以指定应用的 `.app` 路径。手动路径优先，清空输入并确认即可恢复自动检测。检测过程不会启动播放器。

**本机播放** 在文件页选中视频，按 `Enter`、`p` 或双击。已缓存的视频优先使用本地副本。在线播放时，若 WebDAV 尚未运行，请核对片名、播放器和监听范围，按 `Enter` 启动并播放，或按 `Esc` 返回。也可在第 3 页单独启动服务，在第 4 页更换播放器。在线播放期间请保持终端和服务运行。

**查看长名称** 在网盘或本机列表中，单击或用方向键选中文件、文件夹。空间不足时列表会先收起修改时间和大小列，长名称会在列表下方或右侧详情栏自动换行。按 `f` 或点击「全名」查看完整名称，超出一屏时用方向键、`PgUp` / `PgDn` 或滚轮翻页，按 `Esc` 返回。上传确认页也支持 `f`，选择下载位置时可点击「保存」旁的文件名查看全名。

**选集与列表** 文件名中的数字按数值排序，第 2 集排在第 10 集前。按 `v` 隐藏当前目录中的文件夹、音频、字幕和其他文件，可叠加 `/` 关键词筛选。刷新会保留筛选和当前选中项。宽屏右侧显示文件详情与播放入口。

- `c` 复制当前文件的 WebDAV 地址。
- `a` 用 PotPlayer、VLC 或 mpv 打开当前列表。相同内容复用同一份临时 M3U8，停止服务时清理。使用 Infuse 时此键打开连接指南。
- `m` 将 M3U8 保存到会话文件旁的 `playlists` 目录，停止服务后仍保留。列表只包含当前筛选结果中的音视频，不递归，也不包含密码、Cookie 或 CDN 签名。更换端口后需重新导出。

- **Windows** 优先读取当前用户和系统的 32 位、64 位注册表，检查 App Paths、厂商安装记录、文件关联和卸载项中的安装路径，再检查常见目录和 PATH。安装在其他盘符的 PotPlayer 可以通过注册记录找到。也可按 [Alt+F12 连接 WebDAV](https://www.appinn.com/potplayer-webdav-alist/)，主机填 `127.0.0.1`，端口按界面填写，路径为 `/`，关闭 SSL。
- **macOS** 检查系统和当前用户的 Applications 目录，再通过 Spotlight 查询其他位置。Infuse 需要有效的应用包，按 `e` 可手动选择 `Infuse.app`。
- **Infuse** 在同一可信网络内，先在第 3 页停止已有服务，按 `h` 选择电脑在此局域网的 IP，设置专用用户名和密码再启动。在手机或 Apple TV 的 [Infuse 添加文件或共享](https://support.firecore.com/hc/en-us/articles/215090977-Streaming-From-a-Mac-PC-or-NAS)，选择 WebDAV，填写第 4 页的主机、端口与路径以及刚设置的账号密码，保存后可收藏媒体目录。跨设备不能填写 `127.0.0.1`。在安装 Infuse 的 Mac 上也可用 `p` 调用 [Infuse 播放接口](https://support.firecore.com/hc/en-us/articles/215090997-API-for-Third-Party-Apps-Services)。
- **VLC 和 mpv** 可以通过 PATH 或自定义路径直接调用。需要认证时，请在播放器内登录，或改用支持 WebDAV 认证的客户端。

**视频滚动缓存** 在 Windows 文件页用 PotPlayer、VLC 或 mpv 播放视频，或在 Mac 上用 Infuse 播放时，程序会先缓存最多 8 MiB，再打开所选播放器。按 `x` 可取消。切换影片或播放器后，旧任务完成时不会再启动播放器。

- 直接打开 WebDAV 地址或导入 M3U8 时，播放器可以立即读取片头。Windows 服务收到带 PotPlayer、VLC、LibVLC 或 mpv 标识的视频播放请求时会启动滚动缓存。各平台的 WebDAV 服务也能识别 Infuse。通用 HTTP 客户端可以复用已有缓存，但不会主动创建滚动缓存。
- Windows 默认使用系统临时目录。目录不可写时会尝试其下的 `Low\quarkdav` 和 `%LOCALAPPDATA%\Temp\Low\quarkdav`。缓存文件随句柄关闭自动删除。临时目录仍不可用时，视频可以直接中转。
- 播放器读过片头后，前方按约 60 秒估算，最多 64 MiB。时长未知时按文件大小的 10% 估算，最多 32 MiB。后方只保留已下载的最多 16 MiB。拖动后优先读取目标位置，不再主动下载跳过的部分。
- 只为一部视频保留滚动缓存。闲置约 2 分钟、换片或停止服务时释放。文件、服务和播放器页底栏显示中转速度与视频缓存大小。点击「清除缓存」或按 `b` 可立即清除，不影响网盘内容和已下载文件。
- WebDAV 看到的是播放器的读取位置，可能领先于当前画面。高码率、网络抖动或大幅回拖时仍可能等待。若希望关闭下载预取和视频滚动缓存，可使用 `tui --no-prefetch` 或 `serve --no-prefetch`。

TUI 的 WebDAV 始终为只读中转。局域网 HTTP 没有传输加密，只在可信网络使用独立的 WebDAV 密码，不要使用夸克账号密码。请勿映射公网端口，或通过反向代理、隧道向公网提供服务。

## 功能

- **扫码登录**：终端二维码 + PNG 图片；`auto`/`native` 默认使用已还原的 Windows 7.7.5.1119 WSG 账号协议，每秒轮询，不启动官方客户端。等待、过期自动换码、取消、超时及失败阶段都有明确提示。旧公开 CAS 返回的访客 Cookie 不会当作登录态。`--qr-mode official` 保留隔离官方客户端桥（macOS 7.7.5.841 / Windows 7.7.5.1119），`--qr-mode public` 可回退旧 CAS 诊断。
- **macOS 桌面身份**：Mac 上使用官方 macOS 7.7.5.841 同款的 `QuarkPC` / `QuarkCloudDrivePC` User-Agent、`qk_clouddrive` / `fr=mac` / `sys=darwin` 参数；选择 `official` 时取真实 `__trace_id__` 并生成 `client_id=640` / `platform=mac` 二维码。Linux 等未适配桌面桥的系统保留历史协议。
- **Windows 桌面身份**：Windows 默认使用官方 7.7.5.1119 主渲染器捕获的 `Chrome/144.0.0.0 ... QuarkPC/7.7.5.1119 quark-cloud-drive/2.5.40`（无 Channel 后缀）、`pr=ucpro` / `fr=win` / `sys=win32` / `ve=7.7.5.1119`、完整 `uc_param_str` 和设备厂商名，二维码为 `8_iWD15` / `client_id=533` / `platform=win`。独立 WSG 登录已由真实手机扫码完成，文件列表、递归枚举与范围下载已实测通过；下载 CDN 对原生会话只发送刷新的 `__kuus`，Drive 的 `ut` 使用可发现的已注册设备 UTDID。旧 `Channel/pckk_other_ch` + `fr=pc` + `client_id=532` 仍可通过 `PlatformWindows`（Go 调用方）或公开回退保留。
- **Cookie 导入**：`login --cookie` 或环境变量 `QUARK_COOKIE`，适合已经有浏览器登录态的场景。
- **会话持久化** 默认保存到用户配置目录的 `quarkdav/session.json`，每份文件只保存一种凭据。令牌或 Cookie 轮换后自动回写。
- **WebDAV**：`PROPFIND`、`GET`、`HEAD`、`Range`、`MKCOL`、`PUT`（新建与同名覆盖）、`DELETE`、`MOVE`、`COPY`、`LOCK`/`UNLOCK`、`OPTIONS`。
- **上传**：先算整文件 MD5/SHA1，支持夸克秒传；未命中秒传时走 OSS 分片直传。整个 PUT 先落到本地临时文件并确认完整接收，成功上传后才向 WebDAV 客户端返回成功。
- **安全覆盖**：同名覆盖先把旧条目改成隐藏备份名，新内容上传失败时恢复旧文件名与内容；服务内部写操作串行化。
- **大文件读取** 支持精确 Range、短读续传、并发取链合并与过期签名刷新。WebDAV 视频播放可同时读取当前段和后两段，跳转时取消旧预取。
- **媒体扫描** 中转模式下 HEAD 和 PROPFIND 使用列表元数据，常见视频、音频和字幕类型有固定映射。开始读取正文时才获取下载链接。
- **访问范围** 仅允许本机回环或手动指定的私网 IP。私网必须启用 Basic Auth。本机模式和 TUI 禁用 302。
- **隐私**：日志不输出 Cookie、`Authorization`、二维码 token、票据或下载签名。

## 构建与测试

要求 Go **1.23 或更高**。原有 Windows 版本在 Windows + Go 1.25.5 上构建和测试；本次 macOS 适配在 macOS arm64 + Go 1.26.2 上构建和测试。

```powershell
go mod download
go test ./... -count=1
go vet ./...
go build -trimpath -ldflags "-s -w" -o dist\quarkdav.exe ./cmd/quarkdav
```

Windows 程序位于 [dist/quarkdav.exe](dist/quarkdav.exe)。如需核对本次构建的 SHA-256，可运行 `Get-FileHash .\dist\quarkdav.exe`。

macOS（Apple Silicon）：

```sh
go mod download
go test ./... -count=1
go vet ./...
go build -trimpath -ldflags "-s -w" -o dist/quarkdav-darwin-arm64 ./cmd/quarkdav
```

也可从 [macOS 构建记录](https://github.com/tobby888/kuake/actions/workflows/macos.yml) 选择最近一次成功的运行，下载 `quarkdav-macos-universal.tar.gz`。通用版同时包含 Apple Silicon 和 Intel 两种架构，使用本地签名，未经 Apple 公证。在下载目录中执行以下命令即可解压并启动。

```sh
tar -xzf quarkdav-macos-universal.tar.gz
./quarkdav tui
```

本地构建的 `dist/` 目录由 `.gitignore` 忽略，不随源码提交。

## 命令行快速开始

### 1. 登录

使用官方 Skill OAuth 并验证会话

```powershell
.\dist\quarkdav.exe login --oauth
.\dist\quarkdav.exe whoami
.\dist\quarkdav.exe serve --download-mode relay
```

只显示授权地址时用 `login --oauth --no-browser`。手动补交授权码时用 `login --oauth-code`，再按提示输入，不要将授权码写入命令行。浏览器授权等待时间可用 `--timeout 2m` 调整。

如果想保留两套会话，可分别指定 `--session`。以下命令把 OAuth 会话单独存放，保留默认路径的 Cookie 会话。已设置的 `QUARK_COOKIE` 优先于文件，使用 OAuth 会话前请先清除此环境变量。

```powershell
$oauthSession = Join-Path $env:APPDATA 'quarkdav\oauth.session.json'
.\dist\quarkdav.exe login --oauth --session $oauthSession
.\dist\quarkdav.exe tui --session $oauthSession
```

使用原有扫码登录

```powershell
.\dist\quarkdav.exe login
```

1. 终端会显示二维码，同时保存一份 PNG。默认路径是会话目录下的 `login-qr.png`（Windows 通常是 `%AppData%\quarkdav\login-qr.png`），可用 `--qr-out` 指定。macOS 会先启动隔离官方实例，约数秒后出现二维码。
2. 用夸克 App 扫码，并在手机上确认。
3. 看到“登录成功，账号：…”后，会话写入 `%AppData%\quarkdav\session.json`（实际位置由系统 `UserConfigDir()` 决定）。二维码图片会在命令结束时删除。
4. 等待扫码默认最多 5 分钟，可用 `--timeout 2m` 调整。二维码过期会自动换新码，最多刷新 3 次。

检查会话：

```powershell
.\dist\quarkdav.exe whoami
```

导入已有 Cookie（值只用于本地请求，不会打印）：

```powershell
$env:QUARK_COOKIE = '完整 Cookie 请求头或 name=value; name2=value2'
.\dist\quarkdav.exe login --cookie $env:QUARK_COOKIE
Remove-Item Env:\QUARK_COOKIE
```

也可以直接用 `--cookie '...'`，但命令行参数可能进入 shell 历史，推荐环境变量或交互式扫码。

macOS 命令对应为：

```sh
./dist/quarkdav-darwin-arm64 login
./dist/quarkdav-darwin-arm64 whoami
./dist/quarkdav-darwin-arm64 tui
```

Mac 默认会话和二维码临时图片位于 `~/Library/Application Support/quarkdav/`。`login` 结束会删除二维码图片；登录成功前不写会话。

会话文件是敏感凭据，权限应保持仅当前用户可读写（类 Unix 系统上程序会设为 `0600`）。不要把会话文件、二维码 PNG 或 Cookie 提交到版本库或发给别人。

### 2. 启动 WebDAV

```powershell
.\dist\quarkdav.exe serve
```

默认监听 `127.0.0.1:8080`，仅本机回环地址可访问，此时不启用 Basic Auth。启动前，OAuth 通道核对授权账号，Cookie 通道请求最小文件列表。重新授权时请使用原通道对应的登录命令。

需要密码或局域网访问时：

```powershell
$env:QUARKDAV_USER = 'alice'
$env:QUARKDAV_PASSWORD = '换成你自己的强密码'
.\dist\quarkdav.exe serve --addr 127.0.0.1:8080 --read-only
```

`serve` 选项：

| 选项 | 默认值 | 说明 |
| --- | --- | --- |
| `--addr` | `127.0.0.1:8080` | 仅允许回环地址、`localhost` 或指定私网 IP。私网必须设置用户名和密码。拒绝空主机、`0.0.0.0`、`::`、其他主机名和公网 IP |
| `--user` / `--password` | 空 | WebDAV Basic Auth 凭据；两者必须同时设置。推荐用环境变量 `QUARKDAV_USER` / `QUARKDAV_PASSWORD`，避免密码出现在进程参数里 |
| `--session` | 用户配置目录 `quarkdav/session.json` | 登录会话文件路径 |
| `--read-only` | 关闭 | 只读模式。`PUT`、`MKCOL`、`DELETE`、`MOVE`、`COPY`、`LOCK`、`UNLOCK`、`PROPPATCH` 等写方法统一返回 `403` |
| `--temp-dir` | 系统临时目录 | 上传暂存和视频缓存目录。显式指定时只使用该目录，Windows 权限由目录 ACL 决定 |
| `--quiet` | 关闭 | 不输出访问日志和内部错误日志 |
| `--download-mode` | `relay` | 回环仅支持中转。`redirect` 仅在 CLI 显式绑定带认证的私网 IP 时可选 |
| `--segment-mib` | `4` | 每个下载请求的分段上限，取值 1 到 32。也可用于 `tui` |
| `--no-prefetch` | 关闭 | 禁用下载预取、视频启播预缓存和滚动缓存。也可用于 `tui` |

环境变量 `QUARK_COOKIE` 若存在，会**优先于**会话文件，适合临时覆盖；从该环境变量启动时不会把临时 Cookie 写回磁盘。正常从会话文件启动时，服务运行中 Cookie 轮换（例如 `__puus` 更新）会自动保存。

> 如要在可信局域网连接 Infuse，设置好上述凭据后使用 `serve --addr 192.168.1.20:8080 --read-only`，示例 IP 需改成本机的局域网 IP。不要将服务对公网开放。

### 3. 连接 WebDAV

服务地址是 `http://127.0.0.1:8080/`。支持 Basic Auth 的 WebDAV 客户端都可以连接：

- **rclone**：新建 `webdav` remote，URL 填 `http://127.0.0.1:8080/`，vendor 选 `other`，填写用户名/密码。
- **RaiDrive / Cyberduck / WinSCP 等**：添加 WebDAV 连接，地址 `http://127.0.0.1:8080/`，按需填写 Basic Auth。
- **Windows 资源管理器映射网络驱动器**：`net use X: http://127.0.0.1:8080 /user:alice`。Windows 自带的 WebClient 默认限制 HTTP 上的 Basic Auth，通常还需要调整 Windows 注册表/策略（例如允许非 HTTPS 的基本认证并启动 WebClient 服务）；不想改系统设置时，优先用 RaiDrive 或 rclone。

用 curl 验证：

```powershell
# 只读检查（无认证的回环服务去掉 -u 参数）
curl.exe -i -X PROPFIND -H "Depth: 1" -H "Content-Type: application/xml" `
  --data '<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/></D:prop></D:propfind>' `
  -u alice:secret http://127.0.0.1:8080/

# 下载与分段读取
curl.exe -u alice:secret http://127.0.0.1:8080/root.txt
curl.exe -u alice:secret -H "Range: bytes=0-99" http://127.0.0.1:8080/root.txt

# 上传（Close 后已经同步上传到夸克才返回）
curl.exe -u alice:secret -T .\local.bin http://127.0.0.1:8080/docs/local.bin

# 新建目录
curl.exe -u alice:secret -X MKCOL http://127.0.0.1:8080/new-folder

# 改名/移动（Destination 必须是绝对 URL）
curl.exe -u alice:secret -X MOVE -H "Destination: http://127.0.0.1:8080/docs/renamed.bin" `
  http://127.0.0.1:8080/docs/local.bin

# 删除
curl.exe -u alice:secret -X DELETE http://127.0.0.1:8080/docs/renamed.bin
```

## 行为说明

### 路径与目录

- 夸克按 FID 管理文件。WebDAV 按文件名索引逐级查找，并发查询同一目录时共用一次加载。目录列表默认缓存 5 秒。扫描媒体库时最多保留 64 个已加载目录、合计 16,384 项。单个超大目录可单独保留。所有写操作都会使缓存失效，并在改动前刷新相关目录，降低外部变更与缓存不一致的概率。
- 只读中转时，播放器对已取链媒体发起不带条件头的 Range 请求，可复用 30 秒内的目录信息。其他客户端刚替换同名文件时，拖动进度条可能短暂读到旧文件。刷新目录或清空缓存后会使用新信息。
- 列表中的 HTML 实体（如 `&amp;`）会解码为真实文件名。包含 `/`、NUL、`.`、`..` 或无法表示为单个路径段的名字不会暴露给 WebDAV。
- 如果账号里同一目录出现两个同名条目，只暴露列表顺序中的第一个；WebDAV 路径无法同时寻址两个同名项。
- 读取使用 `/1/clouddrive/file/sort` 分页直到服务器报告结束；分页终止优先参考响应 metadata 的 `_total`/`_count`，并带有防重复页保护。

### 读取与下载

- `GET`、`HEAD`、`Range` 由 `x/net/webdav` 的 `ServeContent` 驱动 `DownloadReader`。未命中片头缓存的部分通过新的 Range 请求定位。
- WebDAV 中转支持播放器在一次请求中读取多个字节区间。超过 200 段的请求返回 HTTP 416，避免误下整部视频。若构建时 Go 的兼容设置将区间数限制为 1，程序启动时会将本进程的 `httpservecontentmaxranges` 调整为 200，保留用户在 `GODEBUG` 中显式指定的值。
- 下载逻辑按官方桌面客户端 **7.7.5.1119** 复现：默认 User-Agent 带融合窗口后缀 `quark-cloud-drive/2.5.40 Channel/pckk_other_ch`；`POST /1/clouddrive/file/download` 发送 `support_error_code: ["41060"]`；发送 `fids` 后取 `data[0].download_url`。实测不带该桌面后缀（例如普通 Chrome UA 或只有 `QuarkPC/7.7.5.1119`）请求 6 GB 文件会得到 HTTP 400 / `code=23018 download file size limit`，带后缀即返回链接。
- CDN Range 请求携带账号 Cookie 和官方 `Cache-Control: no-store, no-cache, must-revalidate, proxy-revalidate, max-age=0`，使用闭区间 `Range: bytes=start-end`，只接受 200/206。实测不带 Cookie 的 CDN 请求返回 412（Tengine）。
- 默认 4 MiB 一段。WebDAV 视频跳转到非零位置时，前 4 MiB 按每段最多 2 MiB 读取，可提前接收后两段数据，按顺序交给播放器。每段预读缓冲上限 1 MiB，每个视频流另外复用最多 1 MiB 空闲缓冲。快速跳转可能消耗少量未播放的流量。普通下载仍只预开下一段。中断时从首个未交付字节继续，打开和恢复共用每段 3 次尝试预算。除视频滚动缓存外，预取受请求区间限制，例如 `bytes=0-1` 仅向支持 Range 的 CDN 请求两个字节。
- 签名 URL 最多缓存 1024 项，不按固定 TTL 过期，而是复现官方 `checkDownloadUrlExpired()`：取 `auth_key=<数字>`（否则 `Expires=<数字>`），距该时间不足 1800 秒即视为过期；两个字段都不是数字时不会主动刷新，只依赖 CDN 拒绝后刷新。CDN 返回 401/403/412 时逐出缓存并重新请求 `/file/download`；网络错误、5xx 和上述认证类状态按官方 `retryThrow(fn, 2, 400)` 最多尝试 3 次（间隔 400ms）。404 映射为不存在；416 在越过已知文件尾部时当作 EOF。
- 非成功 CDN 响应若 `Content-Type` 为 `application/xml`，只提取 `<Code>`；否则只报告 HTTP 状态与状态文本，不把响应体写入错误或日志。`code` 23018/38001/41060/25004 映射为 `ErrDownloadUnsupported`，并附带官方错误表的提示（如 `文件不支持下载`、`版权文件不支持下载`、`文件总大小超限`）。
- 中转模式下，HEAD、PROPFIND、304 和无效 Range 不申请下载链接。GET 首字节前失败时，拒绝下载返回 403，上游失败返回 502，缺失返回 404，限流返回 429。HEAD 成功仅表明元数据可读。
- 下载重定向逐跳校验：只允许 HTTPS（测试可显式 `AllowInsecure`），拒绝带 userinfo 的 URL。Cookie 只发送给 `quark.cn`、`*.quark.cn`、`uc.cn`、`*.uc.cn`；测试模式额外允许回环主机。跨域 CDN 重定向不会携带夸克 Cookie。

### 中转和重定向

TUI 和本机回环监听只允许 `relay` 模式。中转由本机负责携带夸克 Cookie、取链和重试，适合 Infuse、PotPlayer 等播放器。CLI 对本机的 `--download-mode redirect` 或 `302` 会明确报错。

仅在 `serve` 显式绑定具体私网 IP 并设置认证时保留兼容选项 `--download-mode redirect`。它对非空文件的 GET 和 HEAD 返回 302，向客户端提供敏感的 CDN 签名链接。客户端需要自行携带有效的夸克 Cookie，常规播放器可能收到 403 或 412。使用中转即可避免将夸克凭据交给播放器。详见 [协议说明](docs/protocol.md#54-下载交付方式)。

### 上传与覆盖

- `PUT` 先写入 `--temp-dir` 下的本地临时文件；`Close` 时检查请求体是否完整读取到 EOF、长度是否等于 `Content-Length`，然后在写锁内上传。客户端中途断开、读取错误或不完整上传都不会调用上传接口，不会覆盖原文件。
- 顺序写入暂存文件时同时计算 MD5 和 SHA1，避免再次通读磁盘。先请求 `upload/pre` 和 `update/hash`，秒传未命中才执行 OSS 分片上传，再按分片编号提交和调用 `upload/finish`。
- 默认优先使用 `metadata.part_size`，缺省 10 MiB。大文件按需调大分片以控制在 10000 片内。文件达到 1 MiB 且存在多个分片时，最多 3 路并发，从文件区间流式读取，暂态故障只重试当前片。0 字节文件提交一个空片。
- 覆盖同名文件时，旧条目先改名为 `.quarkdav-bak-<随机>`，上传成功后删除旧备份。如果上传失败，会尝试删除可能已部分出现的新条目并把旧条目改回原名；恢复也失败时，错误信息会给出备份名。成功路径不会留下备份，但极小窗口内其他客户端可能看到隐藏备份名。
- 跨目录且同时改名的 `MOVE` 会先把源改名为唯一临时名，再移动、再改最终名，失败时尽量回滚；成功不会留下临时名。
- `PUT` 成功返回 `201 Created`（这是 `x/net/webdav` 的行为，即使覆盖已有文件）。当库内部因 `io.Copy`、`Stat` 或 `Close` 失败想返回 `405` 时，本服务改写为 `502 Bad Gateway`，便于客户端识别上游失败。
- 上传失败不会调用 OSS `AbortMultipartUpload`；未完成的分片上传会由对象存储按生命周期过期清理。

### 锁、复制与只读

- `LOCK`/`UNLOCK` 使用 `x/net/webdav` 的内存锁（进程内有效，重启后丢失）。对不存在的资源加锁时，库会创建一个空的锁文件，因此网盘中会出现一个 0 字节文件；这是库的 lock-null 资源实现。
- `COPY` 由库递归读取源并写入目标，因此目录复制会产生对每个文件的上传；它不是服务端秒复制。`MOVE` 是真正的移动。
- 只读模式在 HTTP 中间件层直接拒绝所有写方法为 `403`，同时文件系统层也做了只读检查。

## 安全模型

- 默认只监听回环，显式指定私网 IP 后必须认证。只接受来自回环地址和私网 IP 的连接，代理转发会改变实际来源，请勿通过任何公网入口转发本服务。
- Basic Auth 比较使用恒定时间比较；密码不会打印。`serve` 启动信息只显示用户名，不显示密码。
- CAS 登录、账号票据交换和下载重定向都限制在夸克/UC 可信主机或配置的 API Base（测试可允许回环 HTTP）；不会把 Cookie 发给任意外部重定向目标。
- 回环和 TUI 禁用 302。CLI 私网重定向会把签名链接放入 `Location`，请谨慎使用。
- OSS 上传请求使用不带 Cookie 的独立 HTTP 客户端，只带请求级 `Authorization`、Content-MD5、OSS 日期/回调头。
- 会话文件原子写入、`0600` 权限（类 Unix）；API 错误只保留截断后的服务端消息，不包含查询串或请求头。
- 请把 `session.json`、`QUARK_COOKIE` 和登录二维码当成账号密码同等保护。

## 项目结构

```text
cmd/quarkdav/main.go          CLI 和 TUI 入口
internal/tui/                 Bubble Tea 界面、登录、文件浏览、本机传输、服务和播放器
pkg/quark/                    夸克私有 API SDK（可独立导入）
  auth.go                     CAS 扫码、票据交换、会话校验、账号信息
  session.go                  会话 JSON 原子读写
  client.go                   HTTP 客户端、Cookie 传输、重试与缓存
  platform.go                 Windows/web 与 macOS desktop 协议 profile、Mac UA/设备型号
  cookies.go                  扁平 Cookie 存储（支持 302 上的 Set-Cookie）
  files.go                    列表、分页、路径解析、创建/改名/移动/删除
  transfer.go                 签名链接获取、CDN Range 与重试
  download_reader.go          定位、按段预取与短读恢复
  upload.go                   增量摘要、OSS 分片上传与签名
  types.go / errors.go        数据结构与错误映射
internal/dav/                 x/net/webdav 适配层
  fs.go                       FileSystem：Stat/Mkdir/Rename/RemoveAll/OpenFile
  handles.go                  目录句柄、远程下载文件、临时文件上传与覆盖恢复
  prebuffer.go                视频启播预缓存与 WebDAV 范围复用
  video_window.go             滚动窗口、并发分块下载与过期块清理
  video_duration.go           解析 MKV 和 MP4 片头时长
  handler.go                  Basic Auth、PUT 完整性跟踪、GET/HEAD 下载错误响应层、只读拦截、访问日志
  redirect.go                 下载交付模式（relay 中转 / redirect 302）解析与重定向中间件
internal/testquark/mock.go    内存夸克模拟服务（校验 OSS auth_meta 与提交 XML）
docs/protocol.md              协议还原记录、接口清单与测试说明
docs/macos-adaptation.md      macOS 官方客户端 REA 证据、根因、改动与验证边界
```

## 测试

```powershell
go test ./... -count=1 -v
go vet ./...
```

测试覆盖：

- TUI 模拟扫码和 Cookie 登录、会话复用、目录浏览、筛选、新建、传输冲突与取消、校验失败清理、只读 WebDAV 和 M3U8 特殊字符。
- Windows 上测试 PotPlayer、VLC 和 mpv 的启动参数、切换播放器取消旧任务、视频缓存复用、中文长路径和播放列表占用后的清理。自动化测试使用替身进程，另用本机 PotPlayer 和 FFmpeg 读取过本地模拟网盘中的无声视频。
- 模拟 6 GiB 和 12 GiB 大文件的精确 Range、预取取消、短读恢复、并发取链、媒体库探测、分片并发与失败重试。
- Cookie 解析、合并、删除/过期、回调；文件名解码/校验；错误映射；UUID 与 URL 安全辅助函数。
- 扫码登录：未扫码 → 已扫码 → 确认、过期自动换码、手机取消、302 多跳 Cookie 合并、flush/list 下发 `__puus`、会话读写；分别验证原 Windows/web profile 与 macOS desktop profile 的 CAS `client_id`、二维码路径/参数、UA、Drive 公共 query 和账号补充请求。
- 列表分页、HTML 实体、同名去重、缓存失效、嵌套路径、创建/改名/移动（含异步任务）/删除。
- 下载：官方桌面 UA 门槛（普通 Chrome UA 在模拟服务中得到 23018，默认 UA 成功）、`support_error_code`、链接复用与过期边界、顺序 Range 分段、Seek（Start/Current/End）、CDN 403 后刷新链接、CDN 必须携带 Cookie 且收到官方 `Cache-Control`、302 重定向、异步任务嵌套 `download_url`、服务器忽略 Range 时的回退。
- 上传：多分片、0 字节、带/不带 callback、字符串/对象形式 `auth_info`、秒传、OSS 失败不发布。模拟服务会按收到的请求重新计算 `auth_meta`、校验 `Content-MD5`、callback 原文与分片 ETag。
- HTTP WebDAV 集成：Basic Auth、PROPFIND、GET/HEAD/Range、下载链接被拒（23018 → 403 带官方提示）、CDN 首字节前失败（→ 502 而非 206 0 字节）、错误日志与访问日志状态一致、MKCOL、PUT 新建/覆盖/空文件、上游失败 502 与恢复、截断 PUT 不发布、MOVE/COPY/DELETE、LOCK/UNLOCK、只读拒绝。
- 下载交付模式：CLI 模式解析、302 响应（GET/HEAD/Range、缓存链接复用、不访问 CDN、日志不泄露签名 URL）、跟随 302 后带 Cookie 直连 CDN、未认证请求不取链、目录/空文件/缺失路径保持原语义、取链失败的状态映射、`relay` 模式仍由服务器转发正文。

**验证范围** 传输、WebDAV 和公开登录 profile 的完整跳转流程使用本地模拟网盘、CDN、OSS 与 CAS 验证。Windows 本机播放测试采用本地数据，未测量真实网盘吞吐。macOS 适配另外实测了真实公开 CAS 的取码/等待、无凭证 Drive 的预期 401，以及隔离官方 native 桥的取码、高层 QR 登录入口待确认状态、断线重连和清理。用户真实手机实测公开 CAS 能确认但换票后 Drive 返回 HTTP 401 / 31001；native 桥随后走通手机确认、读取现代 Cookie 并进入 Go Drive 校验。第六轮误把主进程专用的 `guid` 头加到渲染器式请求，第八轮真机得到具体 `HTTP 403 / 14007 [parms forbid]` 后已对照渲染器代码撤回该头，并按当前官方 `sortableList()` 补齐列表查询参数。第八轮撤回 `guid` 并补全官方排序参数后，第九轮真机完成确认并下发 Cookie，先遇到本机 TCP `EADDRNOTAVAIL`（已先关闭官方临时实例并加入幂等 GET 有界退避），随后得到真实 `HTTP 403 / 14007 [parms forbid]`。第十轮用隔离官方 guest 的 CDP 网络事件捕获实际线上请求：UA 不带 Channel 后缀、含 Chromium client hints/Fetch Metadata/Accept-Language、不发 Origin/Referer、Cookie 仅域匹配的 `__kuus`/`__uus`，并保留 axios 原始 `_sort` 分隔符；Go 已逐项对齐，并增加登录时渲染器 XHR A/B 诊断。第十轮真机显示官方渲染器 XHR 已回 HTTP 200，而 Go 仍 403 / 14007，且捕获到 Go 仍缺少的两个 Chromium 自动头 `accept-encoding` 与 `priority`。第十一轮已补齐并支持 gzip/deflate/zstd 响应解码（Brotli 时 GET 有界回退），同时把登录时官方 XHR 探针改为按 native 解密后报告真实业务码/响应类别。第十一轮真机诊断给出 `rendererCompare[goenc=http200/len=10502/enc=none/ct=json/ce=gzip/code=0 ... axraw=... code=0 ...]`：官方 Chromium 请求在相同 Cookie/X-U/查询参数下已确认业务 `code=0`，Go 仍 403/14007，剩余差异锁定为 TLS/HTTP2 传输指纹。第十二轮默认 macOS 生产第一方 HTTPS 请求改走 Chromium 指纹传输（Chrome_131 近似官方 Chrome 130，匹配头顺序与 HTTP/2 设置），非生产/自定义 Transport 回退 Go。第十二轮股票 Chrome_131 profile 真机仍 403/14007；第十三轮用回环 CONNECT 代理抓取官方 Electron 的 ClientHello，发现其扩展集合与股票 Chrome_131 不同（无 certificate compression/ML-KEM，ALPN 顺序 http/1.1→h2），已重建自定义 Electron Chrome130 profile，并捕获成功官方探针的真实 Cookie/X-U/UA 安全采用。第十三轮真机 `compare[ck=match xu=diff ua=match]` 证明头值均已对齐，继续抓官方 HTTP/2 帧发现其 HEADERS priority 为 Exclusive=true/StreamDep=0/Weight=219，而 tls-client 默认 255；第十四轮已显式匹配 HEADERS priority Weight=219，并强制每个 API 请求使用新连接的首流以固定该指纹，同时在探针前清缓存。第十四轮真机仍失败；第十五轮 HPACK 解码官方 HTTP/2 HEADERS 后发现 Chromium 请求头序并非字母序（GET 为 sec-ch-ua-platform→user-agent→accept→sec-ch-ua→…→accept-encoding→accept-language→cookie→priority，POST 另在固定位置插入 content-length/content-type），已按抓包精确重排。第十五轮仍 14007；第十六轮探针强制禁用缓存/Service Worker，只信任 `cache=none` 的真实 code=0，并在采用捕获 X-U 仍失败时回退原始 native `getUserInfo` 三字段重试。第十六轮真机仍失败（cache=none、原始头回退也 14007）。第十七轮改为严格遵守官方客户端逻辑：macOS 生产第一方 JSON API（含 Go `ValidateSession`）直接由官方 Electron 渲染器通过 XHR 执行；扫码确认后保留已登录隔离实例作为 Client 的浏览器 transport，保存会话则在后台懒启动临时官方实例并注入 Cookie/X-U。Go 仍负责查询构造、响应解析与列表结构校验，但线上请求由官方 Chromium 发出。**第十七轮修正后的真实账号登录仍待复测**，详见 [macOS 逆向与适配](docs/macos-adaptation.md)。旧版的实际账号下载验证记录见 [协议说明](docs/protocol.md)。

**Windows 7.7.5.1119 的历史官方桥阶段验证**：用全新临时 profile 启动本机官方客户端，仅做隔离 guest 探测；已确认 `chrome.account` 取码/QR 登录待确认（55401）/访客 `getUserInfo`、`quantum.wsg` 与 `chrome.quarkBizPrivate.encryptOrDecrypt` 往返、clouddrive 主渲染器 guest sort XHR 返回 `HTTP 401 / code:31001`，并验证 Go 共享桥的取码、断线重连、clouddrive 渲染器目标选择和在 Windows 上清理进程树/临时目录。该阶段仅作历史对照；Windows 默认路径此后已改为纯 Go 独立 native 登录，真实扫码、Drive 列举/下载和 WebDAV 验证见 [原生登录逆向记录](docs/native-login-reverse.md)。

## 已知限制

- 夸克私有接口可能变化；若列表/上传字段变化，请按 [docs/protocol.md](docs/protocol.md) 更新 SDK 并运行测试。
- macOS 扫码的 native 层由隔离启动的本机官方客户端完成，Go 不包含 WSG 签名/载荷加密算法；因此默认 macOS 扫码依赖本机 `/Applications/QuarkCloudDrive.app`。旧公开 CAS 只能作回退诊断，实测确认后仍被 Drive 401 / 31001 拒绝。当前版本按官方主进程 User 类验收 native `uId`/`uid_wsg`、`__kuus`/`__uus` Cookie，并只附带官方渲染器请求拦截规则注入的 `X-U-KPS-WG`、`X-U-SIGN-WG`、`X-U-VCODE` 三个头（不发送主进程直连专用的 `guid`）；列表及登录校验使用当前渲染器 `sortableList()` 的完整查询参数，并复现线上捕获的渲染器浏览器信封：无 Channel 后缀 UA、`sec-ch-ua*`、`sec-fetch-*`、`Accept-Language`，不发 Origin/Referer，仅发送域匹配的 `__kuus`/`__uus` Cookie，`_sort` 保留原始 `:`/`,`，并补发官方 XHR 的 `Accept-Encoding: gzip, deflate, br, zstd` 与 `Priority: u=1, i`；响应按 Content-Encoding 解压，LoginError 的探针仅保留固定标签与数值业务码。账号材料保存在类 Unix 权限 `0600`（Windows 依赖用户目录 ACL）的会话文件中，可能过期，失效后需重新扫码。Go 始终以真实 Drive 列表成功为唯一接受标准；生产 macOS 第一方 HTTPS 请求在无桥时另经 Chromium TLS/HTTP2 指纹传输（tls-client Chrome_131 近似 Chrome 130），普通测试和自定义 Transport 仍走 Go。
- Windows 默认使用独立扫码登录。仅在选择 `--qr-mode official` 时需要本机安装夸克客户端。程序通过卸载注册表定位安装目录，也可设置 `QUARKDAV_OFFICIAL_QUARK_EXE` 指定路径。
- 下载的桌面 UA 后缀、`support_error_code` 与 CDN 校验规则来自官方客户端 7.7.5.1119；若夸克升级客户端或调整灰度策略，需要以新版本重新核对。用普通浏览器 UA 或自行去掉后缀会导致大文件下载被拒（23018）。
- 302 重定向模式依赖客户端自行携带夸克 Cookie 访问 CDN；普通 WebDAV 客户端若无法做到，请使用默认的 `relay` 模式。302 模式下服务端无法观察 CDN 的提前拒绝，链接刷新依赖 `auth_key`/`Expires` 的提前 1800 秒判断。
- `DownloadReader` 支持一次传输内的短读恢复，未保存跨进程的断点记录。若 CDN 忽略 Range，起点超过 4 MiB 的跳转会返回错误，以免从头下载数 GiB。
- 未实现分享、配额查询/扩容、回收站、加密空间/保险箱、离线下载、跨重启断点续传。
- 上传必须先在本地临时目录落盘，单个 PUT 的临时占用等于请求体大小；`PUT` 返回前已同步完成整文件上传，因此超大文件在客户端看来耗时较长。
- 不支持随机写、追加写、`Content-Range` 分块 PUT 或 `PROPPATCH` 自定义属性；适合普通文件的上传下载挂载，不是完整块存储。
- 目录列表有短期缓存；其他客户端刚做的改动最多需等待缓存过期，或触发一次写操作/重新读取后才可见。
- 锁只存在进程内。服务重启、多实例同时挂载同一账号时，不保证跨实例锁一致性。
- 真实上传依赖 `upload/pre` 返回旧式 OSS 字段（`upload_id`/`obj_key`/`upload_url`/`bucket`/`auth_info`）。若服务端改为纯 PDS 新协议，上传会返回明确的“不支持的布局”错误，需要适配。
- Windows WebClient 对 HTTP Basic Auth 的限制属于系统行为，必要时用第三方 WebDAV 客户端或在前方加 HTTPS。

## 逆向与致谢

下载与响应逻辑只以下列本机官方桌面客户端为准：**7.7.5.1119** 的 `quark.dll`（`QuarkPC/7.7.5.1119`、`Chrome/144.0.7559.86`）与 `Resources/app.asar` 解包后的 `main.js`/`index.js`。其中 `generateUserAgentForFusionQuantumWindow()` 给出融合窗口 UA 后缀；`fileDownloadApi`、`getDownloadFileInfo`、`updateDownloadUrl`、`checkDownloadUrlExpired`、`downloadAtomicity`、`downloadPart`、`multipartDownload` 及传输响应函数给出请求字段、过期判断、CDN 头、分片、重试与错误处理；错误表给出业务码对应的中文提示。相关字段均在真实账号上对同一大文件做过对照验证。

macOS 逆向以本机官方 **7.7.5.841** arm64（Chromium 130 / `Chrome/130.0.0.0`）为准：用 REA 生成 `quantum_app.asar` 与 scoped `app.asar` 静态证据，核对 `main.js`/渲染器解包源码以及隔离启动后的运行时 UA、参数和 native 账号 API。REA 证据包括官方 `ErrCode` 的待确认 55401/过期 55402，以及 `chrome.account.login(LOGIN_TYPE_QRCODE,{token})` 的真实状态返回；据此实现只调用本机官方实例的隔离登录桥，不在 Go 中伪造签名。证据编号、限制、根因与验证范围见 [macOS 逆向与适配](docs/macos-adaptation.md)。该文档不包含任何真实账号 Cookie；本项目是独立的 Go 实现，也不包含第三方下载实现或用户凭证。测试替身与协议说明见 [docs/protocol.md](docs/protocol.md)。

界面使用 Bubble Tea、Bubbles 和 Lip Gloss，WebDAV 使用 `golang.org/x/net/webdav`。依赖与版本见 [go.mod](go.mod)，项目许可证见 [LICENSE](LICENSE)。
