// WAN Manager 前端模块 — OpenVPN 客户端插件与多配置项管理

let _ovpnConfig = null;
let _ovpnStatus = null;
let _ovpnRules = [];
let _ovpnWanList = [];
let _ovpnTimer = null;
let _ovpnSelectedId = '';
let _ovpnLastUpload = '';

function _ovpnSplitLines(v) {
    return String(v || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean);
}

function _ovpnProfiles() {
    return (_ovpnStatus && Array.isArray(_ovpnStatus.profiles)) ? _ovpnStatus.profiles : [];
}

function _ovpnSyncSelectedProfile() {
    const profiles = _ovpnProfiles();
    const ids = profiles.map(p => p.id);
    if (_ovpnSelectedId && ids.indexOf(_ovpnSelectedId) >= 0) return;
    const activeId = (_ovpnStatus && _ovpnStatus.active_profile) || '';
    if (activeId && ids.indexOf(activeId) >= 0) {
        _ovpnSelectedId = activeId;
    } else {
        _ovpnSelectedId = ids.length ? ids[0] : '';
    }
}

async function loadOpenVPN() {
    try {
        const res = await fetch('/api/v1/openvpn');
        if (res.status === 401) return;
        const data = await res.json();
        if (!res.ok) {
            showToast(data.message || '加载 OpenVPN 状态失败', 'error');
            return;
        }
        _ovpnConfig = data.config || {};
        _ovpnStatus = data.status || {};
        _ovpnWanList = data.wan_list || [];
        _ovpnRules = Array.isArray(_ovpnConfig.rules) ? _ovpnConfig.rules : [];
        _ovpnSyncSelectedProfile();
        fillOVPNForm();
        renderOVPNRules();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus(data);
    } catch (e) {
        console.error('loadOpenVPN failed:', e);
    }
    if (!_ovpnTimer) {
        _ovpnTimer = setInterval(refreshOpenVPNStatus, 5000);
    }
}

async function refreshOpenVPNStatus() {
    const page = document.getElementById('openvpn');
    if (!page || !page.classList.contains('active')) return;
    try {
        const res = await fetch('/api/v1/openvpn');
        if (!res.ok) return;
        const data = await res.json();
        if (data.config) _ovpnConfig = data.config;
        if (data.status) _ovpnStatus = data.status;
        _ovpnSyncSelectedProfile();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus(data);
    } catch (e) {
        // 静默忽略轮询错误
    }
}

function fillOVPNForm() {
    const cfg = _ovpnConfig || {};
    const bindSel = document.getElementById('ovpnBindWAN');
    if (bindSel) {
        bindSel.innerHTML = '<option value="">自动（选择第一个可用 WAN）</option>' +
            _ovpnWanList.map(w => `<option value="${escapeHtml(w)}">${escapeHtml(w)}</option>`).join('');
        bindSel.value = cfg.bind_wan || '';
    }
    const modeSel = document.getElementById('ovpnMode');
    if (modeSel) modeSel.value = cfg.mode || 'split';
    const setVal = (id, v) => { const el = document.getElementById(id); if (el) el.value = v; };
    const setChecked = (id, v) => { const el = document.getElementById(id); if (el) el.checked = !!v; };
    setVal('ovpnLanInterface', cfg.lan_interface || 'br-lan');
    setVal('ovpnTable', cfg.table || 102);
    setChecked('ovpnBlockIPv6', cfg.block_ipv6);
}

function _ovpnStateText(p) {
    if (p.connected) return '已连接';
    if (p.running) return '连接中';
    if (p.active) return p.last_error ? '连接失败' : '等待启动';
    if (p.last_error) return '连接失败';
    return '未连接';
}

