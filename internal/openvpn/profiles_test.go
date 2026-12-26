package openvpn

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const multiConnOvpn = `client
dev tun
proto udp
<connection>
remote 203.0.113.10 1194 udp
</connection>
<connection>
remote 198.51.100.20 443 tcp
</connection>
<auth-user-pass>
inline-u
inline-p
</auth-user-pass>
<key>
SECRET-MULTI-KEY
</key>
`

func TestSaveProfilesSplitsConnections(t *testing.T) {
	dir := t.TempDir()
	metas, infos, err := SaveProfiles(dir, "multi.ovpn", multiConnOvpn, "", "")
	if err != nil {
		t.Fatalf("SaveProfiles 失败: %v", err)
	}
	if len(metas) != 2 || len(infos) != 2 {
		t.Fatalf("应拆分为 2 个配置项，实际 %d 个: %+v", len(metas), metas)
	}
	if !strings.Contains(metas[0].Name, "multi #1") || !strings.Contains(metas[1].Name, "multi #2") {
		t.Errorf("配置项名称未按序号生成: %q / %q", metas[0].Name, metas[1].Name)
	}
	if metas[0].Source != "multi.ovpn" || metas[0].ConnectionIndex != 0 || metas[1].ConnectionIndex != 1 {
		t.Errorf("元数据不符: %+v %+v", metas[0], metas[1])
	}

	c1, err := ReadProfileOvpn(dir, metas[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := ReadProfileOvpn(dir, metas[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c1, "203.0.113.10") || strings.Contains(c1, "198.51.100.20") {
		t.Errorf("配置项 1 内容未只保留第一个连接: %s", c1)
	}
	if !strings.Contains(c2, "198.51.100.20") || strings.Contains(c2, "203.0.113.10") {
		t.Errorf("配置项 2 内容未只保留第二个连接: %s", c2)
	}
	if strings.Contains(c1, "<connection>") || strings.Contains(c2, "<connection>") {
		t.Errorf("拆分后配置项仍残留 <connection> 标签")
	}
	if !strings.Contains(c1, "SECRET-MULTI-KEY") || !strings.Contains(c2, "SECRET-MULTI-KEY") {
		t.Errorf("共享私钥块应在拆分后的配置项中保留")
	}

	list := ListProfiles(dir)
	if len(list) != 2 || list[0].ID != metas[0].ID || list[1].ID != metas[1].ID {
		t.Errorf("ListProfiles 结果不符: %+v", list)
	}
	if info, err := validateOvpnContent(c1); err != nil || len(info.Remotes) != 1 {
		t.Errorf("拆分后的配置项应可独立校验: info=%+v err=%v", info, err)
	}
}

func TestSplitSingleConnectionUnwrap(t *testing.T) {
	content := `client
dev tun
proto udp
<connection>
remote 203.0.113.30 1194 udp
</connection>
`
	dir := t.TempDir()
	metas, infos, err := SaveProfiles(dir, "single.ovpn", content, "", "")
	if err != nil {
		t.Fatalf("SaveProfiles 失败: %v", err)
	}
	if len(metas) != 1 || len(infos) != 1 || len(infos[0].Remotes) != 1 {
		t.Fatalf("单 connection 文件应保留为 1 个配置项: %+v", metas)
	}
	saved, _ := ReadProfileOvpn(dir, metas[0].ID)
	if strings.Contains(saved, "<connection>") {
		t.Errorf("单 connection 标签应被展开，实际内容:\n%s", saved)
	}
	if !strings.Contains(saved, "remote 203.0.113.30 1194 udp") {
		t.Errorf("展开后缺少 remote 指令:\n%s", saved)
	}
}

func TestSaveProfilesReuploadReplacesAndAuth(t *testing.T) {
	dir := t.TempDir()
	cfgA := "client\ndev tun\nproto udp\nremote 203.0.113.1 1194\n"
	metas, _, err := SaveProfiles(dir, "a.ovpn", cfgA, "", "")
	if err != nil || len(metas) != 1 {
		t.Fatalf("上传 a.ovpn 失败: %v", err)
	}
	idA := metas[0].ID

	if err := SaveProfileAuth(dir, idA, "u1", "p1", false); err != nil {
		t.Fatalf("保存账号密码失败: %v", err)
	}
	if !HasAuth(ProfileDir(dir, idA)) {
		t.Errorf("账号密码应保存到该配置项目录")
	}
	b, _ := os.ReadFile(AuthPath(ProfileDir(dir, idA)))
	if string(b) != "u1\np1\n" {
		t.Errorf("账号密码文件内容错误: %q", string(b))
	}

	// 另一个文件不应影响已有配置项
	metasB, _, err := SaveProfiles(dir, "b.ovpn", "client\ndev tun\nproto udp\nremote 203.0.113.2 1194\n", "", "")
	if err != nil || len(metasB) != 1 {
		t.Fatalf("上传 b.ovpn 失败: %v", err)
	}
	if list := ListProfiles(dir); len(list) != 2 {
		t.Fatalf("应有 2 个配置项，实际 %d", len(list))
	}

	// 重新上传 a.ovpn 为 2 个连接块：第 1 个配置项复用原 ID/目录（覆盖内容并保留已保存凭据），第 2 个新增
	metas2, _, err := SaveProfiles(dir, "a.ovpn", multiConnOvpn, "", "")
	if err != nil || len(metas2) != 2 {
		t.Fatalf("重新上传 a.ovpn 失败: %v", err)
	}
	if metas2[0].ID != idA {
		t.Errorf("同一来源同序号的配置项应保持 ID 不变: %q -> %q", idA, metas2[0].ID)
	}
	if !HasAuth(ProfileDir(dir, idA)) {
		t.Errorf("重新上传同一配置项应保留已保存的账号密码")
	}
	newContent, _ := ReadProfileOvpn(dir, idA)
	if !strings.Contains(newContent, "203.0.113.10") {
		t.Errorf("重新上传后内容应更新:\n%s", newContent)
	}
	list := ListProfiles(dir)
	if len(list) != 3 {
		t.Errorf("应保留 b.ovpn + 新 a.ovpn 共 3 个配置项，实际 %d: %+v", len(list), list)
	}

	// 对不存在的配置项操作应返回不存在错误
	if err := SaveProfileAuth(dir, "nope", "u", "p", false); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("对不存在配置项操作应返回不存在错误，实际: %v", err)
	}
	idNew := metas2[1].ID
	if err := SaveProfileAuth(dir, idNew, "u2", "p2", false); err != nil {
		t.Fatalf("保存账号密码失败: %v", err)
	}
	if err := SaveProfileAuth(dir, idNew, "", "", true); err != nil {
		t.Fatalf("清除账号密码失败: %v", err)
	}
	if HasAuth(ProfileDir(dir, idNew)) {
		t.Errorf("清除后不应再有账号密码文件")
	}

	// 再次上传 a.ovpn 为单配置：多余的旧连接块配置项应被清理
	aSingle := "client\ndev tun\nproto udp\nremote 203.0.113.3 1194\n"
	if _, _, err := SaveProfiles(dir, "a.ovpn", aSingle, "", ""); err != nil {
		t.Fatalf("再次上传 a.ovpn 失败: %v", err)
	}
	if !ProfileExists(dir, idA) {
		t.Errorf("单配置项应保留原 ID 并存在")
	}
	if ProfileExists(dir, idNew) {
		t.Errorf("被移除的连接块配置项应被清理")
	}
	if list := ListProfiles(dir); len(list) != 2 {
		t.Errorf("清理后应剩 a.ovpn + b.ovpn 共 2 个配置项，实际 %d: %+v", len(list), list)
	}

	// 删除配置项
	if err := DeleteProfile(dir, idA); err != nil {
		t.Fatalf("删除配置项失败: %v", err)
	}
	if ProfileExists(dir, idA) {
		t.Errorf("删除后 ProfileExists 应为 false")
	}
	if err := DeleteProfile(dir, idA); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("重复删除应返回不存在错误，实际: %v", err)
	}
	if ProfileExists(dir, "../escape") || ProfileExists(dir, "bad/id") {
		t.Errorf("非法配置项 ID 不应存在")
	}
}

func TestLegacyProfileCompatAndDelete(t *testing.T) {
	dir := t.TempDir()
	if _, err := SaveOvpn(dir, dummyOvpn); err != nil {
		t.Fatal(err)
	}
	if err := SaveAuth(dir, "u", "p"); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "openvpn"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	list := ListProfiles(dir)
	if len(list) != 1 || list[0].ID != LegacyProfileID || !ProfileExists(dir, LegacyProfileID) {
		t.Fatalf("旧版单文件应作为 legacy 配置项展示: %+v", list)
	}

	m := NewManager()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	cfg.Enabled = true
	st := m.Status(cfg, 0)
	if !st.OvpnUploaded || !st.AuthSaved || len(st.Profiles) != 1 || !st.Profiles[0].Active {
		t.Errorf("旧版状态兼容异常: %+v", st)
	}

	if err := DeleteProfile(dir, LegacyProfileID); err != nil {
		t.Fatalf("删除 legacy 失败: %v", err)
	}
	for _, p := range []string{OvpnPath(dir), AuthPath(dir), RuntimePath(dir), LogPath(dir)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("legacy 文件应被删除: %s", p)
		}
	}
	if _, err := os.Stat(filepath.Join(binDir, "openvpn")); err != nil {
		t.Errorf("删除 legacy 不应影响插件二进制: %v", err)
	}
}

