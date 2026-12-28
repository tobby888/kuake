package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/internal/tui"
	"github.com/kuake/quarkdav/pkg/quark"
	"github.com/mdp/qrterminal/v3"
	"github.com/skip2/go-qrcode"
	"golang.org/x/term"
)

var version = "0.2.1"

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			return runTUI(nil)
		}
		printUsage()
		return errors.New("缺少子命令")
	}
	switch args[0] {
	case "help", "-h", "--help":
		printUsage()
		return nil
	case "version", "--version":
		fmt.Printf("quarkdav %s\n", version)
		return nil
	case "login":
		return runLogin(args[1:])
	case "tui":
		return runTUI(args[1:])
	case "serve":
		return runServe(args[1:])
	case "whoami":
		return runWhoAmI(args[1:])
	default:
		printUsage()
		return fmt.Errorf("未知子命令 %q", args[0])
	}
}

func printUsage() {
	fmt.Fprint(os.Stdout, `quarkdav - 把夸克网盘挂载为本地 WebDAV

用法:
  quarkdav [tui]   [选项]    打开交互界面，管理网盘文件、启动服务和连接播放器
  quarkdav login   [选项]    夸克 App 扫码、官方 Skill OAuth 授权或导入 Cookie
  quarkdav serve   [选项]    启动本地 WebDAV 服务
  quarkdav whoami  [选项]    检查已保存的登录会话
  quarkdav version           显示版本

运行 "quarkdav <子命令> -h" 查看各子命令选项。
`)
}

func transferFlags(fs *flag.FlagSet) func() (quark.Options, error) {
	size := fs.Int("segment-mib", 4, "下载分段大小，单位 MiB（1–32）")
	disable := fs.Bool("no-prefetch", false, "关闭下载预取、视频启播预缓存和滚动缓存")
	return func() (quark.Options, error) {
		if *size < 1 || *size > 32 {
			return quark.Options{}, errors.New("--segment-mib 必须在 1 到 32 之间")
		}
		return quark.Options{DownloadSegmentSize: int64(*size) << 20, DisablePrefetch: *disable}, nil
	}
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	session := fs.String("session", defaultSessionPath(), "登录会话路径")
	options := transferFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("tui 不接受位置参数")
	}
	opts, err := options()
	if err != nil {
		return err
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("请在交互式终端中运行 quarkdav tui")
	}
	return tui.Run(*session, opts)
}

func defaultSessionPath() string {
	p, err := quark.DefaultSessionPath()
	if err != nil || p == "" {
		return "session.json"
	}
	return quark.ResolveSessionPath(p)
}

func loadClient(sessionPath string, opts quark.Options) (*quark.Client, string, bool, error) {
	if raw := strings.TrimSpace(os.Getenv("QUARK_COOKIE")); raw != "" {
		store := quark.NewCookieStore(raw)
		if store.Header() == "" {
			return nil, "", false, errors.New("环境变量 QUARK_COOKIE 中没有可解析的 Cookie")
		}
		opts.NativeAuth, opts.OAuth = nil, nil
		return quark.NewClient(store, opts), "", true, nil
	}
	sess, err := quark.LoadSession(sessionPath)
	if err != nil {
		return nil, "", false, err
	}
	opts.NativeAuth, opts.OAuth = sess.NativeAuth, sess.OAuth
	return quark.NewClient(quark.NewCookieStore(sess.Cookie), opts), sess.Nickname, false, nil
}

