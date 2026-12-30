// WAN Manager 前端模块 — 自动拆分生成，勿手改此文件（改 internal/web/index.html 后重跑 node internal/web/_split.js）

        // ---- API 鉴权：统一 fetch 包装 ----
        // 支持两种模式（由 401 响应 auth_mode 决定）：
        //   "login"：弹出账号密码登录框，登录成功后签发会话 token 存 localStorage；
        //   "token"：静态 token，401 时引导输入。

        (function () {
            const STORE_KEY = 'wm_api_token';
            let token = '';
            let loginShown = false;
            try { token = localStorage.getItem(STORE_KEY) || ''; } catch (e) {}
            window.__getToken = function () { return token; };
            window.__setToken = function (t) {
                token = t || '';
                try {
                    if (token) localStorage.setItem(STORE_KEY, token);
                    else localStorage.removeItem(STORE_KEY);
                } catch (e) {}
            };
            const origFetch = window.fetch;

            window.fetch = function (url, opts) {
                opts = opts || {};
                opts.headers = opts.headers || {};
                const isLoginUrl = typeof url === 'string' && url.includes('/api/v1/auth/login');
                if (token && !isLoginUrl) {
                    if (opts.headers instanceof Headers) {
                        if (!opts.headers.has('X-Wan-Manager-Token')) opts.headers.set('X-Wan-Manager-Token', token);
                    } else if (!opts.headers['X-Wan-Manager-Token']) {
                        opts.headers['X-Wan-Manager-Token'] = token;
                    }
                }
                return origFetch.call(this, url, opts).then(res => {
                    if (res.status !== 401 || isLoginUrl) return res;
                    return res.clone().json().then(j => {
                        if (j.auth_mode === 'login') {
                            if (loginShown) return res;
                            loginShown = true;
                            showLoginModal(() => {
                                loginShown = false;
                                location.reload();
                            });
                            return res;
                        }
                        const t = prompt('该服务已开启访问鉴权，请输入管理 Token（config.toml 的 [server] token）', token);
                        if (t) {
                            window.__setToken(t);
                            return window.fetch(url, opts);
                        }
                        return res;
                    }).catch(() => res);
                });
            };
        })();

        // ---- 账号密码登录弹窗 ----
        let _loginCallback = null;

        function showLoginModal(cb) {
            _loginCallback = cb;
            const m = document.getElementById('loginModal');
            if (m) {
                m.style.display = 'flex';
                const u = document.getElementById('loginUsername');
                if (u) { u.value = ''; setTimeout(() => u.focus(), 50); }
                const p = document.getElementById('loginPassword');
                if (p) p.value = '';
                const err = document.getElementById('loginError');
                if (err) err.style.display = 'none';
            }
        }

        function hideLoginModal() {
            const m = document.getElementById('loginModal');
            if (m) m.style.display = 'none';
        }

        function submitLogin(event) {
            if (event) event.preventDefault();
            const username = (document.getElementById('loginUsername') || {}).value || '';
            const password = (document.getElementById('loginPassword') || {}).value || '';
            const btn = document.getElementById('loginSubmitBtn');
            const err = document.getElementById('loginError');
            if (btn) btn.disabled = true;
            if (err) err.style.display = 'none';
            fetch('/api/v1/auth/login', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username: username, password: password })
            }).then(res => res.json()).then(d => {
                if (d.token) {
                    window.__setToken(d.token);
                    hideLoginModal();
                    if (_loginCallback) _loginCallback();
                } else {
                    if (err) { err.textContent = d.message || '登录失败'; err.style.display = 'block'; }
                    if (btn) btn.disabled = false;
                }
            }).catch(() => {
                if (err) { err.textContent = '网络错误，请重试'; err.style.display = 'block'; }
                if (btn) btn.disabled = false;
            });
        }
        // 密码框回车提交
        document.addEventListener('DOMContentLoaded', function () {
            const p = document.getElementById('loginPassword');
            if (p) p.addEventListener('keydown', function (e) { if (e.key === 'Enter') submitLogin(e); });
        });


        function formatSpeed(bytesPerSec) {
            if (bytesPerSec < 1024) return { value: bytesPerSec.toFixed(0), unit: 'B/s' };
            if (bytesPerSec < 1024 * 1024) return { value: (bytesPerSec / 1024).toFixed(1), unit: 'KB/s' };
            return { value: (bytesPerSec / 1024 / 1024).toFixed(2), unit: 'MB/s' };
        }
        

        function formatBytes(bytes) {
            if (bytes < 1024) return bytes + ' B';
            if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB';
            if (bytes < 1024 * 1024 * 1024) return (bytes / 1024 / 1024).toFixed(1) + ' MB';
            return (bytes / 1024 / 1024 / 1024).toFixed(2) + ' GB';
        }
        

        function signalToPercent(signal) {
            if (signal >= -50) return 100;
            if (signal <= -90) return 0;
            return 2 * (signal + 90);
        }
        

        function signalClass(signal) {
            if (signal >= -60) return 'active';
            if (signal >= -75) return 'medium';
            return 'weak';
        }
        

        function showPage(pageId, el) {
            document.querySelectorAll('.page').forEach(p => p.classList.remove('active'));
            document.querySelectorAll('.tab').forEach(t => t.classList.remove('active'));
            document.getElementById(pageId).classList.add('active');
            if (el) el.classList.add('active');
        }
        

        async function loadVersion() {
            try {
                const res = await fetch('/api/v1/version');
                const data = await res.json();
                if (data.version) {
                    document.getElementById('versionText').textContent = data.version;
                }
            } catch (e) {
                console.error('获取版本失败:', e);
            }
        }
        

        function connectSSE() {
            // SSE 无法自定义 header，token 走 query 参数（服务端同支持 Authorization/X-Wan-Manager-Token）
            const tk = encodeURIComponent(window.__getToken ? (window.__getToken() || '') : '');
            const eventSource = new EventSource('/api/v1/events' + (tk ? '?token=' + tk : ''));

            eventSource.addEventListener('wan_speed', function(event) {
                try {
                    const data = JSON.parse(event.data);
                    updateWANSpeed(data);
                } catch (e) {
                    console.error('SSE wan_speed parse error:', e);
                }
            });

            eventSource.addEventListener('wan_status', function(event) {
                try {
                    const data = JSON.parse(event.data);
                    updateWANStatus(data);
                } catch (e) {
                    console.error('SSE wan_status parse error:', e);
                }
            });

            eventSource.onerror = function() {
                console.warn('SSE connection error, reconnecting...');
                eventSource.close();
                setTimeout(connectSSE, 5000);
            };

            return eventSource;
        }

        // ---- 初始化 ----

        // ---- 首次初始化检查 ----
        // 服务端未配置任何凭据时，业务接口返回 403 needs_setup，前端据此展示初始化页。
        // 这里通过 status 接口显式探测（幂等、快），避免依赖业务接口的 403。

        async function checkSetup() {
            try {
                const res = await fetch('/api/v1/setup/status');
                const d = await res.json();
                if (d && d.needs_setup) {
                    showSetupModal();
                    return true;
                }
            } catch (e) {
                console.error('checkSetup failed:', e);
            }
            return false;
        }


        function showSetupModal() {
            const m = document.getElementById('setupModal');
            if (m) {
                m.style.display = 'flex';
                const u = document.getElementById('setupUsername');
                if (u) setTimeout(() => u.focus(), 50);
            }
        }

        function hideSetupModal() {
            const m = document.getElementById('setupModal');
            if (m) m.style.display = 'none';
        }

        function submitSetup(event) {
            if (event) event.preventDefault();
            const username = (document.getElementById('setupUsername') || {}).value || '';
            const password = (document.getElementById('setupPassword') || {}).value || '';
            const confirm = (document.getElementById('setupConfirm') || {}).value || '';
            const btn = document.getElementById('setupSubmitBtn');
            const err = document.getElementById('setupError');
            if (btn) btn.disabled = true;
            if (err) err.style.display = 'none';
            fetch('/api/v1/setup', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username: username, password: password, confirm_password: confirm })
            }).then(res => res.json()).then(d => {
                if (d.token) {
                    window.__setToken(d.token);
                    hideSetupModal();
                    showToast('初始化成功，欢迎使用 wan-manager', 'success');
                    init();
                } else {
                    if (err) { err.textContent = d.message || '初始化失败'; err.style.display = 'block'; }
                    if (btn) btn.disabled = false;
                }
            }).catch(() => {
                if (err) { err.textContent = '网络错误，请重试'; err.style.display = 'block'; }
                if (btn) btn.disabled = false;
            });
        }

        // ---- 安全设置（账号密码 / enable_login / token）----

        async function openSecurityModal() {
            const m = document.getElementById('securityModal');
            if (!m) return;
            try {
                const res = await fetch('/api/v1/security');
                const d = await res.json();
                const loginCb = document.getElementById('securityEnableLogin');
                loginCb.checked = !!d.enable_login;
                document.getElementById('securityUsername').value = d.username || '';
                document.getElementById('securityPassword').value = '';
                document.getElementById('securityConfirm').value = '';
                document.getElementById('securityToken').value = '';
                document.getElementById('securityClearToken').checked = false;
                const st = document.getElementById('securityTokenStatus');
                st.textContent = d.has_token ? '当前：已设置' : '当前：未设置';
                document.getElementById('securityLoginDesc').textContent = d.enable_login ? '已启用，未初始化时自动引导设置' : '已关闭，仅用静态 token 或完全开放';
                document.getElementById('securityError').style.display = 'none';
                document.getElementById('securityApiKeyName').value = '';
                document.getElementById('securityApiKeyIP').value = '';
                document.getElementById('securityApiKeyRW').checked = false;
                document.getElementById('securityApiKeyResult').style.display = 'none';
                const kerr = document.getElementById('securityApiKeyError');
                if (kerr) kerr.style.display = 'none';
                renderSecurityApiKeys(d.api_keys || []);
                m.style.display = 'flex';
            } catch (e) {
                showToast('加载安全设置失败', 'error');
            }
        }

        function closeSecurityModal() {
            const m = document.getElementById('securityModal');
            if (m) m.style.display = 'none';
        }

        function saveSecurity(event) {
            if (event) event.preventDefault();
            const btn = document.getElementById('securitySaveBtn');
            const err = document.getElementById('securityError');
            if (btn) btn.disabled = true;
            if (err) err.style.display = 'none';

            const body = {};
            body.enable_login = document.getElementById('securityEnableLogin').checked;
            const username = document.getElementById('securityUsername').value.trim();
            if (username) body.username = username;
            const password = document.getElementById('securityPassword').value;
            if (password) {
                if (password.length < 6) { err.textContent = '密码至少 6 个字符'; err.style.display = 'block'; if (btn) btn.disabled = false; return; }
                if (password !== document.getElementById('securityConfirm').value) {
                    err.textContent = '两次输入的密码不一致'; err.style.display = 'block'; if (btn) btn.disabled = false; return;
                }
                body.password = password;
                body.confirm_password = password;
            }
            const token = document.getElementById('securityToken').value.trim();
            if (token) body.token = token;
            if (document.getElementById('securityClearToken').checked) body.clear_token = true;

            fetch('/api/v1/security', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(body)
            }).then(res => res.json()).then(d => {
                if (d.message && d.message.indexOf('没有需要保存') >= 0) {
                    showToast('没有变更', 'info');
                    closeSecurityModal();
                    return;
                }
                if (d.message && d.message.indexOf('失败') >= 0 && !d.enable_login && d.username === undefined) {
                    err.textContent = d.message; err.style.display = 'block'; return;
                }
                showToast(d.message || '安全设置已保存', 'success');
                closeSecurityModal();
            }).catch(() => {
                err.textContent = '网络错误，请重试'; err.style.display = 'block';
            }).finally(() => {
                if (btn) btn.disabled = false;
            });
        }

        // ---- 专用 API 密钥管理（限制来源 IP、默认只读）----

        function renderSecurityApiKeys(keys) {
            const box = document.getElementById('securityApiKeysList');
            if (!box) return;
            box.innerHTML = '';
            if (!keys || !keys.length) {
                const empty = document.createElement('div');
                empty.style.cssText = 'color: var(--text-muted);';
                empty.textContent = '暂无 API 密钥';
                box.appendChild(empty);
                return;
            }
            keys.forEach(k => {
                const row = document.createElement('div');
                row.style.cssText = 'display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 6px 0; border-bottom: 1px dashed var(--border);';
                const info = document.createElement('div');
                info.style.cssText = 'min-width: 0; flex: 1;';
                const name = document.createElement('div');
                name.style.cssText = 'font-size: 12px; color: var(--text-primary); font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;';
                name.textContent = k.name || '(未命名)';
                const meta = document.createElement('div');
                meta.style.cssText = 'font-size: 11px; color: var(--text-muted);';
                meta.textContent = 'IP: ' + (k.allow_ip || '不限') + ' · ' + (k.read_write ? '读写' : '只读');
                info.appendChild(name);
                info.appendChild(meta);
                const del = document.createElement('button');
                del.type = 'button';
                del.className = 'btn btn-secondary';
                del.style.cssText = 'padding: 2px 10px; font-size: 11px; flex-shrink: 0;';
                del.textContent = '删除';
                del.onclick = () => deleteApiKey(k.name);
                row.appendChild(info);
                row.appendChild(del);
                box.appendChild(row);
            });
        }

        function refreshSecurityApiKeys() {
            return fetch('/api/v1/security/api-keys').then(r => r.json()).then(d => {
                renderSecurityApiKeys(d.api_keys || []);
            }).catch(() => {});
        }

        function createApiKey() {
            const err = document.getElementById('securityApiKeyError');
            const btn = document.getElementById('securityApiKeyCreateBtn');
            if (err) err.style.display = 'none';
            const name = document.getElementById('securityApiKeyName').value.trim();
            const allowIP = document.getElementById('securityApiKeyIP').value.trim();
            const rw = document.getElementById('securityApiKeyRW').checked;
            if (!name) { err.textContent = '请填写密钥名称'; err.style.display = 'block'; return; }
            if (btn) btn.disabled = true;
            fetch('/api/v1/security/api-keys', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ name: name, allow_ip: allowIP, read_write: rw })
            }).then(async res => ({ ok: res.ok, data: await res.json() })).then(({ ok, data }) => {
                if (!ok) { err.textContent = data.message || '生成失败'; err.style.display = 'block'; return; }
                const key = data.api_key || {};
                document.getElementById('securityApiKeyToken').value = key.token || '';
                document.getElementById('securityApiKeyResult').style.display = 'block';
                document.getElementById('securityApiKeyName').value = '';
                document.getElementById('securityApiKeyIP').value = '';
                document.getElementById('securityApiKeyRW').checked = false;
                showToast('API 密钥已创建', 'success');
                return refreshSecurityApiKeys();
            }).catch(() => {
                err.textContent = '网络错误，请重试'; err.style.display = 'block';
            }).finally(() => {
                if (btn) btn.disabled = false;
            });
        }

        function deleteApiKey(name) {
            if (!confirm('确定删除 API 密钥「' + name + '」？使用该密钥的客户端将立即失效。')) return;
            const err = document.getElementById('securityApiKeyError');
            if (err) err.style.display = 'none';
            fetch('/api/v1/security/api-keys/' + encodeURIComponent(name), { method: 'DELETE' })
                .then(async res => ({ ok: res.ok, data: await res.json() }))
                .then(({ ok, data }) => {
                    if (!ok) { if (err) { err.textContent = data.message || '删除失败'; err.style.display = 'block'; } return; }
                    showToast('API 密钥已删除', 'success');
                    return refreshSecurityApiKeys();
                }).catch(() => {
                    if (err) { err.textContent = '网络错误，请重试'; err.style.display = 'block'; }
                });
        }


        async function init() {
            // 首次初始化：未配置管理员时先走设置向导
            if (await checkSetup()) return;

            await loadVersion();
            await loadRouting();
            await loadStaticRoutes();
            await loadOpenVPN();
            loadGameLibrary();
            
            try {
                const res = await fetch('/api/v1/wan');
                const wans = await res.json();
                loadWANStatus(wans);
                // 页面初始化后为每个 WAN 加载延迟
                for (const wan of wans) {
                    loadLatency(wan.name);
                }
            } catch (e) {
                console.error('Initial WAN load failed:', e);
            }
            
            try {
                const res = await fetch('/api/v1/clients');
                const clients = await res.json();
                loadClients(clients);
            } catch (e) {
                console.error('Initial clients load failed:', e);
            }
            
            // SSE 只负责速度和状态增量更新
            connectSSE();
        }

        init();
        
        const appCatalog = {
            'Web': ['http', 'https'],
            '基础服务': ['dns'],
            '远程管理': ['ssh', 'rdp', 'vnc', 'telnet'],
            '即时通讯': ['wechat', 'qq', 'whatsapp', 'telegram', 'skype'],
            '视频': ['douyin', 'bilibili', 'netflix', 'youtube', 'tiktok', 'youku', 'iqiyi', 'tencent'],
            '游戏': ['steam', 'epic', 'lol', 'valorant', 'csgo'],
            '社交': ['weibo', 'zhihu', 'xiaohongshu'],
            '购物': ['taobao', 'jd', 'pdd'],
            '云服务': ['aliyun', 'tencent_cloud', 'huaweicloud'],
            'P2P': ['torrent', 'thunder', 'edonkey']
        };
        
        const appNames = {
            'http': 'HTTP', 'https': 'HTTPS', 'dns': 'DNS',
            'ssh': 'SSH', 'rdp': 'RDP', 'vnc': 'VNC', 'telnet': 'Telnet',
            'wechat': '微信', 'qq': 'QQ', 'whatsapp': 'WhatsApp', 'telegram': 'Telegram', 'skype': 'Skype',
            'douyin': '抖音', 'bilibili': '哔哩哔哩', 'netflix': 'Netflix', 'youtube': 'YouTube',
            'tiktok': 'TikTok', 'youku': '优酷', 'iqiyi': '爱奇艺', 'tencent': '腾讯视频',
            'steam': 'Steam', 'epic': 'Epic', 'lol': '英雄联盟', 'valorant': '无畏契约', 'csgo': 'CS:GO',
            'weibo': '微博', 'zhihu': '知乎', 'xiaohongshu': '小红书',
            'taobao': '淘宝', 'jd': '京东', 'pdd': '拼多多',
            'aliyun': '阿里云', 'tencent_cloud': '腾讯云', 'huaweicloud': '华为云',
            'torrent': 'BitTorrent', 'thunder': '迅雷', 'edonkey': '电驴'
        };
        

        function escapeHtml(s) {
            if (s === undefined || s === null) return '';
            return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
        }

        // mwan3 规则端口列：dst_port / src_port，两者都有则并列展示

        function formatMWAN3Ports(rule) {
            const parts = [];
            if (rule && rule.dst_port) parts.push('→' + rule.dst_port);
            if (rule && rule.src_port) parts.push('←' + rule.src_port);
            return parts.length ? parts.join(' ') : '<span style="color: var(--text-muted);">任意</span>';
        }

        // 渲染同步结果：状态行 + 节点 IP 标签

        function showToast(message, type) {
            const toast = document.createElement('div');
            toast.className = `toast toast-${type}`;
            toast.textContent = message;
            document.body.appendChild(toast);
            
            setTimeout(() => {
                toast.remove();
            }, 3000);
        }
        
    