function _ovpnStateHtml(p) {
    if (p.connected) {
        let html = '<span style="color: var(--success); font-weight: 600;">● 已连接</span>';
        if (p.device) html += `　设备：<code>${escapeHtml(p.device)}</code>`;
        if (p.connected_at) html += `<div style="font-size:12px; color: var(--text-muted);">连接时间：${escapeHtml(new Date(p.connected_at).toLocaleString())}</div>`;
        return html;
    }
    if (p.running) {
        let html = '<span style="color: var(--warning); font-weight: 600;">● 连接中</span>';
        if (p.pid) html += `　PID：${escapeHtml(p.pid)}`;
        return html;
    }
    if (p.active && !p.last_error) {
        return '<span style="color: var(--warning); font-weight: 600;">● 等待启动</span>';
    }
    if (p.last_error) {
        return `<span style="color: #ef5350; font-weight: 600;">● 连接失败</span><div style="font-size:12px; color:#ef5350; word-break:break-all;">${escapeHtml(p.last_error)}</div>`;
    }
    return '<span style="color: var(--text-muted); font-weight: 600;">● 未连接</span>';
}

function renderOVPNStatus() {
    const st = _ovpnStatus || {};
    const cfg = _ovpnConfig || {};

    const installEl = document.getElementById('ovpnInstallStatus');
    const installBtn = document.getElementById('ovpnInstallBtn');
    const topEl = document.getElementById('ovpnTopStatus');
    const binEl = document.getElementById('ovpnBinaryPath');
    if (installBtn) installBtn.disabled = !!st.installing;
    if (installEl) {
        if (st.installing) {
            installEl.innerHTML = `<span style="color: var(--warning);">安装中：${escapeHtml(st.install_message || '下载中...')}</span>`;
        } else if (st.installed) {
            const src = st.plugin_source ? `（${escapeHtml(st.plugin_source)}）` : '';
            installEl.innerHTML = `<span style="color: var(--success);">插件已安装</span>${src}`;
            if (installBtn) installBtn.textContent = '重新安装插件';
        } else {
            installEl.innerHTML = '<span style="color: #ef5350;">插件未安装</span>（点击右侧按钮从 OpenWrt 官方软件源下载）';
            if (installBtn) installBtn.textContent = '安装插件';
        }
    }
    if (st.install_error) {
        if (installEl) installEl.innerHTML += `<div style="color:#ef5350; font-size:12px; margin-top:4px;">安装失败：${escapeHtml(st.install_error)}</div>`;
    }
    if (binEl) binEl.textContent = `可执行文件：${st.binary_path || cfg.binary_path || '-'}　数据目录：${st.data_dir || '-'}`;

    const profiles = _ovpnProfiles();
    const active = profiles.find(p => p.active);
    if (topEl) {
        if (active) {
            if (active.connected) topEl.textContent = `已连接 · ${active.name}${active.device ? ' · ' + active.device : ''}`;
            else if (active.running) topEl.textContent = `正在连接... · ${active.name}`;
            else if (active.last_error) topEl.textContent = `连接失败 · ${active.name}`;
            else topEl.textContent = `等待启动 · ${active.name}`;
        } else if (profiles.length === 0) {
            topEl.textContent = '未上传配置项';
        } else {
            topEl.textContent = '未连接（选择配置项后点击连接）';
        }
    }

    const conn = document.getElementById('ovpnConnStatus');
    if (conn) {
        const lines = [];
        const modeLabel = (cfg.mode === 'global') ? '全局模式' : '规则分流';
        lines.push(`<div>分流模式：${escapeHtml(modeLabel)}　路由表：${escapeHtml(cfg.table || 102)}　底层 WAN：${escapeHtml(cfg.bind_wan || '自动')}　配置项数量：${profiles.length}</div>`);
        if (active) {
            lines.push(`<div>当前配置项：<strong>${escapeHtml(active.name)}</strong>${active.source ? `（${escapeHtml(active.source)}）` : ''}</div>`);
            lines.push(`<div>状态：${_ovpnStateHtml(active)}</div>`);
        } else {
            lines.push('<div>状态：<span style="color: var(--text-muted); font-weight: 600;">● 未连接</span></div>');
        }
        if (!active && st.last_error) {
            lines.push(`<div style="color:#ef5350;">错误：${escapeHtml(st.last_error)}</div>`);
        }
        conn.innerHTML = lines.join('');
    }

    const logEl = document.getElementById('ovpnLogs');
    if (logEl) {
        const logs = st.logs || [];
        logEl.textContent = logs.length ? logs.join('\n') : '暂无日志';
        logEl.scrollTop = logEl.scrollHeight;
    }
    const logPathEl = document.getElementById('ovpnLogPath');
    if (logPathEl) logPathEl.textContent = st.log_file ? `日志文件：${st.log_file}` : '';
}

