package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenVPNProfileAPILifecycle(t *testing.T) {
	h, _ := newTestOpenVPNHandler(t)
	content := "client\ndev tun\nproto udp\n<auth-user-pass>\ninline-u\ninline-p\n</auth-user-pass>\n" +
		"<connection>\nremote 203.0.113.10 1194 udp\n</connection>\n" +
		"<connection>\nremote 198.51.100.20 443 tcp\n</connection>\n" +
		"<key>\nSECRET-PROFILE-KEY\n</key>\n"

	payload, _ := json.Marshal(map[string]interface{}{"filename": "multi.ovpn", "content": content})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/openvpn/profiles", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleOpenVPNProfiles(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("上传配置项失败: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "SECRET-PROFILE-KEY") || strings.Contains(w.Body.String(), "inline-p") {
		t.Errorf("响应回显了敏感内容")
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应非 JSON: %v", err)
	}
	st, _ := resp["status"].(map[string]interface{})
	profiles, _ := st["profiles"].([]interface{})
	if len(profiles) != 2 {
		t.Fatalf("应生成 2 个配置项，实际 %d: %s", len(profiles), w.Body.String())
	}
	p0 := profiles[0].(map[string]interface{})
	p1 := profiles[1].(map[string]interface{})
	id0, _ := p0["id"].(string)
	id1, _ := p1["id"].(string)
	if id0 == "" || id1 == "" || id0 == id1 {
		t.Fatalf("配置项 ID 异常: %q %q", id0, id1)
	}

	// 编辑某个配置项的账号密码
	authBody := `{"username":"alice","password":"S3cretPass"}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/openvpn/profiles/"+id0+"/auth", strings.NewReader(authBody))
	w = httptest.NewRecorder()
	h.handleOpenVPNProfileItem(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("保存账号密码失败: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "S3cretPass") {
		t.Errorf("响应回显了密码")
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	st, _ = resp["status"].(map[string]interface{})
	profiles, _ = st["profiles"].([]interface{})
	for _, raw := range profiles {
		p := raw.(map[string]interface{})
		if p["id"] == id0 && p["auth_saved"] != true {
			t.Errorf("账号密码未生效: %+v", p)
		}
		if p["id"] == id1 && p["auth_saved"] == true {
			t.Errorf("其他配置项不应被设置账号密码: %+v", p)
		}
	}

	// 不存在的配置项操作返回 404
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/openvpn/profiles/nope/connect"},
		{http.MethodDelete, "/api/v1/openvpn/profiles/nope"},
		{http.MethodPut, "/api/v1/openvpn/profiles/nope/auth"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		w = httptest.NewRecorder()
		h.handleOpenVPNProfileItem(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s 应返回 404，实际 %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 未连接时断开为无害操作
	req = httptest.NewRequest(http.MethodPost, "/api/v1/openvpn/profiles/"+id0+"/disconnect", nil)
	w = httptest.NewRecorder()
	h.handleOpenVPNProfileItem(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("断开未连接配置项应返回 200，实际 %d: %s", w.Code, w.Body.String())
	}

	// 删除其中一个配置项
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/openvpn/profiles/"+id1, nil)
	w = httptest.NewRecorder()
	h.handleOpenVPNProfileItem(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("删除配置项失败: %d %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/openvpn/profiles", nil)
	w = httptest.NewRecorder()
	h.handleOpenVPNProfiles(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("读取配置项状态失败: %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	st, _ = resp["status"].(map[string]interface{})
	profiles, _ = st["profiles"].([]interface{})
	if len(profiles) != 1 {
		t.Errorf("删除后应只剩 1 个配置项，实际 %d", len(profiles))
	}
}