func runLogin(args []string) error {
	// flag.Parse echoes invalid bool values. Don't print a mistakenly
	// supplied one-time code in either the error or the usage output.
	for _, arg := range args {
		if strings.HasPrefix(strings.TrimLeft(arg, "-"), "oauth-code=") {
			return errors.New("请单独使用 --oauth-code，按提示粘贴授权码，勿放入命令行参数")
		}
	}
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	sessionPath := fs.String("session", defaultSessionPath(), "登录会话保存路径")
	cookie := fs.String("cookie", "", "直接导入浏览器 Cookie 请求头（也支持环境变量 QUARK_COOKIE）")
	oauth := fs.Bool("oauth", false, "使用夸克官方 Skill 的浏览器 OAuth 授权")
	manual := fs.Bool("oauth-code", false, "从标准输入读取一次性 OAuth 授权码或完整回调地址")
	noBrowser := fs.Bool("no-browser", false, "只显示 OAuth 授权链接，不自动打开浏览器")
	timeout := fs.Duration("timeout", 5*time.Minute, "登录超时（浏览器 OAuth 默认 1 分钟）")
	qrOut := fs.String("qr-out", "", "二维码 PNG 保存路径（默认保存到会话目录下的 login-qr.png）")
	defaultQRMode := strings.TrimSpace(os.Getenv("QUARKDAV_QR_MODE"))
	if defaultQRMode == "" {
		defaultQRMode = "auto"
	}
	qrMode := fs.String("qr-mode", defaultQRMode, "扫码登录实现：auto/native 独立 WSG 协议（不启动客户端），official 官方客户端桥，public 旧公开 CAS")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: quarkdav login [--session PATH] [--oauth [--no-browser] | --oauth-code | --cookie RAW | --qr-mode auto|native|official|public] [--timeout 5m]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("login 不接受位置参数，授权码请在使用 --oauth-code 后按提示输入")
	}
	if *noBrowser && (!*oauth || *manual) {
		return errors.New("--no-browser 只能和 --oauth 浏览器授权一起使用")
	}
	if *manual && *oauth {
		return errors.New("请选择 --oauth 浏览器授权或 --oauth-code 手动输入")
	}
	var code string
	if *oauth || *manual {
		var conflict, explicitTimeout bool
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "cookie", "qr-mode", "qr-out":
				conflict = true
			case "timeout":
				explicitTimeout = true
			}
		})
		if conflict {
			return errors.New("OAuth 登录不能与 --cookie、--qr-mode 或 --qr-out 同时使用")
		}
		if *oauth && !explicitTimeout {
			*timeout = time.Minute
		}
		if *manual {
			var err error
			code, err = readOAuthCode()
			if err != nil {
				return err
			}
		}
	}

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, *timeout)
	defer cancel()
	if *oauth || *manual {
		return runOAuthLogin(ctx, *sessionPath, code, *noBrowser)
	}
	*qrMode = strings.ToLower(strings.TrimSpace(*qrMode))
	switch *qrMode {
	case "auto", "native", "official", "public":
	default:
		return fmt.Errorf("不支持的 --qr-mode %q（可选 auto、native、official 或 public）", *qrMode)
	}
	rawCookie := strings.TrimSpace(*cookie)
	if rawCookie == "" {
		rawCookie = strings.TrimSpace(os.Getenv("QUARK_COOKIE"))
	}

	if rawCookie != "" {
		store := quark.NewCookieStore(rawCookie)
		if store.Header() == "" {
			return errors.New("提供的 Cookie 为空或格式不正确")
		}
		client := quark.NewClient(store, quark.Options{})
		defer client.Close()
		if err := client.ValidateSession(ctx); err != nil {
			return fmt.Errorf("Cookie 校验失败: %w", err)
		}
		account, accErr := client.AccountInfo(ctx)
		if err := quark.SaveSession(*sessionPath, store, account.Nickname); err != nil {
			return fmt.Errorf("保存登录会话失败: %w", err)
		}
		if accErr != nil {
			fmt.Printf("Cookie 导入成功，会话已保存到 %s（账号资料接口未返回昵称）\n", *sessionPath)
		} else {
			printLoginSuccess(account, *sessionPath)
		}
		return nil
	}

	store := quark.NewCookieStore("")
	client := quark.NewClient(store, quark.Options{})
	defer client.Close()

	qrPath := strings.TrimSpace(*qrOut)
	if qrPath == "" {
		qrPath = filepath.Join(filepath.Dir(*sessionPath), "login-qr.png")
	}
	absQR, _ := filepath.Abs(qrPath)
	if err := os.MkdirAll(filepath.Dir(absQR), 0o700); err != nil {
		return fmt.Errorf("创建二维码目录失败: %w", err)
	}
	defer os.Remove(absQR)

	firstQR := true
	hooks := quark.LoginHooks{
		OnQRCode: func(qrURL string) error {
			if !firstQR {
				fmt.Println("\n旧二维码已过期，下面是新的二维码：")
			}
			firstQR = false
			fmt.Println("请用夸克 App 扫描二维码并在手机上确认：")
			fmt.Println()
			qrterminal.GenerateHalfBlock(qrURL, qrterminal.M, os.Stdout)
			fmt.Println()
			if err := qrcode.WriteFile(qrURL, qrcode.Medium, 360, absQR); err != nil {
				return fmt.Errorf("二维码图片没有写入 %s: %w", absQR, err)
			}
			_ = os.Chmod(absQR, 0o600)
			fmt.Printf("如果终端里的二维码不方便扫描，请打开图片：%s\n", absQR)
			fmt.Println("（二维码包含短期登录令牌，请勿分享；命令结束时会自动删除图片。）")
			return nil
		},
		OnStatus: func(status quark.QRStatus, message string) {
			fmt.Println(message)
		},
	}
	var account quark.AccountInfo
	var err error
	switch *qrMode {
	case "official":
		if !quark.OfficialLoginAvailable() {
			return quark.ErrOfficialLoginUnavailable
		}
		account, err = client.LoginWithOfficialQR(ctx, hooks)
	case "public":
		account, err = client.LoginWithQR(ctx, hooks)
	default:
		// auto/native use the recovered WSG account protocol directly and do
		// not launch or load any official desktop binary.
		account, err = client.LoginWithNativeQR(ctx, hooks)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("等待扫码超时（%s），请重新运行 quarkdav login", *timeout)
		}
		if errors.Is(err, context.Canceled) {
			return errors.New("登录已取消")
		}
		return err
	}
	if err := quark.SaveSessionWithNativeAuth(*sessionPath, store, account.Nickname, account.NativeAuth); err != nil {
		return fmt.Errorf("保存登录会话失败: %w", err)
	}
	printLoginSuccess(account, *sessionPath)
	return nil
}

