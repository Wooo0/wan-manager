package openvpn

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	maxLogLines    = 300
	maxLogFileSize = 1 << 20
)

var (
	tunOpenedRe = regexp.MustCompile(`TUN/TAP device (\S+) opened`)
)

// Status 插件与连接状态（供 API / 前端展示，不含任何密钥内容）。
type Status struct {
	Enabled        bool            `json:"enabled"`
	ActiveProfile  string          `json:"active_profile,omitempty"`
	Installed      bool            `json:"installed"`
	Installing     bool            `json:"installing"`
	InstallMessage string          `json:"install_message,omitempty"`
	InstallError   string          `json:"install_error,omitempty"`
	DataDir        string          `json:"data_dir"`
	BinaryPath     string          `json:"binary_path"`
	PluginSource   string          `json:"plugin_source,omitempty"`
	OvpnUploaded   bool            `json:"ovpn_uploaded"`
	OvpnInfo       *Info           `json:"ovpn_info,omitempty"`
	AuthSaved      bool            `json:"auth_saved"`
	Running        bool            `json:"running"`
	Connected      bool            `json:"connected"`
	Device         string          `json:"device,omitempty"`
	PID            int             `json:"pid,omitempty"`
	ConnectedAt    *time.Time      `json:"connected_at,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	LogFile        string          `json:"log_file,omitempty"`
	Logs           []string        `json:"logs"`
	Profiles       []ProfileStatus `json:"profiles"`
}

// Manager 管理 OpenVPN 插件安装与客户端进程生命周期。
type Manager struct {
	mu sync.Mutex

	cfg               Config
	proc              *exec.Cmd
	waitCh            chan struct{}
	stopCh            chan struct{}
	gen               int
	wantRunning       bool
	running           bool
	connected         bool
	activeProfile     string // 当前进程/运行态所属的配置项 ID
	dev               string
	pid               int
	connectedAt       time.Time
	lastErr           string
	activeFingerprint string

	installing bool
	installErr string
	installMsg string

	logMu   sync.Mutex
	logRing []string
}

// NewManager 创建 OpenVPN 管理器（不启动任何进程，不内嵌二进制）。
func NewManager() *Manager {
	return &Manager{}
}

func (m *Manager) setLastErrLocked(err error) {
	if err != nil {
		m.lastErr = err.Error()
	}
}

// resolveProfile 解析当前要运行的配置项：显式 ActiveProfile；为空时兼容旧版单文件模式（legacy）。
func resolveProfile(cfg Config) (id, dir string) {
	id = strings.TrimSpace(cfg.ActiveProfile)
	if id == "" {
		id = LegacyProfileID
	}
	return id, ProfileDir(cfg.DataDirResolved(), id)
}

// Apply 应用配置：启用时按需启动/重启当前选中配置项的 OpenVPN 进程，关闭时停止进程。
// 若 ovpn/账号密码/二进制未变化且同一配置项的进程在运行则不重启（热重载无感）。
func (m *Manager) Apply(cfg Config) error {
	cfg.Normalize()
	m.mu.Lock()
	defer m.mu.Unlock()

	m.cfg = cfg
	if !cfg.Enabled {
		m.wantRunning = false
		m.stopLocked()
		m.lastErr = ""
		return nil
	}
	m.wantRunning = true

	id, dir := resolveProfile(cfg)
	if id != LegacyProfileID {
		if !IsValidProfileID(id) || !ProfileExists(cfg.DataDirResolved(), id) {
			m.stopLocked()
			m.lastErr = "选中的 OpenVPN 配置项不存在或已被删除"
			return errors.New(m.lastErr)
		}
	}

	fp, err := m.fingerprintLocked(cfg, id, dir)
	if err != nil {
		m.stopLocked()
		m.lastErr = err.Error()
		return err
	}
	if m.running && fp == m.activeFingerprint && m.activeProfile == id {
		return nil
	}
	m.stopLocked()
	if err := m.startProcessLocked(); err != nil {
		m.lastErr = err.Error()
		return err
	}
	m.activeFingerprint = fp
	return nil
}

// Stop 停止 OpenVPN 进程（禁用插件或程序退出时调用）。
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.wantRunning = false
	m.stopLocked()
}

// fingerprintLocked 计算影响某配置项进程运行的配置指纹（配置项 ID、ovpn/账号密码、二进制路径与大小）。
// 必须在持有 m.mu 时调用。
func (m *Manager) fingerprintLocked(cfg Config, id, dir string) (string, error) {
	if !BinaryInstalled(cfg) {
		return "", fmt.Errorf("OpenVPN 插件尚未安装（请在面板点击「安装插件」下载）")
	}
	ovpn, err := ReadOvpn(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("尚未上传 .ovpn 配置文件")
		}
		return "", fmt.Errorf("读取 .ovpn 配置失败: %w", err)
	}
	info := ParseInfo(ovpn)
	authSaved := HasAuth(dir)
	if info.HasUserPass && !authSaved && !info.InlineAuth {
		return "", fmt.Errorf(".ovpn 启用了 auth-user-pass，请填写并保存 OpenVPN 用户名密码")
	}
	h := sha256.New()
	h.Write([]byte(cfg.BinaryPathResolved()))
	h.Write([]byte{0})
	h.Write([]byte(id))
	h.Write([]byte{0})
	h.Write([]byte(ovpn))
	h.Write([]byte{0})
	if authSaved {
		if b, err := os.ReadFile(AuthPath(dir)); err == nil {
			h.Write(b)
		}
	}
	if fi, err := os.Stat(cfg.BinaryPathResolved()); err == nil {
		h.Write([]byte(fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// prepareRuntimeLocked 读取配置项的 .ovpn、校验账号密码并生成运行时配置。
func (m *Manager) prepareRuntimeLocked(cfg Config, dir string) (string, error) {
	if err := EnsureDataDir(dir); err != nil {
		return "", err
	}
	ovpn, err := ReadOvpn(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("尚未上传 .ovpn 配置文件")
		}
		return "", fmt.Errorf("读取 .ovpn 配置失败: %w", err)
	}
	info := ParseInfo(ovpn)
	authSaved := HasAuth(dir)
	if info.HasUserPass && !authSaved && !info.InlineAuth {
		return "", fmt.Errorf(".ovpn 启用了 auth-user-pass，请填写并保存 OpenVPN 用户名密码")
	}
	authPath := ""
	if authSaved {
		authPath = AuthPath(dir)
	}
	runtimeConf, err := GenerateRuntimeConfig(ovpn, authPath)
	if err != nil {
		return "", err
	}
	runtimePath := RuntimePath(dir)
	if err := writeFileAtomic(runtimePath, []byte(runtimeConf), 0o600); err != nil {
		return "", fmt.Errorf("写入运行时配置失败: %w", err)
	}
	return runtimePath, nil
}

// startProcessLocked 启动当前配置项的 OpenVPN 进程并启动日志读取与退出监控协程。
// 必须持有 m.mu；失败时返回错误且不改变运行状态。
func (m *Manager) startProcessLocked() error {
	cfg := m.cfg
	cfg.Normalize()
	if !BinaryInstalled(cfg) {
		return fmt.Errorf("OpenVPN 插件尚未安装（请在面板点击「安装插件」下载）")
	}
	id, dir := resolveProfile(cfg)
	runtimePath, err := m.prepareRuntimeLocked(cfg, dir)
	if err != nil {
		return err
	}
	rotateLogIfNeeded(dir)

	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("创建日志管道失败: %w", err)
	}
	cmd := exec.Command(cfg.BinaryPathResolved(), "--config", runtimePath)
	cmd.Dir = dir
	cmd.Env = pluginEnv(cfg)
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return fmt.Errorf("启动 OpenVPN 失败: %w", err)
	}
	pw.Close()

	m.gen++
	thisGen := m.gen
	stopCh := make(chan struct{})
	waitCh := make(chan struct{})
	m.stopCh = stopCh
	m.waitCh = waitCh
	m.proc = cmd
	m.running = true
	m.connected = false
	m.activeProfile = id
	m.dev = ""
	m.pid = cmd.Process.Pid
	m.connectedAt = time.Time{}
	m.lastErr = ""

	go m.readOutput(pr, thisGen, dir)
	go m.waitProcess(cmd, thisGen, stopCh, waitCh)
	log.Printf("OpenVPN 进程已启动 (pid %d, profile %s, config %s)", m.pid, id, runtimePath)
	return nil
}

// stopLocked 终止当前进程并使旧的监控/重连协程失效。必须持有 m.mu。
func (m *Manager) stopLocked() {
	m.gen++
	if m.stopCh != nil {
		close(m.stopCh)
		m.stopCh = nil
	}
	if m.proc != nil {
		cmd := m.proc
		waitCh := m.waitCh
		_ = terminateProcess(cmd.Process)
		if waitCh != nil {
			select {
			case <-waitCh:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				select {
				case <-waitCh:
				case <-time.After(time.Second):
				}
			}
		}
		log.Printf("OpenVPN 进程已停止 (pid %d)", cmd.Process.Pid)
	}
	m.proc = nil
	m.waitCh = nil
	m.running = false
	m.connected = false
	m.activeProfile = ""
	m.dev = ""
	m.pid = 0
	m.connectedAt = time.Time{}
	m.activeFingerprint = ""
}

// waitProcess 等待进程退出，并负责异常退出后的自动重连（指数退避）。
func (m *Manager) waitProcess(cmd *exec.Cmd, gen int, stopCh, waitCh chan struct{}) {
	err := cmd.Wait()
	close(waitCh)

	m.mu.Lock()
	if gen != m.gen {
		m.mu.Unlock()
		return
	}
	if m.proc == cmd {
		m.proc = nil
	}
	m.waitCh = nil
	m.running = false
	m.connected = false
	m.dev = ""
	m.pid = 0
	if m.lastErr == "" {
		if err != nil {
			if errors.Is(err, exec.ErrWaitDelay) {
				m.lastErr = "OpenVPN 进程已退出"
			} else {
				m.lastErr = fmt.Sprintf("OpenVPN 进程异常退出: %v", err)
			}
		} else {
			m.lastErr = "OpenVPN 进程已退出"
		}
	}
	shouldRestart := m.wantRunning && m.cfg.Enabled
	m.mu.Unlock()
	if !shouldRestart {
		return
	}

	backoff := 3 * time.Second
	for {
		select {
		case <-stopCh:
			return
		case <-time.After(backoff):
		}
		m.mu.Lock()
		if gen != m.gen || !m.wantRunning || !m.cfg.Enabled {
			m.mu.Unlock()
			return
		}
		if err := m.startProcessLocked(); err != nil {
			m.lastErr = err.Error()
			m.mu.Unlock()
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		m.mu.Unlock()
		return
	}
}

// readOutput 逐行读取 OpenVPN 输出：写入环形日志与日志文件，并解析连接状态。
func (m *Manager) readOutput(r io.ReadCloser, gen int, dataDir string) {
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		m.appendLog(line, dataDir)
		m.consumeLine(line, gen)
	}
}

func (m *Manager) appendLog(line, dataDir string) {
	m.logMu.Lock()
	m.logRing = append(m.logRing, line)
	if len(m.logRing) > maxLogLines {
		m.logRing = append([]string(nil), m.logRing[len(m.logRing)-maxLogLines:]...)
	}
	// 写入日志文件（追加，失败不影响运行）
	if dataDir != "" {
		if f, err := os.OpenFile(LogPath(dataDir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	m.logMu.Unlock()
}

func (m *Manager) consumeLine(line string, gen int) {
	lower := strings.ToLower(line)
	m.mu.Lock()
	defer m.mu.Unlock()
	if gen != m.gen || !m.running {
		return
	}
	if match := tunOpenedRe.FindStringSubmatch(line); len(match) == 2 {
		m.dev = match[1]
	}
	switch {
	case strings.Contains(line, "Initialization Sequence Completed"):
		if !m.running {
			return
		}
		m.connected = true
		m.connectedAt = time.Now()
		m.lastErr = ""
		if m.dev == "" {
			// 兜底：某些版本日志顺序不同，尝试从 /sys 或 ip 推断由路由层处理
		}
	case strings.Contains(line, "AUTH_FAILED"):
		m.lastErr = "认证失败 (AUTH_FAILED)"
	case strings.Contains(lower, "options error"):
		m.lastErr = truncateLine(line)
	case strings.Contains(line, "Exiting due to fatal error") || strings.Contains(line, "Cannot open TUN/TAP dev"):
		m.lastErr = truncateLine(line)
	case strings.Contains(lower, "tls key negotiation failed") || strings.Contains(lower, "tls handshake failed"):
		m.lastErr = truncateLine(line)
	}
}

func truncateLine(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		return s[:300]
	}
	return s
}

func rotateLogIfNeeded(dataDir string) {
	path := LogPath(dataDir)
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxLogFileSize {
		_ = os.Rename(path, path+".1")
	}
}

// Connection 返回当前连接状态与 tun 设备名（供路由层配置默认路由/NAT）。
func (m *Manager) Connection() (connected bool, dev string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected, m.dev
}

// Running 返回进程是否在运行。
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

// InstallPlugin 下载并安装 OpenVPN 插件二进制（同步执行，供 API 手动触发）。
func (m *Manager) InstallPlugin(ctx context.Context, cfg Config) (string, error) {
	cfg.Normalize()
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return "", fmt.Errorf("插件正在安装中，请稍候")
	}
	m.installing = true
	m.installErr = ""
	m.installMsg = "准备下载"
	m.mu.Unlock()

	path, err := InstallPlugin(ctx, cfg, func(msg string) {
		m.mu.Lock()
		m.installMsg = msg
		m.mu.Unlock()
	})

	m.mu.Lock()
	m.installing = false
	if err != nil {
		m.installErr = err.Error()
		m.installMsg = ""
	} else {
		m.installMsg = "安装完成"
	}
	m.mu.Unlock()
	return path, err
}

// IsInstalling 返回插件是否正在下载安装。
func (m *Manager) IsInstalling() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installing
}

// Status 返回当前状态快照（含所有配置项状态与最近日志）。
func (m *Manager) Status(cfg Config, logLines int) Status {
	cfg.Normalize()
	dataDir := cfg.DataDirResolved()

	m.mu.Lock()
	installing := m.installing
	installMsg := m.installMsg
	installErr := m.installErr
	runProfile := m.activeProfile
	running := m.running
	connected := m.connected
	dev := m.dev
	pid := m.pid
	connectedAt := m.connectedAt
	lastErr := m.lastErr
	m.mu.Unlock()

	// 当前目标配置项：启用时优先取 ActiveProfile，为空兼容旧版单文件（legacy）；未启用时无活动配置项
	activeID := ""
	if cfg.Enabled {
		activeID = strings.TrimSpace(cfg.ActiveProfile)
		if activeID == "" {
			activeID = LegacyProfileID
		}
	}

	metas := ListProfiles(dataDir)
	profiles := make([]ProfileStatus, 0, len(metas))
	for _, meta := range metas {
		dir := ProfileDir(dataDir, meta.ID)
		ps := ProfileStatus{
			ID:              meta.ID,
			Name:            meta.Name,
			Source:          meta.Source,
			ConnectionIndex: meta.ConnectionIndex,
			LogFile:         LogPath(dir),
		}
		if b, err := os.ReadFile(OvpnPath(dir)); err == nil {
			info := ParseInfo(string(b))
			ps.OvpnUploaded = true
			ps.OvpnInfo = &info
		}
		ps.AuthSaved = HasAuth(dir)
		ps.Active = activeID != "" && activeID == meta.ID

		if runProfile != "" && runProfile == meta.ID {
			ps.Running = running
			ps.Connected = connected
			ps.Device = dev
			ps.PID = pid
			if connected && !connectedAt.IsZero() {
				t := connectedAt
				ps.ConnectedAt = &t
			}
			if !connected {
				ps.LastError = lastErr
			}
		} else if ps.Active && lastErr != "" && !connected && runProfile != meta.ID {
			// 启动失败或配置项丢失时，把管理器的最近错误归属到当前选中的配置项
			ps.LastError = lastErr
		}
		profiles = append(profiles, ps)
	}

	var top *ProfileStatus
	if activeID != "" {
		for i := range profiles {
			if profiles[i].ID == activeID {
				top = &profiles[i]
				break
			}
		}
	}
	if top == nil {
		for i := range profiles {
			if profiles[i].ID == LegacyProfileID {
				top = &profiles[i]
				break
			}
		}
	}
	if top == nil && len(profiles) > 0 {
		top = &profiles[0]
	}

	st := Status{
		Enabled:        cfg.Enabled,
		ActiveProfile:  strings.TrimSpace(cfg.ActiveProfile),
		Installing:     installing,
		InstallMessage: installMsg,
		InstallError:   installErr,
		DataDir:        dataDir,
		BinaryPath:     cfg.BinaryPathResolved(),
		PluginSource:   PluginSource(cfg),
		LogFile:        LogPath(dataDir),
		Profiles:       profiles,
	}
	if top != nil {
		st.OvpnUploaded = top.OvpnUploaded
		st.OvpnInfo = top.OvpnInfo
		st.AuthSaved = top.AuthSaved
		st.Running = top.Running
		st.Connected = top.Connected
		st.Device = top.Device
		st.PID = top.PID
		st.ConnectedAt = top.ConnectedAt
		if top.LogFile != "" {
			st.LogFile = top.LogFile
		}
		if !top.Connected {
			st.LastError = top.LastError
		}
	}
	if !st.Connected && st.LastError == "" && lastErr != "" {
		st.LastError = lastErr
	}

	st.Installed = BinaryInstalled(cfg)
	st.Enabled = cfg.Enabled
	m.logMu.Lock()
	ring := m.logRing
	if logLines <= 0 || logLines > len(ring) {
		logLines = len(ring)
	}
	if logLines > 0 {
		st.Logs = append([]string(nil), ring[len(ring)-logLines:]...)
	} else {
		st.Logs = []string{}
	}
	m.logMu.Unlock()
	return st
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// DataDirForConfig 便捷返回配置解析后的数据目录（供路由层生成 dnsmasq 配置等使用）。
func DataDirForConfig(cfg Config) string { return cfg.DataDirResolved() }

// RuntimeConfPath 便捷返回运行时配置路径。
func RuntimeConfPath(cfg Config) string { return RuntimePath(cfg.DataDirResolved()) }

// LogFilePath 便捷返回日志文件路径。
func LogFilePath(cfg Config) string { return LogPath(cfg.DataDirResolved()) }
