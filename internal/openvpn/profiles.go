package openvpn

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// LegacyProfileID 兼容旧版单文件模式：数据目录根下的 client.ovpn / auth.txt 视为一个隐含配置项。
const LegacyProfileID = "legacy"

const (
	profilesDirName = "profiles"
	metaFileName    = "meta.json"
)

// ProfileMeta 配置项元数据（保存在配置项目录的 meta.json，不含任何密钥）。
type ProfileMeta struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Source          string    `json:"source,omitempty"`           // 来源 .ovpn 文件名
	ConnectionIndex int       `json:"connection_index,omitempty"` // 文件内第几个 <connection> 配置块（从 0 开始）
	CreatedAt       time.Time `json:"created_at,omitempty"`
}

// ProfileStatus 单个配置项的运行状态与解析信息（供 API / 前端展示，不含任何密钥内容）。
type ProfileStatus struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Source          string     `json:"source,omitempty"`
	ConnectionIndex int        `json:"connection_index,omitempty"`
	OvpnUploaded    bool       `json:"ovpn_uploaded"`
	OvpnInfo        *Info      `json:"ovpn_info,omitempty"`
	AuthSaved       bool       `json:"auth_saved"`
	Active          bool       `json:"active"` // 是否为当前已选中的配置项
	Running         bool       `json:"running"`
	Connected       bool       `json:"connected"`
	Device          string     `json:"device,omitempty"`
	PID             int        `json:"pid,omitempty"`
	ConnectedAt     *time.Time `json:"connected_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	LogFile         string     `json:"log_file,omitempty"`
}

// IsValidProfileID 校验配置项 ID 是否合法（仅允许小写字母、数字、-、_，避免路径穿越）。
func IsValidProfileID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ProfilesDir 返回所有配置项的存放根目录。
func ProfilesDir(dataDir string) string { return filepath.Join(dataDir, profilesDirName) }

// ProfileDir 返回某配置项的数据目录；legacy 直接复用数据目录本身。
// 调用方需先用 IsValidProfileID 校验非 legacy 的 ID。
func ProfileDir(dataDir, id string) string {
	if id == LegacyProfileID {
		return dataDir
	}
	return filepath.Join(ProfilesDir(dataDir), id)
}

func profileIDFor(source string, index int) string {
	h := sha1.Sum([]byte(source + "\x00" + fmt.Sprintf("%d", index)))
	return hex.EncodeToString(h[:])[:12]
}

func profileMetaPath(dir string) string { return filepath.Join(dir, metaFileName) }

func writeProfileMeta(dir string, meta ProfileMeta) error {
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(profileMetaPath(dir), append(b, '\n'), 0o600)
}

func readProfileMeta(dir, id string) ProfileMeta {
	meta := ProfileMeta{ID: id}
	b, err := os.ReadFile(profileMetaPath(dir))
	if err != nil {
		return meta
	}
	_ = json.Unmarshal(b, &meta)
	meta.ID = id
	return meta
}

func sourceBaseName(source string) string {
	base := filepath.Base(strings.TrimSpace(strings.ReplaceAll(source, "\\", "/")))
	if base == "" || base == "." || base == "/" {
		base = "配置"
	}
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = "配置"
	}
	return base
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// ListProfiles 枚举数据目录中的所有配置项（legacy 旧版单文件排在最后）。
// 只返回仍存在 client.ovpn 的配置项。
func ListProfiles(dataDir string) []ProfileMeta {
	var out []ProfileMeta

	if fi, err := os.Stat(OvpnPath(dataDir)); err == nil && !fi.IsDir() {
		out = append(out, ProfileMeta{ID: LegacyProfileID, Name: "默认配置（旧版）", Source: ovpnFileName})
	}

	entries, err := os.ReadDir(ProfilesDir(dataDir))
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() || !IsValidProfileID(e.Name()) {
				continue
			}
			dir := ProfileDir(dataDir, e.Name())
			if fi, err := os.Stat(OvpnPath(dir)); err != nil || fi.IsDir() {
				continue
			}
			meta := readProfileMeta(dir, e.Name())
			if meta.Name == "" {
				meta.Name = sourceBaseName(meta.Source)
				if meta.Source == "" {
					meta.Name = "配置 " + meta.ID
				}
			}
			out = append(out, meta)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		li := out[i].ID == LegacyProfileID
		lj := out[j].ID == LegacyProfileID
		if li != lj {
			return !li
		}
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		if out[i].ConnectionIndex != out[j].ConnectionIndex {
			return out[i].ConnectionIndex < out[j].ConnectionIndex
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ProfileExists 判断指定配置项是否存在（含 legacy 旧版文件）。
func ProfileExists(dataDir, id string) bool {
	if id == LegacyProfileID {
		fi, err := os.Stat(OvpnPath(dataDir))
		return err == nil && !fi.IsDir()
	}
	if !IsValidProfileID(id) {
		return false
	}
	fi, err := os.Stat(OvpnPath(ProfileDir(dataDir, id)))
	return err == nil && !fi.IsDir()
}

// ReadProfileOvpn 读取指定配置项的 .ovpn 原文。
func ReadProfileOvpn(dataDir, id string) (string, error) {
	if id != LegacyProfileID && !IsValidProfileID(id) {
		return "", fmt.Errorf("无效的配置项 ID")
	}
	b, err := os.ReadFile(OvpnPath(ProfileDir(dataDir, id)))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// connectionBlockRe 匹配顶层 <connection>...</connection> 配置块（OpenVPN 多连接配置）。
var connectionBlockRe = regexp.MustCompile(`(?is)<connection(?:\s[^>]*)?>.*?</connection\s*>`)
var connectionCloseRe = regexp.MustCompile(`(?i)</connection\s*>`)

type ovpnPart struct {
	Content string
	Index   int
}

// connectionInner 去掉 <connection> 标签，只保留内部选项。
func connectionInner(block string) string {
	open := strings.Index(block, ">")
	loc := connectionCloseRe.FindStringIndex(block)
	if open < 0 || loc == nil || loc[0] <= open {
		return block
	}
	return block[open+1 : loc[0]]
}

// splitOvpnParts 把上传内容拆成多个独立配置：
//   - 无 <connection> 块：整个文件为一个配置；
//   - 单个 <connection> 块：展开标签，保留为一个配置；
//   - 多个 <connection> 块：每个块拆成一个独立配置（其余块移除），以便分别连接/断开。
func splitOvpnParts(content string) []ovpnPart {
	ranges := connectionBlockRe.FindAllStringIndex(content, -1)
	switch len(ranges) {
	case 0:
		return []ovpnPart{{Content: content, Index: 0}}
	case 1:
		r := ranges[0]
		inner := strings.Trim(connectionInner(content[r[0]:r[1]]), "\r\n")
		unwrapped := content[:r[0]] + inner + "\n" + content[r[1]:]
		return []ovpnPart{{Content: unwrapped, Index: 0}}
	}
	parts := make([]ovpnPart, 0, len(ranges))
	for i := range ranges {
		var b strings.Builder
		last := 0
		for j, rr := range ranges {
			b.WriteString(content[last:rr[0]])
			if j == i {
				b.WriteString(strings.Trim(connectionInner(content[rr[0]:rr[1]]), "\r\n"))
				b.WriteString("\n")
			}
			last = rr[1]
		}
		b.WriteString(content[last:])
		parts = append(parts, ovpnPart{Content: b.String(), Index: i})
	}
	return parts
}

func ovpnPartName(source string, index int, multi bool, info Info) string {
	base := sourceBaseName(source)
	if !multi {
		return truncateRunes(base, 80)
	}
	name := fmt.Sprintf("%s #%d", base, index+1)
	if len(info.Remotes) > 0 {
		r := info.Remotes[0]
		name += fmt.Sprintf(" (%s:%s)", r.Host, r.Port)
	}
	return truncateRunes(name, 120)
}

// SaveProfiles 保存上传的 .ovpn：按文件名来源覆盖旧配置项；文件内含多个 <connection> 块时
// 拆分为多个配置项（各自独立目录、独立账号密码与连接状态）。返回本次保存的配置项元数据与解析信息。
func SaveProfiles(dataDir, sourceName, content, username, password string) ([]ProfileMeta, []Info, error) {
	sourceName = strings.TrimSpace(strings.ReplaceAll(sourceName, "\\", "/"))
	sourceName = filepath.Base(sourceName)
	if sourceName == "" || sourceName == "." || sourceName == "/" {
		sourceName = ovpnFileName
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if strings.TrimSpace(content) == "" {
		return nil, nil, fmt.Errorf(".ovpn 内容不能为空")
	}
	if len(content) > 2<<20 {
		return nil, nil, fmt.Errorf(".ovpn 文件过大（上限 2MB）")
	}
	username = strings.TrimSpace(username)
	if (username == "") != (password == "") {
		return nil, nil, fmt.Errorf("用户名与密码需同时填写")
	}
	if strings.ContainsAny(username, "\r\n") || strings.ContainsAny(password, "\r\n") {
		return nil, nil, fmt.Errorf("用户名/密码不能包含换行符")
	}

	parts := splitOvpnParts(content)
	multi := len(parts) > 1

	type prepared struct {
		meta    ProfileMeta
		info    Info
		dir     string
		content string
	}
	preps := make([]prepared, 0, len(parts))
	seenIDs := map[string]bool{}
	for i, part := range parts {
		partContent := strings.ReplaceAll(part.Content, "\r\n", "\n")
		if strings.TrimSpace(partContent) == "" {
			if multi {
				return nil, nil, fmt.Errorf("第 %d 个配置内容为空", i+1)
			}
			return nil, nil, fmt.Errorf(".ovpn 内容不能为空")
		}
		info, err := validateOvpnContent(partContent)
		if err != nil {
			if multi {
				return nil, nil, fmt.Errorf("第 %d 个配置无效: %w", i+1, err)
			}
			return nil, nil, err
		}
		id := profileIDFor(sourceName, part.Index)
		if seenIDs[id] {
			continue
		}
		seenIDs[id] = true
		meta := ProfileMeta{
			ID:              id,
			Name:            ovpnPartName(sourceName, i, multi, info),
			Source:          sourceName,
			ConnectionIndex: part.Index,
			CreatedAt:       time.Now(),
		}
		preps = append(preps, prepared{meta: meta, info: info, dir: ProfileDir(dataDir, id), content: partContent})
	}

	created := make([]ProfileMeta, 0, len(preps))
	infos := make([]Info, 0, len(preps))
	for _, p := range preps {
		if err := EnsureDataDir(p.dir); err != nil {
			return nil, nil, err
		}
		if err := writeFileAtomic(OvpnPath(p.dir), []byte(p.content), 0o600); err != nil {
			return nil, nil, fmt.Errorf("保存 .ovpn 失败: %w", err)
		}
		// 配置变更后旧的运行时配置失效
		_ = os.Remove(RuntimePath(p.dir))
		if err := writeProfileMeta(p.dir, p.meta); err != nil {
			return nil, nil, fmt.Errorf("写入配置项元数据失败: %w", err)
		}
		if username != "" && password != "" {
			if err := SaveAuth(p.dir, username, password); err != nil {
				return nil, nil, err
			}
		}
		created = append(created, p.meta)
		infos = append(infos, p.info)
	}

	// 清理同一来源文件中已不存在的旧配置项
	for _, old := range ListProfiles(dataDir) {
		if old.ID == LegacyProfileID {
			continue
		}
		if old.Source == sourceName && !seenIDs[old.ID] {
			_ = os.RemoveAll(ProfileDir(dataDir, old.ID))
		}
	}
	return created, infos, nil
}

// SaveProfileAuth 保存/清除指定配置项的账号密码。
func SaveProfileAuth(dataDir, id, username, password string, clear bool) error {
	if !ProfileExists(dataDir, id) {
		return fmt.Errorf("%w: 配置项不存在", os.ErrNotExist)
	}
	dir := ProfileDir(dataDir, id)
	if clear {
		return SaveAuth(dir, "", "")
	}
	return SaveAuth(dir, username, password)
}

// DeleteProfile 删除配置项（legacy 只删除根目录下的单文件及其运行时文件）。
func DeleteProfile(dataDir, id string) error {
	if id == LegacyProfileID {
		var firstErr error
		for _, p := range []string{OvpnPath(dataDir), AuthPath(dataDir), RuntimePath(dataDir), LogPath(dataDir)} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	}
	if !IsValidProfileID(id) {
		return fmt.Errorf("无效的配置项 ID")
	}
	dir := ProfileDir(dataDir, id)
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: 配置项不存在", os.ErrNotExist)
		}
		return err
	}
	return os.RemoveAll(dir)
}

// LogFilePathFor 返回指定配置项的日志文件路径（不存在配置项时仍返回其预期路径）。
func LogFilePathFor(dataDir, id string) string {
	if id == LegacyProfileID || !IsValidProfileID(id) {
		return LogPath(dataDir)
	}
	return LogPath(ProfileDir(dataDir, id))
}