function renderOVPNProfiles() {
    const st = _ovpnStatus || {};
    const profiles = _ovpnProfiles();

    const sel = document.getElementById('ovpnProfileSelect');
    if (sel) {
        if (profiles.length === 0) {
            sel.innerHTML = '<option value="">（暂无配置项）</option>';
            sel.value = '';
        } else {
            sel.innerHTML = profiles.map(p => {
                const src = p.source ? ` · ${p.source}` : '';
                return `<option value="${escapeHtml(p.id)}">${escapeHtml(p.name || p.id)} · ${escapeHtml(_ovpnStateText(p))}${escapeHtml(src)}</option>`;
            }).join('');
            sel.value = _ovpnSelectedId || '';
        }
    }
    const btnConn = document.getElementById('ovpnConnectBtn');
    const btnDisc = document.getElementById('ovpnDisconnectBtn');
    if (btnConn) btnConn.disabled = !_ovpnSelectedId;
    if (btnDisc) btnDisc.disabled = !profiles.some(p => p.active || p.running || p.connected);

    const div = document.getElementById('ovpnProfiles');
    if (!div) return;
    if (profiles.length === 0) {
        div.innerHTML = '<div class="empty-state">暂无 .ovpn 配置项，请先在上方上传 .ovpn 文件</div>';
        return;
    }
    div.innerHTML = `
        <table class="rule-table">
            <thead>
                <tr>
                    <th>选择</th>
                    <th>配置项</th>
                    <th>远端 / 协议</th>
                    <th>账号凭据</th>
                    <th>连接状态</th>
                    <th>操作</th>
                </tr>
            </thead>
            <tbody>
                ${profiles.map(p => {
                    const info = p.ovpn_info || {};
                    const remotes = (info.remotes || []).map(r => `${escapeHtml(r.host)}:${escapeHtml(r.port)}${r.proto ? '/' + escapeHtml(r.proto) : ''}`).join('<br>') || '-';
                    const proto = info.proto ? `<div style="font-size:12px; color: var(--text-muted);">proto ${escapeHtml(info.proto)} · dev ${escapeHtml(info.dev || 'tun')}</div>` : '';
                    let authHtml;
                    if (p.auth_saved) authHtml = '<span style="color: var(--success);">已保存</span>';
                    else if (!info.has_user_pass) authHtml = '<span style="color: var(--text-muted);">无需认证</span>';
                    else if (info.inline_auth) authHtml = '<span style="color: var(--text-muted);">内联凭据</span>';
                    else authHtml = '<span style="color: var(--warning);">未填写</span>';
                    const busy = p.active || p.running || p.connected;
                    const primaryBtn = busy
                        ? `<button class="btn btn-danger" onclick="disconnectProfile('${escapeHtml(p.id)}')">断开</button>`
                        : `<button class="btn btn-primary" onclick="connectProfile('${escapeHtml(p.id)}')">连接</button>`;
                    return `
                    <tr>
                        <td>
                            <input type="radio" name="ovpnProfileSel" value="${escapeHtml(p.id)}" ${p.id === _ovpnSelectedId ? 'checked' : ''} onclick="selectOVPNProfile(this.value)">
                        </td>
                        <td>
                            <div>${escapeHtml(p.name || p.id)}</div>
                            ${p.source ? `<div style="font-size:12px; color: var(--text-muted);">来源：${escapeHtml(p.source)}</div>` : ''}
                        </td>
                        <td>${remotes}${proto}</td>
                        <td>${authHtml}</td>
                        <td>${_ovpnStateHtml(p)}</td>
                        <td style="white-space: nowrap;">
                            ${primaryBtn}
                            <button class="btn btn-secondary" onclick="openOvpnAuthModal('${escapeHtml(p.id)}')">账号密码</button>
                            <button class="btn btn-danger" onclick="deleteOvpnProfile('${escapeHtml(p.id)}')">删除</button>
                        </td>
                    </tr>`;
                }).join('')}
            </tbody>
        </table>
    `;
}

