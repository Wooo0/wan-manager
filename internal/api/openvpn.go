package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Wooo0/wan-manager/internal/openvpn"
)

// OpenVPN 插件/配置接口：
//
//	GET    /api/v1/openvpn                 状态（插件是否安装、进程/连接状态、日志、配置与配置项列表）
//	PUT    /api/v1/openvpn                 保存 [openvpn] 配置与分流规则（保留当前连接状态并热应用）
//	POST   /api/v1/openvpn/install         下载安装 OpenVPN 插件二进制
//	POST   /api/v1/openvpn/ovpn            兼容旧版：上传单份 .ovpn 到数据目录根（不推荐，新页面使用 profiles）
//	DELETE /api/v1/openvpn/ovpn            兼容旧版：删除根目录下的 .ovpn
//	GET    /api/v1/openvpn/profiles        列出配置项状态（同 GET /api/v1/openvpn 的 status）
//	POST   /api/v1/openvpn/profiles        上传 .ovpn 配置项（JSON: {filename, content, username?, password?}），
//	                                       多 <connection> 块自动拆分为多个配置项，同一来源文件名覆盖旧配置项
//	DELETE /api/v1/openvpn/profiles/{id}   删除配置项（若为当前连接项会先断开并清理分流规则）
//	PUT    /api/v1/openvpn/profiles/{id}/auth       编辑账号密码（{username, password} 或 {clear_auth:true}）
//	POST   /api/v1/openvpn/profiles/{id}/connect    连接该配置项（同一时间仅一个配置项在线）
//	POST   /api/v1/openvpn/profiles/{id}/disconnect 断开该配置项

const maxOvpnUpload = 2 << 20

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = json.NewEncoder(w).Encode(v)
}

func (h *APIHandler) handleOpenVPN(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由管理器未初始化"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.handleGetOpenVPN(w)
	case http.MethodPut:
		h.handlePutOpenVPN(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "不支持的请求方法"})
	}
}

func (h *APIHandler) handleGetOpenVPN(w http.ResponseWriter) {
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由配置未初始化"})
		return
	}
	vpnCfg := cfg.OpenVPN
	vpnCfg.Normalize()
	status := h.routingManager.OpenVPNStatus(200)
	logFile := status.LogFile
	if strings.TrimSpace(logFile) == "" {
		logFile = openvpn.LogFilePath(vpnCfg)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"config":   vpnCfg,
		"status":   status,
		"wan_list": h.routingManager.WANList(),
		"log_file": logFile,
		"data_dir": vpnCfg.DataDirResolved(),
		"modes": []map[string]string{
			{"value": openvpn.ModeSplit, "label": "规则分流（指定设备/IP/域名走 VPN）"},
			{"value": openvpn.ModeGlobal, "label": "全局模式（所有 LAN 设备走 VPN）"},
		},
	})
}

func (h *APIHandler) handlePutOpenVPN(w http.ResponseWriter, r *http.Request) {
	var newCfg openvpn.Config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&newCfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请求参数格式错误"})
		return
	}
	// 先补默认值再校验（Validate 内部会规范化 MAC/IP/域名；不能先 Normalize，
	// 否则非法 MAC 等会被静默丢弃而绕过校验）
	if strings.TrimSpace(newCfg.Mode) == "" {
		newCfg.Mode = openvpn.ModeSplit
	}
	if newCfg.Table == 0 {
		newCfg.Table = openvpn.DefaultTable
	}
	if strings.TrimSpace(newCfg.LanInterface) == "" {
		newCfg.LanInterface = openvpn.DefaultLanInterface
	}
	if err := newCfg.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	newCfg.Normalize()
	if newCfg.BindWAN != "" {
		found := false
		for _, wan := range h.routingManager.WANList() {
			if wan == newCfg.BindWAN {
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": fmt.Sprintf("底层 WAN %q 不存在", newCfg.BindWAN)})
			return
		}
	}
	if conflict := h.routingManager.VPNTableConflict(newCfg.Table); conflict != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": fmt.Sprintf("路由表 %d 已被 WAN %s 使用，请更换", newCfg.Table, conflict)})
		return
	}

	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由配置未初始化"})
		return
	}
	// 连接状态由配置项级 connect/disconnect 管理，保存设置不改变当前连接状态
	newCfg.Enabled = cfg.OpenVPN.Enabled
	newCfg.ActiveProfile = cfg.OpenVPN.ActiveProfile
	cfg.OpenVPN = newCfg
	if err := h.reloadAndSave(cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "保存 OpenVPN 设置失败: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "OpenVPN 设置已保存",
		"config":  newCfg,
		"status":  h.routingManager.OpenVPNStatus(200),
	})
}

func (h *APIHandler) handleOpenVPNInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "不支持的请求方法"})
		return
	}
	if h.routingManager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由管理器未初始化"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	path, err := h.routingManager.OpenVPNInstall(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"message": "安装 OpenVPN 插件失败: " + err.Error(),
			"status":  h.routingManager.OpenVPNStatus(50),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "OpenVPN 插件安装成功",
		"path":    path,
		"status":  h.routingManager.OpenVPNStatus(200),
	})
}