func readOAuthCode() (string, error) {
	var value string
	var err error
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "粘贴一次性授权码或完整回调地址（输入已隐藏）: ")
		var code []byte
		code, err = term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		value = strings.TrimSpace(string(code))
	} else {
		input := bufio.NewScanner(os.Stdin)
		if input.Scan() {
			value = strings.TrimSpace(input.Text())
		}
		err = input.Err()
	}
	if err != nil || value == "" {
		return "", errors.New("未能读取 OAuth 授权码")
	}
	return value, nil
}

func runOAuthLogin(ctx context.Context, sessionPath, code string, noBrowser bool) error {
	client := quark.NewOAuthClient(quark.Options{})
	defer client.Close()
	hooks := quark.OAuthHooks{Code: code}
	if previous, err := quark.LoadSession(sessionPath); err == nil {
		hooks.Previous = previous.OAuth
	}
	if code == "" {
		hooks.OnURL = func(raw string) error {
			if !noBrowser && quark.OpenBrowser(raw) == nil {
				fmt.Println("请在浏览器中完成夸克授权。如未自动打开，请手动访问下方链接。")
			} else {
				fmt.Println("请在浏览器中打开下方链接，完成夸克授权。")
			}
			fmt.Println(raw)
			fmt.Println("授权链接仅限本人使用。按 Ctrl+C 可取消等待。")
			return nil
		}
	}
	account, err := client.LoginWithOAuth(ctx, hooks)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("OAuth 授权超时。已完成授权可运行 quarkdav login --oauth-code 并粘贴回调地址中的 code，否则请重新授权")
	case errors.Is(err, context.Canceled):
		return errors.New("登录已取消")
	case err != nil:
		return fmt.Errorf("OAuth 授权失败: %w", err)
	}
	if err := client.SaveSession(sessionPath, account.Nickname); err != nil {
		return fmt.Errorf("保存 OAuth 会话失败: %w", err)
	}
	printLoginSuccess(account, sessionPath)
	if strings.TrimSpace(os.Getenv("QUARK_COOKIE")) != "" {
		fmt.Println("提示：当前设置了 QUARK_COOKIE，后续使用 OAuth 会话前请清除此环境变量。")
	}
	return nil
}