function renderOVPNUploadStatus(data) {
    const el = document.getElementById('ovpnUploadStatus');
    if (!el) return;
    const st = (data && data.status) || _ovpnStatus || {};
    const profiles = (st.profiles || []);
    const parts = [];
    if (_ovpnLastUpload) parts.push(escapeHtml(_ovpnLastUpload));
    parts.push(`当前共 ${profiles.length} 个配置项；每个配置项可单独编辑账号密码并连接/断开（同一时间仅允许一个配置项在线）。`);
    el.innerHTML = parts.join('<br>');
}

function renderOVPNRules() {
    const div = document.getElementById('ovpnRules');
    if (!div) return;
    const rules = _ovpnRules || [];
    if (rules.length === 0) {
        div.innerHTML = '<div class="empty-state">暂无 VPN 分流规则，点击右上角「添加分流规则」创建</div>';
        return;
    }
    const joinList = (arr, emptyText) => {
        if (!arr || arr.length === 0) return `<span style="color: var(--text-muted);">${emptyText}</span>`;
        return arr.map(v => `<code style="font-size: 12px;">${escapeHtml(v)}</code>`).join('<br>');
    };
    div.innerHTML = `
        <table class="rule-table">
            <thead>
                <tr>
                    <th>名称</th>
                    <th>源设备 MAC</th>
                    <th>源 IP / CIDR</th>
                    <th>目标 IP / CIDR</th>
                    <th>目标域名</th>
                    <th>状态</th>
                    <th>操作</th>
                </tr>
            </thead>
            <tbody>
                ${rules.map((r, i) => `
                    <tr>
                        <td>${escapeHtml(r.name || '-')}</td>
                        <td>${joinList(r.devices, '-')}</td>
                        <td>${joinList(r.src_ips, '-')}</td>
                        <td>${joinList(r.dst_ips, '-')}</td>
                        <td>${joinList(r.domains, '-')}</td>
                        <td>${r.enabled ? '<span style="color: var(--success);">已启用</span>' : '<span style="color: var(--text-muted);">已禁用</span>'}</td>
                        <td>
                            <button class="btn btn-secondary" onclick="openOpenVPNRuleModal(${i})">编辑</button>
                            <button class="btn btn-danger" onclick="deleteOpenVPNRule(${i})">删除</button>
                        </td>
                    </tr>
                `).join('')}
            </tbody>
        </table>
    `;
}

function _collectOVPNFormConfig() {
    const tableRaw = (document.getElementById('ovpnTable') || {}).value || '';
    const table = tableRaw.trim() === '' ? 102 : parseInt(tableRaw, 10);
    if (isNaN(table) || table < 1 || table > 252) {
        throw new Error('VPN 路由表编号必须为 1-252 的整数');
    }
    return {
        enabled: !!(_ovpnConfig && _ovpnConfig.enabled),
        active_profile: (_ovpnConfig && _ovpnConfig.active_profile) || '',
        mode: document.getElementById('ovpnMode').value,
        bind_wan: document.getElementById('ovpnBindWAN').value,
        lan_interface: (document.getElementById('ovpnLanInterface').value || '').trim() || 'br-lan',
        block_ipv6: !!document.getElementById('ovpnBlockIPv6').checked,
        table: table,
        data_dir: (_ovpnConfig && _ovpnConfig.data_dir) || '',
        binary_path: (_ovpnConfig && _ovpnConfig.binary_path) || '',
        download_url: (_ovpnConfig && _ovpnConfig.download_url) || '',
        rules: _ovpnRules || []
    };
}

async function _putOpenVPNConfig(cfg) {
    const res = await fetch('/api/v1/openvpn', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(cfg)
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || '保存 OpenVPN 设置失败');
    return data;
}

function _applyOVPNResponse(data) {
    if (data.config) _ovpnConfig = data.config;
    if (data.status) _ovpnStatus = data.status;
    _ovpnRules = (_ovpnConfig && Array.isArray(_ovpnConfig.rules)) ? _ovpnConfig.rules : [];
    _ovpnSyncSelectedProfile();
}

