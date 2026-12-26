package api

import (
	"context"
	"encoding/json"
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
//	GET    /api/v1/openvpn          状态（插件是否安装、进程/连接状态、日志、配置、WAN 列表）
//	PUT    /api/v1/openvpn          保存 [openvpn] 配置与分流规则（立即热应用）
//	POST   /api/v1/openvpn/install  下载安装 OpenVPN 插件二进制（Release 资产 + sha256 校验）
//	POST   /api/v1/openvpn/ovpn     上传 .ovpn（完整内容仅落盘路由器本地，接口不回显密钥）
//	                                 JSON: {content, username, password, clear_auth}；也支持 text/plain 原始内容
//	DELETE /api/v1/openvpn/ovpn     删除已上传的 .ovpn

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
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"config":   vpnCfg,
		"status":   status,
		"wan_list": h.routingManager.WANList(),
		"log_file": openvpn.LogFilePath(vpnCfg),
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