func TestManagerStatusPerProfile(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir

	metas, _, err := SaveProfiles(dir, "p1.ovpn", "client\ndev tun\nproto udp\nremote 203.0.113.5 1194\n", "", "")
	if err != nil || len(metas) != 1 {
		t.Fatalf("准备配置项失败: %v", err)
	}
	other, _, err := SaveProfiles(dir, "p2.ovpn", "client\ndev tun\nproto udp\nremote 203.0.113.6 1194\n", "", "")
	if err != nil || len(other) != 1 {
		t.Fatalf("准备配置项失败: %v", err)
	}
	if err := SaveProfileAuth(dir, metas[0].ID, "u", "p", false); err != nil {
		t.Fatal(err)
	}

	cfg.ActiveProfile = metas[0].ID
	cfg.Enabled = true
	m := NewManager()
	if err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), "插件尚未安装") {
		t.Fatalf("未安装插件应报错，实际: %v", err)
	}
	st := m.Status(cfg, 0)
	if len(st.Profiles) != 2 {
		t.Fatalf("应返回 2 个配置项状态，实际 %d", len(st.Profiles))
	}
	var p1, p2 *ProfileStatus
	for i := range st.Profiles {
		switch st.Profiles[i].ID {
		case metas[0].ID:
			p1 = &st.Profiles[i]
		case other[0].ID:
			p2 = &st.Profiles[i]
		}
	}
	if p1 == nil || p2 == nil {
		t.Fatalf("未找到对应配置项状态: %+v", st.Profiles)
	}
	if !p1.Active || !p1.AuthSaved || p1.LastError == "" || !strings.Contains(p1.LastError, "插件尚未安装") {
		t.Errorf("活动配置项状态错误: %+v", p1)
	}
	if p2.Active || p2.AuthSaved || p2.LastError != "" {
		t.Errorf("非活动配置项状态错误: %+v", p2)
	}
	if st.ActiveProfile != metas[0].ID || st.LastError == "" {
		t.Errorf("顶层状态未反映活动配置项: %+v", st)
	}

	// 断开（关闭）后错误应清空
	cfg.Enabled = false
	cfg.ActiveProfile = ""
	if err := m.Apply(cfg); err != nil {
		t.Fatalf("关闭应成功: %v", err)
	}
	st = m.Status(cfg, 0)
	for _, p := range st.Profiles {
		if p.Active || p.LastError != "" {
			t.Errorf("关闭后配置项不应保持活动/错误: %+v", p)
		}
	}
	if st.LastError != "" {
		t.Errorf("关闭后顶层错误应清空: %q", st.LastError)
	}
}

func TestApplyMissingProfile(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.DataDir = dir
	cfg.Enabled = true
	cfg.ActiveProfile = "deadbeef1234"
	m := NewManager()
	if err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), "配置项不存在") {
		t.Fatalf("不存在的配置项应报错，实际: %v", err)
	}
	if st := m.Status(cfg, 0); !strings.Contains(st.LastError, "配置项不存在") {
		t.Errorf("状态应记录配置项不存在: %+v", st)
	}
	m.Stop()
	if err := m.Apply(DefaultConfig()); err != nil {
		t.Fatalf("关闭应成功: %v", err)
	}
}
