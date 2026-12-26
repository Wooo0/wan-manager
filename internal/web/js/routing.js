// WAN Manager 前端模块 — 自动拆分生成，勿手改此文件（改 internal/web/index.html 后重跑 node internal/web/_split.js）
        function switchSubTab(tab) {
            currentSubTab = tab;
            document.querySelectorAll('.sub-tab').forEach(t => {
                t.classList.toggle('active', t.dataset.tab === tab);
            });
            document.getElementById('ipRulesPanel').style.display = tab === 'ip' ? 'block' : 'none';
            document.getElementById('appRulesPanel').style.display = tab === 'app' ? 'block' : 'none';
            document.getElementById('mwan3RulesPanel').style.display = tab === 'mwan3' ? 'block' : 'none';
        }
        

        function initAppSelector() {
            const selector = document.getElementById('appSelector');
            let html = '';
            for (const [category, apps] of Object.entries(appCatalog)) {
                html += `<div class="app-category">${category}</div>`;
                html += '<div class="app-list">';
                for (const app of apps) {
                    const isSelected = selectedApps.includes(app);
                    html += `<span class="app-chip ${isSelected ? 'selected' : ''}" onclick="toggleApp('${app}')">${appNames[app] || app}</span>`;
                }
                html += '</div>';
            }
            selector.innerHTML = html;
            updateSelectedAppsDisplay();
        }
        

        function toggleApp(app) {
            const idx = selectedApps.indexOf(app);
            if (idx === -1) {
                selectedApps.push(app);
            } else {
                selectedApps.splice(idx, 1);
            }
            initAppSelector();
        }
        

        function removeApp(app) {
            const idx = selectedApps.indexOf(app);
            if (idx !== -1) {
                selectedApps.splice(idx, 1);
            }
            initAppSelector();
        }
        

        function updateSelectedAppsDisplay() {
            const container = document.getElementById('selectedApps');
            if (selectedApps.length === 0) {
                container.innerHTML = '<span style="font-size: 12px; color: var(--text-muted);">点击下方应用进行选择</span>';
                return;
            }
            container.innerHTML = selectedApps.map(app => 
                `<span class="selected-app-chip">${appNames[app] || app}<span class="remove" onclick="removeApp('${app}')">×</span></span>`
            ).join('');
        }
        

        function onRuleTypeChange() {
            const type = document.getElementById('ruleType').value;
            document.getElementById('ipGroup').style.display = (type === 'custom' || type === 'isp') ? 'block' : 'none';
            document.getElementById('domainGroup').style.display = type === 'custom' ? 'block' : 'none';
            document.getElementById('backupWANGroup').style.display = (type === 'custom' || type === 'game') ? 'block' : 'none';
            document.getElementById('appGroup').style.display = type === 'app' ? 'block' : 'none';
            document.getElementById('gameGroup').style.display = type === 'game' ? 'block' : 'none';
            if (type === 'app') {
                initAppSelector();
            } else if (type === 'game') {
                loadGameLibrary();
            }
        }
        

        async function loadRouting() {
            try {
                const res = await fetch('/api/v1/routing');
                const data = await res.json();
                
                const toggle = document.getElementById('routingToggle');
                const label = document.getElementById('routingLabel');
                
                if (data.enabled && data.active) {
                    toggle.classList.add('active');
                    label.textContent = '策略路由已启用';
                } else {
                    toggle.classList.remove('active');
                    label.textContent = '策略路由已关闭';
                }
                toggle.classList.remove('loading');
                
                updateISPToggle(data.enabled && data.active, !!data.isp_enabled, data.isp_unmatched || '');
                
                // 代理节点选路状态（独立接口，含同步结果）
                loadProxyStatus(data.enabled && data.active);
                
                // 填充运营商未匹配出口下拉（WAN 列表）
                const unmatchedSel = document.getElementById('ispUnmatched');
                if (unmatchedSel) {
                    const wans = data.wan_list || [];
                    unmatchedSel.innerHTML = '<option value="">随机（不设置）</option>' +
                        wans.map(w => `<option value="${w}">指定 ${w}</option>`).join('');
                    unmatchedSel.value = data.isp_unmatched || '';
                }
                
                if (data.balance_ratio) {
                    document.getElementById('wan1Ratio').textContent = data.balance_ratio.wan1 || 1;
                    document.getElementById('wan2Ratio').textContent = data.balance_ratio.wan2 || 1;
                    const wan1NameEl = document.getElementById('wan1Name');
                    const wan2NameEl = document.getElementById('wan2Name');
                    if (wan1NameEl) wan1NameEl.textContent = data.balance_ratio.wan1_name || 'WAN1';
                    if (wan2NameEl) wan2NameEl.textContent = data.balance_ratio.wan2_name || 'WAN2';
                }

                // 运营商 IP 段可视化
                renderISPSegments(data.isp_segments);
                
                const mwan3Rules = data.mwan3_rules || [];
                const customRules = data.config?.rules || [];
                const appRules = customRules.filter(r => r.type === 'app');
                // 运营商分流已独立为全局开关，不再以规则形式呈现，这里过滤掉 type=isp
                const ipRules = customRules.filter(r => r.type !== 'app' && r.type !== 'isp');
                
                document.getElementById('mwan3RuleCount').textContent = mwan3Rules.length;
                document.getElementById('ipRuleCount').textContent = ipRules.length;
                document.getElementById('appRuleCount').textContent = appRules.length;
                
                const mwan3RulesDiv = document.getElementById('mwan3Rules');
                if (data.mwan3_enabled && mwan3Rules.length > 0) {
                    mwan3RulesDiv.innerHTML = `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>规则名称</th>
                                    <th>源地址</th>
                                    <th>目标地址</th>
                                    <th>协议</th>
                                    <th>端口</th>
                                    <th>策略</th>
                                    <th>状态</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${mwan3Rules.map(rule => `
                                    <tr>
                                        <td>${rule.name || '-'}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${rule.src || '<span style="color: var(--text-muted);">任意</span>'}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${rule.dst || '<span style="color: var(--text-muted);">任意</span>'}</td>
                                        <td>${rule.proto || '<span style="color: var(--text-muted);">任意</span>'}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${formatMWAN3Ports(rule)}</td>
                                        <td><span class="rule-type-badge mwan3">${rule.use_policy || '-'}</span></td>
                                        <td>${rule.enabled ? '已启用' : '已禁用'}</td>
                                    </tr>
                                `).join('')}
                            </tbody>
                        </table>
                    `;
                } else {
                    mwan3RulesDiv.innerHTML = '<div class="empty-state">暂无 mwan3 转发规则</div>';
                }
                
                const deviceRulesDiv = document.getElementById('deviceRules');
                const deviceRules = data.device_rules || [];
                if (deviceRules.length > 0) {
                    deviceRulesDiv.innerHTML = `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>设备名称</th>
                                    <th>MAC 地址</th>
                                    <th>WAN 口策略</th>
                                    <th>来源</th>
                                    <th>状态</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${deviceRules.map(rule => `
                                    <tr>
                                        <td>${rule.name || '-'}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${rule.mac || '-'}</td>
                                        <td><span class="rule-type-badge ${rule.wan || 'custom'}">${
                                            rule.policy === 'wan1_priority' ? 'WAN1 优先' :
                                            rule.policy === 'wan2_priority' ? 'WAN2 优先' :
                                            rule.policy === 'wan1_only' || rule.wan === 'wan1' ? 'WAN1 独占' :
                                            rule.policy === 'wan2_only' || rule.wan === 'wan2' ? 'WAN2 独占' :
                                            rule.policy === 'only' ? '固定走 ' + (rule.wan || '指定出口') :
                                            rule.policy === 'balanced' ? '负载均衡' :
                                            (rule.policy || rule.wan || '-')
                                        }</span></td>
                                        <td>${rule.source || '-'}</td>
                                        <td>${rule.enabled ? '已启用' : '已禁用'}</td>
                                    </tr>
                                `).join('')}
                            </tbody>
                        </table>
                    `;
                } else {
                    deviceRulesDiv.innerHTML = '<div class="empty-state">未检测到源设备转发规则（可能由小米路由器独立维护，未通过 iptables/xq3 暴露）</div>';
                }
                
                const customRulesDiv = document.getElementById('customRules');
                // 规则命中统计（iptables 计数器）—— 同时汇总到顶部命中条
                let ruleHits = {};
                try {
                    const hr = await fetch('/api/v1/routing/hits');
                    const hd = await hr.json();
                    (hd.hits || []).forEach(h => { ruleHits[h.name] = h; });
                } catch (e) {}
                let totalPackets = 0, totalBytes = 0, activeRules = 0;
                Object.values(ruleHits).forEach(h => {
                    totalPackets += h.packets;
                    totalBytes += h.bytes;
                    if (h.packets > 0) activeRules++;
                });
                const fmtBytesShort = function (b) {
                    if (b < 1024) return b + ' B';
                    if (b < 1024 * 1024) return (b / 1024).toFixed(1) + ' KB';
                    if (b < 1024 * 1024 * 1024) return (b / 1024 / 1024).toFixed(1) + ' MB';
                    return (b / 1024 / 1024 / 1024).toFixed(2) + ' GB';
                };
                const elPackets = document.getElementById('hitsTotalPackets');
                const elBytes = document.getElementById('hitsTotalBytes');
                const elActive = document.getElementById('hitsActiveRules');
                if (elPackets) elPackets.textContent = totalPackets.toLocaleString();
                if (elBytes) elBytes.textContent = fmtBytesShort(totalBytes);
                if (elActive) elActive.textContent = activeRules;
                // 路由未启用时，命中条灰显
                const hitsBar = document.getElementById('routingHitsBar');
                if (hitsBar) {
                    hitsBar.style.opacity = (data.enabled && data.active) ? '1' : '0.45';
                }
                // 运营商分流命中统计：ruleHits 里有 isp_telecom/isp_unicom/isp_mobile 三条 iptables 计数器
                const ispHits = { telecom: ruleHits['isp_telecom'], unicom: ruleHits['isp_unicom'], mobile: ruleHits['isp_mobile'] };
                let ispAnyHit = false;
                [['telecom', 'ispTelecomHits'], ['unicom', 'ispUnicomHits'], ['mobile', 'ispMobileHits']].forEach(([op, elId]) => {
                    const el = document.getElementById(elId);
                    if (!el) return;
                    const h = ispHits[op];
                    if (!h || h.packets === 0) {
                        el.textContent = '命中 0';
                        el.classList.remove('hot');
                        return;
                    }
                    ispAnyHit = true;
                    el.textContent = `命中 ${h.packets.toLocaleString()} 包 · ${fmtBytesShort(h.bytes)}`;
                    el.classList.add('hot');
                });
                const ispHitsTip = document.getElementById('ispHitsTip');
                if (ispHitsTip) ispHitsTip.style.display = (data.isp_enabled && data.enabled && data.active) ? 'block' : 'none';
                const fmtHits = function (r) {
                    const h = ruleHits[r.name];
                    if (!h) return '<span style="color: var(--text-muted);">-</span>';
                    return `<span title="命中 ${h.packets} 包 / ${formatBytes(h.bytes)}">${h.packets.toLocaleString()} 包 · ${formatBytes(h.bytes)}</span>`;
                };
                // 冲突检测提示条
                const conflicts = data.conflicts || [];
                const conflictBar = conflicts.length > 0 ? `
                    <div style="margin: 10px 0; padding: 10px 12px; border: 1px solid rgba(244,67,54,0.4); background: rgba(244,67,54,0.08); border-radius: 8px; font-size: 12px; color: #ef5350; line-height: 1.8;">
                        <b>⚠ 检测到 ${conflicts.length} 个规则冲突</b>（仅提示，不影响已保存）：
                        <ul style="margin: 4px 0 0 16px; padding: 0;">
                            ${conflicts.map(c => `<li>[${c.level === 'error' ? '错误' : '警告'}] ${escapeHtml(c.message)}</li>`).join('')}
                        </ul>
                    </div>` : '';
                // 实际出口：主 WAN 离线且配置了备 WAN 时显示切换
                const wanHealth = data.wan_health || {};
                const fmtExit = function (r) {
                    const primary = r.wan || '-';
                    if (r.backup_wan && wanHealth[primary] === false && wanHealth[r.backup_wan] !== false) {
                        return `<span class="rule-wan">${primary}</span> <span style="color:#ef5350;font-size:11px;">→ ${r.backup_wan}</span>`;
                    }
                    return `<span class="rule-wan">${primary}</span>`;
                };
                if (ipRules.length > 0) {
                    customRulesDiv.innerHTML = conflictBar + `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>规则名称</th>
                                    <th>出口 WAN</th>
                                    <th>类型</th>
                                    <th>IP/CIDR</th>
                                    <th>命中</th>
                                    <th>状态</th>
                                    <th>操作</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${ipRules.map(rule => `
                                    <tr>
                                        <td>${rule.name || '-'}</td>
                                        <td>${fmtExit(rule)}</td>
                                        <td><span class="rule-type-badge ${rule.type || 'custom'}">${
                                            rule.type === 'isp' ? '运营商' :
                                            rule.type === 'app' ? '应用' :
                                            rule.type === 'game' ? '游戏' : '自定义'
                                        }</span></td>
                                        <td style="font-family: monospace; color: var(--text-muted); font-size: 12px;">
                                            ${rule.type === 'game'
                                                ? '游戏 IP 库（' + (rule.game || rule.name) + '.rules）'
                                                : (rule.ips ? rule.ips.length + ' 个' : '0')}
                                        </td>
                                        <td style="font-size: 12px;">${fmtHits(rule)}</td>
                                        <td>${rule.enabled ? '已启用' : '已禁用'}</td>
                                        <td>
                                            <button class="btn btn-secondary" onclick="editRule('${rule.name}')">编辑</button>
                                            <button class="btn btn-danger" onclick="deleteRule('${rule.name}')">删除</button>
                                        </td>
                                    </tr>
                                `).join('')}
                            </tbody>
                        </table>
                    `;
                } else {
                    customRulesDiv.innerHTML = conflictBar + '<div class="empty-state">暂无 IP 分流规则</div>';
                }
                
                const appRulesDiv = document.getElementById('appRules');
                if (appRules.length > 0) {
                    appRulesDiv.innerHTML = `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>规则名称</th>
                                    <th>目标 WAN</th>
                                    <th>应用数量</th>
                                    <th>状态</th>
                                    <th>操作</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${appRules.map(rule => `
                                    <tr>
                                        <td>${rule.name || '-'}</td>
                                        <td><span class="rule-wan">${rule.wan || '-'}</span></td>
                                        <td>${rule.apps ? rule.apps.length : (rule.ips ? rule.ips.length : 0)} 个</td>
                                        <td>${rule.enabled ? '已启用' : '已禁用'}</td>
                                        <td>
                                            <button class="btn btn-secondary" onclick="editRule('${rule.name}')">编辑</button>
                                            <button class="btn btn-danger" onclick="deleteRule('${rule.name}')">删除</button>
                                        </td>
                                    </tr>
                                `).join('')}
                            </tbody>
                        </table>
                    `;
                }
            } catch (e) {
                console.error('Load routing failed:', e);
            }
        }
        

        function toggleRouting() {
            const toggle = document.getElementById('routingToggle');
            const label = document.getElementById('routingLabel');
            
            if (toggle.classList.contains('loading')) return;
            
            toggle.classList.add('loading');
            label.textContent = '切换中...';
            
            const enabled = !toggle.classList.contains('active');
            
            fetch('/api/v1/routing', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ enabled: enabled })
            }).then(res => res.json()).then(data => {
                // 后端只有真正成功切换才会返回 expected 的 enabled 值；失败时返回 message 且可能不带 enabled
                if (data.enabled !== enabled) {
                    label.textContent = toggle.classList.contains('active') ? '策略路由已启用' : '策略路由已关闭';
                    showToast(data.message || '操作失败，请稍后重试', 'error');
                    return;
                }
                if (enabled) {
                    toggle.classList.add('active');
                    label.textContent = '策略路由已启用';
                } else {
                    toggle.classList.remove('active');
                    label.textContent = '策略路由已关闭';
                }
                // 主开关切换后必须同步刷新 ISP 子开关的可用/禁用状态
                updateISPToggle(enabled, !!data.isp_enabled, data.isp_unmatched || '');
                showToast(data.message || (enabled ? '策略路由已启用' : '策略路由已关闭'), 'success');
            }).catch(err => {
                label.textContent = toggle.classList.contains('active') ? '策略路由已启用' : '策略路由已关闭';
                showToast('操作失败，请稍后重试', 'error');
            }).finally(() => {
                toggle.classList.remove('loading');
            });
        }
        
        // 根据主开关与运营商分流开关状态，刷新子开关的可用/激活样式

        function updateISPToggle(masterEnabled, ispEnabled, unmatched) {
            const ispToggle = document.getElementById('ispToggle');
            const ispLabel = document.getElementById('ispRoutingLabel');
            const unmatchedSel = document.getElementById('ispUnmatched');
            if (!ispToggle) return;
            const ispOn = masterEnabled && ispEnabled;
            if (!masterEnabled) {
                ispToggle.classList.add('disabled');
                ispToggle.classList.remove('active');
                ispLabel.textContent = '按目的 IP 所属运营商自动选路（需先开启策略路由）';
            } else {
                ispToggle.classList.remove('disabled');
                if (ispEnabled) {
                    ispToggle.classList.add('active');
                    ispLabel.textContent = '运营商分流已启用，目的 IP 将按所属运营商选路';
                } else {
                    ispToggle.classList.remove('active');
                    ispLabel.textContent = '运营商分流已关闭';
                }
            }
            if (unmatchedSel) {
                unmatchedSel.disabled = !ispOn;
            }
        }

        // ---- 代理节点选路（ShellClash）----

        // 刷新代理节点的开关/下拉/同步状态；masterEnabled 为策略路由主开关是否启用

        async function loadProxyStatus(masterEnabled) {
            try {
                const res = await fetch('/api/v1/proxy-nodes');
                const data = await res.json();
                const proxySection = document.getElementById('proxySection');
                if (!proxySection) return;
                proxySection.style.display = '';

                const proxyEnabled = !!data.enabled;
                const wan = data.wan || '';

                // 填充 WAN 下拉（与运营商未匹配出口共用 wan_list 来源，这里从配置里取可用 WAN）
                const proxyWANSel = document.getElementById('proxyWAN');
                if (proxyWANSel) {
                    const opts = proxyWANSel.querySelectorAll('option[data-wan]');
                    if (opts.length === 0) {
                        const r = await fetch('/api/v1/routing');
                        const rd = await r.json();
                        const wans = rd.wan_list || [];
                        proxyWANSel.innerHTML = '<option value="">未配置 WAN</option>' +
                            wans.map(w => `<option value="${w}" data-wan="1">${w}</option>`).join('');
                    }
                    proxyWANSel.value = wan;
                }

                updateProxyToggle(masterEnabled, proxyEnabled, wan);
                renderProxyResult(data.result, data.config_path);
            } catch (e) {
                console.error('加载代理节点状态失败', e);
            }
        }

        // 刷新代理节点子开关的可用/激活样式

        function updateProxyToggle(masterEnabled, proxyEnabled, wan) {
            const proxyToggle = document.getElementById('proxyToggle');
            const proxyLabel = document.getElementById('proxyRoutingLabel');
            const proxyWANSel = document.getElementById('proxyWAN');
            const proxySyncBtn = document.getElementById('proxySyncBtn');
            if (!proxyToggle) return;
            const proxyOn = masterEnabled && proxyEnabled;
            if (!masterEnabled) {
                proxyToggle.classList.add('disabled');
                proxyToggle.classList.remove('active');
                proxyLabel.textContent = '解析 ShellClash 节点 IP，固定走指定 WAN（需先开启策略路由）';
            } else {
                proxyToggle.classList.remove('disabled');
                if (proxyEnabled) {
                    proxyToggle.classList.add('active');
                    proxyLabel.textContent = '代理节点选路已启用，节点流量固定走 ' + (wan || '未指定 WAN') + '（第一优先级）';
                } else {
                    proxyToggle.classList.remove('active');
                    proxyLabel.textContent = '代理节点选路已关闭';
                }
            }
            if (proxyWANSel) proxyWANSel.disabled = !proxyOn;
            if (proxySyncBtn) proxySyncBtn.disabled = !proxyOn;
        }


        function renderProxyResult(result, configPath) {            const box = document.getElementById('proxyStatus');
            if (!box) return;
            if (!result) {
                box.style.display = 'none';
                return;
            }
            box.style.display = '';

            const lineEl = document.getElementById('proxyStatusLine');
            const nodesEl = document.getElementById('proxyNodesList');

            const time = result.synced_at ? new Date(result.synced_at).toLocaleTimeString() : '-';
            let html = `配置文件：<span style="font-family:monospace;font-size:11px;">${escapeHtml(result.config_path || configPath || '-')}</span><br>`;
            html += `节点 server：${result.server_count ?? 0} 个 · 解析出 IPv4：<b>${result.ip_count ?? 0}</b> 个` +
                (result.v6_ip_count ? ` · IPv6：<b>${result.v6_ip_count}</b> 个` : '') +
                ` · 最近同步：${time}`;
            if (result.error) {
                html += `<br><span class="err">⚠ ${escapeHtml(result.error)}</span>`;
            } else if ((result.ip_count ?? 0) > 0) {
                html += `<br><span class="ok">✓ 节点流量将固定走指定 WAN</span>`;
            }
            lineEl.innerHTML = html;

            if (result.nodes && result.nodes.length > 0) {
                nodesEl.innerHTML = result.nodes.map(n => {
                    const cls = n.ips && n.ips.length > 0 ? '' : ' dom';
                    const label = n.ips && n.ips.length > 0 ? n.ips.join(', ') : (n.server + (n.error ? '（解析失败）' : ''));
                    return `<span class="proxy-node-tag${cls}" title="${escapeHtml(n.server)}">${escapeHtml(label)}</span>`;
                }).join('');
            } else {
                nodesEl.innerHTML = '';
            }
        }


        function toggleProxy() {
            const proxyToggle = document.getElementById('proxyToggle');
            if (!proxyToggle || proxyToggle.classList.contains('disabled') || proxyToggle.classList.contains('loading')) return;

            const enabled = !proxyToggle.classList.contains('active');
            proxyToggle.classList.add('loading');

            fetch('/api/v1/routing', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ proxy_enabled: enabled })
            }).then(res => res.json()).then(data => {
                if (data.proxy_enabled !== enabled) {
                    showToast(data.message || '操作失败，请稍后重试', 'error');
                    return;
                }
                loadProxyStatus(true);
                showToast(data.message || (enabled ? '代理节点选路已启用' : '代理节点选路已关闭'), 'success');
            }).catch(err => {
                showToast('操作失败，请稍后重试', 'error');
            }).finally(() => {
                proxyToggle.classList.remove('loading');
            });
        }


        function changeProxyWAN() {
            const sel = document.getElementById('proxyWAN');
            if (!sel || sel.disabled) return;
            const wan = sel.value;
            if (!wan) return;
            fetch('/api/v1/routing', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ proxy_wan: wan })
            }).then(res => res.json()).then(data => {
                if (data.proxy_wan !== wan) {
                    showToast(data.message || '切换 WAN 失败', 'error');
                    return;
                }
                loadProxyStatus(true);
                showToast(`节点流量将固定走 ${wan}`, 'success');
            }).catch(err => {
                showToast('切换 WAN 失败，请稍后重试', 'error');
            });
        }


        function syncProxyNodes() {
            const btn = document.getElementById('proxySyncBtn');
            if (!btn || btn.disabled) return;
            const old = btn.textContent;
            btn.textContent = '同步中...';
            btn.disabled = true;
            fetch('/api/v1/proxy-nodes', {
                method: 'POST'
            }).then(res => res.json()).then(data => {
                renderProxyResult(data.result);
                if (data.result && data.result.error) {
                    showToast('同步完成，但有警告：' + data.result.error, 'error');
                } else {
                    showToast('节点同步完成', 'success');
                }
            }).catch(err => {
                showToast('同步失败，请稍后重试', 'error');
            }).finally(() => {
                btn.textContent = old;
                loadProxyStatus(true);
            });
        }


        function toggleISP() {
            const ispToggle = document.getElementById('ispToggle');
            if (!ispToggle || ispToggle.classList.contains('disabled') || ispToggle.classList.contains('loading')) return;
            
            const enabled = !ispToggle.classList.contains('active');
            ispToggle.classList.add('loading');
            
            fetch('/api/v1/routing', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ isp_enabled: enabled })
            }).then(res => res.json()).then(data => {
                // 后端只有真正成功切换才会返回 expected 的 isp_enabled 值；失败时返回 message 且可能不带 isp_enabled
                if (data.isp_enabled !== enabled) {
                    showToast(data.message || '操作失败，请稍后重试', 'error');
                    return;
                }
                if (data.isp_enabled) {
                    ispToggle.classList.add('active');
                } else {
                    ispToggle.classList.remove('active');
                }
                updateISPToggle(true, data.isp_enabled, document.getElementById('ispUnmatched')?.value || '');
                showToast(data.message || (enabled ? '运营商分流已启用' : '运营商分流已关闭'), 'success');
            }).catch(err => {
                showToast('运营商分流切换失败，请稍后重试', 'error');
            }).finally(() => {
                ispToggle.classList.remove('loading');
            });
        }
        
        // 运营商未匹配出口切换

        function changeISPUnmatched() {
            const sel = document.getElementById('ispUnmatched');
            if (!sel || sel.disabled) return;
            const val = sel.value;
            sel.disabled = true;
            fetch('/api/v1/routing', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ isp_unmatched: val })
            }).then(res => res.json()).then(data => {
                showToast(data.message || '已保存', 'success');
            }).catch(err => {
                showToast('保存失败，请稍后重试', 'error');
            }).finally(() => {
                sel.disabled = false;
            });
        }
        

        function openAddRuleModal() {
            document.getElementById('modalTitle').textContent = '添加规则';
            document.getElementById('ruleId').value = '';
            document.getElementById('ruleName').value = '';
            document.getElementById('ruleWAN').value = 'wan1';
            document.getElementById('ruleType').value = 'custom';
            document.getElementById('ruleIPs').value = '';
            document.getElementById('ruleDomains').value = '';
            document.getElementById('ruleBackupWAN').value = '';
            document.getElementById('ruleEnabled').checked = true;
            selectedApps = [];
            onRuleTypeChange();
            document.getElementById('ruleModal').style.display = 'flex';
        }
        

        function closeRuleModal() {
            document.getElementById('ruleModal').style.display = 'none';
        }
        

        function editRule(name) {
            fetch('/api/v1/routing').then(res => res.json()).then(data => {
                const rules = data.config?.rules || [];
                const rule = rules.find(r => r.name === name);
                
                if (rule) {
                    document.getElementById('modalTitle').textContent = '编辑规则';
                    document.getElementById('ruleId').value = rule.name;
                    document.getElementById('ruleName').value = rule.name;
                    document.getElementById('ruleWAN').value = rule.wan || 'wan1';
                    document.getElementById('ruleBackupWAN').value = rule.backup_wan || '';
                    document.getElementById('ruleType').value = rule.type || 'custom';
                    document.getElementById('ruleIPs').value = rule.ips ? rule.ips.join('\n') : '';
                    document.getElementById('ruleDomains').value = rule.domains ? rule.domains.join('\n') : '';
                    document.getElementById('ruleEnabled').checked = rule.enabled;
                    selectedApps = rule.apps || [];
                    if (rule.type === 'game') {
                        loadGameLibrary(rule.game || rule.name);
                    }
                    onRuleTypeChange();
                    document.getElementById('ruleModal').style.display = 'flex';
                }
            });
        }
        

        function deleteRule(name) {
            if (!confirm(`确定要删除规则 "${name}" 吗？`)) return;
            
            fetch(`/api/v1/routing?name=${encodeURIComponent(name)}`, {
                method: 'DELETE'
            }).then(res => res.json()).then(data => {
                showToast(data.message || '删除成功', 'success');
                loadRouting();
            }).catch(err => {
                showToast('删除失败，请稍后重试', 'error');
            });
        }
        

        function submitRule(event) {
            event.preventDefault();
            
            const id = document.getElementById('ruleId').value;
            const type = document.getElementById('ruleType').value;
            const submitBtn = document.getElementById('submitBtn');
            
            const rule = {
                name: document.getElementById('ruleName').value,
                wan: document.getElementById('ruleWAN').value,
                backup_wan: (type === 'custom' || type === 'game') ? document.getElementById('ruleBackupWAN').value : '',
                type: type,
                ips: (type === 'app' || type === 'game') ? [] : document.getElementById('ruleIPs').value.split('\n').map(s => s.trim()).filter(s => s),
                domains: type === 'custom' ? document.getElementById('ruleDomains').value.split('\n').map(s => s.trim()).filter(s => s) : [],
                apps: type === 'app' ? selectedApps : [],
                game: type === 'game' ? document.getElementById('ruleGame').value : '',
                enabled: document.getElementById('ruleEnabled').checked
            };
            
            const originalText = submitBtn.textContent;
            submitBtn.disabled = true;
            submitBtn.innerHTML = '<span class="loading-inline"></span>保存中...';
            
            const method = id ? 'PUT' : 'POST';
            const url = id ? `/api/v1/routing?name=${encodeURIComponent(id)}` : '/api/v1/routing';
            
            fetch(url, {
                method: method,
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(rule)
            }).then(res => res.json()).then(data => {
                showToast(data.message || (id ? '更新成功' : '添加成功'), 'success');
                closeRuleModal();
                loadRouting();
                // 保存后若有规则冲突，弹出提示（不阻止保存）
                if (data.warnings && data.warnings.length > 0) {
                    const errs = data.warnings.filter(w => w.level === 'error');
                    setTimeout(() => {
                        showToast(`⚠ 检测到 ${data.warnings.length} 个规则冲突${errs.length ? '（含 ' + errs.length + ' 个错误级）' : ''}：` +
                            data.warnings.map(w => w.message).join('；'), 'error');
                    }, 600);
                }
            }).catch(err => {
                showToast('操作失败，请稍后重试', 'error');
            }).finally(() => {
                submitBtn.disabled = false;
                submitBtn.textContent = originalText;
            });
        }
        
        let _gameLib = [];

        // 只读加载游戏规则库（rules/game 下的 .rules 文件），供规则弹窗下拉选择。
        // selectValue 可选：加载完成后把下拉框选中到指定 key。

        async function loadGameLibrary(selectValue) {
            try {
                const res = await fetch('/api/v1/game-library');
                const data = await res.json();
                _gameLib = data.games || [];
                const sel = document.getElementById('ruleGame');
                if (_gameLib.length === 0) {
                    sel.innerHTML = '<option value="">无可用 .rules 文件</option>';
                } else {
                    sel.innerHTML = _gameLib.map(g => {
                        const title = g.subtitle || g.title || g.name;
                        const cnt = g.cidr_count != null ? `（${g.cidr_count} CIDR）` : '';
                        const warn = (g.warnings && g.warnings.length) ? ' ⚠' : '';
                        return `<option value="${g.name}">${title} ${cnt}${warn}</option>`;
                    }).join('');
                }
                if (selectValue) sel.value = selectValue;
            } catch (e) {
                console.error('loadGameLibrary failed:', e);
            }
        }

        // 运营商 IP 段可视化：三网各自加载的段数与来源（远程/本地/空）。

        function renderISPSegments(segs) {
            const box = document.getElementById('ispSegments');
            if (!box) return;
            if (!segs) { box.style.display = 'none'; return; }
            const map = {
                'telecom': { count: 'ispTelecomCount', src: 'ispTelecomSrc' },
                'unicom':  { count: 'ispUnicomCount',  src: 'ispUnicomSrc' },
                'mobile':  { count: 'ispMobileCount',  src: 'ispMobileSrc' },
            };
            for (const [op, el] of Object.entries(map)) {
                const info = segs[op] || { count: 0, source: '' };
                const cnt = document.getElementById(el.count);
                const src = document.getElementById(el.src);
                if (cnt) cnt.textContent = info.count || 0;
                if (src) {
                    const s = info.source || '';
                    src.textContent = s === 'remote' ? '远程' : s === 'local' ? '本地' : s === 'empty' ? '空' : '';
                    src.className = 'isp-seg-src ' + (s || '');
                }
            }
            box.style.display = 'block';
        }

        // 从 Git（FQrabbit/SSTap-Rule）一键拉取最新游戏规则库覆盖本机。

        async function updateGameLibraryFromGit() {
            const btn = document.getElementById('gitUpdateBtn');
            if (!btn) return;
            const original = btn.textContent;
            btn.disabled = true;
            btn.textContent = '更新中...';
            try {
                const res = await fetch('/api/v1/game-library/update', { method: 'POST' });
                const data = await res.json();
                if (!res.ok) {
                    showToast(data.message || '从 Git 更新失败', 'error');
                } else {
                    showToast(data.message || '已从 Git 更新游戏规则库', 'success');
                    await loadGameLibrary(); // 刷新下拉，立即可见新游戏
                }
            } catch (e) {
                showToast('从 Git 更新失败，请检查路由器网络', 'error');
            } finally {
                btn.disabled = false;
                btn.textContent = original;
            }
        }

        // ---- 静态路由：系统静态路由展示 + 自定义静态路由管理 ----

        let _customStaticRoutes = [];

        async function loadStaticRoutes() {
            try {
                const res = await fetch('/api/v1/static-routes');
                const data = await res.json();
                if (!res.ok) {
                    showToast(data.message || '加载静态路由失败', 'error');
                    return;
                }
                _customStaticRoutes = data.custom || [];

                // 出接口候选：WAN 设备名 + 系统路由里的出接口
                const devs = new Set();
                (data.wan_interfaces || []).forEach(d => { if (d) devs.add(d); });
                (data.system || []).forEach(r => { if (r.dev) devs.add(r.dev); });
                _customStaticRoutes.forEach(r => { if (r.dev) devs.add(r.dev); });
                const dl = document.getElementById('staticRouteDevList');
                if (dl) {
                    dl.innerHTML = Array.from(devs).map(d => `<option value="${escapeHtml(d)}"></option>`).join('');
                }

                const kindLabel = function (r) {
                    switch (r.kind) {
                        case 'config':
                            return '<span style="color: var(--warning);">静态路由（配置）</span>';
                        case 'static':
                            return '<span style="color: var(--warning);">静态路由</span>';
                        case 'default':
                            return '<span style="color: var(--accent);">默认路由</span>';
                        case 'connected':
                            return '<span style="color: var(--text-muted);">直连路由</span>';
                    }
                    if (r.source === 'network' || r.source === 'network6') return '静态路由（配置）';
                    return '静态路由';
                };
                const sysDiv = document.getElementById('systemStaticRoutes');
                const system = data.system || [];
                if (system.length === 0) {
                    sysDiv.innerHTML = '<div class="empty-state">未获取到系统路由表路由</div>';
                } else {
                    sysDiv.innerHTML = `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>类型</th>
                                    <th>名称</th>
                                    <th>目标网段</th>
                                    <th>网关</th>
                                    <th>出接口</th>
                                    <th>跃点</th>
                                    <th>状态</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${system.map(r => {
                                    const isConfig = r.source === 'network' || r.source === 'network6';
                                    const statusHtml = r.enabled === false
                                        ? '<span style="color: var(--text-muted);">已禁用</span>'
                                        : (isConfig ? '<span style="color: var(--success);">已启用</span>' : '<span style="color: var(--success);">生效中</span>');
                                    return `
                                    <tr>
                                        <td>${kindLabel(r)}</td>
                                        <td>${escapeHtml(r.name || r.target || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.target || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.via || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.dev || '-')}</td>
                                        <td>${r.metric || '-'}</td>
                                        <td>${statusHtml}</td>
                                    </tr>
                                `;
                                }).join('')}
                            </tbody>
                        </table>
                    `;
                }

                const cusDiv = document.getElementById('customStaticRoutes');
                const custom = _customStaticRoutes;
                if (custom.length === 0) {
                    cusDiv.innerHTML = '<div class="empty-state">暂无自定义静态路由，点击右上角「添加静态路由」创建</div>';
                } else {
                    cusDiv.innerHTML = `
                        <table class="rule-table">
                            <thead>
                                <tr>
                                    <th>名称</th>
                                    <th>目标网段</th>
                                    <th>网关</th>
                                    <th>出接口</th>
                                    <th>跃点</th>
                                    <th>状态</th>
                                    <th>操作</th>
                                </tr>
                            </thead>
                            <tbody>
                                ${custom.map((r, i) => {
                                    let status;
                                    if (!r.enabled) {
                                        status = '<span style="color: var(--text-muted);">已禁用</span>';
                                    } else if (r.applied) {
                                        status = '<span style="color: #66bb6a;">已启用 · 已生效</span>';
                                    } else {
                                        status = '<span style="color: #ef5350;">已启用 · 未生效</span>';
                                    }
                                    return `
                                    <tr>
                                        <td>${escapeHtml(r.name || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.target || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.via || '-')}</td>
                                        <td style="font-family: monospace; font-size: 12px;">${escapeHtml(r.dev || '-')}</td>
                                        <td>${r.metric || '-'}</td>
                                        <td>${status}</td>
                                        <td>
                                            <button class="btn btn-secondary" onclick="editStaticRoute(${i})">编辑</button>
                                            <button class="btn btn-danger" onclick="deleteStaticRoute(${i})">删除</button>
                                        </td>
                                    </tr>
                                `;
                                }).join('')}
                            </tbody>
                        </table>
                    `;
                }
            } catch (e) {
                console.error('Load static routes failed:', e);
                const sysDiv = document.getElementById('systemStaticRoutes');
                if (sysDiv) sysDiv.innerHTML = '<div class="empty-state">加载静态路由失败</div>';
            }
        }

        function openStaticRouteModal() {
            document.getElementById('staticRouteModalTitle').textContent = '添加静态路由';
            document.getElementById('staticRouteOriginalName').value = '';
            document.getElementById('staticRouteName').value = '';
            document.getElementById('staticRouteTarget').value = '';
            document.getElementById('staticRouteVia').value = '';
            document.getElementById('staticRouteDev').value = '';
            document.getElementById('staticRouteMetric').value = '';
            document.getElementById('staticRouteEnabled').checked = true;
            document.getElementById('staticRouteError').style.display = 'none';
            document.getElementById('staticRouteModal').style.display = 'flex';
        }

        function closeStaticRouteModal() {
            document.getElementById('staticRouteModal').style.display = 'none';
        }

        function editStaticRoute(idx) {
            const r = _customStaticRoutes[idx];
            if (!r) return;
            document.getElementById('staticRouteModalTitle').textContent = '编辑静态路由';
            document.getElementById('staticRouteOriginalName').value = r.name || '';
            document.getElementById('staticRouteName').value = r.name || '';
            document.getElementById('staticRouteTarget').value = r.target || '';
            document.getElementById('staticRouteVia').value = r.via || '';
            document.getElementById('staticRouteDev').value = r.dev || '';
            document.getElementById('staticRouteMetric').value = r.metric || '';
            document.getElementById('staticRouteEnabled').checked = !!r.enabled;
            document.getElementById('staticRouteError').style.display = 'none';
            document.getElementById('staticRouteModal').style.display = 'flex';
        }

        async function submitStaticRoute(event) {
            event.preventDefault();
            const originalName = document.getElementById('staticRouteOriginalName').value;
            const btn = document.getElementById('staticRouteSubmitBtn');
            const err = document.getElementById('staticRouteError');
            err.style.display = 'none';

            const metricRaw = document.getElementById('staticRouteMetric').value.trim();
            let metric = 0;
            if (metricRaw !== '') {
                metric = parseInt(metricRaw, 10);
                if (isNaN(metric) || metric < 0) {
                    err.textContent = '跃点数必须是非负整数';
                    err.style.display = 'block';
                    return;
                }
            }
            const route = {
                name: document.getElementById('staticRouteName').value.trim(),
                target: document.getElementById('staticRouteTarget').value.trim(),
                via: document.getElementById('staticRouteVia').value.trim(),
                dev: document.getElementById('staticRouteDev').value.trim(),
                metric: metric,
                enabled: document.getElementById('staticRouteEnabled').checked
            };
            if (!route.target) {
                err.textContent = '请填写目标网段';
                err.style.display = 'block';
                return;
            }
            if (!route.via && !route.dev) {
                err.textContent = '网关和出接口至少填写一个';
                err.style.display = 'block';
                return;
            }

            const original = btn.textContent;
            btn.disabled = true;
            btn.textContent = '保存中...';
            try {
                const method = originalName ? 'PUT' : 'POST';
                const url = originalName
                    ? `/api/v1/static-routes?name=${encodeURIComponent(originalName)}`
                    : '/api/v1/static-routes';
                const res = await fetch(url, {
                    method,
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(route)
                });
                const data = await res.json();
                if (!res.ok) {
                    err.textContent = data.message || '保存失败';
                    err.style.display = 'block';
                    return;
                }
                showToast(data.message || '静态路由已保存', 'success');
                closeStaticRouteModal();
                await loadStaticRoutes();
            } catch (e) {
                err.textContent = '保存失败，请稍后重试';
                err.style.display = 'block';
            } finally {
                btn.disabled = false;
                btn.textContent = original;
            }
        }

        async function deleteStaticRoute(idx) {
            const r = _customStaticRoutes[idx];
            if (!r) return;
            if (!confirm(`确定要删除静态路由 "${r.name}" 吗？`)) return;
            try {
                const res = await fetch(`/api/v1/static-routes?name=${encodeURIComponent(r.name)}`, {
                    method: 'DELETE'
                });
                const data = await res.json();
                if (!res.ok) {
                    showToast(data.message || '删除失败', 'error');
                    return;
                }
                showToast(data.message || '静态路由已删除', 'success');
                await loadStaticRoutes();
            } catch (e) {
                showToast('删除失败，请稍后重试', 'error');
            }
        }