func printLoginSuccess(account quark.AccountInfo, sessionPath string) {
	name := account.Nickname
	if name == "" {
		name = "（未返回昵称）"
	}
	fmt.Printf("登录成功，账号：%s\n登录会话已保存到 %s\n", name, sessionPath)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	options := transferFlags(fs)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "仅本机回环地址，或显式指定带认证的局域网 IP 和端口")
	sessionPath := fs.String("session", defaultSessionPath(), "登录会话路径")
	user := fs.String("user", "", "WebDAV Basic Auth 用户名（留空且仅监听回环地址时无需认证）")
	password := fs.String("password", "", "WebDAV Basic Auth 密码（也支持环境变量 QUARKDAV_PASSWORD）")
	readOnly := fs.Bool("read-only", false, "只读模式：拒绝上传、新建、改名、移动和删除")
	tempDir := fs.String("temp-dir", "", "上传暂存和视频预缓存目录（默认使用系统临时目录）")
	quiet := fs.Bool("quiet", false, "不输出 WebDAV 访问日志")
	downloadMode := fs.String("download-mode", "relay", "relay=本机中转（默认）；redirect/302 仅限显式绑定局域网 IP 的兼容用途")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: quarkdav serve [--addr 127.0.0.1:8080] [--user USER --password PASS] [--read-only] [--temp-dir DIR] [--download-mode relay|redirect]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("serve 不接受位置参数: %v", fs.Args())
	}
	if *user == "" {
		*user = os.Getenv("QUARKDAV_USER")
	}
	if *password == "" {
		*password = os.Getenv("QUARKDAV_PASSWORD")
	}
	mode, err := dav.ParseDownloadMode(*downloadMode)
	if err != nil {
		return fmt.Errorf("无效的 --download-mode %q：请使用 relay（中转）或 redirect/302（重定向）", *downloadMode)
	}
	if err := dav.ValidateListen(*addr, *user, *password, mode); err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(*addr)
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
		*addr = net.JoinHostPort(host, port)
	}

	opts, err := options()
	if err != nil {
		return err
	}
	client, nickname, fromEnv, err := loadClient(*sessionPath, opts)
	if err != nil {
		return err
	}
	defer client.Close()
	if client.IsOAuth() && mode == dav.DownloadRedirect {
		return errors.New("302 重定向需要 Cookie 登录，官方 OAuth 请使用 --download-mode relay")
	}
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = client.ValidateSession(checkCtx)
	if err == nil && nickname == "" {
		if account, accErr := client.AccountInfo(checkCtx); accErr == nil {
			nickname = account.Nickname
		}
	}
	checkCancel()
	if err != nil {
		if client.IsOAuth() {
			return oauthCheckError(err)
		}
		return fmt.Errorf("登录会话不可用: %w\n请重新运行: quarkdav login", err)
	}

	logger := log.New(os.Stderr, "", log.LstdFlags)
	if *quiet {
		logger = nil
	}
	// Serialize saves for both credential types. An environment override is
	// temporary and must never overwrite the session on disk.
	if !fromEnv {
		var saveMu sync.Mutex
		save := func() {
			saveMu.Lock()
			defer saveMu.Unlock()
			if err := client.SaveSession(*sessionPath, nickname); err != nil && logger != nil {
				logger.Printf("[auth] 保存刷新后的会话失败: %v", err)
			}
		}
		save()
		client.SetSessionOnChange(save)
	}

	davFS, err := dav.NewFileSystem(client, dav.Options{ReadOnly: *readOnly, TempDir: *tempDir})
	if err != nil {
		return err
	}
	defer davFS.Close()
	handler := dav.NewHandler(davFS, dav.ServerOptions{Username: *user, Password: *password, Logger: logger, DownloadMode: mode})
	server := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", *addr, err)
	}
	urlHost := net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	if *readOnly {
		fmt.Printf("quarkdav WebDAV 已启动（只读）: http://%s/\n", urlHost)
	} else {
		fmt.Printf("quarkdav WebDAV 已启动: http://%s/\n", urlHost)
	}
	if nickname != "" {
		fmt.Printf("夸克账号: %s\n", nickname)
	}
	if client.IsOAuth() {
		fmt.Println("官方 Skill OAuth 通道仅访问已授权文件。删除、覆盖已有文件和 302 直连请改用 Cookie 登录。")
	}
	if *user != "" {
		fmt.Printf("Basic Auth 用户名: %s（密码已隐藏）\n", *user)
	} else {
		fmt.Println("未启用 WebDAV 密码：仅本机回环地址可访问。")
	}
	if mode == dav.DownloadRedirect {
		fmt.Println("下载模式: 302 重定向（客户端直连夸克 CDN，下载流量不经过本服务）")
		fmt.Println("提示: 夸克 CDN 校验账号 Cookie；客户端需能自行携带夸克 Cookie（例如已登录夸克的浏览器），否则 CDN 会拒绝直连，此时请改用 relay 模式。")
	} else {
		fmt.Println("下载模式: 本机中转（下载流量经过本服务）")
	}
	if !*quiet {
		logger.Printf("[serve] listening on %s (read-only=%v, auth=%v)", *addr, *readOnly, *user != "")
	}
	fmt.Println("按 Ctrl+C 停止服务。")

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(listener)
	}()
	select {
	case serveErr := <-errCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return fmt.Errorf("WebDAV 服务异常退出: %w", serveErr)
		}
		return nil
	case <-signalCtx.Done():
		if logger != nil {
			logger.Println("[serve] shutting down")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
			_ = server.Close()
		}
		return nil
	}
}

