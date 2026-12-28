package tui

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

type settings struct {
	hosts                []string
	host                 int
	port, user, password string
}

func defaultSettings() settings {
	s := settings{hosts: []string{"127.0.0.1"}, port: "8080", user: os.Getenv("QUARKDAV_USER"), password: os.Getenv("QUARKDAV_PASSWORD")}
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		if n, ok := addr.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			s.hosts = append(s.hosts, n.IP.String())
		}
	}
	return s
}

type server struct {
	*http.Server
	fs *dav.FileSystem
	meter
	active atomic.Int64

	playlistMu sync.Mutex
	playlists  map[string]playlist
	stopped    bool
}
type serverStopped struct{ server *server }

func (s *server) Close() error {
	s.playlistMu.Lock()
	s.stopped = true
	// Windows players can briefly hold a playlist without delete sharing.
	// Bound the wait across all lists and recheck ownership on each pass.
	var err error
	for attempt := 0; len(s.playlists) > 0; attempt++ {
		for key, p := range s.playlists {
			if removeErr := removeOwnedFile(p.name, p.info); removeErr == nil {
				delete(s.playlists, key)
			} else if runtime.GOOS != "windows" || attempt == 4 {
				err = errors.Join(err, removeErr)
				delete(s.playlists, key)
			}
		}
		if len(s.playlists) > 0 {
			time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
		}
	}
	s.playlists = nil
	s.playlistMu.Unlock()
	err = errors.Join(err, s.Server.Close())
	if s.fs != nil {
		err = errors.Join(err, s.fs.Close())
	}
	return err
}

func (s *server) url(path string) string {
	return (&url.URL{Scheme: "http", Host: s.Addr, Path: path}).String()
}

type streamWriter struct {
	http.ResponseWriter
	s *server
}

func (w streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w streamWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.s.bytes.Add(int64(n))
	return n, err
}

func startServer(c *quark.Client, cfg settings) (*server, tea.Cmd, error) {
	n, err := strconv.Atoi(cfg.port)
	if err != nil || n < 0 || n > 65535 {
		return nil, nil, errors.New("请输入 1 到 65535 的端口，或输入 0 自动选择")
	}
	addr := net.JoinHostPort(cfg.hosts[cfg.host], strconv.Itoa(n))
	if err := dav.ValidateListen(addr, cfg.user, cfg.password, dav.DownloadRelay); err != nil {
		return nil, nil, err
	}
	fs, err := dav.NewFileSystem(c, dav.Options{ReadOnly: true})
	if err != nil {
		return nil, nil, errors.New("无法创建 WebDAV 文件系统")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		fs.Close()
		return nil, nil, errors.New("监听失败，请检查地址或换一个端口")
	}
	s := &server{fs: fs, Server: &http.Server{Addr: listener.Addr().String(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}}
	h := dav.NewHandler(fs, dav.ServerOptions{Username: cfg.user, Password: cfg.password, DownloadMode: dav.DownloadRelay})
	s.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			s.active.Add(1)
			defer s.active.Add(-1)
			w = streamWriter{w, s}
		}
		h.ServeHTTP(w, r)
	})
	return s, func() tea.Msg {
		_ = s.Serve(listener)
		return serverStopped{s}
	}, nil
}

func (m *model) stopService() error {
	err := m.server.Close()
	m.server = nil
	if err != nil {
		m.say("停止 WebDAV 时出错，"+reason(err), true)
	} else {
		m.say("已停止 WebDAV", false)
	}
	return err
}

func (m *model) serviceKey(key string) tea.Cmd {
	if m.server != nil {
		switch key {
		case "c":
			return copyURL(m.server.url("/"))
		case "enter":
			return m.goTo(players)
		case "s":
			m.stopService()
		}
		return nil
	}
	cfg := &m.settings
	switch key {
	case "esc":
		if m.playAfterStart != "" {
			return m.goTo(files)
		}
	case "h", "left", "right":
		if len(cfg.hosts) == 1 {
			cfg.hosts = defaultSettings().hosts
			if len(cfg.hosts) == 1 {
				m.say("未检测到局域网 IPv4 地址，请连接网络后重试", true)
				return nil
			}
		}
		d := 1
		if key == "left" {
			d = -1
		}
		cfg.host = (cfg.host + d + len(cfg.hosts)) % len(cfg.hosts)
		m.say("", false)
	case "t":
		return m.edit(port, cfg.port)
	case "u":
		return m.edit(username, cfg.user)
	case "p":
		return m.edit(password, "")
	case "enter":
		if m.playAfterStart != "" {
			item, ok := m.browser.selected()
			if !ok || item.FID != m.playAfterStart || m.browser.loading != nil {
				m.goTo(files)
				m.say("目录已变化，请重新选择播放文件", true)
				return nil
			}
		}
		s, cmd, err := startServer(m.client, *cfg)
		if err != nil {
			m.say(err.Error(), true)
			return nil
		}
		m.server = s
		if m.playAfterStart != "" {
			m.goTo(files)
			return tea.Batch(cmd, m.fileKey("p"))
		}
		m.page = players
		m.say("服务已启动 · 保持终端打开即可播放", false)
		return cmd
	}
	return nil
}