async function saveOpenVPNConfig() {
    let cfg;
    try {
        cfg = _collectOVPNFormConfig();
    } catch (e) {
        showToast(e.message, 'error');
        return;
    }
    try {
        const data = await _putOpenVPNConfig(cfg);
        _applyOVPNResponse(data);
        fillOVPNForm();
        renderOVPNRules();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus(data);
        showToast(data.message || 'OpenVPN 设置已保存', 'success');
    } catch (e) {
        showToast(e.message || '保存失败', 'error');
    }
}

async function installOpenVPN() {
    const btn = document.getElementById('ovpnInstallBtn');
    if (btn) btn.disabled = true;
    const stEl = document.getElementById('ovpnInstallStatus');
    if (stEl) stEl.innerHTML = '<span style="color: var(--warning);">正在下载并安装插件，请稍候...</span>';
    try {
        const res = await fetch('/api/v1/openvpn/install', { method: 'POST' });
        const data = await res.json();
        if (!res.ok) {
            showToast(data.message || '插件安装失败', 'error');
            if (data.status) { _ovpnStatus = data.status; }
            renderOVPNStatus();
            renderOVPNProfiles();
            return;
        }
        showToast(data.message || '插件安装成功', 'success');
        await loadOpenVPN();
    } catch (e) {
        showToast('插件安装失败：' + (e.message || '网络错误'), 'error');
        if (btn) btn.disabled = false;
    }
}

async function _postOvpnProfiles(body) {
    const res = await fetch('/api/v1/openvpn/profiles', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || '上传失败');
    return data;
}

async function uploadOvpn() {
    const fileInput = document.getElementById('ovpnFile');
    const files = (fileInput && fileInput.files) ? Array.from(fileInput.files) : [];
    if (!files.length) {
        showToast('请先选择 .ovpn 文件', 'error');
        return;
    }
    const username = (document.getElementById('ovpnUsername').value || '').trim();
    const password = document.getElementById('ovpnPassword').value || '';
    if ((username && !password) || (!username && password)) {
        showToast('用户名与密码需同时填写（或都留空）', 'error');
        return;
    }
    let okFiles = 0;
    let totalProfiles = 0;
    const errors = [];
    for (const file of files) {
        if (file.size > 2 * 1024 * 1024) {
            errors.push(`${file.name}: 文件过大（上限 2MB）`);
            continue;
        }
        try {
            const content = await file.text();
            const body = { filename: file.name, content: content };
            if (username || password) { body.username = username; body.password = password; }
            const data = await _postOvpnProfiles(body);
            okFiles++;
            totalProfiles += (data.profiles || []).length;
        } catch (e) {
            errors.push(`${file.name}: ${e.message || '上传失败'}`);
        }
    }
    if (okFiles > 0) {
        _ovpnLastUpload = `最近上传成功 ${okFiles} 个文件，生成/更新 ${totalProfiles} 个配置项`;
        const pwdEl = document.getElementById('ovpnPassword');
        if (pwdEl) pwdEl.value = '';
    }
    if (fileInput) fileInput.value = '';
    await loadOpenVPN();
    if (errors.length) showToast(`部分文件上传失败：${errors.join('；')}`, 'error');
    else if (okFiles > 0) showToast(`上传成功：${okFiles} 个文件 / ${totalProfiles} 个配置项`, 'success');
}

function selectOVPNProfile(id) {
    _ovpnSelectedId = id || '';
    renderOVPNProfiles();
}

function connectSelectedProfile() {
    if (!_ovpnSelectedId) {
        showToast('请先选择或上传一个配置项', 'error');
        return;
    }
    connectProfile(_ovpnSelectedId);
}

function disconnectSelectedProfile() {
    const profiles = _ovpnProfiles();
    const active = profiles.find(p => p.active || p.running || p.connected);
    const target = active ? active.id : _ovpnSelectedId;
    if (!target) {
        showToast('当前没有可断开的配置项', 'error');
        return;
    }
    disconnectProfile(target);
}

async function _postProfileAction(id, action) {
    const res = await fetch(`/api/v1/openvpn/profiles/${encodeURIComponent(id)}/${action}`, { method: 'POST' });
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || '操作失败');
    return data;
}

