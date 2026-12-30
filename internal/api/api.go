package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Wooo0/wan-manager/internal/collector"
	"github.com/Wooo0/wan-manager/internal/config"
	"github.com/Wooo0/wan-manager/internal/dpi"
	"github.com/Wooo0/wan-manager/internal/routing"
	"github.com/Wooo0/wan-manager/internal/rules"
	"github.com/Wooo0/wan-manager/internal/web"
)

// APIHandler API 处理器
type APIHandler struct {
	wanCollector    *collector.WANCollector
	clientCollector *collector.ClientCollector
	routingManager  *routing.Manager
	version         string
	routingCfgPath  string // 路由配置文件路径，用于持久化
	configPath      string // 主配置文件路径（首次初始化时写入 username/password）
	enableLogin     bool   // 账号密码登录总开关
	token           string // 静态 API 访问 token（备用通道）；为空则跳过
	username        string // 账号密码登录（enableLogin 且两者同时配置才生效）
	password        string
	sessionTTL      time.Duration
	sessions        map[string]time.Time // 会话 token -> 过期时间（内存态，重启失效）
	sessionsMu      sync.Mutex
	apiKeys         []config.APIKeyConfig // 专用 API 密钥（可按来源 IP 限制、默认只读）
	apiKeysMu       sync.RWMutex
}

// SummaryResponse 汇总响应
type SummaryResponse struct {
	WANS     []collector.WANStats   `json:"wans"`
	Clients  []collector.ClientInfo `json:"clients"`
	Routing  *RoutingStatus         `json:"routing,omitempty"`
	UpdateAt time.Time              `json:"update_at"`
}

// RoutingStatus 路由状态
type RoutingStatus struct {
	Enabled bool                   `json:"enabled"`
	Active  bool                   `json:"active"`
	Config  *routing.RoutingConfig `json:"config,omitempty"`
}

// reloadAndSave 执行 Reload 并持久化到配置文件
func (h *APIHandler) reloadAndSave(cfg *routing.RoutingConfig) error {
	if err := h.routingManager.Reload(cfg); err != nil {
		return err
	}
	if h.routingCfgPath != "" {
		if err := routing.SaveRoutingConfig(h.routingCfgPath, cfg); err != nil {
			log.Printf("保存路由配置失败: %v", err)
		}
	}
	return nil
}

// NewAPIHandler 创建 API 处理器
func NewAPIHandler(wc *collector.WANCollector, cc *collector.ClientCollector, rm *routing.Manager, version string, routingCfgPath string, configPath string, enableLogin bool, token string, username string, password string, sessionTTL int, apiKeys ...config.APIKeyConfig) *APIHandler {
	if sessionTTL <= 0 {
		sessionTTL = 86400 // 默认 24 小时
	}
	return &APIHandler{
		wanCollector:    wc,
		clientCollector: cc,
		routingManager:  rm,
		version:         version,
		routingCfgPath:  routingCfgPath,
		configPath:      configPath,
		enableLogin:     enableLogin,
		token:           token,
		username:        username,
		password:        password,
		sessionTTL:      time.Duration(sessionTTL) * time.Second,
		sessions:        make(map[string]time.Time),
		apiKeys:         apiKeys,
	}
}

// loginConfigured 账号密码登录是否已配置完整（开关打开且账号密码齐备）。
func (h *APIHandler) loginConfigured() bool {
	return h.enableLogin && h.username != "" && h.password != ""
}

// authEnabled 是否配置了任意一种鉴权。
func (h *APIHandler) authEnabled() bool {
	return h.token != "" || h.loginConfigured() || len(h.activeAPIKeys()) > 0
}

// activeAPIKeys 返回 token 非空的专用密钥。
func (h *APIHandler) activeAPIKeys() []config.APIKeyConfig {
	h.apiKeysMu.RLock()
	defer h.apiKeysMu.RUnlock()
	keys := make([]config.APIKeyConfig, 0, len(h.apiKeys))
	for _, k := range h.apiKeys {
		if strings.TrimSpace(k.Token) != "" {
			keys = append(keys, k)
		}
	}
	return keys
}

// setAPIKeys 替换内存中的专用密钥列表（管理接口保存配置后调用）。
func (h *APIHandler) setAPIKeys(keys []config.APIKeyConfig) {
	h.apiKeysMu.Lock()
	h.apiKeys = keys
	h.apiKeysMu.Unlock()
}

// needsSetup 是否处于"未初始化"状态：账号密码登录开启、但任何凭据都没配置，
// 需要引导首次设置。enable_login=false（用户显式关闭登录）时不引导。
func (h *APIHandler) needsSetup() bool {
	return h.enableLogin && h.token == "" && h.username == "" && h.password == "" && len(h.activeAPIKeys()) == 0
}

// authMode 返回当前鉴权模式（供前端决定弹登录框还是输 token）。
func (h *APIHandler) authMode() string {
	if h.loginConfigured() {
		return "login"
	}
	return "token"
}

// issueSession 签发一个会话 token 并登记过期时间。
func (h *APIHandler) issueSession() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	sess := hex.EncodeToString(buf)
	h.sessionsMu.Lock()
	h.sessions[sess] = time.Now().Add(h.sessionTTL)
	h.sessionsMu.Unlock()
	return sess, nil
}

// isValidSession 校验会话 token 是否有效且未过期。
func (h *APIHandler) isValidSession(t string) bool {
	if t == "" || !h.loginConfigured() {
		return false
	}
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	exp, ok := h.sessions[t]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(h.sessions, t)
		return false
	}
	return true
}

// extractCredential 从请求提取凭据：Authorization: Bearer / X-Wan-Manager-Token / query token（SSE）。
func extractCredential(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if v := r.Header.Get("X-Wan-Manager-Token"); v != "" {
		return v
	}
	return r.URL.Query().Get("token")
}

// matchAPIKey 用常量时间比较查找匹配的专用密钥。
func (h *APIHandler) matchAPIKey(provided string) (config.APIKeyConfig, bool) {
	if provided == "" {
		return config.APIKeyConfig{}, false
	}
	for _, k := range h.activeAPIKeys() {
		if subtle.ConstantTimeCompare([]byte(provided), []byte(strings.TrimSpace(k.Token))) == 1 {
			return k, true
		}
	}
	return config.APIKeyConfig{}, false
}

