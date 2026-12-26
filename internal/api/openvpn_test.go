package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wooo0/wan-manager/internal/routing"
)

func newTestOpenVPNHandler(t *testing.T) (*APIHandler, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := routing.DefaultRoutingConfig()
	cfg.OpenVPN.DataDir = dir
	m := routing.NewManager(cfg, []string{"wan1", "wan2"})
	h := &APIHandler{routingManager: m}
	return h, dir
}

func TestPutOpenVPNValidatesRules(t *testing.T) {
	h, dir := newTestOpenVPNHandler(t)

	// 非法 MAC 必须被拒绝（修复前 Normalize 静默丢弃导致 200）
	bad := `{"enabled":false,"mode":"split","table":102,"data_dir":"` + escapeJSONPath(dir) + `","rules":[{"name":"bad","enabled":true,"devices":["not-a-mac"]}]}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/openvpn", strings.NewReader(bad))
	w := httptest.NewRecorder()
	h.handleOpenVPN(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 MAC 应返回 400，实际 %d: %s", w.Code, w.Body.String())
	}

	// 合法配置保存成功并规范化
	good := `{"enabled":false,"mode":"split","bind_wan":"wan2","lan_interface":"br-lan","block_ipv6":true,"table":103,"data_dir":"` + escapeJSONPath(dir) + `","rules":[{"name":"rule1","enabled":true,"devices":["aa:bb:cc:dd:ee:ff"],"src_ips":["192.168.1.2"],"dst_ips":["198.51.100.0/24"],"domains":["example.com"]}]}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/openvpn", strings.NewReader(good))
	w = httptest.NewRecorder()
	h.handleOpenVPN(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("合法配置应返回 200，实际 %d: %s", w.Code, w.Body.String())
	}
	cfg := h.routingManager.GetConfig()
	if !cfg.OpenVPN.BlockIPv6 || cfg.OpenVPN.Table != 103 || cfg.OpenVPN.BindWAN != "wan2" {
		t.Errorf("配置未生效: %+v", cfg.OpenVPN)
	}
	if len(cfg.OpenVPN.Rules) != 1 || cfg.OpenVPN.Rules[0].Devices[0] != "AA:BB:CC:DD:EE:FF" {
		t.Errorf("规则未规范化: %+v", cfg.OpenVPN.Rules)
	}

	// 保留路由表与不存在的 WAN 均应拒绝
	for _, body := range []string{
		`{"enabled":false,"mode":"split","table":200,"data_dir":"` + escapeJSONPath(dir) + `"}`,
		`{"enabled":false,"mode":"split","table":102,"bind_wan":"wan9","data_dir":"` + escapeJSONPath(dir) + `"}`,
	} {
		req = httptest.NewRequest(http.MethodPut, "/api/v1/openvpn", strings.NewReader(body))
		w = httptest.NewRecorder()
		h.handleOpenVPN(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("应拒绝非法配置 %s，实际 %d", body, w.Code)
		}
	}
}

func TestUploadOvpnDoesNotEchoSecrets(t *testing.T) {
	h, dir := newTestOpenVPNHandler(t)
	content := "client\ndev tun\nproto udp\nremote 203.0.113.10 1194\n<key>\nSECRET-PRIVATE-KEY\n</key>\n"
	payload, _ := json.Marshal(map[string]interface{}{
		"content":  content,
		"username": "u",
		"password": "p",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/openvpn/ovpn", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleOpenVPNOvpn(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("上传 .ovpn 失败: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应非 JSON: %v", err)
	}
	if strings.Contains(w.Body.String(), "SECRET-PRIVATE-KEY") {
		t.Errorf("接口响应回显了私钥内容")
	}
	if strings.Contains(w.Body.String(), `"password":"p"`) {
		t.Errorf("接口响应回显了密码")
	}
	if st, _ := resp["status"].(map[string]interface{}); st == nil || st["auth_saved"] != true || st["ovpn_uploaded"] != true {
		t.Errorf("状态未反映上传结果: %v", resp["status"])
	}
	// 完整内容必须落盘在本地（路由器上用于连接）
	saved, err := os.ReadFile(filepath.Join(dir, "client.ovpn"))
	if err != nil || !strings.Contains(string(saved), "SECRET-PRIVATE-KEY") {
		t.Errorf("完整 .ovpn 未保存到本地: %v", err)
	}
	authData, err := os.ReadFile(filepath.Join(dir, "auth.txt"))
	if err != nil || string(authData) != "u\np\n" {
		t.Errorf("账号密码文件内容错误: %q err=%v", string(authData), err)
	}

	// GET 状态同样不回显密钥
	req = httptest.NewRequest(http.MethodGet, "/api/v1/openvpn", nil)
	w = httptest.NewRecorder()
	h.handleOpenVPN(w, req)
	if strings.Contains(w.Body.String(), "SECRET-PRIVATE-KEY") || strings.Contains(w.Body.String(), `"u\np`) {
		t.Errorf("GET 状态泄露敏感内容: %s", w.Body.String())
	}

	// DELETE 删除本地 .ovpn
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/openvpn/ovpn", nil)
	w = httptest.NewRecorder()
	h.handleOpenVPNOvpn(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("删除 .ovpn 失败: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "client.ovpn")); !os.IsNotExist(err) {
		t.Errorf("删除后 client.ovpn 仍存在")
	}
}

func escapeJSONPath(p string) string {
	b, _ := json.Marshal(p)
	return strings.Trim(string(b), `"`)
}
