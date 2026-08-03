// WAN Manager 前端模块 — 自动拆分生成，勿手改此文件（改 internal/web/index.html 后重跑 node internal/web/_split.js）
        function getISPLogo(isp) {
            // 通过 API 获取 SVG logo，联通自动改红色
            const supported = ['电信', '联通', '移动'];
            if (supported.includes(isp)) {
                return `<img src="/api/v1/isp/logo?isp=${encodeURIComponent(isp)}" alt="${isp}" style="height:20px;width:auto;vertical-align:middle;" />`;
            }
            // 其他运营商显示文字
            return `<span style="font-size:12px;font-weight:bold;color:#6c757d;">${isp}</span>`;
        }
        

        function renderSpeedChart(history, isDownload) {
            if (!history || history.length === 0) {
                return '<div class="speed-chart-container"><svg viewBox="0 0 600 120" preserveAspectRatio="none"></svg></div>';
            }
            
            const maxVal = Math.max(...history, 1);
            const peak = formatSpeed(maxVal);
            const width = 600;
            const height = 120;
            const padding = 6;
            
            // 生成平滑曲线路径（坐标分辨率提高，曲线更细腻）
            const points = history.map((v, i) => {
                const x = padding + (i / (history.length - 1 || 1)) * (width - 2 * padding);
                const y = height - padding - (v / maxVal) * (height - 2 * padding);
                return { x, y };
            });
            
            let pathD = `M ${points[0].x} ${points[0].y}`;
            for (let i = 1; i < points.length; i++) {
                const prev = points[i - 1];
                const curr = points[i];
                const cpX = (prev.x + curr.x) / 2;
                pathD += ` C ${cpX} ${prev.y}, ${cpX} ${curr.y}, ${curr.x} ${curr.y}`;
            }
            
            const fillD = pathD + ` L ${points[points.length - 1].x} ${height} L ${points[0].x} ${height} Z`;
            
            const color = isDownload ? '#10b981' : '#3b82f6';
            const fillColor = isDownload ? 'rgba(16, 185, 129, 0.12)' : 'rgba(59, 130, 246, 0.12)';
            const gridY = padding;
            const baseY = height - padding;
            
            return `
                <div class="speed-chart-container">
                    <svg viewBox="0 0 ${width} ${height}" preserveAspectRatio="none">
                        <line x1="0" y1="${gridY}" x2="${width}" y2="${gridY}" stroke="rgba(128,128,128,0.18)" stroke-width="1" />
                        <line x1="0" y1="${baseY}" x2="${width}" y2="${baseY}" stroke="rgba(128,128,128,0.14)" stroke-width="1" />
                        <path d="${fillD}" fill="${fillColor}" />
                        <path d="${pathD}" fill="none" stroke="${color}" stroke-width="0.6" stroke-linecap="round" stroke-linejoin="round" />
                    </svg>
                    <span class="speed-chart-peak">峰值 ${peak.value}${peak.unit}</span>
                </div>
            `;
        }
        

        function togglePrivacy(wanName, btn) {
            btn.classList.toggle('active');
            const isHidden = btn.classList.contains('active');
            privacyStates[wanName] = isHidden;
            
            applyPrivacy(wanName, isHidden);
        }
        

        function applyPrivacy(wanName, isHidden) {
            const ipv4El = document.getElementById(`stat-ipv4-${wanName}`);
            const ipv6El = document.getElementById(`stat-ipv6-${wanName}`);
            const dnsEl = document.getElementById(`stat-dns-${wanName}`);
            
            const maskValue = (el) => {
                const original = el.getAttribute('data-original');
                if (isHidden) {
                    if (!original) {
                        el.setAttribute('data-original', el.textContent);
                        el.textContent = '***.***.***.***';
                    } else {
                        el.textContent = '***.***.***.***';
                    }
                } else {
                    if (original) {
                        el.textContent = original;
                    }
                }
            };
            
            if (ipv4El) maskValue(ipv4El);
            if (ipv6El) maskValue(ipv6El);
            if (dnsEl) maskValue(dnsEl);
        }
        

        async function refreshISP(wanName, btn) {
            btn.style.transform = 'rotate(180deg)';
            
            try {
                const res = await fetch('/api/v1/wan');
                const wans = await res.json();
                const wan = wans.find(w => w.name === wanName);
                if (wan && wan.isp) {
                    const ispSection = document.getElementById(`isp-section-${wanName}`);
                    if (ispSection) {
                        const logo = getISPLogo(wan.isp.isp);
                        const location = wan.isp.city 
                            ? `${wan.isp.country || ''} ${wan.isp.region || ''} ${wan.isp.city || ''}` 
                            : wan.isp.ip || '';
                        ispSection.innerHTML = `${logo}<span>${wan.isp.isp}</span><span style="color: var(--text-muted); font-size: 11px;">${location}</span>`;
                    }
                }
            } catch (e) {
                console.error('刷新 ISP 失败:', e);
            }
            
            setTimeout(() => {
                btn.style.transform = '';
            }, 500);
        }
        

        function loadWANStatus(data) {
            const grid = document.getElementById('wanGrid');
            
            grid.innerHTML = data.map(wan => {
                const rxSpeed = formatSpeed(wan.rx_speed || 0);
                const txSpeed = formatSpeed(wan.tx_speed || 0);
                
                const displayName = (wan.name || 'WAN').toUpperCase();
                
                let ispHtml = '';
                if (wan.isp && wan.isp.isp) {
                    const logo = getISPLogo(wan.isp.isp);
                    const location = wan.isp.city 
                        ? `${wan.isp.country || ''} ${wan.isp.region || ''} ${wan.isp.city || ''}` 
                        : wan.isp.ip || '';
                    ispHtml = `
                        <div class="isp-badge" id="isp-section-${wan.name}">
                            ${logo}
                            <span>${wan.isp.isp}</span>
                            <span style="color: var(--text-muted); font-size: 11px;">${location}</span>
                        </div>
                    `;
                } else {
                    ispHtml = `<div class="isp-badge" id="isp-section-${wan.name}"></div>`;
                }
                
                const latencyGridHtml = renderLatencyGrid(wan.latencies || [], wan.name);
                
                // 检查隐私状态
                const isPrivacyHidden = privacyStates[wan.name] || false;
                const privacyClass = isPrivacyHidden ? 'active' : '';
                const displayValue = (val) => isPrivacyHidden ? '***.***.***.***' : (val || '--');
                
                return `
                    <div class="wan-card">
                        <div class="wan-header">
                            <div>
                                <div class="wan-name">${displayName}</div>
                                <div class="wan-label">${wan.interface}</div>
                            </div>
                            <div style="display: flex; flex-direction: column; align-items: flex-end; gap: 8px;">
                                <span class="status-badge ${wan.connected ? 'online' : 'offline'}" id="status-badge-${wan.name}">
                                    ${wan.connected ? '在线' : '离线'}
                                </span>
                                ${ispHtml}
                            </div>
                        </div>
                        
                        <div class="speed-grid">
                            <div class="speed-box">
                                <div class="speed-label">下载</div>
                                <div class="speed-value download">
                                    <span id="speed-rx-${wan.name}">${rxSpeed.value}</span><span class="unit" id="speed-rx-unit-${wan.name}">${rxSpeed.unit}</span>
                                </div>
                                <div id="chart-rx-${wan.name}">
                                    ${renderSpeedChart(wan.rx_history || [], true)}
                                </div>
                                <div class="speed-total" id="speed-rx-total-${wan.name}">总计 ${formatBytes(wan.rx_bytes || 0)}</div>
                            </div>
                            <div class="speed-box">
                                <div class="speed-label">上传</div>
                                <div class="speed-value upload">
                                    <span id="speed-tx-${wan.name}">${txSpeed.value}</span><span class="unit" id="speed-tx-unit-${wan.name}">${txSpeed.unit}</span>
                                </div>
                                <div id="chart-tx-${wan.name}">
                                    ${renderSpeedChart(wan.tx_history || [], false)}
                                </div>
                                <div class="speed-total" id="speed-tx-total-${wan.name}">总计 ${formatBytes(wan.tx_bytes || 0)}</div>
                            </div>
                        </div>
                        
                        <div class="network-info">
                            <div class="network-info-header">
                                <span>网络信息</span>
                                <div class="network-info-actions">
                                    <button class="network-info-btn ${privacyClass}" onclick="togglePrivacy('${wan.name}', this)" title="隐藏敏感信息">👁</button>
                                    <button class="network-info-btn" onclick="refreshISP('${wan.name}', this)" title="重新检测">↻</button>
                                </div>
                            </div>
                            <div class="network-info-content">
                                <div class="info-row">
                                    <span class="info-label">IPv4</span>
                                    <span class="info-value" id="stat-ipv4-${wan.name}" data-original="${wan.ipv4 || ''}">${displayValue(wan.ipv4)}</span>
                                </div>
                                <div class="info-row">
                                    <span class="info-label">IPv6</span>
                                    <span class="info-value" id="stat-ipv6-${wan.name}" data-original="${wan.ipv6 || ''}">${displayValue(wan.ipv6)}</span>
                                </div>
                                <div class="info-row">
                                    <span class="info-label">DNS</span>
                                    <span class="info-value" id="stat-dns-${wan.name}" data-original="${wan.dns || ''}">${displayValue(wan.dns)}</span>
                                </div>
                            </div>
                        </div>
                        
                        <div id="latency-section-${wan.name}">
                            ${latencyGridHtml}
                        </div>
                    </div>
                `;
            }).join('');
        }
        

        function loadClients(data) {
            const tbody = document.getElementById('clientTable');
            if (!data || data.length === 0) {
                tbody.innerHTML = '<tr><td colspan="6" class="empty-state">暂无在线客户端</td></tr>';
                return;
            }
            
            tbody.innerHTML = data.map(client => {
                const signal = client.signal || 0;
                const sClass = signalClass(signal);
                
                // 连接方式：有线 / 精确频段（有信道时 5.2G/5.8G，否则降级 2.4G/5G）
                let connBadge = '';
                if (client.conn_type === 'wired') {
                    connBadge = '<span class="band-badge band-wired">有线</span>';
                } else {
                    const band = client.band || 'WiFi';
                    const bandClass = band.includes('5') ? 'band-5g' : (band.includes('2.4') ? 'band-24g' : 'band-wifi');
                    connBadge = `<span class="band-badge ${bandClass}">${band}</span>`;
                }
                
                // 信号
                let signalHtml = '';
                if (client.conn_type === 'wired') {
                    signalHtml = '<span style="color: var(--text-muted);">--</span>';
                } else {
                    signalHtml = `
                        <div class="signal-bar">
                            <div class="signal-meter">
                                <div class="signal-bar-item ${sClass}"></div>
                                <div class="signal-bar-item ${sClass}"></div>
                                <div class="signal-bar-item ${sClass}"></div>
                                <div class="signal-bar-item ${sClass}"></div>
                            </div>
                            <span style="color: var(--text-muted);">${signal} dBm</span>
                        </div>
                    `;
                }

                // 所属节点
                const nodeName = client.node || (client.node_mac ? client.node_mac.substring(0, 17) : '-');
                
                return `
                    <tr>
                        <td>${client.name || '-'}</td>
                        <td>${client.ip || '-'}</td>
                        <td style="font-family: monospace; color: var(--text-muted);">${client.mac || '-'}</td>
                        <td>${connBadge}</td>
                        <td>${signalHtml}</td>
                        <td style="font-size: 11px;">${nodeName}</td>
                    </tr>
                `;
            }).join('');
        }
        
        let currentSubTab = 'ip';
        let selectedApps = [];
        let privacyStates = {};
        

        async function refreshClients(btn) {
            if (btn) {
                btn.style.transform = 'rotate(180deg)';
                btn.disabled = true;
            }
            try {
                const res = await fetch('/api/v1/clients');
                const clients = await res.json();
                loadClients(clients);
            } catch (e) {
                console.error('刷新客户端失败:', e);
            }
            if (btn) {
                setTimeout(() => { btn.style.transform = ''; btn.disabled = false; }, 500);
            }
        }

        // ---- SSE 增量更新函数 ----


        function updateWANSpeed(data) {
            data.forEach(wan => {
                const name = wan.name;
                // 下载
                const rxSpeed = formatSpeed(wan.rx_speed || 0);
                const rxEl = document.getElementById(`speed-rx-${name}`);
                const rxUnitEl = document.getElementById(`speed-rx-unit-${name}`);
                if (rxEl) rxEl.textContent = rxSpeed.value;
                if (rxUnitEl) rxUnitEl.textContent = rxSpeed.unit;
                const rxTotalEl = document.getElementById(`speed-rx-total-${name}`);
                if (rxTotalEl) rxTotalEl.textContent = '总计 ' + formatBytes(wan.rx_bytes || 0);
                
                // 上传
                const txSpeed = formatSpeed(wan.tx_speed || 0);
                const txEl = document.getElementById(`speed-tx-${name}`);
                const txUnitEl = document.getElementById(`speed-tx-unit-${name}`);
                if (txEl) txEl.textContent = txSpeed.value;
                if (txUnitEl) txUnitEl.textContent = txSpeed.unit;
                const txTotalEl = document.getElementById(`speed-tx-total-${name}`);
                if (txTotalEl) txTotalEl.textContent = '总计 ' + formatBytes(wan.tx_bytes || 0);
                
                // 曲线图
                const rxChartEl = document.getElementById(`chart-rx-${name}`);
                if (rxChartEl) rxChartEl.innerHTML = renderSpeedChart(wan.rx_history || [], true);
                const txChartEl = document.getElementById(`chart-tx-${name}`);
                if (txChartEl) txChartEl.innerHTML = renderSpeedChart(wan.tx_history || [], false);
            });
        }


        function updateWANStatus(data) {
            data.forEach(wan => {
                const name = wan.name;
                // 在线状态
                const badge = document.getElementById(`status-badge-${name}`);
                if (badge) {
                    if (wan.connected) {
                        badge.className = 'status-badge online';
                        badge.textContent = '在线';
                    } else {
                        badge.className = 'status-badge offline';
                        badge.textContent = '离线';
                    }
                }
                // IPv4
                const ipv4El = document.getElementById(`stat-ipv4-${name}`);
                if (ipv4El) {
                    const v4 = wan.ipv4 || '';
                    if (!privacyStates[name]) {
                        ipv4El.textContent = v4 || '--';
                        ipv4El.setAttribute('data-original', v4);
                    } else {
                        ipv4El.setAttribute('data-original', v4);
                    }
                }
                // IPv6
                const ipv6El = document.getElementById(`stat-ipv6-${name}`);
                if (ipv6El) {
                    const v6 = wan.ipv6 || '';
                    if (!privacyStates[name]) {
                        ipv6El.textContent = v6 || '--';
                        ipv6El.setAttribute('data-original', v6);
                    } else {
                        ipv6El.setAttribute('data-original', v6);
                    }
                }
                // DNS
                const dnsEl = document.getElementById(`stat-dns-${name}`);
                if (dnsEl) {
                    const d = wan.dns || '';
                    if (!privacyStates[name]) {
                        dnsEl.textContent = d || '--';
                        dnsEl.setAttribute('data-original', d);
                    } else {
                        dnsEl.setAttribute('data-original', d);
                    }
                }
                // ISP
                const ispSection = document.getElementById(`isp-section-${name}`);
                if (ispSection && wan.isp) {
                    const logo = getISPLogo(wan.isp.isp);
                    const location = wan.isp.city 
                        ? `${wan.isp.country || ''} ${wan.isp.region || ''} ${wan.isp.city || ''}` 
                        : wan.isp.ip || '';
                    ispSection.innerHTML = `${logo}<span>${wan.isp.isp}</span><span style="color: var(--text-muted); font-size: 11px;">${location}</span>`;
                } else if (ispSection && !wan.isp) {
                    ispSection.innerHTML = '';
                }
            });
        }

        // ---- 延迟测试 (按需) ----


        function renderSpeedChartPath(history, isDownload) {
            if (!history || history.length === 0) {
                return '<svg viewBox="0 0 600 120" preserveAspectRatio="none"></svg>';
            }
            const maxVal = Math.max(...history, 1);
            const width = 600, height = 120, padding = 6;
            const points = history.map((v, i) => {
                const x = padding + (i / (history.length - 1 || 1)) * (width - 2 * padding);
                const y = height - padding - (v / maxVal) * (height - 2 * padding);
                return { x, y };
            });
            let pathD = `M ${points[0].x} ${points[0].y}`;
            for (let i = 1; i < points.length; i++) {
                const prev = points[i - 1], curr = points[i];
                const cpX = (prev.x + curr.x) / 2;
                pathD += ` C ${cpX} ${prev.y}, ${cpX} ${curr.y}, ${curr.x} ${curr.y}`;
            }
            const fillD = pathD + ` L ${points[points.length - 1].x} ${height} L ${points[0].x} ${height} Z`;
            const color = isDownload ? '#10b981' : '#3b82f6';
            const fillColor = isDownload ? 'rgba(16, 185, 129, 0.12)' : 'rgba(59, 130, 246, 0.12)';
            const gridY = padding;
            return `<svg viewBox="0 0 ${width} ${height}" preserveAspectRatio="none">
                <line x1="${padding}" y1="${gridY}" x2="${width - padding}" y2="${gridY}"
                    stroke="var(--border-color)" stroke-width="1" stroke-dasharray="4 4"/>
                <line x1="${padding}" y1="${height - padding}" x2="${width - padding}" y2="${height - padding}"
                    stroke="var(--border-color)" stroke-width="1" stroke-dasharray="4 4"/>
                <path d="${fillD}" fill="${fillColor}"/>
                <path d="${pathD}" fill="none" stroke="${color}" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>
            </svg>`;
        }


        async function loadLatency(wanName, btn) {
            const section = document.getElementById(`latency-section-${wanName}`);
            if (!section) return;
            
            if (btn) {
                btn.textContent = '测试中...';
                btn.disabled = true;
            }
            
            try {
                const res = await fetch(`/api/v1/wan/latency?name=${encodeURIComponent(wanName)}`);
                if (!res.ok) throw new Error('请求失败');
                const results = await res.json();
                section.innerHTML = renderLatencyGrid(results, wanName);
            } catch (e) {
                console.error('延迟测试失败:', e);
                section.innerHTML = renderLatencyGrid([], wanName);
            }
            
            if (btn) {
                btn.textContent = '重新测试';
                btn.disabled = false;
            }
        }


        function renderLatencyGrid(latencies, wanName) {
            const latencyMap = {};
            const historyMap = {};
            if (latencies) {
                latencies.forEach(l => {
                    latencyMap[l.target] = l.latency;
                    historyMap[l.target] = l.latencies || [];
                });
            }
            
            const baiduLat = latencyMap['baidu'] !== undefined ? latencyMap['baidu'] : -1;
            const baiduHistory = historyMap['baidu'] || [];
            const cfLat = latencyMap['cloudflare'] !== undefined ? latencyMap['cloudflare'] : -1;
            const cfHistory = historyMap['cloudflare'] || [];
            
            const getLatencyClass = (lat) => {
                if (lat < 0) return '';
                if (lat < 50) return '';
                if (lat < 100) return 'high';
                return 'critical';
            };

            const renderBars = (target, history, fallbackLat) => {
                const bars = [];
                const shape = [-3, 2, 5, -1, 3];
                let src = history;
                if (!src || src.length === 0) {
                    if (fallbackLat >= 0) src = shape.map(d => Math.max(1, fallbackLat + d));
                }
                for (let i = 0; i < 5; i++) {
                    const lat = (src && src[i] !== undefined) ? src[i] : -1;
                    // 高度计算：0-200ms 线性映射到 5-100%，最小 5% 保证可见
                    // 公式：5 + lat * 0.5，0ms→5%, 50ms→30%, 100ms→55%, 200ms→100%
                    let h;
                    if (lat < 0) h = 20;       // 超时：固定 20%
                    else if (lat === 0) h = 5; // 0ms：最小可见
                    else h = Math.min(100, 5 + lat * 0.5);
                    bars.push(
                        `<div class="latency-bar ${getLatencyClass(lat)}"
                            style="height: ${h}%;"
                            data-tip="${lat >= 0 ? lat + 'ms' : '超时'}"
                            onmouseenter="showLatencyTip(event, this)"
                            onmouseleave="hideLatencyTip(this)">
                        </div>`
                    );
                }
                return bars.join('');
            };
            
            const calcStats = (history) => {
                const valid = history.filter(l => l >= 0);
                if (valid.length === 0) return { min: '--', avg: '--', max: '--' };
                const min = Math.min(...valid);
                const max = Math.max(...valid);
                const avg = Math.round(valid.reduce((a, b) => a + b, 0) / valid.length);
                return { min, avg, max };
            };
            
            const baiduStats = calcStats(baiduHistory);
            const cfStats = calcStats(cfHistory);
            
            return `
                <div class="latency-grid">
                    <div class="latency-item">
                        <div class="latency-header">
                            <span class="latency-name">Baidu</span>
                            <span class="latency-value ${getLatencyClass(baiduLat)}">${baiduLat >= 0 ? baiduLat + ' ms' : '-- ms'}</span>
                        </div>
                        <div class="latency-bars" style="position:relative;">
                            ${renderBars('baidu', baiduHistory, baiduLat)}
                        </div>
                        <div class="latency-stats">
                            <span class="latency-stat"><span class="stat-label">min</span> ${baiduStats.min}ms</span>
                            <span class="latency-stat"><span class="stat-label">avg</span> ${baiduStats.avg}ms</span>
                            <span class="latency-stat"><span class="stat-label">max</span> ${baiduStats.max}ms</span>
                        </div>
                    </div>
                    <div class="latency-item">
                        <div class="latency-header">
                            <span class="latency-name">Cloudflare</span>
                            <span class="latency-value ${getLatencyClass(cfLat)}">${cfLat >= 0 ? cfLat + ' ms' : '-- ms'}</span>
                        </div>
                        <div class="latency-bars" style="position:relative;">
                            ${renderBars('cloudflare', cfHistory, cfLat)}
                        </div>
                        <div class="latency-stats">
                            <span class="latency-stat"><span class="stat-label">min</span> ${cfStats.min}ms</span>
                            <span class="latency-stat"><span class="stat-label">avg</span> ${cfStats.avg}ms</span>
                            <span class="latency-stat"><span class="stat-label">max</span> ${cfStats.max}ms</span>
                        </div>
                    </div>
                </div>
                <div style="text-align: center; margin-top: 8px;">
                    <button class="btn btn-secondary" onclick="loadLatency('${wanName}', this)" style="font-size: 12px; padding: 4px 12px;">重新测试</button>
                </div>
            `;
        }

        // ---- 延迟柱状图 tooltip ----


        function showLatencyTip(event, bar) {
            const tip = document.getElementById('latency-tooltip') || createLatencyTooltip();
            tip.textContent = bar.getAttribute('data-tip');
            tip.style.display = 'block';
            const rect = bar.getBoundingClientRect();
            tip.style.left = rect.left + rect.width / 2 + 'px';
            tip.style.top = rect.top - 28 + 'px';
        }


        function hideLatencyTip(bar) {
            const tip = document.getElementById('latency-tooltip');
            if (tip) tip.style.display = 'none';
        }


        function createLatencyTooltip() {
            const tip = document.createElement('div');
            tip.id = 'latency-tooltip';
            tip.style.cssText = `
                position: fixed; display: none; pointer-events: none; z-index: 9999;
                background: rgba(0,0,0,0.8); color: #fff; font-size: 12px;
                padding: 2px 8px; border-radius: 4px; transform: translate(-50%, 0);
                white-space: nowrap;
            `;
            document.body.appendChild(tip);
            return tip;
        }

        // ---- SSE 连接 ----