// clientIP 取请求来源 IP（TCP 对端，不信任可伪造的转发头）。
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// apiKeyIPAllowed 校验来源 IP 是否在密钥的 allow_ip 列表内（单 IP 或 CIDR，逗号分隔；空=不限）。
func apiKeyIPAllowed(key config.APIKeyConfig, ip string) bool {
	allow := strings.TrimSpace(key.AllowIP)
	if allow == "" {
		return true
	}
	addr := net.ParseIP(ip)
	if addr == nil {
		return false
	}
	for _, item := range strings.Split(allow, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			if _, cidr, err := net.ParseCIDR(item); err == nil && cidr.Contains(addr) {
				return true
			}
			continue
		}
		if allowed := net.ParseIP(item); allowed != nil && allowed.Equal(addr) {
			return true
		}
	}
	return false
}

// apiKeysSummary 安全设置页展示用（不回显密钥本身）。
func (h *APIHandler) apiKeysSummary() []map[string]interface{} {
	keys := h.activeAPIKeys()
	out := make([]map[string]interface{}, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]interface{}{
			"name":       k.Name,
			"allow_ip":   k.AllowIP,
			"read_write": k.ReadWrite,
		})
	}
	return out
}

// generateAPIKeyToken 生成 32 字节随机密钥（64 位十六进制）。
func generateAPIKeyToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// validateAllowIP 校验 allow_ip 字段：逗号分隔的单 IP 或 CIDR；留空合法（不限来源）。
// 返回规范化后的字符串（去空白、单空格分隔）与第一个非法项的报错。
func validateAllowIP(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	parts := make([]string, 0, 4)
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			if _, _, err := net.ParseCIDR(item); err != nil {
				return "", fmt.Errorf("allow_ip 中的网段无效: %s", item)
			}
		} else if net.ParseIP(item) == nil {
			return "", fmt.Errorf("allow_ip 中的 IP 无效: %s", item)
		}
		parts = append(parts, item)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return strings.Join(parts, ","), nil
}

// authMiddleware 鉴权守卫：
//   - 未初始化（无任何凭据）→ 业务接口返回 403 needs_setup，引导前端进入首次设置页；
//   - 已配置任意鉴权 → 校验静态 token 或会话 token，否则 401；
//   - 未配置任何鉴权 → 放行（向后兼容，仅建议内网开发环境）。
func (h *APIHandler) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.needsSetup() {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"message":     "系统尚未初始化，请先设置管理员账号密码",
				"needs_setup": true,
			})
			return
		}
		if !h.authEnabled() {
			next(w, r)
			return
		}
		provided := extractCredential(r)
		if h.token != "" && provided == h.token {
			next(w, r)
			return
		}
		if key, ok := h.matchAPIKey(provided); ok {
			if !apiKeyIPAllowed(key, clientIP(r)) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"message": "来源 IP 不在该密钥的允许列表内",
					"code":    "ip_not_allowed",
				})
				return
			}
			if !key.ReadWrite && r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"message": "该密钥为只读密钥，仅允许 GET/HEAD",
					"code":    "read_only_key",
				})
				return
			}
			next(w, r)
			return
		}
		if h.isValidSession(provided) {
			next(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"message":       "未授权：请登录或提供有效的访问凭据",
			"auth_required": true,
			"auth_mode":     h.authMode(),
		})
	}
}

// handleLogin 账号密码登录：校验后签发会话 token。
func (h *APIHandler) handleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !h.enableLogin {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{"message": "账号密码登录已关闭（config.toml 的 [server] enable_login = false），请使用静态 token 或检查配置"})
		return
	}
	if h.username == "" || h.password == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "未启用账号密码登录（需在 config.toml 配置 [server] username/password）"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请求格式错误"})
		return
	}
	if req.Username != h.username || req.Password != h.password {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"message":   "用户名或密码错误",
			"auth_mode": "login",
		})
		return
	}
	// 签发会话 token（32 字节随机 hex）
	sess, err := h.issueSession()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "签发会话失败"})
		return
	}
	log.Printf("登录成功: %s", h.username)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":    "登录成功",
		"token":      sess,
		"expires_in": int(h.sessionTTL.Seconds()),
	})
}

// handleSetupStatus 返回是否需要首次初始化。
func (h *APIHandler) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"needs_setup": h.needsSetup(),
		"version":     h.version,
	})
}