func (h *APIHandler) handleOpenVPNOvpn(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由管理器未初始化"})
		return
	}
	dataDir := h.routingManager.OpenVPNDataDir()
	switch r.Method {
	case http.MethodDelete:
		_ = os.Remove(openvpn.OvpnPath(dataDir))
		_ = os.Remove(openvpn.RuntimePath(dataDir))
		h.reloadOpenVPNIfEnabled()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"message": "已删除 .ovpn 配置",
			"status":  h.routingManager.OpenVPNStatus(200),
		})
	case http.MethodPost:
		h.handleUploadOvpn(w, r, dataDir)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "不支持的请求方法"})
	}
}

func (h *APIHandler) handleUploadOvpn(w http.ResponseWriter, r *http.Request, dataDir string) {
	var req struct {
		Content   string `json:"content"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		ClearAuth bool   `json:"clear_auth"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxOvpnUpload+2))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "读取请求内容失败"})
		return
	}
	if len(body) > maxOvpnUpload+1 {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"message": "上传内容过大（上限 2MB）"})
		return
	}
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请求参数格式错误"})
			return
		}
	} else {
		req.Content = string(body)
		req.Username = r.URL.Query().Get("username")
		req.Password = r.URL.Query().Get("password")
	}

	var info *openvpn.Info
	if strings.TrimSpace(req.Content) != "" {
		parsed, err := openvpn.SaveOvpn(dataDir, req.Content)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
			return
		}
		info = &parsed
	}
	authTouched := req.ClearAuth || strings.TrimSpace(req.Username) != "" || req.Password != ""
	if authTouched {
		var err error
		if req.ClearAuth {
			err = openvpn.SaveAuth(dataDir, "", "")
		} else {
			err = openvpn.SaveAuth(dataDir, req.Username, req.Password)
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
			return
		}
	}
	if strings.TrimSpace(req.Content) == "" && !authTouched {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请提供 .ovpn 内容或账号密码"})
		return
	}
	h.reloadOpenVPNIfEnabled()
	status := h.routingManager.OpenVPNStatus(200)
	if info == nil {
		info = status.OvpnInfo
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message":    "OpenVPN 配置已保存（完整内容仅保存在路由器本地）",
		"info":       info,
		"auth_saved": status.AuthSaved,
		"status":     status,
	})
}

// reloadOpenVPNIfEnabled 在 OpenVPN 已启用时触发热应用（重启进程/更新规则）。
func (h *APIHandler) reloadOpenVPNIfEnabled() {
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil || !cfg.OpenVPN.Enabled {
		return
	}
	if err := h.reloadAndSave(cfg); err != nil {
		log.Printf("OpenVPN 配置已变化但应用失败: %v", err)
	}
}

// handleOpenVPNProfiles 配置项集合接口：GET 返回状态列表，POST 上传 .ovpn 生成/覆盖配置项。
func (h *APIHandler) handleOpenVPNProfiles(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由管理器未初始化"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": h.routingManager.OpenVPNStatus(200),
		})
	case http.MethodPost:
		h.handleUploadOpenVPNProfiles(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "不支持的请求方法"})
	}
}