func oauthCheckError(err error) error {
	if errors.Is(err, quark.ErrAuthExpired) {
		return fmt.Errorf("OAuth 会话已失效，请运行 quarkdav login --oauth 重新授权: %w", err)
	}
	return fmt.Errorf("暂时无法验证 OAuth 会话: %w", err)
}

func runWhoAmI(args []string) error {
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	sessionPath := fs.String("session", defaultSessionPath(), "登录会话路径")
	timeout := fs.Duration("timeout", 30*time.Second, "网络检查超时")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: quarkdav whoami [--session PATH] [--timeout 30s]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("whoami 不接受位置参数: %v", fs.Args())
	}
	client, nickname, fromEnv, err := loadClient(*sessionPath, quark.Options{})
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	var validateErr, accErr error
	var account quark.AccountInfo
	nativeAuth := client.NativeAuth()
	independent := nativeAuth != nil && nativeAuth.Independent
	if client.IsOAuth() {
		account, validateErr = client.AccountInfo(ctx)
	} else if independent {
		validateErr = client.ValidateNativeSession(ctx)
	} else {
		validateErr = client.ValidateSession(ctx)
	}
	if validateErr != nil {
		if client.IsOAuth() {
			return oauthCheckError(validateErr)
		}
		return fmt.Errorf("登录会话已失效: %w\n请重新运行: quarkdav login", validateErr)
	}
	if !client.IsOAuth() {
		account, accErr = client.AccountInfo(ctx)
	}
	if accErr == nil && account.Nickname != "" {
		nickname = account.Nickname
	}
	if client.IsOAuth() {
		if nickname == "" {
			fmt.Println("官方 Skill OAuth 会话有效（未返回昵称）")
		} else {
			fmt.Printf("官方 Skill OAuth 会话有效，账号：%s\n", nickname)
		}
	} else if nickname == "" {
		fmt.Println("登录会话有效（夸克账号资料接口没有返回昵称）")
	} else if independent {
		fmt.Printf("独立原生登录会话有效，账号：%s\n", nickname)
	} else {
		fmt.Printf("登录会话有效，账号：%s\n", nickname)
	}
	// Refresh the cached nickname when we loaded from a session file and the
	// profile endpoint succeeded. QUARK_COOKIE imports are not written here.
	if !fromEnv && (client.IsOAuth() || (accErr == nil && account.Nickname != "")) {
		if err := client.SaveSession(*sessionPath, nickname); err != nil {
			fmt.Fprintf(os.Stderr, "警告: 更新会话文件失败: %v\n", err)
		}
	}
	return nil
}
