package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wooo0/wan-manager/internal/config"
)

func newAuthTestHandler() *APIHandler {
	return &APIHandler{
		enableLogin: true,
		token:       "admin-static-token",
		username:    "admin",
		password:    "secret-pass",
		sessionTTL:  time.Hour,
		sessions:    map[string]time.Time{},
		apiKeys: []config.APIKeyConfig{
			{Name: "ha", Token: "ha-readonly-key", AllowIP: "192.168.1.155", ReadWrite: false},
			{Name: "cidr", Token: "cidr-rw-key", AllowIP: "192.168.1.0/24, 10.0.0.5", ReadWrite: true},
			{Name: "open", Token: "open-key"},
		},
	}
}

func doAuthRequest(h *APIHandler, method, remote, headerName, credential string) *httptest.ResponseRecorder {
	mw := h.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(method, "http://192.168.1.1:8899/api/v1/wan", nil)
	req.RemoteAddr = remote
	if credential != "" {
		req.Header.Set(headerName, credential)
	}
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyAuth(t *testing.T) {
	h := newAuthTestHandler()

	cases := []struct {
		name       string
		method     string
		remote     string
		header     string
		credential string
		want       int
		wantCode   string
	}{
		{"readonly key allowed ip GET", http.MethodGet, "192.168.1.155:50000", "Authorization", "Bearer ha-readonly-key", http.StatusOK, ""},
		{"readonly key via X-Wan-Manager-Token", http.MethodGet, "192.168.1.155:50000", "X-Wan-Manager-Token", "ha-readonly-key", http.StatusOK, ""},
		{"readonly key wrong ip GET", http.MethodGet, "192.168.1.200:50000", "Authorization", "Bearer ha-readonly-key", http.StatusForbidden, "ip_not_allowed"},
		{"readonly key allowed ip POST", http.MethodPost, "192.168.1.155:50000", "Authorization", "Bearer ha-readonly-key", http.StatusForbidden, "read_only_key"},
		{"rw key via CIDR POST", http.MethodPost, "192.168.1.9:50000", "Authorization", "Bearer cidr-rw-key", http.StatusOK, ""},
		{"rw key via single ip POST", http.MethodPost, "10.0.0.5:50000", "Authorization", "Bearer cidr-rw-key", http.StatusOK, ""},
		{"rw key outside allow list", http.MethodGet, "10.0.0.6:50000", "Authorization", "Bearer cidr-rw-key", http.StatusForbidden, "ip_not_allowed"},
		{"key without allow_ip any source GET", http.MethodGet, "172.16.0.9:50000", "Authorization", "Bearer open-key", http.StatusOK, ""},
		{"key without allow_ip readonly POST blocked", http.MethodPost, "172.16.0.9:50000", "Authorization", "Bearer open-key", http.StatusForbidden, "read_only_key"},
		{"unknown key unauthorized", http.MethodGet, "192.168.1.155:50000", "Authorization", "Bearer nope", http.StatusUnauthorized, ""},
		{"no credential unauthorized", http.MethodGet, "192.168.1.155:50000", "Authorization", "", http.StatusUnauthorized, ""},
		{"admin static token still works", http.MethodPost, "192.168.1.155:50000", "Authorization", "Bearer admin-static-token", http.StatusOK, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doAuthRequest(h, tc.method, tc.remote, tc.header, tc.credential)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("body %q missing code %q", rec.Body.String(), tc.wantCode)
			}
		})
	}
}

func TestAuthEnabledWithOnlyAPIKeys(t *testing.T) {
	h := &APIHandler{enableLogin: true, sessions: map[string]time.Time{}}
	if h.authEnabled() {
		t.Fatal("authEnabled should be false without any credential")
	}
	if !h.needsSetup() {
		t.Fatal("needsSetup should be true without any credential")
	}
	h.apiKeys = []config.APIKeyConfig{{Name: "ha", Token: "some-key"}}
	if !h.authEnabled() {
		t.Fatal("authEnabled should be true when an api key is configured")
	}
	if h.needsSetup() {
		t.Fatal("needsSetup should be false when an api key is configured")
	}
}