func (h *APIHandler) handleUploadOpenVPNProfiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename string `json:"filename"`
		Content  string `json:"content"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请求参数格式错误"})
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": ".ovpn 内容不能为空"})
		return
	}
	dataDir := h.routingManager.OpenVPNDataDir()
	metas, infos, err := openvpn.SaveProfiles(dataDir, req.Filename, req.Content, req.Username, req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	h.reconcileActiveProfileAfterProfileChange(dataDir)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message":  fmt.Sprintf("已保存 %d 个配置项（完整内容仅保存在路由器本地）", len(metas)),
		"profiles": metas,
		"infos":    infos,
		"status":   h.routingManager.OpenVPNStatus(200),
	})
}

// reconcileActiveProfileAfterProfileChange 配置项增删改后同步活动配置：
// 活动配置仍存在则按需热重载（内容变化会重启连接）；已不存在则断开并清理分流规则。
func (h *APIHandler) reconcileActiveProfileAfterProfileChange(dataDir string) {
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil || !cfg.OpenVPN.Enabled {
		return
	}
	if cfg.OpenVPN.ActiveProfile != "" && !openvpn.ProfileExists(dataDir, cfg.OpenVPN.ActiveProfile) {
		cfg.OpenVPN.ActiveProfile = ""
		cfg.OpenVPN.Enabled = false
	}
	if err := h.reloadAndSave(cfg); err != nil {
		log.Printf("OpenVPN 配置项变更后应用失败: %v", err)
	}
}

// handleOpenVPNProfileItem 单个配置项操作：
//
//	DELETE /api/v1/openvpn/profiles/{id}              删除
//	PUT    /api/v1/openvpn/profiles/{id}/auth         编辑账号密码
//	POST   /api/v1/openvpn/profiles/{id}/connect      连接（同一时间仅一个配置项在线）
//	POST   /api/v1/openvpn/profiles/{id}/disconnect   断开
func (h *APIHandler) handleOpenVPNProfileItem(w http.ResponseWriter, r *http.Request) {
	if h.routingManager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由管理器未初始化"})
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/openvpn/profiles/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "配置项不存在"})
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 2 {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "不支持的 OpenVPN 配置项操作"})
		return
	}
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}
	switch action {
	case "":
		if r.Method == http.MethodDelete {
			h.handleDeleteOpenVPNProfile(w, r, id)
			return
		}
	case "auth":
		if r.Method == http.MethodPut {
			h.handleSetOpenVPNProfileAuth(w, r, id)
			return
		}
	case "connect":
		if r.Method == http.MethodPost {
			h.handleConnectOpenVPNProfile(w, r, id)
			return
		}
	case "disconnect":
		if r.Method == http.MethodPost {
			h.handleDisconnectOpenVPNProfile(w, r, id)
			return
		}
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "不支持的请求方法"})
}

func (h *APIHandler) handleDeleteOpenVPNProfile(w http.ResponseWriter, r *http.Request, id string) {
	dataDir := h.routingManager.OpenVPNDataDir()
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由配置未初始化"})
		return
	}
	wasActive := cfg.OpenVPN.ActiveProfile == id ||
		(id == openvpn.LegacyProfileID && cfg.OpenVPN.ActiveProfile == "" && cfg.OpenVPN.Enabled)
	if err := openvpn.DeleteProfile(dataDir, id); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "配置项不存在或已被删除"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	if wasActive || cfg.OpenVPN.ActiveProfile == id {
		cfg.OpenVPN.ActiveProfile = ""
		cfg.OpenVPN.Enabled = false
		if err := h.reloadAndSave(cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "删除配置项失败: " + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "已删除配置项",
		"status":  h.routingManager.OpenVPNStatus(200),
	})
}

func (h *APIHandler) handleSetOpenVPNProfileAuth(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		Username  string `json:"username"`
		Password  string `json:"password"`
		ClearAuth bool   `json:"clear_auth"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "请求参数格式错误"})
		return
	}
	dataDir := h.routingManager.OpenVPNDataDir()
	if !openvpn.ProfileExists(dataDir, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "配置项不存在或已被删除"})
		return
	}
	if err := openvpn.SaveProfileAuth(dataDir, id, req.Username, req.Password, req.ClearAuth); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	cfg := h.routingManager.GetConfigCopy()
	if cfg != nil && cfg.OpenVPN.Enabled {
		active := cfg.OpenVPN.ActiveProfile
		if active == "" {
			active = openvpn.LegacyProfileID
		}
		if active == id {
			if err := h.reloadAndSave(cfg); err != nil {
				log.Printf("OpenVPN 账号密码变更后应用失败: %v", err)
			}
		}
	}
	msg := "账号密码已保存"
	if req.ClearAuth {
		msg = "账号密码已清除"
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": msg,
		"status":  h.routingManager.OpenVPNStatus(200),
	})
}

func (h *APIHandler) handleConnectOpenVPNProfile(w http.ResponseWriter, r *http.Request, id string) {
	dataDir := h.routingManager.OpenVPNDataDir()
	if !openvpn.ProfileExists(dataDir, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "配置项不存在或已被删除"})
		return
	}
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由配置未初始化"})
		return
	}
	// 同一时间仅一个配置项在线：切换 ActiveProfile 会触发旧连接断开、新配置连接
	cfg.OpenVPN.ActiveProfile = id
	cfg.OpenVPN.Enabled = true
	if err := h.reloadAndSave(cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "切换 OpenVPN 配置项失败: " + err.Error()})
		return
	}
	status := h.routingManager.OpenVPNStatus(200)
	msg := "正在连接所选配置项"
	for _, p := range status.Profiles {
		if p.ID == id && p.LastError != "" {
			msg = "连接失败：" + p.LastError
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": msg,
		"status":  status,
	})
}

func (h *APIHandler) handleDisconnectOpenVPNProfile(w http.ResponseWriter, r *http.Request, id string) {
	cfg := h.routingManager.GetConfigCopy()
	if cfg == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "路由配置未初始化"})
		return
	}
	active := cfg.OpenVPN.ActiveProfile
	matched := active == id || (id == openvpn.LegacyProfileID && active == "" && cfg.OpenVPN.Enabled)
	msg := "该配置项当前未在连接状态"
	if matched {
		cfg.OpenVPN.ActiveProfile = ""
		cfg.OpenVPN.Enabled = false
		if err := h.reloadAndSave(cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "断开 OpenVPN 失败: " + err.Error()})
			return
		}
		msg = "已断开配置项连接"
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": msg,
		"status":  h.routingManager.OpenVPNStatus(200),
	})
}