async function connectProfile(id) {
    try {
        const data = await _postProfileAction(id, 'connect');
        if (data.status) _ovpnStatus = data.status;
        _ovpnSelectedId = id;
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus();
        const p = _ovpnProfiles().find(x => x.id === id);
        if (p && p.last_error) showToast(`连接失败：${p.last_error}`, 'error');
        else showToast(data.message || '正在连接所选配置项', 'success');
    } catch (e) {
        showToast(e.message || '连接失败', 'error');
    }
}

async function disconnectProfile(id) {
    try {
        const data = await _postProfileAction(id, 'disconnect');
        if (data.status) _ovpnStatus = data.status;
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus();
        showToast(data.message || '已断开连接', 'success');
    } catch (e) {
        showToast(e.message || '断开失败', 'error');
    }
}

function openOvpnAuthModal(id) {
    const modal = document.getElementById('ovpnAuthModal');
    if (!modal) return;
    const p = _ovpnProfiles().find(x => x.id === id);
    document.getElementById('ovpnAuthProfileId').value = id;
    document.getElementById('ovpnAuthProfileName').textContent = p ? (p.name || p.id) : id;
    document.getElementById('ovpnAuthUsername').value = '';
    document.getElementById('ovpnAuthPassword').value = '';
    const err = document.getElementById('ovpnAuthError');
    if (err) err.style.display = 'none';
    modal.style.display = 'flex';
}

function closeOvpnAuthModal() {
    const modal = document.getElementById('ovpnAuthModal');
    if (modal) modal.style.display = 'none';
}

function _showOvpnAuthError(msg) {
    const err = document.getElementById('ovpnAuthError');
    if (err) { err.textContent = msg; err.style.display = 'block'; }
}

async function _putProfileAuth(id, body) {
    const res = await fetch(`/api/v1/openvpn/profiles/${encodeURIComponent(id)}/auth`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || '保存账号密码失败');
    return data;
}

async function saveOvpnAuth() {
    const id = document.getElementById('ovpnAuthProfileId').value;
    const username = (document.getElementById('ovpnAuthUsername').value || '').trim();
    const password = document.getElementById('ovpnAuthPassword').value || '';
    if (!username || !password) {
        _showOvpnAuthError('请同时填写用户名与密码；如需清除请点击「清除已保存账号密码」');
        return;
    }
    try {
        const data = await _putProfileAuth(id, { username: username, password: password });
        if (data.status) _ovpnStatus = data.status;
        closeOvpnAuthModal();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus();
        showToast(data.message || '账号密码已保存', 'success');
    } catch (e) {
        _showOvpnAuthError(e.message || '保存账号密码失败');
    }
}

async function clearOvpnAuth() {
    const id = document.getElementById('ovpnAuthProfileId').value;
    if (!confirm('确定清除该配置项已保存的账号密码吗？')) return;
    try {
        const data = await _putProfileAuth(id, { clear_auth: true });
        if (data.status) _ovpnStatus = data.status;
        closeOvpnAuthModal();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus();
        showToast(data.message || '账号密码已清除', 'success');
    } catch (e) {
        _showOvpnAuthError(e.message || '清除账号密码失败');
    }
}

async function deleteOvpnProfile(id) {
    const p = _ovpnProfiles().find(x => x.id === id);
    const name = p ? (p.name || p.id) : id;
    if (!confirm(`确定删除配置项「${name}」吗？（若正在连接会先断开并清理分流规则）`)) return;
    try {
        const res = await fetch(`/api/v1/openvpn/profiles/${encodeURIComponent(id)}`, { method: 'DELETE' });
        const data = await res.json();
        if (!res.ok) {
            showToast(data.message || '删除失败', 'error');
            return;
        }
        if (data.status) _ovpnStatus = data.status;
        if (_ovpnSelectedId === id) _ovpnSelectedId = '';
        _ovpnSyncSelectedProfile();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus();
        showToast(data.message || '已删除配置项', 'success');
    } catch (e) {
        showToast('删除失败：' + (e.message || '网络错误'), 'error');
    }
}