func doJSONRequest(t *testing.T, mux *http.ServeMux, method, path, remote, credential, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://192.168.1.1:8899"+path, rdr)
	req.RemoteAddr = remote
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAPIKeyManagement(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	initial := `[server]
enable_login = true
username = "admin"
password = "secret-pass"

[[server.api_keys]]
name = "old"
token = "old-token-value"
allow_ip = "192.168.1.155"
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	h := &APIHandler{
		configPath:  cfgPath,
		enableLogin: true,
		token:       "admin-static-token",
		username:    "admin",
		password:    "secret-pass",
		sessionTTL:  time.Hour,
		sessions:    map[string]time.Time{},
		apiKeys:     cfg.Server.APIKeys,
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	// 1. 创建密钥：去空格、默认只读
	rec := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token",
		`{"name":"ha-netops","allow_ip":" 192.168.1.155 ","read_write":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		APIKey struct {
			Name      string `json:"name"`
			AllowIP   string `json:"allow_ip"`
			ReadWrite bool   `json:"read_write"`
			Token     string `json:"token"`
		} `json:"api_key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	newKey := created.APIKey
	if newKey.Name != "ha-netops" || newKey.AllowIP != "192.168.1.155" || newKey.ReadWrite || len(newKey.Token) != 64 {
		t.Fatalf("unexpected created key: %+v", newKey)
	}

	// 2. 新密钥立即可用：允许 IP 只读 GET 通过、写操作被拒、非允许 IP 被拒
	for _, tc := range []struct {
		name, method, remote, token string
		want                        int
	}{
		{"new key GET allowed ip", http.MethodGet, "192.168.1.155:50000", newKey.Token, http.StatusOK},
		{"new key POST readonly", http.MethodPost, "192.168.1.155:50000", newKey.Token, http.StatusForbidden},
		{"new key wrong ip", http.MethodGet, "192.168.1.156:50000", newKey.Token, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := doAuthRequest(h, tc.method, tc.remote, "Authorization", "Bearer "+tc.token)
			if r.Code != tc.want {
				t.Fatalf("status = %d, want %d body=%s", r.Code, tc.want, r.Body.String())
			}
		})
	}

	// 3. 已持久化到配置文件
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Server.APIKeys) != 2 {
		t.Fatalf("persisted keys = %d, want 2", len(reloaded.Server.APIKeys))
	}
	found := false
	for _, k := range reloaded.Server.APIKeys {
		if k.Name == "ha-netops" && k.Token == newKey.Token {
			found = true
		}
	}
	if !found {
		t.Fatalf("new key not persisted: %+v", reloaded.Server.APIKeys)
	}

	// 4. 校验：重名 / 空名 / 非法 allow_ip
	if r := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token",
		`{"name":"ha-netops"}`); r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "已存在") {
		t.Fatalf("duplicate name status = %d body=%s", r.Code, r.Body.String())
	}
	if r := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token",
		`{"name":"  "}`); r.Code != http.StatusBadRequest {
		t.Fatalf("empty name status = %d body=%s", r.Code, r.Body.String())
	}
	if r := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token",
		`{"name":"bad-ip","allow_ip":"192.168.1.999"}`); r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "allow_ip") {
		t.Fatalf("invalid ip status = %d body=%s", r.Code, r.Body.String())
	}
	if r := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token",
		`{"name":"bad-cidr","allow_ip":"192.168.1.0/33"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid cidr status = %d body=%s", r.Code, r.Body.String())
	}

	// 5. 列表只返回摘要，不回显密钥
	if r := doJSONRequest(t, mux, http.MethodGet, "/api/v1/security", "192.168.1.155:50000", "admin-static-token", ""); r.Code != http.StatusOK ||
		!strings.Contains(r.Body.String(), "ha-netops") || strings.Contains(r.Body.String(), newKey.Token) || strings.Contains(r.Body.String(), "old-token-value") {
		t.Fatalf("security GET status = %d body=%s", r.Code, r.Body.String())
	}
	if r := doJSONRequest(t, mux, http.MethodGet, "/api/v1/security/api-keys", "192.168.1.155:50000", "admin-static-token", ""); r.Code != http.StatusOK ||
		!strings.Contains(r.Body.String(), "old") || strings.Contains(r.Body.String(), newKey.Token) {
		t.Fatalf("api-keys GET status = %d body=%s", r.Code, r.Body.String())
	}

	// 6. 只读密钥不能管理密钥
	if r := doJSONRequest(t, mux, http.MethodPost, "/api/v1/security/api-keys", "192.168.1.155:50000", newKey.Token,
		`{"name":"hack"}`); r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "read_only_key") {
		t.Fatalf("readonly key create status = %d body=%s", r.Code, r.Body.String())
	}

	// 7. 删除：立即使旧密钥失效并从配置移除
	if r := doJSONRequest(t, mux, http.MethodDelete, "/api/v1/security/api-keys/ha-netops", "192.168.1.155:50000", "admin-static-token", ""); r.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", r.Code, r.Body.String())
	}
	if r := doAuthRequest(h, http.MethodGet, "192.168.1.155:50000", "Authorization", "Bearer "+newKey.Token); r.Code != http.StatusUnauthorized {
		t.Fatalf("deleted key still works: %d", r.Code)
	}
	reloaded, _ = config.Load(cfgPath)
	if len(reloaded.Server.APIKeys) != 1 || reloaded.Server.APIKeys[0].Name != "old" {
		t.Fatalf("after delete keys = %+v", reloaded.Server.APIKeys)
	}
	if r := doJSONRequest(t, mux, http.MethodDelete, "/api/v1/security/api-keys/not-exist", "192.168.1.155:50000", "admin-static-token", ""); r.Code != http.StatusNotFound {
		t.Fatalf("delete missing status = %d", r.Code)
	}
}
