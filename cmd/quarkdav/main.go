package main

import (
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
  quarkdav login   [选项]    使用夸克 App 扫码登录，或导入已有 Cookie
  quarkdav serve   [选项]    启动本地 WebDAV 服务
  quarkdav whoami  [选项]    检查已保存的登录会话
  quarkdav version           显示版本

运行 "quarkdav <子命令> -h" 查看各子命令选项。
`)
}

func transferFlags(fs *flag.FlagSet) func() (quark.Options, error) {
	size := fs.Int("segment-mib", 4, "下载分段大小，单位 MiB（1–32）")
	disable := fs.Bool("no-prefetch", false, "关闭下载预取和 Infuse 滚动缓存")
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
	return p
}

func loadCookieStore(sessionPath string) (*quark.CookieStore, string, *quark.NativeAuth, error) {
	if raw := strings.TrimSpace(os.Getenv("QUARK_COOKIE")); raw != "" {
		store := quark.NewCookieStore(raw)
		if store.Header() == "" {
			return nil, "", nil, errors.New("环境变量 QUARK_COOKIE 中没有可解析的 Cookie")
		}
		return store, "", nil, nil
	}
	sess, err := quark.LoadSession(sessionPath)
	if err != nil {
		return nil, "", nil, err
	}
	return quark.NewCookieStore(sess.Cookie), sess.Nickname, sess.NativeAuth, nil
}

func runLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	sessionPath := fs.String("session", defaultSessionPath(), "登录会话保存路径")
	cookie := fs.String("cookie", "", "直接导入浏览器 Cookie 请求头（也支持环境变量 QUARK_COOKIE）")
	timeout := fs.Duration("timeout", 5*time.Minute, "等待扫码登录的最长时间")
	qrOut := fs.String("qr-out", "", "二维码 PNG 保存路径（默认保存到会话目录下的 login-qr.png）")
	defaultQRMode := strings.TrimSpace(os.Getenv("QUARKDAV_QR_MODE"))
	if defaultQRMode == "" {
		defaultQRMode = "auto"
	}
	qrMode := fs.String("qr-mode", defaultQRMode, "扫码登录实现：auto/native 独立 WSG 协议（不启动客户端），official 官方客户端桥，public 旧公开 CAS")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法: quarkdav login [--session PATH] [--cookie RAW] [--timeout 5m] [--qr-out PATH] [--qr-mode auto|native|official|public]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	*qrMode = strings.ToLower(strings.TrimSpace(*qrMode))
	switch *qrMode {
	case "auto", "native", "official", "public":
	default:
		return fmt.Errorf("不支持的 --qr-mode %q（可选 auto、native、official 或 public）", *qrMode)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("login 不接受位置参数: %v", fs.Args())
	}
	rawCookie := strings.TrimSpace(*cookie)
	if rawCookie == "" {
		rawCookie = strings.TrimSpace(os.Getenv("QUARK_COOKIE"))
	}

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, *timeout)
	defer cancel()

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
	store, nickname, nativeAuth, err := loadCookieStore(*sessionPath)
	if err != nil {
		return err
	}
	fromEnv := strings.TrimSpace(os.Getenv("QUARK_COOKIE")) != ""
	opts.NativeAuth = nativeAuth
	client := quark.NewClient(store, opts)
	defer client.Close()
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = client.ValidateSession(checkCtx)
	if err == nil && nickname == "" {
		if account, accErr := client.AccountInfo(checkCtx); accErr == nil {
			nickname = account.Nickname
		}
	}
	checkCancel()
	if err != nil {
		return fmt.Errorf("登录会话不可用: %w\n请重新运行: quarkdav login", err)
	}

	logger := log.New(os.Stderr, "", log.LstdFlags)
	if *quiet {
		logger = nil
	}
	// Validation or the profile lookup may have rotated cookies. Persist them
	// before serving when the session came from the session file. A temporary
	// QUARK_COOKIE environment override is never written to disk.
	if !fromEnv {
		if err := quark.SaveSessionWithNativeAuth(*sessionPath, store, nickname, nativeAuth); err != nil && logger != nil {
			logger.Printf("[auth] 保存校验后的会话失败: %v", err)
		}
	}
	// Persist cookie rotations (especially __puus) back to the session file.
	// Serialize saves because responses can rotate cookies concurrently.
	if !fromEnv {
		var saveMu sync.Mutex
		store.SetOnChange(func() {
			saveMu.Lock()
			defer saveMu.Unlock()
			if err := quark.SaveSessionWithNativeAuth(*sessionPath, store, nickname, nativeAuth); err != nil && logger != nil {
				logger.Printf("[auth] 保存刷新后的会话失败: %v", err)
			}
		})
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
	store, nickname, nativeAuth, err := loadCookieStore(*sessionPath)
	if err != nil {
		return err
	}
	client := quark.NewClient(store, quark.Options{NativeAuth: nativeAuth})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	var validateErr error
	independent := nativeAuth != nil && nativeAuth.Independent
	if independent {
		validateErr = client.ValidateNativeSession(ctx)
	} else {
		validateErr = client.ValidateSession(ctx)
	}
	if validateErr != nil {
		return fmt.Errorf("登录会话已失效: %w\n请重新运行: quarkdav login", validateErr)
	}
	account, accErr := client.AccountInfo(ctx)
	if accErr == nil && account.Nickname != "" {
		nickname = account.Nickname
	}
	if nickname == "" {
		fmt.Println("登录会话有效（夸克账号资料接口没有返回昵称）")
	} else if independent {
		fmt.Printf("独立原生登录会话有效，账号：%s\n", nickname)
	} else {
		fmt.Printf("登录会话有效，账号：%s\n", nickname)
	}
	// Refresh the cached nickname when we loaded from a session file and the
	// profile endpoint succeeded. QUARK_COOKIE imports are not written here.
	if accErr == nil && account.Nickname != "" && strings.TrimSpace(os.Getenv("QUARK_COOKIE")) == "" {
		if err := quark.SaveSessionWithNativeAuth(*sessionPath, store, nickname, nativeAuth); err != nil {
			fmt.Fprintf(os.Stderr, "警告: 更新会话文件失败: %v\n", err)
		}
	}
	return nil
}