function openOpenVPNRuleModal(idx) {
    const modal = document.getElementById('openvpnRuleModal');
    if (!modal) return;
    const r = (idx >= 0 && _ovpnRules[idx]) ? _ovpnRules[idx] : {
        name: '', enabled: true, devices: [], src_ips: [], dst_ips: [], domains: []
    };
    document.getElementById('ovpnRuleModalTitle').textContent = idx >= 0 ? '编辑 VPN 分流规则' : '添加 VPN 分流规则';
    document.getElementById('ovpnRuleEditIdx').value = idx;
    document.getElementById('ovpnRuleName').value = r.name || '';
    document.getElementById('ovpnRuleEnabled').checked = idx >= 0 ? !!r.enabled : true;
    document.getElementById('ovpnRuleDevices').value = (r.devices || []).join('\n');
    document.getElementById('ovpnRuleSrcIPs').value = (r.src_ips || []).join('\n');
    document.getElementById('ovpnRuleDstIPs').value = (r.dst_ips || []).join('\n');
    document.getElementById('ovpnRuleDomains').value = (r.domains || []).join('\n');
    const err = document.getElementById('ovpnRuleError');
    if (err) err.style.display = 'none';
    modal.style.display = 'flex';
}

function closeOpenVPNRuleModal() {
    const modal = document.getElementById('openvpnRuleModal');
    if (modal) modal.style.display = 'none';
}

async function submitOpenVPNRule(event) {
    if (event) event.preventDefault();
    const errEl = document.getElementById('ovpnRuleError');
    if (errEl) errEl.style.display = 'none';
    const idx = parseInt(document.getElementById('ovpnRuleEditIdx').value, 10);
    const rule = {
        name: (document.getElementById('ovpnRuleName').value || '').trim(),
        enabled: document.getElementById('ovpnRuleEnabled').checked,
        devices: _ovpnSplitLines(document.getElementById('ovpnRuleDevices').value),
        src_ips: _ovpnSplitLines(document.getElementById('ovpnRuleSrcIPs').value),
        dst_ips: _ovpnSplitLines(document.getElementById('ovpnRuleDstIPs').value),
        domains: _ovpnSplitLines(document.getElementById('ovpnRuleDomains').value)
    };
    if (!rule.name) {
        if (errEl) { errEl.textContent = '请填写规则名称'; errEl.style.display = 'block'; }
        return;
    }
    const oldRules = _ovpnRules.map(r => JSON.parse(JSON.stringify(r)));
    const nextRules = _ovpnRules.slice();
    if (idx >= 0 && idx < nextRules.length) {
        nextRules[idx] = rule;
    } else {
        nextRules.push(rule);
    }
    _ovpnRules = nextRules;
    let cfg;
    try {
        cfg = _collectOVPNFormConfig();
    } catch (e) {
        _ovpnRules = oldRules; renderOVPNRules();
        if (errEl) { errEl.textContent = e.message; errEl.style.display = 'block'; }
        return;
    }
    try {
        const data = await _putOpenVPNConfig(cfg);
        _applyOVPNResponse(data);
        closeOpenVPNRuleModal();
        renderOVPNRules();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus(data);
        showToast('VPN 分流规则已保存', 'success');
    } catch (e) {
        _ovpnRules = oldRules;
        renderOVPNRules();
        if (errEl) { errEl.textContent = e.message || '保存失败'; errEl.style.display = 'block'; }
    }
}

async function deleteOpenVPNRule(idx) {
    const r = _ovpnRules[idx];
    if (!r) return;
    if (!confirm(`确定删除 VPN 分流规则 "${r.name}" 吗？`)) return;
    const oldRules = _ovpnRules.map(x => JSON.parse(JSON.stringify(x)));
    const nextRules = _ovpnRules.slice();
    nextRules.splice(idx, 1);
    _ovpnRules = nextRules;
    let cfg;
    try {
        cfg = _collectOVPNFormConfig();
    } catch (e) {
        _ovpnRules = oldRules; renderOVPNRules();
        showToast(e.message, 'error');
        return;
    }
    try {
        const data = await _putOpenVPNConfig(cfg);
        _applyOVPNResponse(data);
        renderOVPNRules();
        renderOVPNStatus();
        renderOVPNProfiles();
        renderOVPNUploadStatus(data);
        showToast('VPN 分流规则已删除', 'success');
    } catch (e) {
        _ovpnRules = oldRules;
        renderOVPNRules();
        showToast(e.message || '删除失败', 'error');
    }
}
