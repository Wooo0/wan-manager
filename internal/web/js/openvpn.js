// WAN Manager 前端模块 — OpenVPN 客户端插件管理

let _ovpnConfig = null;
let _ovpnStatus = null;
let _ovpnRules = [];
let _ovpnWanList = [];
let _ovpnTimer = null;

function _ovpnSplitLines(v) {
    return String(v || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean);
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
        fillOVPNForm();
        renderOVPNRules();
        renderOVPNStatus();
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
        renderOVPNStatus();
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
    setChecked('ovpnEnabled', cfg.enabled);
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
            installEl.innerHTML = '<span style="color: #ef5350;">插件未安装</span>（点击右侧按钮从 OpenWrt 软件源下载，失败自动回退 Release 静态版）';
            if (installBtn) installBtn.textContent = '安装插件';
        }
    }
    if (st.install_error) {
        if (installEl) installEl.innerHTML += `<div style="color:#ef5350; font-size:12px; margin-top:4px;">安装失败：${escapeHtml(st.install_error)}</div>`;
    }
    if (binEl) binEl.textContent = `可执行文件：${st.binary_path || cfg.binary_path || '-'}　数据目录：${st.data_dir || '-'}`;
    if (topEl) {
        if (!cfg.enabled) topEl.textContent = 'OpenVPN 已关闭';
        else if (st.connected) topEl.textContent = `已连接${st.device ? ' · ' + st.device : ''}`;
        else if (st.running) topEl.textContent = '正在连接...';
        else topEl.textContent = 'OpenVPN 已启用 · 未连接';
    }

    const conn = document.getElementById('ovpnConnStatus');
    if (conn) {
        const lines = [];
        const modeLabel = (cfg.mode === 'global') ? '全局模式' : '规则分流';
        lines.push(`<div>开关：${cfg.enabled ? '<span style="color: var(--success);">已启用</span>' : '<span style="color: var(--text-muted);">已关闭</span>'}　模式：${escapeHtml(modeLabel)}　路由表：${escapeHtml(cfg.table || 102)}　底层 WAN：${escapeHtml(cfg.bind_wan || '自动')}</div>`);
        let stateHtml;
        if (st.connected) {
            stateHtml = '<span style="color: var(--success); font-weight: 600;">● 已连接</span>';
            if (st.device) stateHtml += `　设备：<code>${escapeHtml(st.device)}</code>`;
            if (st.connected_at) stateHtml += `　连接时间：${escapeHtml(new Date(st.connected_at).toLocaleString())}`;
        } else if (st.running) {
            stateHtml = '<span style="color: var(--warning); font-weight: 600;">● 连接中</span>';
            if (st.pid) stateHtml += `　PID：${st.pid}`;
        } else {
            stateHtml = '<span style="color: var(--text-muted); font-weight: 600;">● 未运行</span>';
        }
        lines.push(`<div>状态：${stateHtml}</div>`);
        if (st.last_error) {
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
    if (logPathEl) logPathEl.textContent = cfg.data_dir ? `日志文件：${cfg.data_dir}/openvpn.log` : '';
}

function renderOVPNUploadStatus(data) {
    const el = document.getElementById('ovpnUploadStatus');
    if (!el) return;
    const st = (data && data.status) || _ovpnStatus || {};
    const info = st.ovpn_info;
    const parts = [];
    if (st.ovpn_uploaded && info) {
        const remotes = (info.remotes || []).map(r => `${r.host}:${r.port}${r.proto ? '/' + r.proto : ''}`).join(', ') || '-';
        parts.push(`已上传 .ovpn：${escapeHtml(remotes)}　协议：${escapeHtml(info.proto || '-')}　设备：${escapeHtml(info.dev || 'tun')}`);
        parts.push(`内容检测：私钥 ${info.has_private_key ? '有' : '无'}　证书 ${info.has_cert ? '有' : '无'}　CA ${info.has_ca ? '有' : '无'}　tls-auth ${info.has_tls_auth ? '有' : '无'}　tls-crypt ${info.has_tls_crypt ? '有' : '无'}　账号认证 ${info.has_user_pass ? '需要' : '不需要'}`);
    } else {
        parts.push('尚未上传 .ovpn 配置文件');
    }
    parts.push(`账号密码：${st.auth_saved ? '<span style="color: var(--success);">已保存</span>' : '未保存'}`);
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
        enabled: !!document.getElementById('ovpnEnabled').checked,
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
        renderOVPNUploadStatus(data);
        if (data.status && !data.status.installed && data.config.enabled) {
            showToast('已保存，正在自动下载安装 OpenVPN 插件（也可点击「安装插件」查看进度）', 'success');
        } else {
            showToast(data.message || 'OpenVPN 设置已保存', 'success');
        }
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
            return;
        }
        showToast(data.message || '插件安装成功', 'success');
        await loadOpenVPN();
    } catch (e) {
        showToast('插件安装失败：' + (e.message || '网络错误'), 'error');
        if (btn) btn.disabled = false;
    }
}

async function _postOvpn(body) {
    const res = await fetch('/api/v1/openvpn/ovpn', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body)
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.message || '保存失败');
    return data;
}

async function uploadOvpn() {
    const fileInput = document.getElementById('ovpnFile');
    const file = fileInput && fileInput.files && fileInput.files[0];
    if (!file) {
        showToast('请先选择 .ovpn 文件', 'error');
        return;
    }
    if (file.size > 2 * 1024 * 1024) {
        showToast('.ovpn 文件过大（上限 2MB）', 'error');
        return;
    }
    const username = (document.getElementById('ovpnUsername').value || '').trim();
    const password = document.getElementById('ovpnPassword').value || '';
    try {
        const content = await file.text();
        const body = { content: content };
        if (username || password) { body.username = username; body.password = password; }
        const data = await _postOvpn(body);
        _applyOVPNResponse(data);
        document.getElementById('ovpnPassword').value = '';
        if (fileInput) fileInput.value = '';
        fillOVPNForm();
        renderOVPNStatus();
        renderOVPNUploadStatus(data);
        showToast(data.message || '已保存 .ovpn 配置', 'success');
    } catch (e) {
        showToast(e.message || '上传 .ovpn 失败', 'error');
    }
}

async function saveOvpnAuth() {
    const username = (document.getElementById('ovpnUsername').value || '').trim();
    const password = document.getElementById('ovpnPassword').value || '';
    if (!username || !password) {
        showToast('请填写 OpenVPN 用户名与密码', 'error');
        return;
    }
    try {
        const data = await _postOvpn({ username: username, password: password });
        _applyOVPNResponse(data);
        document.getElementById('ovpnPassword').value = '';
        renderOVPNStatus();
        renderOVPNUploadStatus(data);
        showToast('OpenVPN 账号密码已保存', 'success');
    } catch (e) {
        showToast(e.message || '保存账号密码失败', 'error');
    }
}

async function deleteOvpn() {
    if (!confirm('确定删除已上传的 .ovpn 配置吗？（账号密码文件保留）')) return;
    try {
        const res = await fetch('/api/v1/openvpn/ovpn', { method: 'DELETE' });
        const data = await res.json();
        if (!res.ok) {
            showToast(data.message || '删除失败', 'error');
            return;
        }
        await loadOpenVPN();
        showToast(data.message || '已删除 .ovpn 配置', 'success');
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
        renderOVPNUploadStatus(data);
        showToast('VPN 分流规则已删除', 'success');
    } catch (e) {
        _ovpnRules = oldRules;
        renderOVPNRules();
        showToast(e.message || '删除失败', 'error');
    }
}
