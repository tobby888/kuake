package dav

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// ValidateListen applies the same listener policy before either UI opens a
// socket. Named hosts other than localhost are deliberately never resolved.
func ValidateListen(addr, user, password string, mode DownloadMode) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("请指定监听地址和端口，例如 127.0.0.1:8080")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return errors.New("监听端口须为 0 到 65535 之间的整数")
	}
	if mode != DownloadRelay && mode != DownloadRedirect {
		return errors.New("下载模式仅支持 relay 或 redirect")
	}
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	local := strings.EqualFold(host, "localhost") || ip.IsLoopback()
	if ip.Zone() != "" || (!local && !ip.IsPrivate()) {
		return errors.New("只允许监听本机或指定的内网 IP，请勿使用通配地址、域名或公网地址")
	}
	if local && mode == DownloadRedirect {
		return errors.New("本机不支持 302 重定向，请使用 relay 中转模式")
	}
	if !local || user != "" || password != "" {
		if strings.TrimSpace(user) == "" || strings.TrimSpace(password) == "" {
			return errors.New("请同时设置 WebDAV 用户名和密码，只有本机监听时可以同时留空")
		}
		if strings.Contains(user, ":") {
			return errors.New("WebDAV 用户名不能包含冒号")
		}
	}
	return nil
}

// Check the actual TCP peer before authentication or any upstream operation.
// Headers supplied by the client cannot override the transport address.
func withPrivatePeers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		ip := peer.Addr().Unmap()
		if err != nil || (!ip.IsLoopback() && !ip.IsPrivate()) {
			http.Error(w, "local or private network only", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