// handleSetup 首次初始化：设置管理员账号密码并持久化到 config.toml，随后自动登录。
// 仅在未初始化状态可用；一旦设置完成即锁定。
func (h *APIHandler) handleSetup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !h.needsSetup() {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"message": "系统已完成初始化，如需修改请编辑 config.toml 或直接使用现有凭据",
		})
		return
	}
	var req struct {
		Username        string `json:"username"`
		Password        string `json:"password"`
		ConfirmPassword string `json:"confirm_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请求格式错误"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 2 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "用户名至少 2 个字符"})
		return
	}
	if len(req.Password) < 6 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "密码至少 6 个字符"})
		return
	}
	if req.Password != req.ConfirmPassword {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "两次输入的密码不一致"})
		return
	}

	// 持久化到主配置（重新加载避免覆盖其它字段）
	cfg, err := config.Load(h.configPath)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "读取配置失败: " + err.Error()})
		return
	}
	cfg.Server.Username = req.Username
	cfg.Server.Password = req.Password
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "保存配置失败: " + err.Error()})
		return
	}
	// 更新内存态并签发会话（自动登录）
	h.username = req.Username
	h.password = req.Password
	sess, err := h.issueSession()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "签发会话失败"})
		return
	}
	log.Printf("首次初始化完成，管理员账号已创建: %s", h.username)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":    "初始化成功",
		"token":      sess,
		"expires_in": int(h.sessionTTL.Seconds()),
	})
}

// handleSecurity 账号与安全设置（需已登录）：
//   - GET：返回 enable_login / username / has_token / session_ttl（token 不回显明文）
//   - POST：可提交 enable_login / username / password(+confirm_password) / token 的任意组合，
//     持久化到 config.toml 并同步更新内存态；改密码后当前会话保持有效，下次登录用新密码。
func (h *APIHandler) handleSecurity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodGet:
		json.NewEncoder(w).Encode(map[string]interface{}{
			"enable_login": h.enableLogin,
			"username":     h.username,
			"has_token":    h.token != "",
			"session_ttl":  int(h.sessionTTL.Seconds()),
			"api_keys":     h.apiKeysSummary(),
		})
		return
	case http.MethodPost:
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		EnableLogin     *bool   `json:"enable_login"`
		Username        string  `json:"username"`
		Password        string  `json:"password"`
		ConfirmPassword string  `json:"confirm_password"`
		Token           *string `json:"token"` // 非空=设置；配合 clear_token 清除
		ClearToken      bool    `json:"clear_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请求格式错误"})
		return
	}

	cfg, err := config.Load(h.configPath)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "读取配置失败: " + err.Error()})
		return
	}

	changed := false
	if req.EnableLogin != nil {
		cfg.Server.EnableLogin = *req.EnableLogin
		h.enableLogin = *req.EnableLogin
		changed = true
	}
	if req.Username != "" {
		cfg.Server.Username = strings.TrimSpace(req.Username)
		h.username = cfg.Server.Username
		changed = true
	}
	if req.Password != "" {
		if req.Password != req.ConfirmPassword {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "两次输入的密码不一致"})
			return
		}
		if len(req.Password) < 6 {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "密码至少 6 个字符"})
			return
		}
		cfg.Server.Password = req.Password
		h.password = req.Password
		changed = true
	}
	if req.Token != nil {
		cfg.Server.Token = strings.TrimSpace(*req.Token)
		h.token = cfg.Server.Token
		changed = true
	} else if req.ClearToken {
		cfg.Server.Token = ""
		h.token = ""
		changed = true
	}

	if !changed {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "没有需要保存的变更"})
		return
	}
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "保存配置失败: " + err.Error()})
		return
	}
	log.Printf("安全设置已更新（enable_login=%v, username=%q, has_token=%v）", h.enableLogin, h.username, h.token != "")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":      "安全设置已保存",
		"enable_login": h.enableLogin,
		"username":     h.username,
		"has_token":    h.token != "",
	})
}

// handleSecurityAPIKeys 管理专用 API 密钥（列表 / 新建）。
// GET 只返回摘要；POST 创建并仅本次返回明文密钥（写入 config.toml 的 [[server.api_keys]]，立即生效）。
func (h *APIHandler) handleSecurityAPIKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch r.Method {
	case http.MethodGet:
		json.NewEncoder(w).Encode(map[string]interface{}{"api_keys": h.apiKeysSummary()})
		return
	case http.MethodPost:
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Name      string `json:"name"`
		AllowIP   string `json:"allow_ip"`
		ReadWrite bool   `json:"read_write"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请求格式错误"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请填写密钥名称"})
		return
	}
	if len(name) > 40 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "密钥名称最多 40 个字符"})
		return
	}
	allowIP, err := validateAllowIP(req.AllowIP)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	cfg, err := config.Load(h.configPath)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "读取配置失败: " + err.Error()})
		return
	}
	for _, k := range cfg.Server.APIKeys {
		if strings.EqualFold(strings.TrimSpace(k.Name), name) {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "密钥名称已存在: " + name})
			return
		}
	}
	token, err := generateAPIKeyToken()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "生成密钥失败"})
		return
	}
	cfg.Server.APIKeys = append(cfg.Server.APIKeys, config.APIKeyConfig{
		Name:      name,
		Token:     token,
		AllowIP:   allowIP,
		ReadWrite: req.ReadWrite,
	})
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "保存配置失败: " + err.Error()})
		return
	}
	h.setAPIKeys(cfg.Server.APIKeys)
	log.Printf("已创建 API 密钥 %q（allow_ip=%q, read_write=%v）", name, allowIP, req.ReadWrite)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "API 密钥已创建",
		"api_key": map[string]interface{}{
			"name":       name,
			"allow_ip":   allowIP,
			"read_write": req.ReadWrite,
			"token":      token, // 仅创建时返回一次
		},
	})
}

// handleSecurityAPIKeyItem 删除专用 API 密钥：DELETE /api/v1/security/api-keys/{name}。
func (h *APIHandler) handleSecurityAPIKeyItem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.URL.Path[len("/api/v1/security/api-keys/"):])
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "缺少密钥名称"})
		return
	}
	cfg, err := config.Load(h.configPath)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "读取配置失败: " + err.Error()})
		return
	}
	kept := make([]config.APIKeyConfig, 0, len(cfg.Server.APIKeys))
	found := false
	for _, k := range cfg.Server.APIKeys {
		if strings.EqualFold(strings.TrimSpace(k.Name), name) {
			found = true
			continue
		}
		kept = append(kept, k)
	}
	if !found {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "未找到密钥: " + name})
		return
	}
	cfg.Server.APIKeys = kept
	if err := config.SaveConfig(h.configPath, cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "保存配置失败: " + err.Error()})
		return
	}
	h.setAPIKeys(cfg.Server.APIKeys)
	log.Printf("已删除 API 密钥 %q", name)
	json.NewEncoder(w).Encode(map[string]interface{}{"message": "API 密钥已删除"})
}

// RegisterRoutes 注册路由
func (h *APIHandler) RegisterRoutes(mux *http.ServeMux) {
	// Web 界面（无需鉴权，凭据校验在 API 层）
	mux.HandleFunc("/", h.handleRoot)

	// 免鉴权接口
	mux.HandleFunc("/api/v1/version", h.handleVersion)
	mux.HandleFunc("/api/v1/health", h.handleHealth)
	mux.HandleFunc("/api/v1/auth/login", h.handleLogin)
	mux.HandleFunc("/api/v1/setup/status", h.handleSetupStatus)
	mux.HandleFunc("/api/v1/setup", h.handleSetup)

	// API 接口（未配置任何鉴权时全部放行）
	mux.HandleFunc("/api/v1/summary", h.authMiddleware(h.handleSummary))
	mux.HandleFunc("/api/v1/wan", h.authMiddleware(h.handleWAN))
	mux.HandleFunc("/api/v1/clients", h.authMiddleware(h.handleClients))
	mux.HandleFunc("/api/v1/routing", h.authMiddleware(h.handleRouting))
	mux.HandleFunc("/api/v1/routing/hits", h.authMiddleware(h.handleRoutingHits))
	mux.HandleFunc("/api/v1/apps/catalog", h.authMiddleware(h.handleAppCatalog))
	mux.HandleFunc("/api/v1/dpi/flows", h.authMiddleware(h.handleDPIFlows))
	// isp/logo 是运营商 SVG 图标，前端用 <img> 标签加载，无法携带鉴权 header，故豁免鉴权（与 version/health 同类）
	mux.HandleFunc("/api/v1/isp/logo", h.handleISPLogo)
	mux.HandleFunc("/api/v1/game-library", h.authMiddleware(h.handleGameLibrary))
	mux.HandleFunc("/api/v1/game-library/update", h.authMiddleware(h.handleGameLibraryUpdate))
	mux.HandleFunc("/api/v1/proxy-nodes", h.authMiddleware(h.handleProxyNodes))
	mux.HandleFunc("/api/v1/static-routes", h.authMiddleware(h.handleStaticRoutes))
	mux.HandleFunc("/api/v1/openvpn", h.authMiddleware(h.handleOpenVPN))
	mux.HandleFunc("/api/v1/openvpn/install", h.authMiddleware(h.handleOpenVPNInstall))
	mux.HandleFunc("/api/v1/openvpn/ovpn", h.authMiddleware(h.handleOpenVPNOvpn))
	mux.HandleFunc("/api/v1/openvpn/profiles", h.authMiddleware(h.handleOpenVPNProfiles))
	mux.HandleFunc("/api/v1/openvpn/profiles/", h.authMiddleware(h.handleOpenVPNProfileItem))
	mux.HandleFunc("/api/v1/security", h.authMiddleware(h.handleSecurity))
	mux.HandleFunc("/api/v1/security/api-keys", h.authMiddleware(h.handleSecurityAPIKeys))
	mux.HandleFunc("/api/v1/security/api-keys/", h.authMiddleware(h.handleSecurityAPIKeyItem))
	mux.HandleFunc("/api/v1/events", h.authMiddleware(h.handleEvents))
	mux.HandleFunc("/api/v1/wan/latency", h.authMiddleware(h.handleWANLatency))
}

// handleVersion 返回版本信息
func (h *APIHandler) handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{
		"version": h.version,
	})
}

// handleProxyNodes 代理节点固定选路：GET 返回配置与最近同步结果，POST 手动触发一次同步。
func (h *APIHandler) handleProxyNodes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由管理器未初始化"})
		return
	}

	switch r.Method {
	case "GET":
		cfg := h.routingManager.GetConfigCopy()
		json.NewEncoder(w).Encode(map[string]interface{}{
			"enabled":       cfg.Proxy.Enabled,
			"config_path":   cfg.Proxy.ConfigPath,
			"wan":           cfg.Proxy.WAN,
			"sync_interval": cfg.Proxy.SyncInterval,
			"result":        h.routingManager.GetProxyResult(),
		})
	case "POST":
		result := h.routingManager.SyncProxyNodesNow()
		json.NewEncoder(w).Encode(map[string]interface{}{"result": result})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// staticRouteView 自定义静态路由 + 当前是否已成功下发到系统。
type staticRouteView struct {
	routing.StaticRoute
	Applied bool `json:"applied"`
}

// handleStaticRoutes 静态路由管理：
//   - GET：返回系统静态路由（只读）、自定义静态路由（含是否已生效）与 WAN 设备名参考
//   - POST / PUT?name=原名称 / DELETE?name=名称：自定义静态路由增改删（持久化到 routing.toml 并立即下发）
func (h *APIHandler) handleStaticRoutes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由管理器未初始化"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.handleGetStaticRoutes(w)
	case http.MethodPost:
		h.handleSaveStaticRoute(w, r, false)
	case http.MethodPut:
		h.handleSaveStaticRoute(w, r, true)
	case http.MethodDelete:
		h.handleDeleteStaticRoute(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *APIHandler) handleGetStaticRoutes(w http.ResponseWriter) {
	cfg := h.routingManager.GetConfigCopy()
	appliedKeys := make(map[string]bool)
	for _, ar := range h.routingManager.AppliedStaticRoutes() {
		appliedKeys[routing.StaticRouteKey(ar.Target, ar.Via, ar.Dev)] = true
	}

	custom := make([]staticRouteView, 0, len(cfg.StaticRoutes))
	customKeys := make(map[string]bool, len(cfg.StaticRoutes))
	for _, sr := range cfg.StaticRoutes {
		key := routing.StaticRouteKey(sr.Target, sr.Via, sr.Dev)
		customKeys[key] = true
		custom = append(custom, staticRouteView{
			StaticRoute: sr,
			Applied:     sr.Enabled && appliedKeys[key],
		})
	}

	allSystem := routing.ListSystemStaticRoutes()
	system := make([]routing.SystemStaticRoute, 0, len(allSystem))
	for _, sr := range allSystem {
		// 本工具下发的自定义路由已在自定义列表展示，系统列表中不重复出现
		if customKeys[routing.StaticRouteKey(sr.Target, sr.Via, sr.Dev)] {
			continue
		}
		system = append(system, sr)
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"system":         system,
		"custom":         custom,
		"wan_interfaces": h.routingManager.WANInterfaces(),
	})
}

func (h *APIHandler) handleSaveStaticRoute(w http.ResponseWriter, r *http.Request, update bool) {
	var route routing.StaticRoute
	if err := json.NewDecoder(r.Body).Decode(&route); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "请求参数格式错误"})
		return
	}
	if err := routing.NormalizeStaticRoute(&route); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由配置未初始化"})
		return
	}

	if update {
		originalName := strings.TrimSpace(r.URL.Query().Get("name"))
		if originalName == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "缺少原路由名称"})
			return
		}
		idx := -1
		for i, existing := range cfg.StaticRoutes {
			if existing.Name == originalName {
				idx = i
				break
			}
		}
		if idx < 0 {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "静态路由不存在"})
			return
		}
		for i, existing := range cfg.StaticRoutes {
			if i != idx && existing.Name == route.Name {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"message": "同名静态路由已存在: " + route.Name})
				return
			}
		}
		cfg.StaticRoutes[idx] = route
	} else {
		for _, existing := range cfg.StaticRoutes {
			if existing.Name == route.Name {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"message": "同名静态路由已存在: " + route.Name})
				return
			}
		}
		cfg.StaticRoutes = append(cfg.StaticRoutes, route)
	}

	if err := h.reloadAndSave(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "保存静态路由失败: " + err.Error()})
		return
	}

	applied := false
	key := routing.StaticRouteKey(route.Target, route.Via, route.Dev)
	for _, ar := range h.routingManager.AppliedStaticRoutes() {
		if routing.StaticRouteKey(ar.Target, ar.Via, ar.Dev) == key {
			applied = true
			break
		}
	}
	msg := "静态路由已添加"
	if update {
		msg = "静态路由已更新"
	}
	if route.Enabled && !applied {
		msg += "（已保存，但下发到系统失败，请检查网关/出接口或查看日志）"
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message": msg,
		"route":   route,
		"applied": applied,
	})
}

func (h *APIHandler) handleDeleteStaticRoute(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由名称不能为空"})
		return
	}
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由配置未初始化"})
		return
	}
	idx := -1
	for i, existing := range cfg.StaticRoutes {
		if existing.Name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "静态路由不存在"})
		return
	}
	cfg.StaticRoutes = append(cfg.StaticRoutes[:idx], cfg.StaticRoutes[idx+1:]...)
	if err := h.reloadAndSave(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "删除静态路由失败: " + err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"message": "静态路由已删除"})
}

// handleRoot 根路径返回 Web 管理界面
func (h *APIHandler) handleRoot(w http.ResponseWriter, r *http.Request) {
	// 只处理精确匹配的根路径
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	// 如果请求 JSON，返回 API 信息
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"name":    "wan-manager",
			"version": h.version,
			"endpoints": []string{
				"/api/v1/health",
				"/api/v1/summary",
				"/api/v1/wan",
				"/api/v1/clients",
				"/api/v1/routing",
				"/api/v1/static-routes",
				"/api/v1/openvpn",
			},
		})
		return
	}

	// 返回 Web 界面
	html, err := web.IndexHTML()
	if err != nil {
		http.Error(w, "加载页面失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(html)
}

func (h *APIHandler) handleSummary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	resp := SummaryResponse{
		WANS:     h.wanCollector.GetStats(),
		Clients:  h.clientCollector.GetClients(),
		UpdateAt: time.Now(),
	}

	// 添加路由状态
	if h.routingManager != nil {
		resp.Routing = &RoutingStatus{
			Enabled: h.routingManager.GetConfig().Enabled,
			Active:  h.routingManager.IsActive(),
		}
	}

	json.NewEncoder(w).Encode(resp)
}

func (h *APIHandler) handleWAN(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(h.wanCollector.GetStats())
}

func (h *APIHandler) handleClients(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(h.clientCollector.GetClients())
}

func (h *APIHandler) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"time":   time.Now(),
	})
}

// handleRoutingHits 返回每条分流规则的命中统计（包数/字节数）。
func (h *APIHandler) handleRoutingHits(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由管理器未初始化"})
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"hits": h.routingManager.ReadRuleHits(),
		"time": time.Now(),
	})
}

// handleRouting 处理路由相关请求
func (h *APIHandler) handleRouting(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	switch r.Method {
	case "GET":
		h.handleGetRouting(w, r)
	case "POST":
		h.handlePostRouting(w, r)
	case "PUT":
		h.handlePutRouting(w, r)
	case "DELETE":
		h.handleDeleteRouting(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleGetRouting 获取路由配置和状态
func (h *APIHandler) handleGetRouting(w http.ResponseWriter, r *http.Request) {
	result := map[string]interface{}{
		"enabled":     false,
		"active":      false,
		"isp_enabled": false,
	}

	mwan3Config, err := routing.LoadMWAN3Config("")
	if err == nil && len(mwan3Config.Interfaces) > 0 {
		result["mwan3_enabled"] = true
		result["mwan3"] = mwan3Config

		wan1Name, wan1Weight, wan2Name, wan2Weight := routing.GetWAN1WAN2Ratio(mwan3Config)
		result["balance_ratio"] = map[string]interface{}{
			"wan1":      wan1Weight,
			"wan2":      wan2Weight,
			"wan1_name": wan1Name,
			"wan2_name": wan2Name,
			"display":   fmt.Sprintf("%s : %s = %d : %d", wan1Name, wan2Name, wan1Weight, wan2Weight),
		}

		// 同时返回解析后的自定义规则（用于兼容）
		ipRules := routing.ParseIPRulesFromMWAN3(mwan3Config)
		result["custom_rules"] = ipRules
	} else {
		result["mwan3_enabled"] = false
		result["mwan3_rules"] = []interface{}{}
	}

	// 源设备(MAC) -> WAN 转发规则：优先从 mwan3 的 device 段解析，
	// 回落到 iptables MAC 链 / xq3 / miwifi 等独立配置
	deviceRules := routing.LoadDeviceWANRulesFromMWAN3(mwan3Config)
	if len(deviceRules) == 0 {
		deviceRules = routing.LoadDeviceWANRules()
	}
	result["device_rules"] = deviceRules
	result["device_policy_options"] = routing.DeviceRulePolicyOptions()

	// WAN 口列表（供前端运营商未匹配出口下拉使用）：
	// 只列真正参与策略路由分流的 WAN（config.toml 的 [[wan]] 定义），
	// 避免把 wan6/wan6_2 等 IPv6 逻辑接口也列进来（它们不参与 IPv4 分流）。
	wans := []string{}
	if h.routingManager != nil {
		wans = h.routingManager.WANList()
	}
	if len(wans) == 0 && mwan3Config != nil {
		for _, iface := range mwan3Config.Interfaces {
			wans = append(wans, iface.Name)
		}
	}
	result["wan_list"] = wans

	if h.routingManager != nil {
		// 返回配置深拷贝，避免直接修改管理器持有的共享 config 指针
		// （无锁并发读写，与 Reload/其他读取构成 data race）。
		cfgCopy := h.routingManager.GetConfigCopy()
		result["enabled"] = cfgCopy.Enabled
		result["active"] = h.routingManager.IsActive()
		result["isp_enabled"] = cfgCopy.ISP.Enabled
		result["isp_unmatched"] = cfgCopy.ISP.Unmatched
		result["wan_health"] = h.routingManager.GetWANHealth()
		result["conflicts"] = routing.CheckRuleConflicts(cfgCopy.Rules)

		// 运营商 IP 段可视化：count 取已合并进配置的段数，source 取启动时记录的来源（remote/local/empty）
		ispSegments := map[string]interface{}{}
		for _, op := range []string{"telecom", "unicom", "mobile"} {
			count := 0
			switch op {
			case "telecom":
				count = len(cfgCopy.ISP.Telecom)
			case "unicom":
				count = len(cfgCopy.ISP.Unicom)
			case "mobile":
				count = len(cfgCopy.ISP.Mobile)
			}
			ispSegments[op] = map[string]interface{}{
				"count":  count,
				"source": h.routingManager.GetISPDataSource(op),
			}
		}
		result["isp_segments"] = ispSegments

		if cfgCopy.MWAN3Config == nil && mwan3Config != nil {
			cfgCopy.MWAN3Config = mwan3Config
		}
		result["config"] = cfgCopy
	}

	json.NewEncoder(w).Encode(result)
}

// handlePostRouting 添加路由规则或切换策略路由开关
func (h *APIHandler) handlePostRouting(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "路由管理器未初始化",
		})
		return
	}

	// 先解析为通用 map，判断是开关切换还是添加规则
	var raw map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "请求参数格式错误",
		})
		return
	}

	// 运营商分流开关 / 未匹配出口设置（isp_enabled 与 isp_unmatched 可单独或同时提交）
	ispVal, hasISP := raw["isp_enabled"]
	unmatchedVal, hasUnmatched := raw["isp_unmatched"]
	if hasISP || hasUnmatched {
		cfg := h.routingManager.GetConfigCopy()
		if hasISP {
			enabled, ok := ispVal.(bool)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "isp_enabled 参数必须是布尔值",
				})
				return
			}
			cfg.ISP.Enabled = enabled
		}
		if hasUnmatched {
			u, ok := unmatchedVal.(string)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "isp_unmatched 参数必须是字符串",
				})
				return
			}
			cfg.ISP.Unmatched = u
		}
		if err := h.reloadAndSave(cfg); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{
				"message": "运营商分流设置失败: " + err.Error(),
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"message":       "运营商分流设置已保存",
			"isp_enabled":   cfg.ISP.Enabled,
			"isp_unmatched": cfg.ISP.Unmatched,
		})
		return
	}

	// 代理节点选路设置（proxy_enabled / proxy_wan / proxy_config_path 可单独或同时提交）
	proxyVal, hasProxy := raw["proxy_enabled"]
	proxyWANVal, hasProxyWAN := raw["proxy_wan"]
	proxyPathVal, hasProxyPath := raw["proxy_config_path"]
	if hasProxy || hasProxyWAN || hasProxyPath {
		cfg := h.routingManager.GetConfigCopy()
		if hasProxy {
			enabled, ok := proxyVal.(bool)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "proxy_enabled 参数必须是布尔值",
				})
				return
			}
			cfg.Proxy.Enabled = enabled
		}
		if hasProxyWAN {
			wan, ok := proxyWANVal.(string)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "proxy_wan 参数必须是字符串",
				})
				return
			}
			cfg.Proxy.WAN = wan
		}
		if hasProxyPath {
			p, ok := proxyPathVal.(string)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "proxy_config_path 参数必须是字符串",
				})
				return
			}
			cfg.Proxy.ConfigPath = p
		}
		if err := h.reloadAndSave(cfg); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{
				"message": "代理节点选路设置失败: " + err.Error(),
			})
			return
		}
		// 设置变更后立即同步一次，让节点 IP 尽快生效（未启用路由时仅缓存解析结果）
		if cfg.Proxy.Enabled {
			h.routingManager.SyncProxyNodesNow()
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"message":           "代理节点选路设置已保存",
			"proxy_enabled":     cfg.Proxy.Enabled,
			"proxy_wan":         cfg.Proxy.WAN,
			"proxy_config_path": cfg.Proxy.ConfigPath,
		})
		return
	}

	// 如果有 enabled 字段但没有 name 字段，说明是开关切换
	if enabledVal, hasEnabled := raw["enabled"]; hasEnabled {
		if _, hasName := raw["name"]; !hasName {
			enabled, ok := enabledVal.(bool)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "enabled 参数必须是布尔值",
				})
				return
			}

			cfg := h.routingManager.GetConfigCopy()
			cfg.Enabled = enabled

			if err := h.reloadAndSave(cfg); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				json.NewEncoder(w).Encode(map[string]string{
					"message": "切换失败: " + err.Error(),
				})
				return
			}

			msg := "策略路由已关闭"
			if enabled {
				msg = "策略路由已启用"
			}
			json.NewEncoder(w).Encode(map[string]interface{}{
				"message":       msg,
				"enabled":       enabled,
				"isp_enabled":   cfg.ISP.Enabled,
				"isp_unmatched": cfg.ISP.Unmatched,
			})
			return
		}
	}

	// 否则按添加规则处理，从 raw map 构造 Rule
	rule := routing.Rule{Enabled: true}
	if v, ok := raw["name"].(string); ok {
		rule.Name = v
	}
	if v, ok := raw["wan"].(string); ok {
		rule.WAN = v
	}
	if v, ok := raw["backup_wan"].(string); ok {
		rule.BackupWAN = v
	}
	if v, ok := raw["type"].(string); ok {
		rule.Type = v
	}
	if ips, ok := raw["ips"].([]interface{}); ok {
		for _, ip := range ips {
			if s, ok := ip.(string); ok {
				rule.IPs = append(rule.IPs, s)
			}
		}
	}
	if apps, ok := raw["apps"].([]interface{}); ok {
		for _, app := range apps {
			if s, ok := app.(string); ok {
				rule.Apps = append(rule.Apps, s)
			}
		}
	}
	if v, ok := raw["game"].(string); ok {
		rule.Game = v
	}
	if domains, ok := raw["domains"].([]interface{}); ok {
		for _, d := range domains {
			if s, ok := d.(string); ok {
				rule.Domains = append(rule.Domains, s)
			}
		}
	}

	if rule.Name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "规则名称不能为空",
		})
		return
	}

	// 游戏规则：必须指定 .rules 文件且目录中存在，否则建出空 ipset 无意义
	if rule.Type == "game" {
		if rule.Game == "" {
			rule.Game = rule.Name
		}
		if err := h.validateGameRule(rule.Game); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
	}

	cfg := h.routingManager.GetConfigCopy()
	cfg.Rules = append(cfg.Rules, rule)

	if err := h.reloadAndSave(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "添加规则失败: " + err.Error(),
		})
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":  "规则添加成功",
		"rule":     rule,
		"warnings": routing.CheckRuleConflicts(cfg.Rules),
	})
}

// handlePutRouting 更新路由规则
func (h *APIHandler) handlePutRouting(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "路由管理器未初始化",
		})
		return
	}

	name := r.URL.Query().Get("name")
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "规则名称不能为空",
		})
		return
	}

	var updatedRule routing.Rule
	if err := json.NewDecoder(r.Body).Decode(&updatedRule); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "请求参数格式错误",
		})
		return
	}

	// 游戏规则：校验 .rules 文件存在
	if updatedRule.Type == "game" {
		if updatedRule.Game == "" {
			updatedRule.Game = updatedRule.Name
		}
		if err := h.validateGameRule(updatedRule.Game); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
	}

	cfg := h.routingManager.GetConfigCopy()
	found := false
	for i, rule := range cfg.Rules {
		if rule.Name == name {
			cfg.Rules[i] = updatedRule
			found = true
			break
		}
	}

	if !found {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "规则不存在",
		})
		return
	}

	if err := h.reloadAndSave(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "更新规则失败: " + err.Error(),
		})
		return
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":  "规则更新成功",
		"rule":     updatedRule,
		"warnings": routing.CheckRuleConflicts(cfg.Rules),
	})
}

// handleDeleteRouting 删除路由规则
func (h *APIHandler) handleDeleteRouting(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "路由管理器未初始化",
		})
		return
	}

	name := r.URL.Query().Get("name")
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "规则名称不能为空",
		})
		return
	}

	cfg := h.routingManager.GetConfigCopy()
	found := false
	for i, rule := range cfg.Rules {
		if rule.Name == name {
			cfg.Rules = append(cfg.Rules[:i], cfg.Rules[i+1:]...)
			found = true
			break
		}
	}

	if !found {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "规则不存在",
		})
		return
	}

	if err := h.reloadAndSave(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "删除规则失败: " + err.Error(),
		})
		return
	}

	json.NewEncoder(w).Encode(map[string]string{
		"message": "规则删除成功",
	})
}

// validateGameRule 校验游戏规则引用的 .rules 文件是否存在于游戏目录。
func (h *APIHandler) validateGameRule(gameKey string) error {
	dir := h.routingManager.GameRulesDir()
	if dir == "" {
		return fmt.Errorf("未配置游戏规则目录（game_rules_dir）")
	}
	if _, err := os.Stat(filepath.Join(dir, gameKey+".rules")); err != nil {
		return fmt.Errorf("未找到 %s.rules，请将规则文件放入 %s 目录后重试", gameKey, dir)
	}
	return nil
}

// handleGameLibrary 列出游戏规则目录下所有可用的 .rules 文件（只读）。
// 游戏的分配/启用走统一的 /api/v1/routing（Rule.Type="game"）。
// 该接口仅用于规则弹窗中的下拉选择器。
func (h *APIHandler) handleGameLibrary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if h.routingManager == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"rules_dir": "", "games": []interface{}{}})
		return
	}

	dir := h.routingManager.GameRulesDir()
	lib := []map[string]interface{}{}
	if dir != "" {
		if files, err := rules.ParseDir(dir); err == nil {
			keys := make([]string, 0, len(files))
			for k := range files {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				rf := files[k]
				lib = append(lib, map[string]interface{}{
					"name":       k,
					"title":      rf.Title,
					"subtitle":   rf.Subtitle,
					"source":     rf.Source,
					"cidr_count": len(rf.CIDRs),
					"warnings":   rf.Warnings,
				})
			}
		}
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"rules_dir": dir,
		"games":     lib,
	})
}

// handleGameLibraryUpdate 从 Git（FQrabbit/SSTap-Rule）拉取最新游戏规则库，
// 覆盖写入当前游戏目录。供 Web 面板「从 Git 更新」按钮调用。
func (h *APIHandler) handleGameLibraryUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.routingManager == nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "路由管理器未初始化"})
		return
	}

	dir := h.routingManager.GameRulesDir()
	if dir == "" {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": "未配置游戏规则目录（game_rules_dir）"})
		return
	}

	res, err := rules.UpdateFromGit(dir)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "从 Git 更新失败: " + err.Error(),
		})
		return
	}

	msg := fmt.Sprintf("已从 Git 更新 %d 个游戏规则（分支 %s）", res.Count, res.Branch)
	if len(res.Errors) > 0 {
		msg += fmt.Sprintf("，%d 个文件处理失败", len(res.Errors))
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message": msg,
		"result":  res,
	})
}

// handleAppCatalog 获取应用目录
func (h *APIHandler) handleAppCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	categories := make(map[string][]dpi.ApplicationInfo)
	for _, app := range dpi.AppCatalog {
		categories[app.Category] = append(categories[app.Category], app)
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"apps":       dpi.AppCatalog,
		"categories": categories,
	})
}

// handleDPIFlows 获取 DPI 识别的流列表
func (h *APIHandler) handleDPIFlows(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if h.routingManager == nil || h.routingManager.GetDPIDetector() == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{
			"enabled": false,
			"flows":   []dpi.FlowInfo{},
		})
		return
	}

	detector := h.routingManager.GetDPIDetector()
	flows := detector.GetAllFlows()

	json.NewEncoder(w).Encode(map[string]interface{}{
		"enabled": true,
		"total":   len(flows),
		"flows":   flows,
	})
}

// handleISPLogo 返回运营商 SVG logo
func (h *APIHandler) handleISPLogo(w http.ResponseWriter, r *http.Request) {
	isp := r.URL.Query().Get("isp")
	if isp == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "缺少 isp 参数",
		})
		return
	}

	svg := web.GetISPSVG(isp)
	if svg == "" {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "未找到该运营商的 logo",
		})
		return
	}

	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write([]byte(svg))
}

// WanSpeedItem SSE wan_speed 单条数据（高频，仅速度/流量）
type WanSpeedItem struct {
	Name      string    `json:"name"`
	RxSpeed   float64   `json:"rx_speed"`
	TxSpeed   float64   `json:"tx_speed"`
	RxBytes   uint64    `json:"rx_bytes"`
	TxBytes   uint64    `json:"tx_bytes"`
	RxHistory []float64 `json:"rx_history"`
	TxHistory []float64 `json:"tx_history"`
}

// WanStatusItem SSE wan_status 单条数据（状态变化时推送）
type WanStatusItem struct {
	Name      string                    `json:"name"`
	Interface string                    `json:"interface"`
	Connected bool                      `json:"connected"`
	IPv4      string                    `json:"ipv4,omitempty"`
	IPv6      string                    `json:"ipv6,omitempty"`
	DNS       string                    `json:"dns,omitempty"`
	ISP       *collector.ISPInfo        `json:"isp,omitempty"`
	Latencies []collector.LatencyResult `json:"latencies,omitempty"`
}

// handleEvents SSE 实时事件推送
// 两个信道：
//
//	wan_speed  — 每秒推送速度/流量/曲线数据
//	wan_status — 仅在 WAN 连接状态变化时推送完整网络状态
func (h *APIHandler) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE 不支持", http.StatusInternalServerError)
		return
	}

	speedTicker := time.NewTicker(1 * time.Second)
	defer speedTicker.Stop()

	// 订阅连接状态变化通知
	statusCh := h.wanCollector.SubscribeStatusChanges()

	ctx := r.Context()

	// 首次连接推送一次完整状态
	h.pushInitialStatus(w, flusher)

	for {
		select {
		case <-ctx.Done():
			h.wanCollector.UnsubscribeStatusChanges(statusCh)
			return
		case <-speedTicker.C:
			h.pushSpeedEvent(w, flusher)
		case changes := <-statusCh:
			h.pushStatusEvent(w, flusher, changes)
		}
	}
}

// pushInitialStatus 首次连接时推送所有 WAN 的完整状态
func (h *APIHandler) pushInitialStatus(w http.ResponseWriter, flusher http.Flusher) {
	stats := h.wanCollector.GetStats()
	items := make([]WanStatusItem, len(stats))
	for i, s := range stats {
		items[i] = WanStatusItem{
			Name:      s.Name,
			Interface: s.Interface,
			Connected: s.Connected,
			IPv4:      s.IPv4,
			IPv6:      s.IPv6,
			DNS:       s.DNS,
		}
		if s.ISP != nil {
			items[i].ISP = &collector.ISPInfo{
				ISP:     s.ISP.ISP,
				Country: s.ISP.Country,
				Region:  s.ISP.Region,
				City:    s.ISP.City,
				IP:      s.ISP.IP,
			}
		}
	}
	h.writeSSEEvent(w, flusher, "wan_status", items)
}

// pushSpeedEvent 推送速度事件
func (h *APIHandler) pushSpeedEvent(w http.ResponseWriter, flusher http.Flusher) {
	stats := h.wanCollector.GetStats()
	items := make([]WanSpeedItem, len(stats))
	for i, s := range stats {
		items[i] = WanSpeedItem{
			Name:      s.Name,
			RxSpeed:   s.RxSpeed,
			TxSpeed:   s.TxSpeed,
			RxBytes:   s.RxBytes,
			TxBytes:   s.TxBytes,
			RxHistory: s.RxHistory,
			TxHistory: s.TxHistory,
		}
	}
	h.writeSSEEvent(w, flusher, "wan_speed", items)
}

// pushStatusEvent 推送状态变化事件
func (h *APIHandler) pushStatusEvent(w http.ResponseWriter, flusher http.Flusher, names []string) {
	stats := h.wanCollector.GetStats()
	statMap := make(map[string]collector.WANStats, len(stats))
	for _, s := range stats {
		statMap[s.Name] = s
	}

	items := make([]WanStatusItem, 0, len(names))
	for _, name := range names {
		s, ok := statMap[name]
		if !ok {
			continue
		}
		item := WanStatusItem{
			Name:      s.Name,
			Interface: s.Interface,
			Connected: s.Connected,
			IPv4:      s.IPv4,
			IPv6:      s.IPv6,
			DNS:       s.DNS,
		}
		if s.ISP != nil {
			item.ISP = &collector.ISPInfo{
				ISP:     s.ISP.ISP,
				Country: s.ISP.Country,
				Region:  s.ISP.Region,
				City:    s.ISP.City,
				IP:      s.ISP.IP,
			}
		}
		items = append(items, item)
	}
	if len(items) > 0 {
		h.writeSSEEvent(w, flusher, "wan_status", items)
	}
}

// writeSSEEvent 写入一条 SSE 命名事件
func (h *APIHandler) writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, event string, data interface{}) {
	jsonData, err := json.Marshal(data)
	if err != nil {
		log.Printf("SSE 序列化失败 (%s): %v", event, err)
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, jsonData)
	flusher.Flush()
}

// handleWANLatency 按需延迟测试
// GET /api/v1/wan/latency?name=wan1
func (h *APIHandler) handleWANLatency(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")

	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, `{"error":"缺少 name 参数"}`, http.StatusBadRequest)
		return
	}

	// 找到对应 WAN 的接口名
	var iface string
	for _, s := range h.wanCollector.GetStats() {
		if s.Name == name {
			iface = s.Interface
			break
		}
	}
	if iface == "" {
		http.Error(w, `{"error":"未找到指定 WAN"}`, http.StatusNotFound)
		return
	}

	// 测试 5 次，2 秒超时
	results := h.wanCollector.PingTargets(
		[]string{"www.baidu.com", "1.1.1.1"},
		iface,
		5,
	)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(results)
}
