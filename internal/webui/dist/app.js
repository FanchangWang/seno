/* Seno Web UI —— 零依赖，hash 路由，暗色单主题。 */
'use strict';

const state = {
  token: localStorage.getItem('seno_token') || '',
  status: null,
  view: '',
};

// 引导页换端口跳过来时会把 Token 塞在 #t= 里：跨端口 localStorage 不共享，
// 不带这一段，用户在新地址上会立刻被要求输入一个刚生成、还没抄下来的 Token。
// 拿到就落进 localStorage，并立刻把地址栏清干净（别留在历史记录里）。
(function takeTokenFromHash() {
  const m = /^#t=(.+)$/.exec(location.hash || '');
  if (!m) return;
  let tk = '';
  try { tk = decodeURIComponent(m[1]); } catch (_) { tk = m[1]; }
  if (tk) {
    state.token = tk;
    localStorage.setItem('seno_token', tk);
  }
  try {
    history.replaceState(null, '', location.pathname + location.search);
  } catch (_) {
    location.hash = '';
  }
})();

// 导入配置时勾了"用包里的 API Token 覆盖本机"：新 Token 要等核心重启后才生效，
// 现在就换上会让整个页面开始 401。所以先存一份 pending，重启完成（或下一次打开页面）再换。
const TOKEN_PENDING = 'seno_token_pending';
const applyPendingToken = () => {
  let tk = '';
  try { tk = sessionStorage.getItem(TOKEN_PENDING) || ''; } catch (_) { return false; }
  if (!tk) return false;
  state.token = tk;
  try {
    localStorage.setItem('seno_token', tk);
    sessionStorage.removeItem(TOKEN_PENDING);
  } catch (_) {}
  return true;
};
applyPendingToken();

// 菜单统一 4 个字：两个字的"节点 / 目标 / 规则"看不出是列表还是配置，
// 四个字能把这一页到底干什么说清楚（用户明确要求扩到最多 4 字）。
const NAV = [
  { id: 'overview', name: '运行概览', icon: 'overview' },
  { id: 'nodes', name: '节点列表', icon: 'nodes' },
  { id: 'targets', name: '探测目标', icon: 'targets' },
  { id: 'rules', name: '分流规则', icon: 'rules' },
  { id: 'conns', name: '连接明细', icon: 'conns' },
  { id: 'usage', name: '流量统计', icon: 'usage' },
  { id: 'logs', name: '运行日志', icon: 'logs' },
  { id: 'settings', name: '系统设置', icon: 'settings' },
  { id: 'doctor', name: '诊断', icon: 'doctor' },
];

/* 自绘 24 网格线条图标：不引外部图标库或 CDN。
 * 之前用的 ◧ ≡ ◎ ⚖ 这些 Unicode 字符靠系统字体渲染，字重、基线、可选变体各不相同，
 * 换成同一套 path 后粗细与留白才一致；stroke 用 currentColor，深浅主题自动跟随。 */
/* 品牌 logo 内联一份：引导页写盘后原监听会关掉，靠 <img src="/favicon.svg">
 * 再去请求就必然破图（换端口那几秒尤其明显），所以直接内嵌同一份图形。
 * 渐变 id 必须按每处用法区分：同一份 LOGO_SVG 在文档里出现两次时 id 会撞车，
 * 而品牌区在引导模式下是 display:none，SVG 里的 defs 跟着不参与渲染，
 * 引导页那份 stroke="url(#seno-logo-g)" 就解析到隐藏的渐变上——笔画直接消失，
 * 只剩四个圆点，看着像"这不是同一个 logo"。 */
function logoSVG(key) {
  const gid = 'seno-logo-g-' + (key || 'a');
  return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" width="46" height="46" aria-hidden="true">'
    + '<defs><linearGradient id="' + gid + '" x1="45" y1="17" x2="20" y2="48" gradientUnits="userSpaceOnUse">'
    + '<stop offset="0" stop-color="#3ee0cf"/><stop offset="1" stop-color="#8f7dff"/></linearGradient></defs>'
    + '<rect width="64" height="64" rx="14" fill="#0d1117"/>'
    + '<rect x="0.6" y="0.6" width="62.8" height="62.8" rx="13.4" fill="none" stroke="#ffffff" stroke-opacity="0.07"/>'
    + '<path d="M45 17C36 16.5 28 19.5 19 26C28 30 36 34 45 38C37 44 28 48 20 48" fill="none" '
    + 'stroke="url(#' + gid + ')" stroke-width="5.2" stroke-linecap="round" stroke-linejoin="round"/>'
    + '<circle cx="45" cy="17" r="5" fill="#3ee0cf"/><circle cx="19" cy="26" r="4.4" fill="#4fbde0"/>'
    + '<circle cx="45" cy="38" r="4.4" fill="#6b8cff"/><circle cx="20" cy="48" r="5" fill="#8f7dff"/></svg>';
}

const LOGO_SVG = logoSVG('brand');

const ICONS = {
  overview: '<rect x="3.5" y="3.5" width="7" height="9" rx="1.6"/><rect x="13.5" y="3.5" width="7" height="5" rx="1.6"/><rect x="13.5" y="11.5" width="7" height="9" rx="1.6"/><rect x="3.5" y="15.5" width="7" height="5" rx="1.6"/>',
  nodes: '<rect x="3.5" y="3.5" width="17" height="7" rx="2"/><rect x="3.5" y="13.5" width="17" height="7" rx="2"/><path d="M7 7h.01M7 17h.01"/>',
  targets: '<circle cx="12" cy="12" r="7.2"/><path d="M12 2.4v3.4M12 18.2v3.4M2.4 12h3.4M18.2 12h3.4"/>',
  rules: '<path d="M6 3.5V9a4 4 0 0 0 4 4h7.5"/><path d="M6 20.5V15a4 4 0 0 1 4-4"/><path d="M14.5 9.5L18 13l-3.5 3.5"/>',
  conns: '<path d="M4 8.5h13M13.5 5L17 8.5 13.5 12"/><path d="M20 15.5H7M10.5 12L7 15.5l3.5 3.5"/>',
  usage: '<path d="M3.5 20.5h17"/><path d="M6.5 17V11M12 17V5M17.5 17v-4"/>',
  logs: '<path d="M6 3.5h7.5L18 8v12.5H6z"/><path d="M13.5 3.5V8H18"/><path d="M9 12.5h6M9 16h6"/>',
  settings: '<circle cx="12" cy="12" r="3.2"/><path d="M12 3v2.5M12 18.5V21M3 12h2.5M18.5 12H21M5.6 5.6L7.4 7.4M16.6 16.6l1.8 1.8M5.6 18.4L7.4 16.6M16.6 7.4l1.8-1.8"/>',
  doctor: '<path d="M3 12h3.5L9 6l3.5 12L15 12h6"/>',
  info: '<circle cx="12" cy="12" r="9"/><path d="M12 11.2v5.6M12 7.6h.01"/>',
  eye: '<path d="M2.6 12S6.2 5.9 12 5.9 21.4 12 21.4 12 17.8 18.1 12 18.1 2.6 12 2.6 12z"/><circle cx="12" cy="12" r="2.9"/>',
  'eye-off': '<path d="M4.2 4.4l15.4 15.4"/><path d="M9.8 6.3A9.6 9.6 0 0 1 12 6c5.8 0 9.4 6 9.4 6a17.4 17.4 0 0 1-3.4 3.8"/><path d="M6.5 7.8A17.3 17.3 0 0 0 2.6 12S6.2 18 12 18a9.5 9.5 0 0 0 3.2-.5"/><path d="M9.7 10.1a3 3 0 0 0 4.2 4.2"/>',
  top: '<path d="M5.5 4h13"/><path d="M12 20.5V9"/><path d="M7.5 13L12 8.5l4.5 4.5"/>',
  up: '<path d="M6.5 15l5.5-5.5L17.5 15"/>',
  down: '<path d="M6.5 9l5.5 5.5L17.5 9"/>',
  bottom: '<path d="M5.5 20h13"/><path d="M12 3.5V15"/><path d="M7.5 11L12 15.5l4.5-4.5"/>',
  // 品牌区的核心状态：两节扣在一起的链环 = 已连上；断开 + 斜杠 = 连不上。
  link: '<path d="M10.2 13.8a3.4 3.4 0 0 1 0-4.8l2.4-2.4a3.4 3.4 0 0 1 4.8 4.8l-1.5 1.5"/>'
    + '<path d="M13.8 10.2a3.4 3.4 0 0 1 0 4.8l-2.4 2.4a3.4 3.4 0 0 1-4.8-4.8l1.5-1.5"/>',
  'link-off': '<path d="M9.5 14.5l-1.2 1.2a3.4 3.4 0 0 1-4.8-4.8l1.2-1.2"/>'
    + '<path d="M14.5 9.5l1.2-1.2a3.4 3.4 0 0 1 4.8 4.8l-1.2 1.2"/>'
    + '<path d="M4.8 4.8l14.4 14.4"/>',
};

function ico(name, cls = '') {
  return `<svg class="ico${cls ? ' ' + cls : ''}" viewBox="0 0 24 24" aria-hidden="true"><use href="#i-${name}"></use></svg>`;
}

// 密钥类输入框的显示/隐藏按钮。data-eye 指向要控制的 input，
// 一个 bindEyes() 把整块（模态窗、引导页）里的都绑上，免得每处各写一遍。
function eyeBtn(targetId, open) {
  return `<button type="button" class="ghost icon-btn" data-eye="${targetId}" title="${open ? '隐藏' : '显示'}"
    aria-label="${open ? '隐藏' : '显示'}">${ico(open ? 'eye-off' : 'eye')}</button>`;
}

function bindEyes(root) {
  (root || document).querySelectorAll('[data-eye]').forEach((b) => {
    b.onclick = () => {
      const el = document.getElementById(b.dataset.eye);
      if (!el) return;
      const reveal = el.type === 'password';
      el.type = reveal ? 'text' : 'password';
      b.innerHTML = ico(reveal ? 'eye-off' : 'eye');
      b.title = reveal ? '隐藏' : '显示';
      b.setAttribute('aria-label', b.title);
      if (reveal) { el.focus(); el.select(); }
    };
  });
}

const ICON_SPRITE = `<svg class="ico-sprite" aria-hidden="true">${Object.entries(ICONS)
  .map(([n, p]) => `<symbol id="i-${n}" viewBox="0 0 24 24">${p}</symbol>`).join('')}</svg>`;
if (document.body) document.body.insertAdjacentHTML('afterbegin', ICON_SPRITE);

const $ = (sel, root = document) => root.querySelector(sel);
const main = () => $('#main');
let pollTimer = null;
let pollFn = null;

/* ---------------- 基础工具 ---------------- */

function esc(v) {
  return String(v === undefined || v === null ? '' : v).replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}

// shortURL 截断超长检测 URL：X 的 GraphQL URL 有 2.7 KB，整段铺开会把卡片撑爆。
// 长 URL 只留前面一段：完整地址在 title 里，省略号比"（97 字符）"更有用。
function shortURL(u, n) {
  if (!u) return '—';
  n = n || 72;
  return u.length <= n ? u : u.slice(0, n) + '…';
}

function fmtBytes(n) {
  n = Number(n) || 0;
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(n >= 100 ? 0 : 1)) + ' ' + u[i];
}

function fmtDur(sec) {
  sec = Math.max(0, Math.floor(Number(sec) || 0));
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  if (d) return `${d} 天 ${h} 小时`;
  if (h) return `${h} 小时 ${m} 分`;
  if (m) return `${m} 分 ${s} 秒`;
  return `${s} 秒`;
}

// Go 的 RFC3339 带纳秒（2026-12-13T19:29:29.1003189+08:00），
// 部分引擎只认 3 位小数，这里先截到毫秒再解析。
function toDate(v) {
  if (v instanceof Date) return v;
  if (typeof v === 'number') return new Date(v);
  const s = String(v || '').replace(/(\.\d{3})\d+/, '$1');
  const d = new Date(s);
  return d;
}

function fmtTime(v) {
  if (!v) return '-';
  const d = toDate(v);
  if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '-';
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

// 只要时分秒：卡片里的表格列窄，带日期会把最后一列挤出可视区。
function fmtClock(v) {
  if (!v) return '-';
  const d = toDate(v);
  if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '-';
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

let toastTimer = null;
function toast(msg, isErr) {
  const el = $('#toast');
  el.textContent = msg;
  el.className = 'toast show' + (isErr ? ' err' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.className = 'toast'; }, isErr ? 6000 : 3200);
}

async function api(path, opts = {}) {
  const init = { method: opts.method || 'GET', headers: {} };
  if (state.token) init.headers.Authorization = 'Bearer ' + state.token;
  if (opts.json !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(opts.json);
  }
  const res = await fetch(path, init);
  if (res.status === 401) {
    openTokenModal();
    throw new Error('需要 API Token');
  }
  const ct = res.headers.get('content-type') || '';
  const data = ct.includes('application/json') ? await res.json() : await res.text();
  if (!res.ok) throw new Error((data && data.error) || data || ('HTTP ' + res.status));
  return data;
}

function setPoll(fn, ms) {
  clearInterval(pollTimer);
  pollTimer = null;
  pollFn = fn || null;
  if (fn && ms) pollTimer = setInterval(() => { fn().catch(() => {}); }, ms);
}

// autoSaver：卡片式页面上的"改完就存"。
//
// 页面本身就是一组可编辑卡片，再让用户跑去点右上角保存纯属多余，
// 所以每次变更只把列表标脏，短时间内的连续操作合并成一次 PUT。
// 状态徽标三态：待保存 / 保存中 / 已保存（或失败原因）。
function autoSaver(apply, stateSel) {
  let timer = null;
  let busy = false;
  let again = false;
  let seq = 0;

  const paint = (kind, text, title) => {
    const el = $(stateSel || '#save-state');
    if (!el) return;
    el.className = 'save-state ' + kind;
    el.textContent = text;
    el.title = title || '';
  };

  const run = async () => {
    if (busy) { again = true; return; }
    busy = true;
    const my = ++seq;
    paint('busy', '保存中…');
    try {
      const res = await apply();
      if (my === seq) {
        const t = new Date();
        const p = (n) => String(n).padStart(2, '0');
        paint('ok', `已保存 ${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}`,
          res && res.need_restart ? '部分项要重启才生效' : '');
      }
      return true;
    } catch (e) {
      paint('err', '保存失败');
      toast('保存失败：' + e.message, true);
      return false;
    } finally {
      busy = false;
      if (again) { again = false; timer = setTimeout(run, 120); }
    }
  };

  return {
    schedule() {
      clearTimeout(timer);
      paint('dirty', '待保存…');
      timer = setTimeout(run, 350);
    },
    flush() {
      clearTimeout(timer);
      return run();
    },
  };
}

function refresh() {
  if (pollFn) pollFn().catch((e) => toast(e.message, true));
}

/* ---------------- Token ---------------- */

// 鉴权口径由服务端按请求来路判定（本机 / 局域网 / 公网），前端只负责把结果画出来。
// 判断逻辑只有一处，避免"后端放行了、页面还在喊要 token"这种两套规则打架。
let authInfo = null;

async function loadAuth() {
  try {
    // 这条请求必须带上本机存的 Token：/api/auth 虽然是公开端点，
    // 但它靠 Authorization 判定"你这条请求算不算已授权"，不带就永远回 need_token，
    // 于是填完 Token 侧栏还挂着"需要 Token"。
    const init = { headers: {} };
    if (state.token) init.headers.Authorization = 'Bearer ' + state.token;
    const r = await fetch('/api/auth', init);
    authInfo = r.ok ? await r.json() : null;
  } catch (_) {
    authInfo = null;
  }
  paintAuth();
}

function paintAuth() {
  const btn = $('#token-btn');
  if (!btn) return;
  const foot = $('#side-foot');
  const a = authInfo;
  let cls = 'tok-chip';
  let label = 'API Token';
  let title = '面板访问口令';
  // 窄屏底部导航没有位置放这个 chip，只在需要警惕时飘一条出来。
  let alert = false;

  if (!a) {
    label = 'API Token';
  } else if (a.blocked && a.reason === 'host') {
    cls += ' bad'; label = '请用 IP 打开'; alert = true;
    title = '面板只接受用 IP 或 localhost 访问，用域名打开会被拒绝';
  } else if (a.blocked) {
    cls += ' bad'; label = '外网已拒绝'; alert = true;
    title = '服务端没有设置 API Token，外网来源一律拒绝';
  } else if (!a.token_set) {
    if (a.api_lan) {
      cls += ' warn'; label = '内网无防护'; alert = true;
      title = '面板已对内网开放且没有设置 Token，同一网络都能改配置';
    } else {
      cls += ' ok'; label = '仅本机'; title = '面板只监听在本机，访问不需要 Token';
    }
  } else if (a.need_token) {
    cls += ' warn'; label = '需要 Token'; alert = true;
    title = '这台设备还没填 Token，点这里填一次';
  } else {
    cls += ' ok'; label = '已授权'; title = '这台设备已放行；Token 只存在本机浏览器';
  }

  btn.className = cls;
  const lab = $('#tok-label');
  if (lab) lab.textContent = label;
  btn.title = title;
  if (foot) foot.classList.toggle('show-alert', alert);
}

function openTokenModal() {
  const a = authInfo || {};
  const title = $('#token-title');
  const desc = $('#token-desc');
  const input = $('#token-input');
  const go = $('#token-go');
  go.hidden = true;
  input.disabled = false;

  if (a.blocked && a.reason === 'host') {
    title.textContent = '请用 IP 地址打开面板';
    desc.textContent = '当前地址是域名。面板只认 IP 或 localhost：恶意网页能把自己的域名解析到本机，用域名访问时服务端分不清是谁在访问，所以一律拒绝。请换成 http://127.0.0.1'
      + (location.port ? ':' + location.port : '') + '（本机）或面板所在机器的局域网 IP 再打开。';
    input.disabled = true;
  } else if (a.blocked) {
    title.textContent = '这台设备被拒绝访问';
    desc.textContent = '服务端没有设置 API Token，从外网打开面板会被直接拒绝。请到面板所在的那台机器上打开「系统设置 → 代理入口」，给 API Token 随机生成一个再回来。';
    input.disabled = true;
  } else if (!a.token_set && a.api_lan) {
    title.textContent = '面板没有设置 Token';
    desc.textContent = '面板已对内网开放且没有设置 Token，同一网络里的任何设备都能打开并修改配置。自己家里用问题不大；不想这样，就到「系统设置 → 代理入口」生成一个。';
    input.disabled = true;
    go.hidden = false;
  } else if (!a.token_set) {
    title.textContent = '本机访问免 Token';
    desc.textContent = '面板只监听在本机，本机打开不需要 Token。要让手机或其他电脑也能打开，到系统设置里允许局域网访问并生成一个 Token。';
    input.disabled = true;
    go.hidden = false;
  } else if (a.need_token) {
    title.textContent = '输入 API Token';
    desc.textContent = '服务端设置了 Token，这台设备打开面板要填一次。它只保存在当前浏览器，换浏览器或清缓存后要重新填。';
  } else {
    title.textContent = 'API Token';
    desc.textContent = '这台设备已经放行。Token 只保存在当前浏览器；想在别的设备上用，把同一个 Token 输进去即可。';
  }

  input.value = state.token;
  // 每次打开都回到遮蔽态：Token 是长期口令，不该一直摊在屏幕上。
  input.type = 'password';
  const eye = $('#token-eye');
  if (eye) {
    eye.hidden = input.disabled;
    eye.innerHTML = ico('eye');
    eye.title = '显示';
    eye.setAttribute('aria-label', '显示');
  }
  $('#token-modal').hidden = false;
  if (!input.disabled) input.focus();
}

function bindToken() {
  $('#token-btn').onclick = openTokenModal;
  $('#token-cancel').onclick = () => { $('#token-modal').hidden = true; };
  $('#token-go').onclick = () => {
    $('#token-modal').hidden = true;
    location.hash = '#/settings';
  };
  $('#token-form').onsubmit = (e) => {
    e.preventDefault();
    if ($('#token-input').disabled) return;
    state.token = $('#token-input').value.trim();
    localStorage.setItem('seno_token', state.token);
    $('#token-modal').hidden = true;
    // 先等鉴权状态刷成"已授权"，再重绘页面：否则这一轮的请求会用旧状态渲染，
    // 刚好跳到 401 弹窗。
    loadAuth().then(() => route());
  };
}

/* ---------------- 概览 ---------------- */

async function overview() {
  main().innerHTML = `
    <div class="page-head">
      <div>
        <h1>运行概览</h1>
        <div class="sub" id="ov-sub">读取中…</div>
      </div>
      <div class="inline">
        <button class="ghost sm" id="ov-probe">重新探测</button>
        <button class="danger sm" id="ov-restart">重启核心</button>
        <button class="ghost sm" onclick="window.__refresh()">刷新</button>
      </div>
    </div>
    <div class="grid" id="ov-cards"></div>
    <div class="card" style="margin-top:14px"><h3>探测目标</h3><div id="ov-targets"></div></div>
    <div class="card" style="margin-top:14px"><h3>调度器</h3><div id="ov-sched">读取中…</div></div>`;

  const load = async () => {
    const st = await api('/api/status');
    state.status = st;
    paintHealth(st);

    const nodes = st.nodes || {};
    const targets = st.targets || {};
    const tnames = Object.keys(targets).sort();
    const tpass = tnames.reduce((a, k) => a + (targets[k].pass || 0), 0);

    // 概览只回答"现在怎么样"，所以速度取最新采样值，不画历史曲线。
    const [tr, cn, bd, sc] = await Promise.all([
      api('/api/traffic?window=60').catch(() => ({ points: [] })),
      api('/api/connections?limit=200&closed=0').catch(() => ({ connections: [] })),
      api('/api/bindings').catch(() => ({ bindings: [] })),
      api('/api/sched').catch(() => null),
    ]);
    const pts = tr.points || [];
    const last = pts.length ? pts[pts.length - 1] : { up: 0, down: 0 };
    const activeConns = (cn.connections || []).length;
    const bindCount = (bd.bindings || []).length;

    // 只说运行状态，不把内部网卡标识（如 windows-iface(#13)）暴露给用户。
    $('#ov-sub').textContent =
      `已运行 ${fmtDur(st.uptime_sec)} · ${st.tun ? 'TUN 已接管本机流量' : '本机流量走代理端口'}${st.warming ? ' · 首轮探测未完成' : ''}`;

    $('#ov-cards').innerHTML = `
      <div class="card">
        <h3>代理入口</h3>
        <div class="big mono">${esc(st.listen || '-')}</div>
        <div class="hint">HTTP 与 SOCKS5 共用</div>
      </div>
      <div class="card">
        <h3>实时速度</h3>
        <div class="big mono">↓ ${fmtBytes(last.down || 0)}/s</div>
        <div class="hint">↑ ${fmtBytes(last.up || 0)}/s · 每秒采样</div>
      </div>
      <div class="card">
        <h3>节点</h3>
        <div class="big">${nodes.passed || 0} <span class="muted" style="font-size:14px">/ ${nodes.total || 0}</span></div>
        <div class="hint">通过 / 总数 · 启用 ${nodes.enabled || 0}</div>
      </div>
      <div class="card">
        <h3>连接与绑定</h3>
        <div class="big">${activeConns} <span class="muted" style="font-size:14px">活跃连接</span></div>
        <div class="hint">${bindCount} 个域名绑定在固定节点上</div>
      </div>`;

    const rows = tnames.map((k) => {
      const t = targets[k] || {};
      const bad = (t.pass || 0) === 0;
      const pr = (st.probe || []).find((p) => p.target === k);
      const progCell = pr && pr.running
        ? `<span class="tag run">${esc(pr.done || 0)}/${esc(pr.total || 0)}</span>`
        : '<span class="faint">—</span>';
      return `<tr>
        <td data-label="目标" class="mono">${k === 'default' ? '<span class="tag">基线</span> ' : ''}${esc(k)}</td>
        <td data-label="路径" class="num">${esc(t.total || 0)}</td>
        <td data-label="通过" class="num">${bad ? `<span class="tag bad">0</span>` : `<span class="tag ok">${esc(t.pass)}</span>`}</td>
        <td data-label="进度">${progCell}</td>
        <td data-label="最近" class="nowrap faint">${fmtTime(t.last_run)}</td>
      </tr>`;
    }).join('');
    $('#ov-targets').innerHTML = rows
      ? `<div class="table-wrap"><table>
         <colgroup><col style="width:24%"><col style="width:12%"><col style="width:12%"><col style="width:14%"><col></colgroup>
         <thead><tr><th>目标</th><th class="num">路径</th><th class="num">通过</th><th>进度</th><th>最近</th></tr></thead>
         <tbody>${rows}</tbody></table></div>
         <div class="hint" style="margin-top:8px">同一个节点在不同目标上各算一次：一条线可能通 GitHub 却通不了 Gemini。合计 ${tpass} 条通过结论。</div>`
      : `<div class="empty">还没有探测结论</div>`;

    $('#ov-sched').innerHTML = renderSched(sc);
  };

  // 主动操作：重新探测（丢弃缓存结论）与重启核心。
  $('#ov-probe').onclick = async () => {
    const btn = $('#ov-probe');
    btn.disabled = true;
    btn.textContent = '探测中…';
    try {
      await api('/api/probe', { method: 'POST', json: { force: true } });
      toast('已清空旧结论并开始全量重新探测，约 1~2 分钟');
    } catch (e) { toast(e.message, true); }
    setTimeout(() => { btn.textContent = '重新探测'; btn.disabled = false; }, 4000);
  };
  $('#ov-restart').onclick = async () => {
    if (!confirmAction('重启核心会断开当前所有代理连接，进程会在 2 秒内重新拉起。确定继续？')) return;
    try {
      await api('/api/core/restart', { method: 'POST' });
      toast('正在重启核心，稍后自动刷新');
      setTimeout(() => location.reload(), 6000);
    } catch (e) { toast(e.message, true); }
  };

  await load();
  setPoll(load, 4000);
}

// 触发方式：只说明这条任务"因为什么"跑起来，是静态标签，不做闪烁。
// 闪烁留给"运行中"这类进行中状态，两者混在一起会让人以为任务还在跑。
const TRIG_META = {
  manual: { text: '手动', tip: '你在界面上点了立即探测 / 重新探测', cls: ' manual' },
  schedule: { text: '定时', tip: '到达周期后的常规轮次', cls: '' },
  auto: { text: '自动', tip: '系统按事件提前：结论过期、目标配置变更、来源拉到新节点', cls: '' },
  startup: { text: '启动', tip: '进程启动或新增目标后的第一轮', cls: '' },
};
function trigTag(k) {
  const t = TRIG_META[k] || TRIG_META.schedule;
  return `<span class="tag trig${t.cls}" title="${t.tip}">${t.text}</span>`;
}

// renderSched 画调度时间轴。
//
// 队列是串行的（一次只跑一条），所以"正在跑 + 排在前面的"这两行就足以
// 解释一个常见疑问：刚点的探测为什么还没开始 —— 前面还压着一条两分钟的任务。
function renderSched(sc) {
  if (!sc) return '<div class="empty">调度器未就绪</div>';
  const run = sc.running;
  const queued = sc.queued || [];
  const hist = sc.history || [];

  const nowLine = run
    ? `<span class="tag run">运行中</span> <b>${esc(run.label)}</b> ${trigTag(run.trigger)} <span class="faint mono">已跑 ${fmtSpent(run.spent_ms)}</span>`
    : '<span class="tag">空闲</span> <span class="faint">当前没有任务在执行</span>';

  let waitLine = '<span class="faint">队列里没有待跑任务</span>';
  if (queued.length) {
    const q = queued[0];
    let tail;
    if (q.trigger === 'manual') {
      tail = `${trigTag('manual')} <span class="faint">插队中</span>`;
    } else if ((q.in_sec || 0) * 1000 < 500) {
      tail = '<span class="faint">马上开始</span>';
    } else {
      tail = `<span class="faint mono">${fmtSpent(q.in_sec * 1000)} 后</span>`;
    }
    waitLine = `<span class="faint">下一条</span> <b>${esc(q.label)}</b> ${tail}`;
  }

  const rows = hist.slice(0, 10).map((h) => `<tr>
      <td class="mono faint nowrap">${fmtClock(h.started)}</td>
      <td>${esc(h.label)}</td>
      <td>${trigTag(h.trigger)}</td>
      <td class="num mono">${fmtSpent(h.spent_ms)}</td>
      <td class="faint">${esc(h.detail || '—')}</td>
    </tr>`).join('');

  // 和上面的"探测目标"用同一种表格：同一页里两张列表长得不一样，
  // 会让人以为调度器那段不是表格、没法横向看列。
  const table = rows
    ? `<div class="table-wrap"><table>
         <colgroup><col style="width:12%"><col style="width:30%"><col style="width:11%"><col style="width:11%"><col></colgroup>
         <thead><tr><th>时间</th><th>任务</th><th>触发</th><th class="num">耗时</th><th>结果</th></tr></thead>
         <tbody>${rows}</tbody></table></div>`
    : '<div class="empty">还没有执行记录</div>';

  return `
    <div class="sched-head">
      <div>${nowLine}</div>
      <div>${waitLine}</div>
    </div>
    ${table}
    <div class="hint" style="margin-top:10px">所有探测、来源刷新排在同一条队列里，一次只跑一条。触发列：手动＝你点了立即探测；定时＝到达周期；自动＝系统按事件提前（结论过期、配置变更、拉到新节点）；启动＝进程启动或新目标首轮。手动触发插到队首，不打断正在跑的那条。</div>`;
}

// 时间轴用的紧凑时长：5.2s / 51.9s / 2m14s。
function fmtSpent(ms) {
  const s = Math.max(0, (Number(ms) || 0) / 1000);
  if (s < 60) return (s < 10 ? s.toFixed(1) : s.toFixed(0)) + 's';
  const m = Math.floor(s / 60);
  return m + 'm' + String(Math.round(s % 60)).padStart(2, '0') + 's';
}

// 时间轴用的时钟：只要时分秒。
function fmtClock(v) {
  if (!v) return '--:--:--';
  const d = toDate(v);
  if (isNaN(d.getTime()) || d.getFullYear() < 2000) return '--:--:--';
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

// confirmAction 弹出浏览器原生确认；返回是否继续。
function confirmAction(msg) { return window.confirm(msg); }

/* ---------------- 节点 ---------------- */

// nodes 是"节点 + 来源"一页：上半是节点池实况，下半是这些节点从哪儿来的。
// 两件事本来就是一回事，拆成两个菜单只会让人来回跳。
async function nodes() {
  main().innerHTML = `
    <div class="page-head">
      <div><h1>节点列表</h1><div class="sub" id="nodes-sub">读取中…</div></div>
      <div class="inline">
        <input id="node-search" class="search" placeholder="搜索 ID / 服务器 / 来源">
        <select id="node-proto" title="按协议筛选"><option value="">全部协议</option></select>
        <select id="node-src" title="按来源筛选"><option value="">全部来源</option></select>
        <label class="checkline"><input type="checkbox" id="node-all"> 显示未通过</label>
        <button class="ghost sm" id="node-probe">立即探测</button>
      </div>
    </div>
    <div class="tabs" id="node-tabs">
      <button class="tab on" data-view="nodes">节点 <b id="cnt-all">0</b></button>
      <button class="tab" data-view="sources">来源 <b id="cnt-src">0</b></button>
    </div>
    <div class="bulk-bar" id="bulk-bar" hidden>
      <span id="bulk-count">已选 0 个</span>
      <div class="inline">
        <button class="ghost sm" data-bulk="enable">启用</button>
        <button class="ghost sm" data-bulk="disable">停用</button>
        <button class="ghost sm" data-bulk="probe">立即探测</button>
        <button class="ghost sm" id="bulk-clear">清空选择</button>
      </div>
    </div>
    <div class="hint" id="nodes-base" style="margin:-8px 0 12px"></div>
    <div id="nodes-pane"><div id="nodes-table"></div></div>
    <div id="sources-pane" style="display:none"></div>`;

  let rows = [];
  let q = '';
  let view = 'nodes';
  let proto = '';
  let src = '';
  // 批量操作选中的节点 id。筛选变化不自动清空——用户可能先选一批再改搜索词。
  const sel = new Set();
  // 进度快照：来自 /api/status 的 probe 数组，用来标"探测中 / 等待探测"。
  let prog = [];
  let curAct = new Set();
  let curT0 = 0;
  const activeSet = () => {
    const s = new Set();
    prog.forEach((p) => { if (p.running) (p.active || []).forEach((id) => s.add(id)); });
    return s;
  };
  // 本轮开始时间：取所有在跑目标里最早的那个。比它更早的结论说明本轮还没轮到，
  // 用最小值可以少误标（多目标各自开始时点不同）。
  const roundStart = () => {
    let t = Infinity;
    prog.forEach((p) => {
      if (!p.running || !p.started_at) return;
      const ms = toDate(p.started_at).getTime();
      if (isFinite(ms) && ms < t) t = ms;
    });
    return isFinite(t) ? t : 0;
  };

  // 状态列：通过的列出目标与延迟；未通过的直接写失败码与原因，
  // 否则用户只能看到一片"未通过"，不知道是超时、协议没实现还是域名解析失败。
  const statusCell = (n) => {
    const paths = n.paths || [];
    // 停用的节点排在列表里也不参与选路：状态列先说这个，免得"通过 1203ms"误导。
    if (n.enabled === false) {
      const last = paths.length ? ` · 停用前通过 ${esc(paths[0].ttfb_ms)}ms` : '';
      return `<span class="tag">已停用</span><div class="faint small">不参与选路${last}</div>`;
    }
    if (curAct.has(n.id)) return '<span class="tag run">探测中</span>';
    if (paths.length) {
      return paths.map((p) => `<span class="tag ok" title="${esc(p.target)} · TTFB ${esc(p.ttfb_ms)}ms">通过 ${esc(p.ttfb_ms)}ms</span>`).join(' ');
    }
    const at = n.last_probe_at ? toDate(n.last_probe_at).getTime() : 0;
    if (curT0 && (!at || at < curT0)) return '<span class="tag wait">等待探测</span>';
    if (n.fail) {
      const f = n.fail;
      const reason = f.reason || '';
      return `<span class="tag bad">${esc(f.status)}${f.code ? ' ' + esc(f.code) : ''}</span>
        <div class="faint small reason" title="${esc(reason)}">${esc(reason || '未通过')}</div>`;
    }
    return '<span class="faint">未探测</span>';
  };

  const render = () => {
    curAct = activeSet();
    curT0 = roundStart();
    $('#cnt-all').textContent = rows.length;
    $('#node-tabs').querySelectorAll('.tab').forEach((b) => b.classList.toggle('on', b.dataset.view === view));
    $('#nodes-pane').style.display = view === 'nodes' ? '' : 'none';
    $('#sources-pane').style.display = view === 'sources' ? '' : 'none';
    // 视图切换时，工具条里只有"节点"那组有意义；来源视图只留"刷新全部"。
    $('#node-search').style.visibility = view === 'nodes' ? '' : 'hidden';
    $('#node-all').parentElement.style.visibility = view === 'nodes' ? '' : 'hidden';
    $('#node-proto').style.visibility = view === 'nodes' ? '' : 'hidden';
    $('#node-src').style.visibility = view === 'nodes' ? '' : 'hidden';
    $('#node-probe').style.visibility = view === 'nodes' ? '' : 'hidden';
    $('#bulk-bar').hidden = view !== 'nodes' || !sel.size;
    $('#nodes-base').textContent = state.baseline
      ? `探测基线（default）：${state.baseline} · 失败通常是节点自身不通，或这条 URL 在节点线路上不可达`
      : '';

    const list = rows.filter((n) => {
      if (proto && n.protocol !== proto) return false;
      if (src && n.source !== src) return false;
      if (!q) return true;
      const s = `${n.id} ${n.server} ${n.source} ${n.protocol}`.toLowerCase();
      return s.includes(q.toLowerCase());
    });
    const passed = rows.filter((n) => (n.paths || []).length).length;
    const runText = prog.filter((p) => p.running)
      .map((p) => `${p.target} ${p.done}/${p.total}`).join(' · ');
    const filtered = proto || src || q;
    $('#nodes-sub').textContent = `通过 ${passed} / 共 ${state.total || rows.length} 个`
      + (filtered ? ` · 当前筛出 ${list.length} 个` : '')
      + (runText ? ` · 探测中：${runText}` : '')
      + ($('#node-all').checked ? '' : '；表格只列通过的，勾选"显示未通过"看全部');

    if (!list.length) {
      // 池子真的空着时，光给一句"没结果"没法往下走：把两个入口都摆出来。
      if (!state.total) {
        $('#nodes-table').innerHTML = `<div class="empty empty-card">
          <div>节点池还是空的。Seno 至少要有一个可用节点才能选路。</div>
          <div class="inline" style="justify-content:center;margin-top:16px">
            <button class="primary sm" id="nodes-goto-sources">添加订阅</button>
            <button class="ghost sm" id="nodes-goto-manual">手动贴节点</button>
          </div>
        </div>`;
        const toSources = $('#nodes-goto-sources');
        if (toSources) toSources.onclick = () => { view = 'sources'; render(); };
        const toManual = $('#nodes-goto-manual');
        if (toManual) toManual.onclick = () => { view = 'sources'; render(); openManualModal(); };
        return;
      }
      $('#nodes-table').innerHTML = `<div class="empty">没有符合条件的结果。${$('#node-all').checked ? '' : '勾选"显示未通过"查看全部节点与失败原因。'}</div>`;
      return;
    }
    // 操作列按钮写"下一步能做什么"，不写当前状态：启用与否已经由按钮样式和状态列体现。
    const tr = list.map((n) => `
      <tr>
        <td class="pick"><input type="checkbox" data-sel="${esc(n.id)}" ${sel.has(n.id) ? 'checked' : ''} aria-label="选中 ${esc(n.id)}"></td>
        <td data-label="节点" class="mono"><div class="ell" title="${esc(n.id)}">${esc(n.id)}</div>${n.name && n.name !== n.id ? `<div class="faint small ell" title="${esc(n.name)}">${esc(n.name)}</div>` : ''}</td>
        <td data-label="协议"><span class="tag">${esc(n.protocol)}</span></td>
        <td data-label="服务器" class="mono srv" title="${esc(n.server)}:${esc(n.port)}">${esc(n.server)}:${esc(n.port)}</td>
        <td data-label="状态" class="st">${statusCell(n)}</td>
        <td data-label="上次探测" class="faint nowrap">${fmtTime(n.last_probe_at)}</td>
        <td data-label="来源" class="faint src" title="${esc(n.source)}">${esc(n.source)}</td>
        <td data-label="操作">
          <div class="inline">
            <button class="ghost sm" data-probe="${esc(n.id)}">探测</button>
            <button class="sm ${n.enabled ? '' : 'ghost'}" data-id="${esc(n.id)}" data-en="${n.enabled ? 0 : 1}"
              title="${n.enabled ? '停用后不再参与选路，也不会被探测' : '重新启用，下一轮探测会带上它'}">${n.enabled ? '停用' : '启用'}</button>
          </div>
        </td>
      </tr>`).join('');
    const allPicked = list.length > 0 && list.every((n) => sel.has(n.id));
    $('#nodes-table').innerHTML = `
      <div class="table-wrap"><table class="nodes-table">
        <colgroup>
          <col style="width:34px"><col style="width:17%"><col style="width:7%"><col style="width:20.5%">
          <col style="width:21.5%"><col style="width:10%"><col style="width:8%"><col style="width:12%">
        </colgroup>
        <thead><tr>
          <th class="pick"><input type="checkbox" id="sel-all" ${allPicked ? 'checked' : ''} aria-label="全选当前列表"></th>
          <th>节点</th><th>协议</th><th>服务器</th><th>状态</th><th>上次探测</th><th>来源</th><th>操作</th>
        </tr></thead>
        <tbody>${tr}</tbody>
      </table></div>`;
    const syncBulk = () => {
      $('#bulk-bar').hidden = view !== 'nodes' || !sel.size;
      $('#bulk-count').textContent = `已选 ${sel.size} 个`;
    };
    const all = $('#sel-all');
    if (all) all.onchange = () => {
      if (all.checked) list.forEach((n) => sel.add(n.id));
      else list.forEach((n) => sel.delete(n.id));
      render();
    };
    $('#nodes-table').querySelectorAll('input[data-sel]').forEach((cb) => {
      cb.onchange = () => {
        if (cb.checked) sel.add(cb.dataset.sel);
        else sel.delete(cb.dataset.sel);
        syncBulk();
        // 全选框的勾选态要跟着变，但不重整张表（否则滚动位置会跳）。
        const box = $('#sel-all');
        if (box) box.checked = list.every((n) => sel.has(n.id));
      };
    });
    syncBulk();
    // 单条探测：只发这一个请求，结果直接回来，不用等下一轮。
    $('#nodes-table').querySelectorAll('button[data-probe]').forEach((b) => {
      b.onclick = async () => {
        b.disabled = true;
        b.textContent = '探测中';
        try {
          const r = await api('/api/nodes/probe', { method: 'POST', json: { id: b.dataset.probe } });
          const res = r.result || {};
          const head = `${res.status}${res.code ? ' ' + res.code : ''}`;
          toast(`${head} · ${res.ttfb_ms != null ? res.ttfb_ms + 'ms' : ''}${res.err ? ' · ' + res.err : ''}`);
          await load();
        } catch (e) {
          toast(e.message, true);
          b.disabled = false;
          b.textContent = '探测';
        }
      };
    });
    $('#nodes-table').querySelectorAll('button[data-id]').forEach((b) => {
      b.onclick = async () => {
        b.disabled = true;
        try {
          await api('/api/nodes/' + encodeURIComponent(b.dataset.id), {
            method: 'PATCH', json: { enabled: b.dataset.en === '1' },
          });
          await load();
        } catch (e) { toast(e.message, true); b.disabled = false; }
      };
    });
  };

  // 来源视图：节点池的输入。订阅可按 interval 定时拉取，也可手动贴节点。
  let srcCache = [];

  // 订阅表单：新增与编辑共用一个模态。type 只放 raw / archive——
  // local（本地目录 / 手动节点文件）是给排障与手动节点用的，不让人在这儿改。
  const openSourceModal = (src) => {
    const cur = src || {};
    const isNew = !src;
    const body = `
      <div class="field">
        <label>来源 ID</label>
        <input id="src-id" value="${esc(cur.id || '')}" ${isNew ? '' : 'disabled'} placeholder="my-sub">
        <div class="help">小写字母、数字、下划线或短横；同一个 ID 再保存就是覆盖。</div>
      </div>
      <div class="field">
        <label>类型</label>
        <select id="src-type">
          <option value="raw"${(cur.type || 'raw') === 'raw' ? ' selected' : ''}>raw · 订阅地址（mihomo / clash / v2ray / URI 列表）</option>
          <option value="archive"${cur.type === 'archive' ? ' selected' : ''}>archive · 压缩包（zip，可再限定子目录）</option>
        </select>
      </div>
      <div class="field">
        <label>订阅地址</label>
        <input id="src-url" value="${esc(cur.url || '')}" placeholder="https://example.com/sub">
      </div>
      <div class="field" id="src-path-field"${cur.type === 'archive' ? '' : ' hidden'}>
        <label>包内子目录 <span class="faint">可留空</span></label>
        <input id="src-path" value="${esc(cur.path || '')}" placeholder="ipp">
        <div class="help">zip 解压后只采这个子树。仓库根目录常混着历史归档节点，限定子目录才拉得干净。</div>
      </div>
      <div class="field">
        <label>拉取间隔</label>
        <input id="src-every" value="${esc(cur.interval || '6h')}" placeholder="6h">
        <div class="help">支持 s / m / h，例如 30m、6h、12h；留空按 30m。</div>
      </div>
      <div class="field">
        <label class="switchline"><input type="checkbox" id="src-direct" ${cur.direct ? 'checked' : ''}> 直连（绕过内置代理）</label>
        <div class="help">不勾选时按规则分流：国内地址直连、境外地址按规则走代理；像 gitlab.com 这种规则内本就直连的地址，仍然直连。勾选后这条来源不经过代理，只从本机网络出去。</div>
      </div>
      <div class="field">
        <label class="switchline"><input type="checkbox" id="src-on" ${cur.enabled === false ? '' : 'checked'}> 启用（停用后不再定时拉，已有节点留在池里）</label>
      </div>`;
    openModal({
      title: isNew ? '添加订阅' : '编辑订阅：' + cur.id,
      wide: true,
      body,
      okText: isNew ? '添加并拉取' : '保存并拉取',
      onSubmit: async (close) => {
        const id = $('#src-id').value.trim();
        const type = $('#src-type').value;
        const url = $('#src-url').value.trim();
        const every = $('#src-every').value.trim();
        // 子目录只对 archive 有意义；切回 raw 时留着旧值会让人以为还在生效。
        const subdir = type === 'archive' ? ($('#src-path').value.trim()) : '';
        if (!id) throw new Error('ID 不能为空');
        if (!url) throw new Error('订阅地址不能为空');
        const r = await api('/api/sources', {
          method: 'POST',
          json: {
            id, type, url, path: subdir, interval: every,
            enabled: $('#src-on').checked, direct: $('#src-direct').checked,
          },
        });
        close();
        toast(r.message || '已保存');
        await load();
      },
    });
    // 类型切换时联动显示"包内子目录"，免得 raw 也摆着一个用不上的空框。
    $('#src-type').onchange = (e) => {
      $('#src-path-field').hidden = e.currentTarget.value !== 'archive';
    };
  };

  // 手动节点：整段文本保存到一个 local 来源（config/sources/manual.txt）。
  const openManualModal = async () => {
    let text = '';
    let nodes = 0;
    try {
      const r = await api('/api/sources/manual');
      text = r.text || '';
      nodes = r.nodes || 0;
    } catch (e) { toast(e.message, true); return; }
    openModal({
      title: '手动节点',
      wide: true,
      desc: `一行一条，当前能解析 ${nodes} 个。保存后立即入池并开始存活探测。`,
      body: `
        <div class="field">
          <label>节点 URI</label>
          <textarea id="man-text" style="min-height:180px" spellcheck="false"
            placeholder="ss://...&#10;vmess://...&#10;trojan://...&#10;hysteria2://...">${esc(text)}</textarea>
          <div class="help">支持 ss / vmess / vless / trojan / hysteria2 / mieru 等；也接受整段 Clash YAML。</div>
        </div>`,
      okText: '保存',
      onSubmit: async (close) => {
        const r = await api('/api/sources/manual', { method: 'PUT', json: { text: $('#man-text').value } });
        close();
        toast(r.message || '已保存');
        await load();
      },
    });
  };

  const renderSources = (list) => {
    srcCache = list || [];
    const on = srcCache.filter((x) => x.enabled).length;
    $('#cnt-src').textContent = srcCache.length;
    const box = $('#sources-pane');
    const head = `
      <div class="card-head" style="margin-bottom:10px">
        <div class="sub">${srcCache.length} 个来源 · 启用 ${on} · 按各自的间隔定时拉取，拉到的节点要过了 204 存活探测才会进节点列表</div>
        <div class="inline">
          <button class="ghost sm" id="src-add">添加订阅</button>
          <button class="ghost sm" id="src-manual">手动节点</button>
          <button class="ghost sm" id="src-refresh">全部刷新</button>
        </div>
      </div>`;
    if (!srcCache.length) {
      box.innerHTML = head + `<div class="empty">还没有任何来源。点「添加订阅」填一个 mihomo / clash / v2ray 订阅地址，
        或点「手动节点」直接贴几条 URI。</div>`;
      bindSourceHead();
      return;
    }
    box.innerHTML = head + `
      <div class="table-wrap"><table>
        <colgroup><col style="width:13%"><col style="width:7%"><col style="width:24%"><col style="width:7%"><col style="width:23%"><col style="width:26%"></colgroup>
        <thead><tr><th>来源</th><th>类型</th><th>地址</th><th>间隔</th><th>上次刷新</th><th>操作</th></tr></thead>
        <tbody>${srcCache.map((x) => {
          // 失败只影响"这一轮"：上一轮成功的数据还在，所以显示成"本轮失败"而不是"失败"。
          // 重启后到首轮拉取之间，状态里只有回填的节点数（既没成功也没失败），单独说"待拉取"。
          // 回填的节点数也算"数据还在"：重启后首轮就失败时，别把池里的节点说成"没有"。
          const haveData = x.last_ok || x.nodes > 0;
          const st = x.last_err
            ? (haveData ? '<span class="tag warn">本轮失败</span>' : '<span class="tag bad">失败</span>')
            : (x.last_ok ? '<span class="tag ok">成功</span>'
              : (x.last_run ? '<span class="tag bad">失败</span>'
                : (x.nodes && x.enabled ? '<span class="tag">待拉取</span>' : '')));
          return `<tr>
          <td class="mono" data-label="来源">${esc(x.id)}
            ${x.enabled ? '' : '<span class="tag">已停用</span>'}
            ${x.direct ? '<span class="tag">直连</span>' : ''}
            ${st}
          </td>
          <td data-label="类型">${esc(x.type)}</td>
          <td class="mono" data-label="地址" style="max-width:420px;overflow:hidden;text-overflow:ellipsis" title="${esc(x.url || x.path || '')}">
            <div class="clamp">${esc(shortURL(x.url || x.path, 76))}</div>
            ${x.type === 'archive' && x.path ? `<div class="faint small">子目录 ${esc(x.path)}</div>` : ''}</td>
          <td class="mono" data-label="间隔">${esc(x.interval || '—')}</td>
          <td data-label="上次刷新"><div class="mono">${x.last_run ? fmtClock(x.last_run) : '—'}</div>
            <div class="faint small clamp" title="${esc(x.last_msg || '')}">${esc(x.last_msg || '')}</div>
            ${x.last_ok_at ? `<div class="faint small">上次成功 ${fmtClock(x.last_ok_at)}${x.nodes ? ` · ${esc(x.nodes)} 个节点` : ''}</div>`
              : (!x.last_run && x.nodes && x.enabled ? `<div class="faint small">池里 ${esc(x.nodes)} 个节点，本轮还没拉取</div>`
                : (x.last_err && x.nodes ? `<div class="faint small">还在用上次拉到的 ${esc(x.nodes)} 个节点</div>` : ''))}</td>
          <td data-label="操作">
            <div class="inline nowrap">
              <button class="ghost sm" data-src="${esc(x.id)}">刷新</button>
              ${x.type === 'local'
                ? `<button class="ghost sm" data-manual="${esc(x.id)}">编辑节点</button>`
                : `<button class="ghost sm" data-edit="${esc(x.id)}">编辑</button>`}
              <button class="ghost sm danger" data-del="${esc(x.id)}">删除</button>
            </div>
          </td>
        </tr>`;
        }).join('')}</tbody></table></div>`;

    bindSourceHead();

    box.querySelectorAll('button[data-src]').forEach((b) => {
      b.onclick = async () => {
        b.disabled = true;
        const old = b.textContent;
        b.textContent = '刷新中…';
        try {
          const r = await api('/api/sources/refresh', { method: 'POST', json: { id: b.dataset.src } });
          toast(r.message || '已刷新');
          await load();
        } catch (e) {
          toast(e.message, true);
        } finally {
          b.disabled = false;
          b.textContent = old;
        }
      };
    });
    box.querySelectorAll('button[data-edit]').forEach((b) => {
      b.onclick = () => {
        const src = srcCache.find((x) => x.id === b.dataset.edit);
        if (src) openSourceModal(src);
      };
    });
    box.querySelectorAll('button[data-manual]').forEach((b) => {
      b.onclick = () => openManualModal();
    });
    box.querySelectorAll('button[data-del]').forEach((b) => {
      b.onclick = async () => {
        const id = b.dataset.del;
        if (!confirm(`删除来源「${id}」？已拉到的节点会留在池里，直到自然过期。`)) return;
        b.disabled = true;
        try {
          await api('/api/sources/' + encodeURIComponent(id), { method: 'DELETE' });
          toast('已删除 ' + id);
          await load();
        } catch (e) { toast(e.message, true); b.disabled = false; }
      };
    });
  };

  const bindSourceHead = () => {
    const add = $('#src-add');
    if (add) add.onclick = () => openSourceModal(null);
    const man = $('#src-manual');
    if (man) man.onclick = () => openManualModal();
    const all = $('#src-refresh');
    if (all) all.onclick = async () => {
      all.disabled = true;
      all.textContent = '刷新中…';
      try {
        const r = await api('/api/sources/refresh', { method: 'POST', json: {} });
        toast(r.message || '已刷新');
        await load();
      } catch (e) { toast(e.message, true); }
      all.disabled = false;
      all.textContent = '全部刷新';
    };
  };

  const fillSelect = (sel, values, keep) => {
    const el = $(sel);
    if (!el) return;
    const cur = keep === undefined ? el.value : keep;
    el.innerHTML = `<option value="">${sel === '#node-proto' ? '全部协议' : '全部来源'}</option>`
      + values.map((v) => `<option value="${esc(v)}">${esc(v)}</option>`).join('');
    if (cur && values.includes(cur)) el.value = cur;
  };

  const load = async () => {
    const all = $('#node-all').checked ? '?all=1' : '';
    const [data, st, src] = await Promise.all([
      api('/api/nodes' + all),
      api('/api/status').catch(() => null),
      api('/api/sources').catch(() => ({ sources: [] })),
    ]);
    prog = (st && st.probe) || [];
    rows = data.nodes || [];
    // total 是池内全部节点：默认只列通过的，不给总数会被读成"只有 4 个节点"。
    state.total = Number(data.total) || rows.length;
    renderSources(src.sources || []);
    // 筛选项从现有节点里收集，不写死协议白名单：以后加协议不用改这里。
    const uniq = (key) => [...new Set(rows.map((n) => n[key]).filter(Boolean))].sort();
    fillSelect('#node-proto', uniq('protocol'));
    fillSelect('#node-src', uniq('source'));
    // 顺带取一次基线目标：节点"通不通"就是拿 default 这条 URL 试出来的。
    try {
      const tg = await api('/api/targets');
      const dft = ((tg.data && tg.data.targets) || []).find((t) => t.name === 'default');
      state.baseline = dft ? `${dft.url}（期望 ${dft.expect_status || '2xx'}）` : '';
    } catch (_) { /* 取不到就不显示，不影响节点列表 */ }
    render();
  };

  $('#node-tabs').querySelectorAll('.tab').forEach((b) => {
    b.onclick = () => { view = b.dataset.view; render(); };
  });
  $('#node-search').oninput = (e) => { q = e.target.value.trim(); render(); };
  $('#node-proto').onchange = (e) => { proto = e.target.value; render(); };
  $('#node-src').onchange = (e) => { src = e.target.value; render(); };
  // 批量操作：启停是同步的，探测是异步排队，接口立刻返回条数。
  const runBulk = async (action) => {
    const ids = [...sel];
    if (!ids.length) return;
    try {
      const r = await api('/api/nodes/batch', { method: 'POST', json: { ids, action } });
      if (action === 'probe') {
        toast(`已排队探测 ${r.queued} 个节点，结果会在探测过程中陆续回填`);
      } else {
        toast(`${action === 'enable' ? '启用' : '停用'} ${r.ok} 个${r.failed ? `，失败 ${r.failed} 个` : ''}`);
      }
      if (action !== 'probe') await load();
    } catch (e) { toast(e.message, true); }
  };
  $('#bulk-bar').querySelectorAll('button[data-bulk]').forEach((b) => {
    b.onclick = () => runBulk(b.dataset.bulk);
  });
  $('#bulk-clear').onclick = () => { sel.clear(); render(); };
  $('#node-all').onchange = () => load().catch((e) => toast(e.message, true));
  $('#node-probe').onclick = async () => {
    const b = $('#node-probe');
    b.disabled = true;
    b.textContent = '探测中…';
    try {
      await api('/api/probe', { method: 'POST', json: { force: true } });
      toast('已清空旧结论并开始全量重新探测');
      setTimeout(() => load().catch(() => {}), 20000);
    } catch (e) { toast(e.message, true); }
    setTimeout(() => { b.textContent = '立即探测'; b.disabled = false; }, 4000);
  };
  await load();
  setPoll(load, 8000);
}

/* ---------------- 连接 ---------------- */

async function conns() {
  main().innerHTML = `
    <div class="page-head">
      <div><h1>连接明细</h1><div class="sub" id="conns-sub">读取中…</div></div>
      <div class="inline">
        <input id="conns-host" class="search" type="search" placeholder="搜索域名，例如 x.com">
        <label class="checkline"><input type="checkbox" id="show-closed" checked> 显示已结束</label>
        <button class="ghost sm" onclick="window.__refresh()">刷新</button>
      </div>
    </div>
    <div class="card" style="margin-bottom:14px">
      <div class="inline" style="justify-content:space-between">
        <div class="inline" style="gap:18px">
          <span class="mono" id="conns-down">↓ 0 B/s</span>
          <span class="mono faint" id="conns-up">↑ 0 B/s</span>
        </div>
        <div class="faint small">实时速度（每秒采样，不保留历史曲线）</div>
      </div>
    </div>
    <div class="tabs" id="conn-tabs">
      <button class="tab on" data-view="list">访问列表 <b id="cnt-conns">0</b></button>
      <button class="tab" data-view="bind">域名绑定 <b id="cnt-bind">0</b></button>
    </div>
    <div id="conns-table"></div>
    <div id="bindings" style="display:none"></div>`;

  let view = 'list';

  const load = async () => {
    const closed = $('#show-closed').checked ? '1' : '0';
    const q = ($('#conns-host').value || '').trim();
    const data = await api('/api/connections?limit=120&closed=' + closed + (q ? '&host=' + encodeURIComponent(q) : ''));
    const list = data.connections || [];
    const active = list.filter((c) => !c.closed).length;
    const hasActive = active > 0;
    const tail = closed === '1' ? `，含历史共 ${list.length} 条` : '';
    $('#conns-sub').textContent = q
      ? `域名含"${q}"：${list.length} 条（${active} 条活跃）${tail}`
      : `${active} 条活跃${tail}`;
    $('#cnt-conns').textContent = list.length;
    if (!list.length) {
      $('#conns-table').innerHTML = `<div class="empty">${q ? `没有域名包含"${esc(q)}"的连接。` : '暂无连接。浏览器或终端经代理访问后，这里会实时出现。'}</div>`;
    } else {
      const tr = list.map((c) => {
        const start = toDate(c.start);
        const end = c.closed && c.end ? toDate(c.end) : new Date();
        const dur = (end - start) / 1000;
        return `<tr>
          <td data-label="域名" class="mono">${esc(c.host)}</td>
          <td data-label="节点" class="mono">${esc(c.node)}</td>
          <td data-label="规则" class="faint">${esc(c.rule || '-')}${c.target ? ' → ' + esc(c.target) : ''}</td>
          <td data-label="上行" class="num">${fmtBytes(c.up)}</td>
          <td data-label="下行" class="num">${fmtBytes(c.down)}</td>
          <td data-label="时长" class="num nowrap">${isFinite(dur) ? dur.toFixed(dur >= 10 ? 0 : 1) + 's' : '-'}</td>
          <td data-label="开始" class="faint nowrap">${fmtTime(c.start)}</td>
          <td data-label="结束" class="faint nowrap">${c.closed && c.end ? fmtTime(c.end) : '<span class="faint">—</span>'}</td>
          <td data-label="状态">${c.closed ? '<span class="tag">已结束</span>' : '<span class="tag ok">活跃</span>'}</td>
          ${hasActive ? `<td data-label="操作">${c.closed ? '' : `<button class="sm danger" data-cid="${esc(c.id)}">断开</button>`}</td>` : ''}
        </tr>`;
      }).join('');
      // 全是已结束的连接时，"操作"列一个按钮都没有，留着只是一列空白。
      $('#conns-table').innerHTML = `<div class="table-wrap"><table>
        <thead><tr><th>域名</th><th>节点</th><th>规则</th><th class="num">上行</th><th class="num">下行</th><th class="num">时长</th><th>开始</th><th>结束</th><th>状态</th>${hasActive ? '<th>操作</th>' : ''}</tr></thead>
        <tbody>${tr}</tbody></table></div>`;
      $('#conns-table').querySelectorAll('button[data-cid]').forEach((b) => {
        b.onclick = async () => {
          b.disabled = true;
          try { await api('/api/connections/' + encodeURIComponent(b.dataset.cid), { method: 'DELETE' }); toast('已断开'); await load(); }
          catch (e) { toast(e.message, true); b.disabled = false; }
        };
      });
    }
    // 实时速度：只取最新一个采样点。
    const t = await api('/api/traffic?window=60').catch(() => ({ points: [] }));
    const pts = t.points || [];
    const last = pts.length ? pts[pts.length - 1] : { up: 0, down: 0 };
    $('#conns-down').textContent = '↓ ' + fmtBytes(last.down || 0) + '/s';
    $('#conns-up').textContent = '↑ ' + fmtBytes(last.up || 0) + '/s';
    await paintBindings();
  };

  // 绑定列表：域名 → 节点，带剩余有效期与手动解绑。
  const paintBindings = async () => {
    const box = $('#bindings');
    if (!box) return;
    const d = await api('/api/bindings').catch(() => ({ bindings: [] }));
    const list = d.bindings || [];
    $('#cnt-bind').textContent = list.length;
    if (!list.length) {
      box.innerHTML = `<div class="empty">当前没有绑定。访问任意站点后，这里会出现"域名 → 节点"的对应关系。</div>`;
      return;
    }
    const rows = list.map((b) => `<tr>
      <td data-label="域名" class="mono">${esc(b.domain)}</td>
      <td data-label="节点" class="mono">${esc(b.node)}</td>
      <td data-label="目标" class="faint">${esc(b.target || '—')}</td>
      <td data-label="已绑定" class="num nowrap">${fmtDur(b.age_sec)}</td>
      <td data-label="剩余" class="num nowrap faint">${fmtDur(b.expire_sec)}</td>
      <td data-label="操作"><button class="ghost sm" data-unbind="${esc(b.domain)}">解绑</button></td>
    </tr>`).join('');
    box.innerHTML = `<div class="table-wrap"><table>
      <thead><tr><th>域名</th><th>节点</th><th>目标</th><th class="num">已绑定</th><th class="num">剩余</th><th>操作</th></tr></thead>
      <tbody>${rows}</tbody></table></div>`;
    box.querySelectorAll('button[data-unbind]').forEach((b) => {
      b.onclick = async () => {
        b.disabled = true;
        try {
          await api('/api/bindings/' + encodeURIComponent(b.dataset.unbind), { method: 'DELETE' });
          toast('已解绑，下次访问会重新挑节点');
          await paintBindings();
        } catch (e) { toast(e.message, true); b.disabled = false; }
      };
    });
  };

  const paintView = () => {
    $('#conn-tabs').querySelectorAll('.tab').forEach((b) => b.classList.toggle('on', b.dataset.view === view));
    const list = view === 'list';
    $('#conns-table').style.display = list ? '' : 'none';
    $('#bindings').style.display = list ? 'none' : '';
    // 搜索与"显示已结束"只作用于访问列表；绑定页用不到，隐藏掉避免误操作。
    $('#conns-host').style.visibility = list ? '' : 'hidden';
    $('#show-closed').parentElement.style.visibility = list ? '' : 'hidden';
  };
  $('#conn-tabs').querySelectorAll('.tab').forEach((b) => {
    b.onclick = () => { view = b.dataset.view; paintView(); };
  });
  $('#show-closed').onchange = () => load().catch((e) => toast(e.message, true));
  // 输入即筛：防抖 300ms，短域名边打边查不会打出一串请求。
  let hostTimer = null;
  $('#conns-host').oninput = () => {
    clearTimeout(hostTimer);
    hostTimer = setTimeout(() => load().catch((e) => toast(e.message, true)), 300);
  };
  paintView();
  await load();
  setPoll(load, 3000);
}

/* ---------------- 规则 / 目标 ---------------- */
/* ---------------- 通用：模态框 ---------------- */

// 页面一律是只读展示，新增/修改都从这里弹出来。
function openModal(opt) {
  const mask = document.createElement('div');
  mask.className = 'modal';
  mask.innerHTML = `
    <form class="modal-card${opt.wide ? ' wide' : ''}">
      <div class="modal-head">
        <h2>${esc(opt.title)}</h2>
        ${opt.desc ? `<p class="muted">${opt.desc}</p>` : ''}
      </div>
      <div class="modal-body">${opt.body || ''}</div>
      <div class="modal-actions">
        <button type="button" class="ghost" data-x>取消</button>
        <button type="submit" class="primary">${esc(opt.okText || '保存')}</button>
      </div>
    </form>`;
  document.body.appendChild(mask);
  // 密钥类字段可以挂「生成」按钮（data-gen 指向目标输入框），统一在这里绑定。
  mask.querySelectorAll('[data-gen]').forEach((b) => {
    b.onclick = () => {
      const el = document.getElementById(b.dataset.gen);
      if (!el) return;
      el.value = randomToken();
      el.type = 'text'; // 生成后明文显示一次，方便复制到别的设备
      el.focus();
      el.select();
      // 眼睛按钮的图标跟着切：此刻输入框已经是明文。
      const eye = mask.querySelector(`[data-eye="${b.dataset.gen}"]`);
      if (eye) { eye.innerHTML = ico('eye-off'); eye.title = '隐藏'; eye.setAttribute('aria-label', '隐藏'); }
      toast('已生成新 Token，保存后生效');
    };
  });
  bindEyes(mask);
  const form = mask.querySelector('form');
  const close = () => {
    mask.remove();
    document.removeEventListener('keydown', onKey);
  };
  const onKey = (e) => { if (e.key === 'Escape') close(); };
  document.addEventListener('keydown', onKey);
  mask.addEventListener('mousedown', (e) => { if (e.target === mask) close(); });
  mask.querySelector('[data-x]').onclick = close;
  form.onsubmit = async (e) => {
    e.preventDefault();
    const btn = form.querySelector('button[type="submit"]');
    btn.disabled = true;
    try {
      await opt.onSubmit(close, form);
    } catch (err) {
      toast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  };
  const first = form.querySelector('input:not([type=checkbox]),select,textarea');
  if (first) setTimeout(() => { try { first.focus(); } catch (_) { /* 忽略 */ } }, 40);
  return { close, form, mask };
}

// 只读展示用的小工具 ------------------------------------------

function tagList(items, max) {
  const list = items || [];
  if (!list.length) return '<span class="faint">—</span>';
  const n = max || 12;
  const head = list.slice(0, n).map((x) => `<span class="tag mono">${esc(x)}</span>`).join('');
  const more = list.length > n ? `<span class="tag">+${list.length - n}</span>` : '';
  return `<span class="taglist">${head}${more}</span>`;
}

/* ---------------- 配置检查（设置页摘要行 + 诊断页明细共用同一套渲染） ---------------- */

// 结论横幅。三个出口（CLI、设置页、诊断页）口径一致：error 才叫错，其余都算提醒。
function checkBannerHTML(rep) {
  const issues = rep.issues || [];
  const errs = issues.filter((x) => x.level === 'error');
  const warns = issues.filter((x) => x.level !== 'error');
  if (rep.ok) {
    return `<div class="banner ok" style="margin:0">全部通过${warns.length ? `，另有 ${warns.length} 项提醒` : ''}</div>`;
  }
  return `<div class="banner bad" style="margin:0">${errs.length} 项错误${warns.length ? `、${warns.length} 项提醒` : ''}：这样的配置启动会被拦下</div>`;
}

// 每份文件一个 chip，一眼看出是哪一份挂了。
// 文件名只在 title 里出现：用户认的是"分流规则""分类清单"，不是 rules/rules.yaml。
function cfgName(rel) {
  const f = CFG_FILES.find((x) => x.rel === rel);
  return f ? f.name : rel;
}

function checkFilesHTML(rep) {
  const items = rep.items || [];
  return `<div class="check-files">${items.map((it) => `<div class="check-file${it.ok ? '' : ' bad'}" title="${esc(it.file)}">
      <span>${esc(cfgName(it.file))}</span>
      <span class="tag ${it.ok ? 'ok' : 'bad'}">${it.ok ? '通过' : '有错'}</span>
    </div>`).join('')}</div>`;
}

function checkIssuesHTML(rep) {
  const issues = rep.issues || [];
  if (!issues.length) return '';
  // 问题行同样用中文名，文件名放 title：不认识的相对路径原样显示。
  return `<ul class="check-issues">${issues.map((x) => `<li>
      <span class="tag ${x.level === 'error' ? 'bad' : 'warn'}">${x.level === 'error' ? '错误' : '提醒'}</span>
      <span title="${esc(x.file)}">${esc(cfgName(x.file))}</span><span>${esc(x.detail)}</span>
    </li>`).join('')}</ul>`;
}

// 诊断页已经有一条总状态横幅，卡里再放一遍就是同一句话说三次。
function checkHTML(rep, withBanner = true) {
  return (withBanner ? checkBannerHTML(rep) : '') + checkFilesHTML(rep) + checkIssuesHTML(rep);
}

/* ---------------- 设置 ---------------- */

// 导入导出用同一份"有哪几块配置"的清单，免得两处描述不一致。
const CFG_FILES = [
  { rel: 'config.yaml', name: '主配置', desc: '端口、DNS、TUN、探测参数' },
  { rel: 'rules/targets.yaml', name: '探测目标', desc: '每个网站的检测链与周期' },
  { rel: 'rules/rules.yaml', name: '分流规则', desc: '域名 / 分类 → 直连或代理' },
  { rel: 'rules/rulesets.yaml', name: '分类清单', desc: 'geosite / geoip 数据源' },
  { rel: 'sources/sources.yaml', name: '节点来源', desc: '订阅地址与拉取周期' },
];

function openExportModal() {
  const body = `
    <div class="field" style="margin-bottom:8px"><label>包含哪些配置</label></div>
    ${CFG_FILES.map((f, i) => `<label class="chk-line"><input type="checkbox" id="ex-${i}" checked>
      <span><b>${esc(f.name)}</b><span class="faint"> ${esc(f.desc)}</span></span></label>`).join('')}
    <label class="chk-line" style="margin-top:6px"><input type="checkbox" id="ex-secrets">
      <span><b>包含 API Token</b><span class="faint"> 勾上后包里是完整 token，别外传</span></span></label>`;

  openModal({
    title: '导出配置',
    wide: true,
    body,
    okText: '导出并下载',
    onSubmit: async (close) => {
      const picked = CFG_FILES.filter((f, i) => document.getElementById('ex-' + i).checked).map((f) => f.rel);
      if (!picked.length) throw new Error('至少选一份配置');
      const q = new URLSearchParams();
      q.set('files', picked.join(','));
      q.set('secrets', document.getElementById('ex-secrets').checked ? '1' : '0');
      const bundle = await api('/api/config/export?' + q.toString());
      const blob = new Blob([JSON.stringify(bundle, null, 2)], { type: 'application/json' });
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      const t = new Date();
      const p = (n) => String(n).padStart(2, '0');
      a.download = `seno-config-${t.getFullYear()}${p(t.getMonth() + 1)}${p(t.getDate())}-${p(t.getHours())}${p(t.getMinutes())}.json`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 3000);
      close();
      toast(`已导出 ${picked.length} 份配置`);
    },
  });
}

function openImportModal() {
  let bundle = null;
  let preview = null;     // 上一次 /import/preview 的结果（监听地址对比）
  let pendingPort = '';   // 勾了"覆盖监听"且面板端口变了：重启后要跳到新端口
  const apiPortOf = (addr) => {
    const mt = String(addr || '').match(/:(\d+)$/);
    return mt ? mt[1] : '';
  };
  const m = openModal({
    title: '导入配置',
    wide: true,
    okText: '导入勾选的配置块',
    body: `
      <div class="field"><label>配置文件包</label>
        <input type="file" id="imp-file" accept=".json,application/json">
      </div>
      <div id="imp-list" class="hint">选一个由「导出配置」生成的 JSON 文件。</div>`,
    onSubmit: async (close) => {
      if (!bundle) throw new Error('先选一个配置文件包');
      const apply = bundle.rows.filter((r) => document.getElementById('im-' + r.i).checked).map((r) => r.rel);
      if (!apply.length) throw new Error('至少勾一块要覆盖的配置');
      const ovMixed = !!(document.getElementById('im-ov-mixed') || {}).checked;
      const ovAPI = !!(document.getElementById('im-ov-api') || {}).checked;
      const ovToken = !!(document.getElementById('im-ov-token') || {}).checked;
      pendingPort = '';
      if (ovAPI && preview && preview.incoming) {
        const p = apiPortOf(preview.incoming.api);
        if (p && p !== location.port) pendingPort = p;
      }
      const res = await api('/api/config/import', {
        method: 'POST',
        json: {
          files: bundle.files, apply,
          override_mixed: ovMixed, override_api: ovAPI, override_token: ovToken,
        },
      });
      close();
      // 用户明确选了"用包里的 Token 覆盖"：给重启流程留一份 pending，
      // 重启完成时再换上（现在就换会让整个页面开始 401）。
      if (res.api_token) {
        try { sessionStorage.setItem(TOKEN_PENDING, res.api_token); } catch (_) {}
      }
      toast(res.message || '已导入');
      if (res.need_restart) askRestart();
    },
  });

  // 导入完不直接刷新页面：主配置的改动本来就要重启才生效，
  // 先刷新会让人以为"已经在跑了"，结果端口、DNS 还是旧的。
  const askRestart = () => {
    openModal({
      title: '需要重启才生效',
      desc: '主配置块已覆盖，端口、DNS、TUN 这些改动要重启核心才会生效。',
      body: `<div class="hint">重启期间面板会短暂断开，几秒后自动回到这个页面${pendingPort ? `（面板端口变成 ${esc(pendingPort)}，会自动跳过去）` : ''}。</div>`,
      okText: '立即重启',
      onSubmit: async (close) => {
        await api('/api/core/restart', { method: 'POST' });
        close();
        toast('正在重启，约 10 秒后自动刷新');
        setTimeout(() => {
          // 重启前先把新的 API Token 换上，否则回来就是一堆 401。
          applyPendingToken();
          if (pendingPort) {
            const u = new URL(location.href);
            u.port = pendingPort;
            location.replace(u.toString());
          } else {
            location.reload();
          }
        }, 9000);
      },
    });
  };

  const input = m.form.querySelector('#imp-file');
  input.onchange = async () => {
    const file = input.files && input.files[0];
    const box = m.form.querySelector('#imp-list');
    if (!file) return;
    preview = null;
    try {
      const b = JSON.parse(await file.text());
      if (!b || b.format !== 'seno-config' || !b.files) throw new Error('不是 Seno 导出的配置包');
      const rows = CFG_FILES.filter((f) => b.files[f.rel] !== undefined)
        .map((f, i) => ({ rel: f.rel, name: f.name, i, size: b.files[f.rel].length }));
      bundle = Object.assign(b, { rows });

      // 监听地址差异问后端要：前端没有 YAML 解析器，用正则抠 listen 只会抠出坑。
      try {
        preview = await api('/api/config/import/preview', { method: 'POST', json: { files: b.files } });
      } catch (_) { preview = null; }
      const line = (x) => (x ? `代理 ${x.mixed || '—'} · 面板 ${x.api || '—'}` : '—');
      const d = (preview && preview.has_config && preview.diff) ? preview.diff : null;
      // 代理与面板分开勾：常见场景是"只换面板端口、代理口保留"（或者反过来）。
      // 两边值一致的就不给勾选框，免得让人以为不勾会丢东西。
      const oneRow = (key, label, isToken) => {
        const same = !d || !d[key];
        const lv = (preview && preview.local && preview.local[key]) || '';
        const show = (v) => isToken ? (v || '（没设 Token）') : (v || '—');
        // 包里没带 Token（导出时没勾"含 Token"）：这一项导入时一律保留本机，
        // 不给勾——勾了也只会把鉴权关掉，不是用户想要的。
        if (isToken && preview && preview.incoming_has_token === false) {
          return `<label class="chk-line"><input type="checkbox" disabled>
            <span><b>${label}</b><span class="faint"> 包里没带 Token（导出时未包含），导入后仍用本机 ${esc(show(lv))}</span></span></label>`;
        }
        if (same) {
          return `<label class="chk-line"><input type="checkbox" disabled>
            <span><b>${label}</b><span class="faint"> 本机与包里一致（${esc(show(lv))}），不用选</span></span></label>`;
        }
        const iv = (preview.incoming && preview.incoming[key]) || '';
        const tail = isToken
          ? `不勾就保留本机，本浏览器继续用现在的 Token`
          : `不勾就保留本机`;
        return `<label class="chk-line"><input type="checkbox" id="im-ov-${key}">
          <span><b>用包里的「${label}」覆盖本机</b>
          <span class="faint"> 本机 ${esc(show(lv))} ← 包里 ${esc(show(iv))}；${tail}</span></span></label>`;
      };
      const diffBlock = (preview && preview.has_config && preview.any_diff) ? `
        <div class="field" style="margin-top:10px">
          <label>本机与包里不一致</label>
          <div class="help" style="margin-bottom:6px">换机器导入时几乎都该保留本机：端口一变当场连不上，Token 一换这个浏览器就 401。</div>
          ${oneRow('mixed', '代理地址')}
          ${oneRow('api', '面板地址')}
          ${oneRow('token', 'API Token', true)}
        </div>` : '';

      box.className = '';
      box.innerHTML = `
        <div class="hint" style="margin:2px 0 8px">导出时间 ${esc(b.exported_at || '未知')}${b.secrets_included ? ' · <b>含 API Token</b>' : ' · 不含 token'}</div>
        ${rows.map((r) => `<label class="chk-line"><input type="checkbox" id="im-${r.i}" checked>
          <span><b>${esc(r.name)}</b><span class="faint"> ${esc(r.rel)} · ${r.size} 字节</span></span></label>`).join('')}
        ${diffBlock}
        <div class="hint" style="margin-top:8px">没勾的块保持现状。导入前会拿"现有文件 + 要覆盖的"拼一份完整配置先校验，坏了直接拒绝。</div>`;
    } catch (e) {
      bundle = null;
      box.className = 'banner bad';
      box.textContent = '读不了这个文件：' + e.message;
    }
  };
}

const durationHint = '支持 500ms / 30s / 5m / 2h 这种写法';

function splitList(v) {
  return String(v || '').split(/[\n,]+/).map((s) => s.trim()).filter(Boolean);
}

function fieldID(key) {
  return 'f_' + key.replace(/[^a-zA-Z0-9]/g, '_');
}

function textField(key, label, value, help, extra = '') {
  return `<div class="field"><label for="${fieldID(key)}">${label}</label>
    <input id="${fieldID(key)}" value="${esc(value === undefined || value === null ? '' : value)}" ${extra}>
    ${help ? `<div class="help">${help}</div>` : ''}</div>`;
}

function listField(key, label, value, help, full) {
  return `<div class="field ${full ? 'full' : ''}"><label for="${fieldID(key)}">${label}</label>
    <textarea id="${fieldID(key)}" class="short" placeholder="每行一个，也可以逗号分隔">${esc((value || []).join('\n'))}</textarea>
    ${help ? `<div class="help">${help}</div>` : ''}</div>`;
}

function switchField(key, label, checked, help) {
  // 同样走"标签行 → 控件行 → 说明"三段。开关要放进固定高度的 .ctl-row：
  // 直接当字段子元素时会被 .field > label 的 20px 行高压扁，
  // 与同一行的输入框（36px）对不齐，看着就是"勾选框和内容不一样高"。
  return `<div class="field"><label>${label}</label>
    <div class="ctl-row"><label class="switchline nowrap">
      <input type="checkbox" id="${fieldID(key)}" ${checked ? 'checked' : ''}
             onchange="this.nextElementSibling.textContent = this.checked ? '开启' : '关闭'">
      <span class="muted">${checked ? '开启' : '关闭'}</span>
    </label></div>
    ${help ? `<div class="help">${help}</div>` : ''}</div>`;
}

function selectField(key, label, value, options, help, disabled) {
  const opts = (options || []).map((o) => {
    const v = typeof o === 'string' ? o : o.value;
    const t = typeof o === 'string' ? o : o.label;
    return `<option value="${esc(v)}" ${String(value === undefined || value === null ? '' : value) === String(v) ? 'selected' : ''}>${esc(t)}</option>`;
  }).join('');
  return `<div class="field"><label for="${fieldID(key)}">${label}</label>
    <select id="${fieldID(key)}" ${disabled ? 'disabled' : ''}>${opts}</select>
    ${help ? `<div class="help">${help}</div>` : ''}</div>`;
}

// 监听地址按"端口 + 是否允许局域网访问"两段展示，配置里仍是 host:port。
function addrParse(v) {
  const s = String(v || '').trim();
  if (!s) return { port: '', lan: false, host: '' };
  const i = s.lastIndexOf(':');
  if (i < 0) return { port: s, lan: true, host: '' };
  const host = s.slice(0, i).replace(/^\[|\]$/g, '');
  const loop = host === '127.0.0.1' || host === 'localhost' || host === '::1';
  return { port: s.slice(i + 1), lan: !loop, host };
}

function addrJoin(port, lan, host) {
  port = String(port || '').trim();
  if (!port) return '';
  if (!lan) return '127.0.0.1:' + port;
  const wildcard = !host || host === '0.0.0.0' || host === '::';
  return (wildcard ? '0.0.0.0' : host) + ':' + port;
}

const SETTINGS_SCHEMA = [
  {
    id: 'listen',
    title: '代理入口',
    desc: '改端口或局域网开关后，重启进程生效。',
    fields: [
      { k: 'listen.mixed', label: '混合端口', type: 'addr', help: 'HTTP 代理和 SOCKS5 共用这个端口；关掉“允许局域网访问”就只有本机能用。' },
      { k: 'listen.api', label: '面板端口', type: 'addr', help: '浏览器打开面板、命令行调接口都走它；勾上“允许局域网访问”后手机等设备也能打开，这时最好同时设一个 API Token。' },
      { k: 'listen.api_token', label: 'API Token', type: 'password', gen: true, help: '本机打开面板永远免填；给其他设备用时设一个，它们要填它才能改配置。没设 Token 时内网仍可访问，外网来源会被直接拒绝。' },
    ],
  },
  {
    id: 'dns',
    title: 'DNS',
    desc: '解析与 fake-ip 都走这里。',
    cols: 2,
    fields: [
      { k: 'dns.servers', label: '上游 DNS', type: 'list', help: '填 DNS 服务器地址，不支持 DoH 网址；常用 223.5.5.5、119.29.29.29、8.8.8.8。' },
      { k: 'dns.listen', label: 'DNS 监听端口', type: 'addr', empty: true, help: '留空表示不对外提供 DNS；开启 TUN 时留空会自动在本机出口地址上监听 53。' },
      { k: 'dns.timeout', label: '查询超时', type: 'duration', help: durationHint },
      { k: 'dns.fake_ip_range', label: 'fake-ip 网段', type: 'text', help: '默认 198.18.0.0/16；没有 TUN 时不会启用 fake-ip。' },
      { k: 'dns.enable_ipv6', label: '解析 AAAA', type: 'switch', help: '关闭后只返回 IPv4' },
    ],
  },
  {
    id: 'tun',
    title: 'TUN',
    desc: '接管整机流量：Linux 与 Windows 都能开，需要管理员权限。',
    fields: [
      { k: 'tun.enabled', label: '启用 TUN', type: 'switch', help: '接管整机的 TCP 与 DNS；Windows 要管理员身份运行，Linux 要 root。不改这条时，本机流量走混合端口。' },
      { k: 'tun.stack', label: '协议栈', type: 'note', value: 'gvisor' },
      { k: 'tun.name', label: '网卡名', type: 'text', def: 'seno0', help: '默认 seno0；Windows 上就是设备管理器里那块网卡的名字' },
      { k: 'tun.address', label: 'IPv4 地址', type: 'text', def: '198.19.0.1/30', help: '留空用 198.19.0.1/30，别和 fake-ip 网段重叠' },
      { k: 'tun.address6', label: 'IPv6 地址', type: 'text', def: '不接管 IPv6', help: '可留空；留空表示只接管 IPv4' },
      { k: 'tun.mtu', label: 'MTU', type: 'number', def: '1500', help: '576-9000，默认 1500' },
      { k: 'tun.auto_route', label: '自动路由', type: 'switch', help: '把默认路由指到 TUN；关掉就要自己配路由，一般不关' },
      { k: 'tun.direct_interface', label: '直连网卡', type: 'iface', help: 'seno 自己连节点、查 DNS 走这块网卡，避免被自己的 TUN 抓回去。Windows 自动探测，可不填。' },
      { k: 'tun.direct_mark', label: '直连标记', type: 'number', help: 'Linux 用的路由标记，默认 9011；Windows 不使用' },
    ],
  },
  {
    id: 'probe',
    title: '探测',
    desc: '决定多久测一次、同时测几条、单条多久算超时。',
    fields: [
      { k: 'probe.default_interval', label: '默认间隔', type: 'duration', help: durationHint },
      { k: 'probe.concurrency', label: '并发数', type: 'number', help: '同时探测几条，范围 1-8，默认 4；免费节点多时别开太大。' },
      { k: 'probe.max_paths_per_target', label: '每个目标最多路径', type: 'number', help: '默认 64；单个目标里另设则优先用目标的。' },
      { k: 'probe.max_bytes', label: '测速下载上限', type: 'size', help: '默认 5MB，可写 512KB / 4MB / 1GB；单个目标里另设则优先用目标的。' },
      { k: 'probe.timeout', label: '单条超时', type: 'duration', help: '默认 10s，冷门线路偏慢就调大；单个目标里另设则优先用目标的。' },
      { k: 'probe.stale_after', label: '结论有效期', type: 'duration', help: '超过后结论仍可用但标记为过期' },
    ],
  },
  {
    id: 'runtime',
    title: '运行时',
    desc: '拨号重试与熔断。',
    fields: [
      { k: 'runtime.dial_retry', label: '拨号重试次数', type: 'number', help: '0 表示不重试' },
      { k: 'runtime.breaker_failures', label: '熔断阈值', type: 'number', help: '连续失败多少次后冷却' },
      { k: 'runtime.breaker_cooldown', label: '熔断冷却', type: 'duration', help: durationHint },
    ],
  },
  {
    id: 'log',
    title: '日志',
    desc: '访问日志默认开，能在"日志"页与连接页看到每条请求走了哪条路径。',
    fields: [
      { k: 'log.level', label: '级别', type: 'select', options: ['debug', 'info', 'warn', 'error'] },
      { k: 'log.max_size_mb', label: '单文件上限', type: 'mb', help: '切分阈值' },
      { k: 'log.max_files', label: '保留文件数', type: 'number' },
      { k: 'log.dir', label: '日志目录', type: 'text', hideView: true, help: '默认 logs' },
      { k: 'log.access', label: '访问日志', type: 'switch', help: '每条连接记录 host / 规则 / 节点 / 耗时' },
      { k: 'log.console', label: '同时输出到终端', type: 'switch', help: '前台运行时能看到' },
    ],
  },
  {
    id: 'storage',
    title: '存储',
    desc: '节点索引与探测历史。',
    fields: [
      // 路径类字段只在编辑弹窗里出现：设置页展示的是"能调什么"，不是"文件落在哪"。
      { k: 'storage.path', label: '数据库路径', type: 'text', hideView: true, help: '默认 data/seno.db' },
      { k: 'storage.retention_days', label: '历史保留天数', type: 'number' },
    ],
  },
  {
    id: 'fetch',
    title: '下载',
    desc: 'GitHub 资源（geo 数据、节点订阅）的加速前缀。',
    fields: [
      { k: 'fetch.github_mirror', label: 'GitHub 加速前缀', type: 'text', help: '例 https://gh-proxy.org；留空直连。首次启动下载 geo 数据、以及 GitHub 上的订阅都走它。' },
    ],
  },
];

// 卡片按内容长短配对：两张卡片字段数接近，右侧就不会拉出一大片空白。
const SETTINGS_ORDER = ['listen', 'runtime', 'dns', 'log', 'tun', 'probe', 'storage', 'fetch'];

const getPath = (obj, path) => path.split('.').reduce((a, k) => (a == null ? a : a[k]), obj);

function setPath(obj, path, val) {
  const keys = path.split('.');
  const last = keys.pop();
  let t = obj;
  for (const k of keys) {
    if (t[k] == null || typeof t[k] !== 'object') t[k] = {};
    t = t[k];
  }
  t[last] = val;
}

// 只读展示时把值翻译成人话。
function fmtSettingValue(f, v) {
  switch (f.type) {
    case 'switch': return v ? '开启' : '关闭';
    case 'note': return f.value || '—';
    case 'addr': {
      const a = addrParse(v);
      if (!a.port) return f.empty ? '不监听' : '—';
      return `${a.port} · ${a.lan ? '局域网可访问' : '仅本机'}`;
    }
    case 'mb': {
      const n = Math.round((Number(v) || 0) / 1048576);
      return n > 0 ? n + ' MB' : '默认';
    }
    case 'size': return v ? String(v) : '默认';
    case 'password': return v ? '已设置' : '未设置';
    case 'list': return (v || []).join('、') || '—';
    case 'duration': return v ? String(v) : '默认';
    case 'select': {
      const o = (f.options || []).find((x) => String(typeof x === 'string' ? x : x.value) === String(v));
      if (o) return typeof o === 'string' ? o : o.label;
      return v === '' || v == null ? '—' : String(v);
    }
    default:
      if (v === '' || v == null) return f.def ? `默认 ${f.def}` : '—';
      return String(v);
  }
}

function renderSettingField(f, cfg, ifaces) {
  const v = getPath(cfg, f.k);
  switch (f.type) {
    case 'switch':
      return switchField(f.k, f.label, !!v, f.help);
    case 'select':
      return selectField(f.k, f.label, v, f.options || [], f.help);
    case 'list':
      // 多值字段用 textarea，独占整行：跟单行输入框并排会撑出高矮差。
      return listField(f.k, f.label, v, f.help, true);
    case 'number':
      return textField(f.k, f.label, v, f.help, 'type="number" inputmode="numeric"');
    case 'mb':
      return textField(f.k, f.label, Math.round((Number(v) || 0) / 1048576), f.help, 'type="number" min="1" inputmode="numeric"');
    case 'size':
      return textField(f.k, f.label, v, f.help, 'placeholder="5MB"');
    case 'password':
      // 密钥类字段一律：输入框 + 显示/隐藏 + （gen 时）生成。
      // 只有眼睛没有生成的是普通密钥；两个都有的是 API Token。
      return `<div class="field"><label for="${fieldID(f.k)}">${f.label}</label>
        <div class="ctl-row">
          <input id="${fieldID(f.k)}" type="password" autocomplete="new-password" value="${esc(v || '')}" placeholder="${f.gen ? '留空表示不校验' : ''}">
          ${eyeBtn(fieldID(f.k), false)}
          ${f.gen ? `<button type="button" class="ghost nowrap" data-gen="${fieldID(f.k)}">生成</button>` : ''}
        </div>
        ${f.help ? `<div class="help">${f.help}</div>` : ''}</div>`;
    case 'duration':
      return textField(f.k, f.label, v, f.help, 'placeholder="10m" list="duration-options"');
    case 'addr': {
      const a = addrParse(v);
      // 标签行只放标签，开关挪到输入框同一行右侧：标签行里混进开关会把这一列撑高，
      // 并排的几列输入框起点就对不齐了。
      return `<div class="field addr-field">
        <label for="${fieldID(f.k)}_port">${f.label}</label>
        <div class="ctl-row">
          <input id="${fieldID(f.k)}_port" type="number" min="1" max="65535" inputmode="numeric"
                 value="${esc(a.port)}" placeholder="${f.empty ? '留空不监听' : '端口'}">
          <label class="switchline nowrap"><input type="checkbox" id="${fieldID(f.k)}_lan" ${a.lan ? 'checked' : ''}><span>局域网</span></label>
        </div>
        ${f.help ? `<div class="help">${f.help}</div>` : ''}</div>`;
    }
    case 'iface': {
      const opts = [{ value: 'auto', label: 'auto（自动识别）' }];
      (ifaces || []).forEach((n) => { if (n !== 'auto') opts.push({ value: n, label: n }); });
      if (v && v !== 'auto' && !opts.some((o) => o.value === v)) opts.push({ value: v, label: v + '（当前值）' });
      return selectField(f.k, f.label, v || 'auto', opts, f.help);
    }
    case 'note':
      return `<div class="field"><label>${f.label}</label><div class="muted">${esc(f.value || '—')}</div></div>`;
    default:
      return textField(f.k, f.label, v, f.help);
  }
}

function readSettingField(f, cur) {
  if (f.type === 'note') return undefined;
  const el = document.getElementById(fieldID(f.k));
  if (f.type === 'addr') {
    const port = document.getElementById(fieldID(f.k) + '_port');
    const lan = document.getElementById(fieldID(f.k) + '_lan');
    if (!port) return undefined;
    const p = port.value.trim();
    if (!p) {
      if (f.empty) return '';
      throw new Error(f.label + '：端口不能为空');
    }
    const n = Number(p);
    if (!Number.isInteger(n) || n < 1 || n > 65535) throw new Error(f.label + '：端口必须是 1-65535');
    return addrJoin(p, lan && lan.checked, addrParse(cur).host);
  }
  if (!el) return undefined;
  switch (f.type) {
    case 'switch': return !!el.checked;
    case 'number': {
      if (el.value.trim() === '') return undefined;
      const n = Number(el.value);
      if (!isFinite(n)) throw new Error(f.label + '：需要一个数字');
      return n;
    }
    case 'mb': {
      if (el.value.trim() === '') return undefined;
      return Math.round(Number(el.value) * 1048576);
    }
    case 'size': return el.value.trim();
    case 'list': return splitList(el.value);
    case 'duration': return el.value.trim();
    default: return el.value.trim();
  }
}

async function settings() {
  const d = await api('/api/settings');
  let cfg = d.config || {};
  let draft = JSON.parse(JSON.stringify(cfg));
  // 后端给出"改了必须重启核心"的字段清单（与热应用的判断同源）。
  const restartSet = new Set(d.restart_fields || []);
  const needRestart = (k) => restartSet.has(k);
  // 重启提示里把字段 key 翻成人看得懂的名字。
  const fieldName = (k) => {
    if (k === 'tun') return 'TUN（全部）';
    for (const g of SETTINGS_SCHEMA) {
      for (const f of g.fields) if (f.k === k) return f.label;
    }
    return k;
  };
  let ifaces = ['auto'];
  try { ifaces = (await api('/api/net')).interfaces || ifaces; } catch (_) { /* 网卡清单拿不到就只留 auto */ }

  // 配置检查：设置页只留一条摘要行，明细在「诊断」页——两处都摊开就是同一份结论说两遍。
  // 保存设置会重绘整页，这里缓存上次结果，避免每次都闪一下"检查中"。
  let checkRep = null;
  const paintHealth = () => {
    const box = $('#health-line');
    if (!box) return;
    if (!checkRep) {
      box.className = 'health-line';
      box.innerHTML = '<i class="dot"></i><span>正在检查配置…</span><span class="go">查看诊断 →</span>';
      return;
    }
    const issues = checkRep.issues || [];
    const errs = issues.filter((x) => x.level === 'error');
    const warns = issues.filter((x) => x.level !== 'error');
    const ok = checkRep.ok;
    box.className = 'health-line ' + (ok ? 'ok' : 'bad');
    // 说结论就行：不报"几份文件"，那是内部口径（节点来源没建时文件数是 4，会被当成缺一份）。
    const text = ok
      ? `配置检查通过${warns.length ? `，${warns.length} 项提醒` : ''}`
      : `配置 ${errs.length} 项错误：${errs.map((x) => cfgName(x.file)).join('、')}`;
    box.innerHTML = `<i class="dot"></i><span>${esc(text)}</span><span class="go">查看诊断 →</span>`;
  };
  const runCheck = async () => {
    try {
      checkRep = await api('/api/config/check');
    } catch (_) {
      checkRep = null;
    }
    paintHealth();
  };

  const render = () => {
    main().innerHTML = `
      <div class="page-head">
        <div><h1>系统设置</h1><div class="sub">全部只读展示，点各卡片右上角"编辑"修改；带「需重启」标记的项保存后要重启核心，其余保存即生效。</div></div>
      </div>
      <div class="banner info" id="set-note" hidden></div>
      <button class="health-line" id="health-line" type="button">
        <i class="dot"></i><span>正在检查配置…</span><span class="go">查看诊断 →</span>
      </button>
      <div class="page-stack">
        <section class="card io-card">
          <div class="io-row">
            <div>
              <h3>导入导出</h3>
              <div class="hint">把 5 份配置打成一个 JSON：导出时挑带哪几份、要不要连 API Token 一起带；导入时挑覆盖哪几块，导入前先校验一遍，不通过不会动现有配置。</div>
            </div>
            <div class="inline">
              <button class="ghost sm" id="cfg-export">导出配置…</button>
              <button class="ghost sm" id="cfg-import">导入配置…</button>
            </div>
          </div>
        </section>
        <div class="card-grid">
        ${SETTINGS_ORDER.map((id) => SETTINGS_SCHEMA.find((x) => x.id === id)).filter(Boolean).map((g) => `
          <section class="card" data-g="${g.id}">
            <div class="card-head">
              <h3>${esc(g.title)}</h3>
              <button class="ghost sm" data-edit="${g.id}">编辑</button>
            </div>
            ${g.desc ? `<div class="hint" style="margin:-6px 0 10px">${esc(g.desc)}</div>` : ''}
            <dl class="kv">
              ${g.fields.filter((f) => !f.hideView).map((f) => `<dt>${esc(f.label)}${needRestart(f.k) ? '<span class="tag warn">需重启</span>' : ''}</dt>
                <dd class="${f.type === 'switch' || f.type === 'note' ? '' : 'mono'}">${esc(fmtSettingValue(f, getPath(cfg, f.k)))}</dd>`).join('')}
            </dl>
          </section>`).join('')}
        </div>
      </div>
      <datalist id="duration-options">
        <option value="500ms"></option><option value="1s"></option><option value="3s"></option>
        <option value="5s"></option><option value="10s"></option><option value="30s"></option>
        <option value="1m"></option><option value="2m"></option><option value="5m"></option>
        <option value="10m"></option><option value="1h"></option><option value="6h"></option>
      </datalist>`;

    // 摘要行每次重绘都要重新绑：render() 会整块重写 innerHTML。
    const hl = $('#health-line');
    if (hl) hl.onclick = () => { location.hash = '#/doctor'; };

    main().querySelectorAll('button[data-edit]').forEach((b) => {
      b.onclick = () => {
        const g = SETTINGS_SCHEMA.find((x) => x.id === b.dataset.edit);
        if (!g) return;
        const m = openModal({
          title: '编辑 · ' + g.title,
          wide: true,
          body: `<div class="form-grid tight cols-2">${g.fields.map((f) => renderSettingField(f, cfg, ifaces)).join('')}</div>
                 <div class="banner info" style="margin:8px 0 0">带「需重启」标记的项保存后要重启核心；没有标记的保存即生效。</div>`,
          onSubmit: async (close) => {
            const next = JSON.parse(JSON.stringify(draft));
            for (const f of g.fields) {
              const v = readSettingField(f, getPath(cfg, f.k));
              if (v !== undefined) setPath(next, f.k, v);
            }
            const res = await api('/api/settings', { method: 'PUT', json: { config: next } });
            draft = next;
            cfg = next;
            // 面板 Token 一保存就记进这台浏览器：在局域网里刚生成还没抄下来时，
            // 下一秒自己这页就会被挡在外面，连输的地方都找不到。
            const touchedToken = g.fields.some((f) => f.k === 'listen.api_token');
            let keepToken = false;
            if (touchedToken) {
              const ntk = String(getPath(next, 'listen.api_token') || '');
              state.token = ntk;
              if (ntk) { localStorage.setItem('seno_token', ntk); keepToken = true; }
              else localStorage.removeItem('seno_token');
            }
            close();
            render();
            // Token / 面板监听可能刚变过，侧栏那颗状态要跟着走。
            loadAuth();
            // 配置刚被改过，摘要行必须重算：旧的"全部通过"这时候是假话。
            runCheck();
            const note = $('#set-note');
            if (note) {
              note.hidden = false;
              const back = res && res.backup ? '已保留上一版配置' : '';
              const saved = keepToken ? '新 Token 已存到这台浏览器，不用再输。' : '';
              if (res && res.need_restart) {
                const fields = (res.restart_fields || []).map(fieldName).join('、');
                note.innerHTML = `已保存。以下项需要重启才生效：<b>${esc(fields || '未知')}</b>${saved ? '<div class="faint small">' + esc(saved) + '</div>' : ''}`;
                toast('已保存，部分项需重启', true);
              } else {
                note.textContent = `已保存并立即生效。${saved}`;
                toast(keepToken ? '已保存，Token 已记到这台浏览器' : '已保存并生效');
              }
            }
          },
        });
        // 需重启的字段直接在标签行打标：抽象提示词没用，标到字段上才看得见。
        g.fields.forEach((f) => {
          if (!needRestart(f.k)) return;
          const id = fieldID(f.k) + (f.type === 'addr' ? '_port' : '');
          const el = m.form.querySelector('#' + CSS.escape(id));
          const box = el && el.closest('.field');
          const lab = box && box.querySelector('label');
          if (lab && !lab.querySelector('.tag')) lab.insertAdjacentHTML('beforeend', '<span class="tag warn">需重启</span>');
        });
      };
    });
    // 导入导出按钮同样在网格里，每次重绘都得重绑。
    const exBtn = $('#cfg-export');
    if (exBtn) exBtn.onclick = openExportModal;
    const imBtn = $('#cfg-import');
    if (imBtn) imBtn.onclick = openImportModal;
  };

  render();
  // 有上次结果就直接铺出来（保存设置会重绘整页，不该闪一下再请求一次）。
  paintHealth();
  if (!checkRep) runCheck();
  setPoll(null, 0);
}

/* ---------------- 规则 ---------------- */

const MATCH_TYPES = [
  { value: 'geosite', label: 'geosite 分类' },
  { value: 'geoip', label: 'geoip 分类' },
  { value: 'domain', label: '域名（含子域，可多个）' },
  { value: 'ip_cidr', label: 'IP 段' },
  { value: 'final', label: '兜底（必须最后一条）' },
];
// "单域名"与"域名列表"曾经是两个选项，语义完全一样，已合并成 domain。
// domain_list 只作为历史配置的读入写法保留（后端仍认）。
const RULE_TYPES = MATCH_TYPES.filter((t) => t.value !== 'final');

// 阶段六删掉四档路径偏好：选路只按速度，规则只剩"直连 / 去哪个目标"。
const ACTIONS = [
  { value: 'direct', label: 'direct 直连' },
  { value: 'proxy', label: 'proxy 代理' },
];

// 分类清单只拉一次，之后各页面共用。
async function loadCatalog() {
  if (state.catalog) return state.catalog;
  try {
    const c = await api('/api/catalog');
    // 缺 dat 文件时后端可能回 null，这里统一成空数组，页面才不会被 .length 抛错。
    state.catalog = { geosite: (c && c.geosite) || [], geoip: (c && c.geoip) || [] };
  } catch (_) {
    state.catalog = { geosite: [], geoip: [] };
  }
  return state.catalog;
}

function actionOptions(targets) {
  return ACTIONS.concat((targets || []).map((t) => ({ value: t.name, label: 'target: ' + t.name })));
}

function actionLabel(v, targets) {
  const a = actionOptions(targets).find((x) => x.value === v);
  return a ? a.label : (v || '—');
}

// geosite / geoip 的分类选择器：勾选式列表 + 搜索，避免手打分类名。
function geoPickerHTML(kind, selected, catalog) {
  const list = (catalog && catalog[kind]) || [];
  const sel = selected || [];
  if (!list.length) {
    return `<div class="field"><label>${kind} 分类</label>
      <input id="rm-text" value="${esc(sel.join(', '))}" placeholder="分类清单不可用，暂时手输（逗号分隔）">
      <div class="help">data/ 下缺少 ${kind}.dat 时无法列出分类；启动时会自动下载，也可先用逗号分隔手输。</div></div>`;
  }
  return `<div class="field"><label>${kind} 分类（可多选）</label>
    <input id="rm-search" placeholder="搜索分类，例如 cn / microsoft">
    <div class="pick-list" id="rm-pick">
      ${[...list.filter((x) => sel.includes(x)), ...list.filter((x) => !sel.includes(x))].map((x) => `<label class="pick-item" data-v="${esc(x)}">
        <input type="checkbox" value="${esc(x)}" ${sel.includes(x) ? 'checked' : ''}>
        <span class="mono" title="${esc(x)}">${esc(x)}</span></label>`).join('')}
    </div>
    <div class="help" id="rm-pick-hint">已选 ${sel.length} 个</div></div>`;
}

function bindGeoPicker() {
  const pick = $('#rm-pick');
  const search = $('#rm-search');
  const hint = $('#rm-pick-hint');
  if (!pick) return;
  const count = () => {
    const n = pick.querySelectorAll('input:checked').length;
    if (hint) hint.textContent = `已选 ${n} 个`;
  };
  // 勾选变化后把选中的整体挪到最前面：分类有几百个，勾完还得回去找很麻烦。
  const reorder = () => {
    const items = Array.from(pick.querySelectorAll('.pick-item'));
    const on = items.filter((el) => el.querySelector('input').checked);
    const off = items.filter((el) => !el.querySelector('input').checked);
    [...on, ...off].forEach((el) => pick.appendChild(el));
  };
  pick.addEventListener('change', () => { count(); reorder(); });
  if (search) {
    search.oninput = () => {
      const q = search.value.trim().toLowerCase();
      pick.querySelectorAll('.pick-item').forEach((el) => {
        el.hidden = !!q && !el.dataset.v.toLowerCase().includes(q);
      });
    };
  }
}

function readGeoPicker() {
  const pick = $('#rm-pick');
  if (!pick) return splitList($('#rm-text') ? $('#rm-text').value : '');
  return Array.from(pick.querySelectorAll('input:checked')).map((x) => x.value);
}

function ruleDialog(rule, ctx, done) {
  const r = JSON.parse(JSON.stringify(rule || { name: '', match: { type: 'domain', value: [] }, action: 'proxy' }));
  const type0 = (r.match && r.match.type) || 'domain';
  // 兜底规则的匹配类型由位置决定（必须是最后一条），编辑时锁死，
  // 下拉里也不再提供——否则用户能把它改成普通规则，兜底就丢了。
  const lockType = type0 === 'final';

  const m = openModal({
    title: rule ? '编辑规则' : '添加规则',
    wide: true,
    body: `
      <div class="form-grid tight">
        <div class="field"><label for="rm-name">名称</label>
          <input id="rm-name" value="${esc(r.name || '')}" placeholder="例如 cn-site"></div>
        <div class="field"><label for="rm-type">匹配类型</label>
          <select id="rm-type" ${lockType ? 'disabled' : ''}>${(lockType ? MATCH_TYPES : RULE_TYPES).map((t) => `<option value="${t.value}" ${t.value === type0 ? 'selected' : ''}>${t.label}</option>`).join('')}</select>
          ${lockType ? '<div class="help">兜底规则固定是最后一条，类型不可修改。</div>' : ''}</div>
        <div class="field"><label for="rm-action">动作</label>
          <select id="rm-action">${actionOptions(ctx.targets).map((a) => `<option value="${esc(a.value)}" ${a.value === r.action ? 'selected' : ''}>${esc(a.label)}</option>`).join('')}</select></div>
        ${lockType ? '' : `<div class="field"><label for="rm-group">位置</label>
          <select id="rm-group">
            <option value="top" ${(!rule || r.group === 'top') ? 'selected' : ''}>先生效（排在默认基线之前）</option>
            <option value="bottom" ${(rule && r.group !== 'top') ? 'selected' : ''}>后生效（排在默认基线之后、final 之前）</option>
          </select>
          <div class="help">新规则默认先生效，否则会被国内的直连基线先命中；只想给基线打补丁的，也可以选后生效。</div></div>`}
      </div>
      <div id="rm-value"></div>
      <div class="field resolve-block" id="rm-resolve-wrap" hidden>
        <label class="switchline"><input type="checkbox" id="rm-resolve" ${r.match && r.match.resolve ? 'checked' : ''}>
        <span>先解析成 IP 再匹配（仅当目标是域名、要按 IP 段判断时才勾）</span></label>
        <div class="help">目标是 IP 字面量时不需要勾，照样按网段匹配；勾上后每个走到这条规则的域名都会多一次 DNS 查询（最多等 800ms）。</div>
      </div>`,
    onSubmit: async (close) => {
      const type = $('#rm-type').value;
      const vals = type === 'final' ? []
        : (type === 'geosite' || type === 'geoip') ? readGeoPicker() : splitList($('#rm-text') ? $('#rm-text').value : '');
      if (type !== 'final' && !vals.length) throw new Error('这个匹配类型至少要填一个值');
      const out = { name: $('#rm-name').value.trim() || 'rule', action: $('#rm-action').value };
      const grp = $('#rm-group');
      if (grp && type !== 'final' && grp.value === 'top') out.group = 'top';
      const mm = { type };
      if (type !== 'final') mm.value = vals;
      if ((type === 'geoip' || type === 'ip_cidr') && $('#rm-resolve').checked) mm.resolve = true;
      out.match = mm;
      done(out);
      close();
    },
  });

  const paintValue = () => {
    const type = $('#rm-type').value;
    const box = $('#rm-value');
    const vals = (r.match && r.match.value) || [];
    if (type === 'final') {
      box.innerHTML = `<div class="banner info" style="margin:0 0 12px">final 是兜底规则，不填值，必须放在最后一条。</div>`;
    } else if (type === 'geosite' || type === 'geoip') {
      box.innerHTML = geoPickerHTML(type, vals, ctx.catalog);
      bindGeoPicker();
    } else {
      const isIP = type === 'ip_cidr';
      box.innerHTML = `<div class="field"><label for="rm-text">${isIP ? 'IP 段（每行一个）' : '域名（每行一个）'}</label>
        <textarea id="rm-text" class="short" placeholder="${isIP ? '10.0.0.0/8' : 'google.com\n*.googleapis.com'}">${esc(vals.join('\n'))}</textarea>
        <div class="help">${isIP ? '支持单个 IP 或 CIDR。' : '支持 domain、*.domain、full:domain、keyword: 写法。'}</div></div>`;
    }
    $('#rm-resolve-wrap').hidden = !(type === 'geoip' || type === 'ip_cidr');
  };

  $('#rm-type').onchange = paintValue;
  paintValue();
  return m;
}

async function rules() {
  const [rd, rsd, td] = await Promise.all([
    api('/api/rules'),
    api('/api/rulesets'),
    api('/api/targets').catch(() => ({ data: { targets: [] } })),
  ]);
  const rulesFile = (rd.data && rd.data.rules) ? rd.data : { version: 1, rules: [] };
  const rs = rsd.data || { version: 1 };
  const targets = (td.data && td.data.targets) || [];
  const catalog = await loadCatalog();
  const ctx = { targets, catalog };

  // 规则的两个"位置"：先生效（group=top）与后生效（缺省），外加两段不可动的边界。
  // 顺序与后端 rule.RulesFile.Normalize 完全一致，前端页面看到的就是实际生效顺序。
  const SECTIONS = [
    { key: 'system', title: '系统 · 固定最先', hint: '内网与私网地址必须直连，不能改动', empty: '缺少私网直连规则，内网访问可能被代理' },
    { key: 'top', title: '先生效', hint: '自己加的规则（按服务分流那几条也在这一组），排在默认基线之前', empty: '这个组还没有规则，点右上角「添加规则」' },
    { key: 'bottom', title: '后生效', hint: '默认的国内直连 / 非国内代理 / geoip 兜底，可以改、删、挪', empty: '这个组没有规则，未命中的流量直接落到兜底' },
    { key: 'final', title: '兜底', hint: '必须最后一条，可改动作不能删', empty: '缺少 final，未匹配的流量没有出口' },
  ];
  const isSysRule = (r) => {
    if (!r || !r.match) return false;
    const vals = Array.isArray(r.match.value) ? r.match.value : [];
    return (r.match.type === 'geosite' || r.match.type === 'geoip') && vals.length === 1
      && String(vals[0]).toLowerCase() === 'private';
  };
  const isFinalRule = (r) => !!(r && r.match && r.match.type === 'final');
  const groupOf = (r) => (isSysRule(r) ? 'system'
    : isFinalRule(r) ? 'final'
      : (r.group === 'top' ? 'top' : 'bottom'));
  // 把数组归位成 系统 → 先生效 → 后生效 → final，之后所有下标都等于页面顺序。
  const normalizeOrder = () => {
    const g = { system: [], top: [], bottom: [], final: [] };
    rulesFile.rules.forEach((r) => g[groupOf(r)].push(r));
    rulesFile.rules = [...g.system, ...g.top, ...g.bottom, ...g.final];
  };
  normalizeOrder();

  const paintHead = () => {
    const rsCard = $('#rs-card');
    if (rsCard) {
      rsCard.innerHTML = `
        <dt>geosite 地址</dt><dd class="mono">${esc(rs.geosite_url || '—')}</dd>
        <dt>geoip 地址</dt><dd class="mono">${esc(rs.geoip_url || '—')}</dd>
        <dt>刷新间隔</dt><dd class="mono">${esc(rs.refresh_interval || '—')}</dd>
        <dt>分类清单</dt><dd>geosite ${(catalog.geosite || []).length} 个 · geoip ${(catalog.geoip || []).length} 个${!((catalog.geosite || []).length && (catalog.geoip || []).length) ? '（geo 数据还没下好，下完重启进程才生效）' : ''}</dd>`;
    }
  };

  // 规则列表同样是"改完就存"：每次变更合并成一次 PUT，不再有保存按钮。
  // 次序由后端按 系统 → 先生效 → 后生效 → final 归位，这里只保证 group 字段跟着走。
  const cleanRules = () => rulesFile.rules.map((r) => {
    const out = { name: r.name, action: r.action };
    if (r.group === 'top') out.group = 'top';
    if (r.match && r.match.type) {
      const type = r.match.type === 'domain_list' ? 'domain' : r.match.type;
      const m = { type };
      if (type !== 'final') m.value = r.match.value || [];
      if ((r.match.type === 'geoip' || r.match.type === 'ip_cidr') && r.match.resolve) m.resolve = true;
      out.match = m;
    }
    return out;
  });

  // 保存即生效：规则是"换快照"，不需要重启。只有热加载失败时才提示重启。
  const showRestartHint = (res, text) => {
    const note = $('#rules-note');
    if (!note) return;
    note.hidden = false;
    if (!res || res.applied) {
      note.innerHTML = `${esc(text)}，已立即生效（目标名改动会同时调整探测循环）。`;
      return;
    }
    const why = (res && res.apply_error) ? res.apply_error : '未接入热加载';
    note.innerHTML = `${esc(text)}，但热加载失败：${esc(why)}
      <button class="ghost sm" id="rules-restart" style="margin-left:8px">立即重启核心</button>`;
    $('#rules-restart').onclick = async (ev) => {
      const b = ev.currentTarget;
      b.disabled = true;
      b.textContent = '重启中…';
      try {
        await api('/api/core/restart', { method: 'POST' });
        toast('核心已重启，约 10 秒后恢复');
      } catch (e) {
        toast(e.message, true);
        b.disabled = false;
        b.textContent = '立即重启核心';
      }
    };
  };

  const saver = autoSaver(async () => {
    const res = await api('/api/rules', { method: 'PUT', json: { data: { version: 1, rules: cleanRules() } } });
    showRestartHint(res, '分流规则已保存');
    return res;
  });
  const markDirty = () => saver.schedule();
  // 前端筛选：规则多时按名称/值/动作快速定位，不改动数据。
  const applyFilter = () => {
    const box = $('#rules-table');
    const input = $('#rules-filter');
    if (!box || !input) return;
    const q = input.value.trim().toLowerCase();
    let shown = 0;
    box.querySelectorAll('tbody tr').forEach((tr) => {
      const hit = !q || tr.textContent.toLowerCase().includes(q);
      tr.hidden = !hit;
      if (hit) shown++;
    });
    const cnt = $('#rules-count');
    if (cnt) cnt.textContent = q ? `筛选出 ${shown} / 共 ${rulesFile.rules.length} 条` : `共 ${rulesFile.rules.length} 条`;
  };

  const paintTable = () => {
    const box = $('#rules-table');
    if (!rulesFile.rules.length) {
      box.innerHTML = `<div class="empty">还没有规则。没有规则时所有流量都走默认代理，点右上角"添加规则"开始。</div>`;
      return;
    }
    // 规则的"位置"只有两种：先生效（group=top）与后生效（不写 group）。
    // 私网规则和 final 是锁定的边界，不参与分组，也挪不动。
    const rows = rulesFile.rules.map((r, i) => {
      const t = (r.match && r.match.type) || '';
      const vals = (r.match && Array.isArray(r.match.value)) ? r.match.value : [];
      const label = t === 'domain_list'
        ? '域名（含子域，可多个）'
        : ((MATCH_TYPES.find((x) => x.value === t) || {}).label || t || '—');
      const g = groupOf(r);
      // 只有私网规则是不可动的；final 能改动作但不能删；后生效里的默认基线就是普通规则。
      const locked = g === 'system' || g === 'final';
      const chip = g === 'system'
        ? '<span class="grp-chip locked" title="私网直连必须最先跑，不能移动">系统</span>'
        : g === 'final'
          ? '<span class="grp-chip locked" title="兜底规则必须最后一条，不能移动">兜底</span>'
          : `<button class="grp-chip ${g}" data-grp="${i}" title="点一下换到${g === 'top' ? '「后生效」' : '「先生效」'}">${g === 'top' ? '先生效' : '后生效'}</button>`;
      const upOn = !locked && i > 0 && groupOf(rulesFile.rules[i - 1]) === g;
      const downOn = !locked && i < rulesFile.rules.length - 1 && groupOf(rulesFile.rules[i + 1]) === g;
      // 引用了 dat 里不存在的分类时，规则看着配了其实永不命中——直接在值上标出来，
      // 不用等用户去翻启动日志。
      const known = (catalog.geosite || []).map((x) => String(x).toLowerCase());
      const valHTML = vals.length
        ? vals.map((v) => {
          const base = String(v).split('@')[0].toLowerCase();
          const miss = t === 'geosite' && known.length && !known.includes(base);
          return miss
            ? `<span class="tag bad" title="geosite.dat 里没有「${esc(base)}」这个分类，这条规则不会命中">${esc(v)}</span>`
            : esc(v);
        }).join(', ')
        : '—';
      return `<tr class="${locked ? 'locked' : ''}">
        <td data-label="#" class="num faint">${i + 1}</td>
        <td data-label="名称">${esc(r.name || '—')}</td>
        <td data-label="位置" class="nowrap">${chip}</td>
        <td data-label="匹配" class="nowrap">${esc(label)}</td>
        <td data-label="值"><span class="clamp" title="${esc(vals.join(', ') || '—')}">${valHTML}</span></td>
        <td data-label="动作" class="nowrap">${esc(actionLabel(r.action, targets))}</td>
        <td data-label="解析" class="nowrap">${r.match && r.match.resolve ? '<span class="tag">是</span>' : '<span class="faint">—</span>'}</td>
        <td data-label="操作"><div class="inline">
          ${g === 'system'
            ? '<span class="faint">固定不可改</span>'
            : `<button class="ghost sm" data-edit="${i}">编辑</button>
          <button class="ghost sm" data-up="${i}" ${upOn ? '' : 'disabled'} title="在同组内上移">${ico('up')}</button>
          <button class="ghost sm" data-down="${i}" ${downOn ? '' : 'disabled'} title="在同组内下移">${ico('down')}</button>
          ${locked ? '<span class="faint">固定</span>' : `<button class="danger sm" data-del="${i}">删除</button>`}`}
        </div></td>
      </tr>`;
    });
    // 分组标题插在每段第一行之前；空组也要留一行占位，否则用户不知道这个组存在。
    const secRow = (key) => {
      const n = rulesFile.rules.filter((r) => groupOf(r) === key).length;
      const s = SECTIONS.find((x) => x.key === key);
      return `<tr class="sec"><td colspan="8"><span class="sec-title">${s.title}</span>
        <span class="sec-count">${n} 条</span><span class="sec-hint">${s.hint}</span></td></tr>`;
    };
    const emptyRow = (key) => `<tr class="sec empty"><td colspan="8"><span class="faint">${SECTIONS.find((x) => x.key === key).empty}</span></td></tr>`;
    let html = '';
    for (const s of SECTIONS) {
      const idx = [];
      rulesFile.rules.forEach((r, i) => { if (groupOf(r) === s.key) idx.push(i); });
      if (!idx.length) { html += secRow(s.key) + emptyRow(s.key); continue; }
      html += secRow(s.key);
      for (const i of idx) html += rows[i];
    }
    box.innerHTML = `<div class="table-wrap"><table class="rules">
      <thead><tr><th class="num">#</th><th>名称</th><th>位置</th><th>匹配</th><th>值</th><th>动作</th><th>解析</th><th class="num">操作</th></tr></thead>
      <tbody>${html}</tbody></table></div>`;

    const list = rulesFile.rules;
    box.querySelectorAll('button[data-grp]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.grp);
        const r = list[i];
        if (!r) return;
        const toTop = groupOf(r) !== 'top';
        if (toTop) r.group = 'top'; else delete r.group;
        normalizeOrder();
        markDirty();
        paintTable();
        toast(toTop ? `「${r.name}」已改为先生效` : `「${r.name}」已改为后生效`);
      };
    });
    box.querySelectorAll('button[data-edit]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.edit);
        ruleDialog(list[i], ctx, (out) => {
          list[i] = out;
          normalizeOrder();
          markDirty();
          paintTable();
        });
      };
    });
    box.querySelectorAll('button[data-up]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.up);
        if (i > 0) { [list[i - 1], list[i]] = [list[i], list[i - 1]]; markDirty(); paintTable(); }
      };
    });
    box.querySelectorAll('button[data-down]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.down);
        if (i < list.length - 1) { [list[i + 1], list[i]] = [list[i], list[i + 1]]; markDirty(); paintTable(); }
      };
    });
    box.querySelectorAll('button[data-del]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.del);
        if (!confirm(`删除规则「${list[i].name || i + 1}」？`)) return;
        list.splice(i, 1);
        markDirty();
        paintTable();
      };
    });
    applyFilter();
  };

  main().innerHTML = `
    <div class="page-head">
      <div><h1>分流规则</h1><div class="sub">从上往下匹配，先命中先生效。自己加的规则默认进「先生效」，默认的国内直连 / 非国内代理在「后生效」；私网规则与 final 是两端的边界。</div></div>
      <div class="inline">
        <span class="save-state" id="save-state">已同步</span>
        <button class="ghost sm" id="rules-add">添加规则</button>
      </div>
    </div>
    <div class="banner info" id="rules-note" hidden></div>
    <section class="card" style="margin-bottom:14px">
      <div class="card-head">
        <h3>数据源</h3>
        <button class="ghost sm" id="rs-edit">编辑</button>
      </div>
      <dl class="kv" id="rs-card"></dl>
    </section>
    <section class="card">
      <div class="card-head">
        <h3>规则列表</h3>
        <div class="inline">
          <input id="rules-filter" placeholder="筛选名称 / 值 / 动作" style="width:220px">
          <span class="faint" id="rules-count">共 ${rulesFile.rules.length} 条</span>
        </div>
      </div>
      <div id="rules-table"></div>
    </section>`;

  paintHead();
  paintTable();
  $('#rules-filter').oninput = applyFilter;

  $('#rules-add').onclick = () => {
    ruleDialog(null, ctx, (out) => {
      rulesFile.rules.push(out);
      normalizeOrder();
      markDirty();
      paintTable();
    });
  };

  $('#rs-edit').onclick = () => {
    openModal({
      title: '编辑数据源',
      wide: true,
      body: `<div class="form-grid tight">
        ${textField('rs.geosite_url', 'geosite 地址', rs.geosite_url, '不填则所有 geosite 规则不生效')}
        ${textField('rs.geoip_url', 'geoip 地址', rs.geoip_url, '不填则所有 geoip 规则不生效')}
        ${textField('rs.refresh_interval', '刷新间隔', rs.refresh_interval, durationHint)}
      </div>`,
      onSubmit: async (close) => {
        const data = {
          version: 1,
          geosite_url: $('#f_rs_geosite_url').value.trim(),
          geoip_url: $('#f_rs_geoip_url').value.trim(),
          refresh_interval: $('#f_rs_refresh_interval').value.trim(),
        };
        const res = await api('/api/rulesets', { method: 'PUT', json: { data } });
        Object.assign(rs, data);
        close();
        paintHead();
        showRestartHint('分类清单已保存');
        toast('已保存');
      },
    });
  };

  setPoll(null, 0);
}

/* ---------------- 目标 ---------------- */

// targetCond 把检查链压成一行给人看：状态码 + 含/不含 + 地区。
function targetCond(t) {
  const parts = ['状态码 ' + (t.expect_status || '2xx')];
  for (const c of (t.checks || [])) {
    if (c.type === 'body') parts.push((c.not ? '不含 ' : '含 ') + c.value);
    else if (c.type === 'region') {
      // Gemini 的白名单有 50 多个国家，整段铺开会把卡片撑成一列竖排文字，
      // 所以只露前 6 个，剩下的用数量带过；完整列表在编辑弹窗里。
      const allow = c.allow || [];
      const head = allow.slice(0, 6).join('/');
      const tail = allow.length > 6 ? ' 等 ' + allow.length + ' 国' : '';
      parts.push('出口 ' + head + tail + (c.source === 'gemini-rpc' ? '（Gemini 判）' : ''));
    }
    else if (c.type === 'status') parts.push('状态码 ' + c.value);
  }
  if ((t.fallback || []).length) parts.push('备用 ' + t.fallback.length + ' 个');
  return parts.join(' · ');
}

// 目标表单里"留空 = 用哪个值"的默认值，直接来自设置页的 probe 段。
// 标签统一写成"默认 30s"，不写"留空用设置页的值"——后者要用户自己翻页对照。
let probeDefaults = { interval: '10m', timeout: '10s', maxBytes: '5MB', budget: 64, minHealthy: 3, status: '2xx' };

async function loadProbeDefaults() {
  const st = await api('/api/settings').catch(() => null);
  const p = (st && st.config && st.config.probe) || {};
  if (p.default_interval) probeDefaults.interval = String(p.default_interval);
  if (p.timeout) probeDefaults.timeout = String(p.timeout);
  if (p.max_bytes) probeDefaults.maxBytes = String(p.max_bytes);
  if (p.max_paths_per_target) probeDefaults.budget = Number(p.max_paths_per_target);
  return probeDefaults;
}

// 目标编辑。阶段六把它从"十几个专属开关"收成三段：
// 请求（地址/备用/状态码）、判定（正文/地区）、调度（测速/预算/间隔）。
// 加新站点只需要往这几格里填，不再需要改代码或新增字段。
function targetDialog(t, done) {
  const d = JSON.parse(JSON.stringify(t));
  const isDefault = d.name === 'default';
  const def = probeDefaults;
  const bodies = (d.checks || []).filter((c) => c.type === 'body');
  const region = (d.checks || []).find((c) => c.type === 'region');
  const bodyIn = bodies.filter((c) => !c.not).map((c) => c.value).join('\n');
  const bodyOut = bodies.filter((c) => c.not).map((c) => c.value).join('\n');

  openModal({
    title: isDefault ? '编辑基础目标' : '编辑探测目标',
    wide: true,
    okText: '确定',
    body: `
      <div class="form-grid">
        <div class="field ${isDefault ? 'span2' : ''}"><label for="tm-name">名称</label>
          <input id="tm-name" value="${esc(d.name || '')}" ${isDefault ? 'disabled' : ''} placeholder="例如 xage"></div>
        <div class="field span2"><label for="tm-url">检测地址（必填）</label>
          <input id="tm-url" value="${esc(d.url || '')}" placeholder="https://www.google.com/generate_204">
          <div class="help">基础目标（default）就是存活探测：能通过的路径才算"活着"，节点列表也只显示这些。</div></div>
        <div class="field span2"><label for="tm-fallback">备用地址（一行一个，可留空）</label>
          <textarea id="tm-fallback" class="short" placeholder="https://www.gstatic.com/generate_204">${esc((d.fallback || []).join('\n'))}</textarea>
          <div class="help">主地址失败时再试备用，任意一个通过就算通过。</div></div>

        <div class="field"><label for="tm-status">期望状态码 <span class="faint">默认 ${esc(def.status)}</span></label>
          <input id="tm-status" value="${esc(d.expect_status == null ? def.status : d.expect_status)}" placeholder="${esc(def.status)}">
          <div class="help">支持 2xx 通配，也支持 200,204 列举。</div></div>
        <div class="field"><label for="tm-interval">探测间隔 <span class="faint">${isDefault ? '由设置页决定' : '默认 ' + esc(def.interval)}</span></label>
          <input id="tm-interval" value="${esc(isDefault ? '' : (d.interval || ''))}" placeholder="${esc(def.interval)}" ${isDefault ? 'disabled' : ''}>
          <div class="help">${isDefault ? '基础目标是存活探测，间隔固定用设置页的“默认间隔”，这里填了也不生效。' : '留空就用默认值。'}</div></div>

        <div class="field"><label for="tm-body-in">正文必须包含（一行一条）</label>
          <textarea id="tm-body-in" class="short" placeholder="tweetResult">${esc(bodyIn)}</textarea>
          <div class="help">返回 200 但内容是白屏、登录墙时靠它识别。留空表示不看正文。</div></div>
        <div class="field"><label for="tm-body-out">正文必须不含（一行一条）</label>
          <textarea id="tm-body-out" class="short" placeholder="TweetTombstone">${esc(bodyOut)}</textarea>
          <div class="help">出现即判失败。年龄墙、地区限制页都写这里。</div></div>

        <div class="field"><label for="tm-region">允许的出口地区</label>
          <input id="tm-region" value="${esc(region ? (region.allow || []).join(', ') : '')}" placeholder="US, JP, KR, HK, TW, NL">
          <div class="help">两位国家码，逗号分隔；留空表示不限。</div></div>
        <div class="field"><label for="tm-region-src">地区判定方</label>
          <select id="tm-region-src">
            <option value="cf-trace"${(!region || region.source !== 'gemini-rpc') ? ' selected' : ''}>Cloudflare trace（快，通用）</option>
            <option value="gemini-rpc"${(region && region.source === 'gemini-rpc') ? ' selected' : ''}>Gemini 自己（测 Gemini 用）</option>
          </select></div>

        <div class="field span2"><label for="tm-dl">测速地址（可留空）</label>
          <input id="tm-dl" value="${esc(d.download_url || '')}" placeholder="https://codeload.github.com/...">
          <div class="help">填了就额外比吞吐：有速度按速度排，没速度按延迟排。</div></div>
        <div class="field"><label for="tm-dlb">测速下载上限 <span class="faint">默认 ${esc(def.maxBytes)}</span></label>
          <input id="tm-dlb" value="${esc(d.download_bytes || '')}" placeholder="${esc(def.maxBytes)}">
          <div class="help">可写 512KB / 4MB / 1GB；读够这么多就断开，不会真把文件下完。</div></div>
        <div class="field"><label for="tm-timeout">超时 <span class="faint">默认 ${esc(def.timeout)}</span></label>
          <input id="tm-timeout" value="${esc(d.timeout || '')}" placeholder="${esc(def.timeout)}">
          <div class="help">单条路径的探测超时，写 10s / 30s；留空就用默认值。</div></div>

        <div class="field"><label for="tm-budget">每轮最多测几条 <span class="faint">默认 ${esc(def.budget)}</span></label>
          <input id="tm-budget" type="number" min="0" value="${esc(d.budget || '')}" placeholder="${esc(def.budget)}">
          <div class="help">单轮最多试多少条候选路径，防止弱设备上一轮跑太久。</div></div>
        <div class="field"><label for="tm-minhealthy">够几条就停 <span class="faint">默认 ${esc(def.minHealthy)}</span></label>
          <input id="tm-minhealthy" type="number" min="0" value="${esc(d.min_healthy || '')}" placeholder="${esc(def.minHealthy)}">
          <div class="help">上一轮通过的先测；累计达标就不再碰后面的候选。</div></div>

        <div class="field span2"><label for="tm-headers">请求头（每行 key: value，可留空）</label>
          <textarea id="tm-headers" class="short" placeholder="cookie: @file:/opt/seno/config/x.cookie">${esc(Object.entries(d.headers || {}).map(([k, v]) => k + ': ' + v).join('\n'))}</textarea>
          <div class="help">值写 <code>@file:/绝对路径</code> 时由核心读文件，cookie 就不会落进 YAML。</div></div>

        <div class="field span2">
          <div class="ctl-row">
            <label class="switchline nowrap"><input type="checkbox" id="tm-follow" ${d.follow_redirect === false ? '' : 'checked'}><span>跟随 3xx 跳转</span></label>
            <label class="switchline nowrap"><input type="checkbox" id="tm-enabled" ${d.enabled === false ? '' : 'checked'}><span>启用这个目标</span></label>
          </div>
          <div class="help">停用后不再探测，也不参与选路。</div>
        </div>
      </div>`,
    onSubmit: async (close) => {
      const out = JSON.parse(JSON.stringify(d));
      out.url = $('#tm-url').value.trim();
      if (!out.url) throw new Error('检测地址必填');
      if (!isDefault) out.name = $('#tm-name').value.trim() || out.name;
      out.expect_status = $('#tm-status').value.trim() || '2xx';
      out.follow_redirect = $('#tm-follow').checked;
      out.timeout = $('#tm-timeout').value.trim();
      // 基础目标的间隔由设置页决定，不再往文件里写一个不生效的值。
      if (isDefault) delete out.interval; else out.interval = $('#tm-interval').value.trim();
      out.fallback = splitList($('#tm-fallback').value);

      // 检查链按"正文 → 地区"固定顺序重建，避免每次保存都改一遍文件。
      const checks = [];
      for (const v of splitList($('#tm-body-in').value)) checks.push({ type: 'body', value: v });
      for (const v of splitList($('#tm-body-out').value)) checks.push({ type: 'body', value: v, not: true });
      const allow = splitList($('#tm-region').value).map((x) => x.toUpperCase());
      if (allow.length) checks.push({ type: 'region', allow, source: $('#tm-region-src').value });
      out.checks = checks;

      out.headers = {};
      for (const line of $('#tm-headers').value.split('\n')) {
        const i = line.indexOf(':');
        if (i <= 0) continue;
        const k = line.slice(0, i).trim();
        const v = line.slice(i + 1).trim();
        if (k && v) out.headers[k] = v;
      }
      if (!Object.keys(out.headers).length) delete out.headers;

      out.download_url = $('#tm-dl').value.trim();
      out.download_bytes = $('#tm-dlb').value.trim() || 0;
      out.budget = Number($('#tm-budget').value) || 0;
      out.min_healthy = Number($('#tm-minhealthy').value) || 0;
      if (!isDefault) {
        if ($('#tm-enabled').checked) delete out.enabled; else out.enabled = false;
      }
      // 旧字段一律清掉：文件里不允许再出现这些专属开关。
      for (const k of ['path_filter', 'contains', 'not_contains', 'region', 'region_check', 'age_check']) delete out[k];
      for (const k of Object.keys(out)) {
        const v = out[k];
        if (v === '' || v === null || v === undefined || v === 0) delete out[k];
        if (Array.isArray(v) && !v.length) delete out[k];
      }
      if (out.checks && !out.checks.length) delete out.checks;
      done(out);
      close();
    },
  });
  if (isDefault) {
    const en = $('#tm-enabled');
    if (en) en.disabled = true;
  }
}

async function targets() {
  const td = await api('/api/targets');
  // 表单里的"默认 xx"取自设置页，所以进页先对齐一次。
  await loadProbeDefaults();
  const file = (td.data && td.data.targets) ? td.data : { version: 1, targets: [] };
  const list = file.targets;
  // 哪些目标的路径列表是展开的：按目标名记在闭包里，
  // 这样 6 秒一次的轮询重绘不会把用户展开的表又收回去。
  const probeOpen = new Set();
  // 页面上的每次改动都直接落盘，不再有"先改本地、再点右上角保存"这一步。
  const clean = () => list.map((t) => {
    const o = {};
    for (const [k, v] of Object.entries(t)) {
      if (v === '' || v === null || v === undefined) continue;
      if (Array.isArray(v) && v.length === 0) continue;
      o[k] = v;
    }
    if (o.name === 'default') {
      o.builtin = true;
      delete o.enabled;
    }
    // 旧版专属开关一律不写回：判定统一走 checks，选路不再有档位。
    for (const k of ['path_filter', 'contains', 'not_contains', 'region', 'region_check', 'age_check']) delete o[k];
    return o;
  });

  // 目标同样是"保存即生效"：新目标会立刻拉起探测循环，不用重启核心。
  const showRestartHint = (res, text) => {
    const el = $('#target-note');
    if (!el) return;
    el.hidden = false;
    if (!res || res.applied) {
      el.innerHTML = `${esc(text)}，已立即生效；新增目标会马上开始探测。`;
      return;
    }
    const why = (res && res.apply_error) ? res.apply_error : '未接入热加载';
    el.innerHTML = `${esc(text)}，但热加载失败：${esc(why)}
      <button class="ghost sm" id="target-restart" style="margin-left:8px">立即重启核心</button>`;
    $('#target-restart').onclick = async (ev) => {
      const b = ev.currentTarget;
      b.disabled = true;
      b.textContent = '重启中…';
      try {
        await api('/api/core/restart', { method: 'POST' });
        toast('核心已重启，约 10 秒后恢复');
      } catch (e) {
        toast(e.message, true);
        b.disabled = false;
        b.textContent = '立即重启核心';
      }
    };
  };

  const saver = autoSaver(async () => {
    const res = await api('/api/targets', { method: 'PUT', json: { data: { version: 1, targets: clean() } } });
    showRestartHint(res, '探测目标已保存');
    return res;
  });

  // 每个目标自己的探测结论。default 不通的路径换目标可能通，
  // 所以这里按目标分开列，绝不能合并成"全部通过路径"。
  let probeMap = {};
  const loadProbe = async () => {
    try {
      const d = await api('/api/probes');
      probeMap = {};
      (d.targets || []).forEach((t) => { probeMap[t.target] = t; });
    } catch (_) { probeMap = {}; }
  };

  // 每个目标自报结论：有路径才展开标题+表格，没有就压成一行，避免 7 张卡重复同一句空话。
  const probeBlock = (p, name) => {
    if (!p) {
      return `<div class="target-probe"><div class="probe-empty">还没有探测结论；核心启动或点"探测本目标"后会出现。</div></div>`;
    }
    const pr = p.progress || {};
    const head = pr.running
      ? `<span class="tag run">探测中 ${esc(pr.done || 0)}/${esc(pr.total || 0)}</span>`
      : `<span class="tag ${p.pass ? 'ok' : 'bad'}">通过 ${esc(p.pass || 0)}</span>`;
    const rows = (p.nodes || []).map((n) => `<tr>
      <td class="mono">${esc(n.label || n.id)}<div class="faint small">${esc(n.protocol || '')}</div></td>
      <td class="mono">${n.server ? esc(n.server) + (n.port ? ':' + esc(n.port) : '') : '<span class="faint">—</span>'}</td>
      <td class="mono">${n.region_name ? esc(n.region_name) + (n.region && n.region !== n.region_name ? ' <span class="faint">' + esc(n.region) + '</span>' : '') : (n.region ? esc(n.region) : '<span class="faint">—</span>')}</td>
      <td class="num">${n.ttfb_ms != null ? esc(n.ttfb_ms) + 'ms' : '-'}</td>
      <td class="faint nowrap">${fmtClock(n.at)}</td>
    </tr>`).join('');
    const n = (p.nodes || []).length;
    // 路径列表默认收起：卡片一多，一屏全是表格，反而看不到目标本身。
    // 展开状态记在 probeOpen 里，6 秒轮询重绘后不会被收起。
    const open = probeOpen.has(name) ? ' open' : '';
    if (!rows) {
      return `<div class="target-probe"><div class="probe-empty">${head}
        ${pr.running ? '正在探测' : '还没有通过的路径'}
        <span class="faint">· 最近 ${fmtClock(p.last_run)}</span></div></div>`;
    }
    return `<div class="target-probe">
      <div class="probe-title">本目标通过的路径
        <span class="faint" style="letter-spacing:0;margin-left:8px">共 ${esc(p.total || 0)} 条结论 · 最近 ${fmtClock(p.last_run)}</span></div>
      <details class="probe-details" data-t="${esc(name)}"${open}>
        <summary>通过路径（${n} 条）</summary>
        <div class="table-wrap probe-scroll"><table>
        <colgroup><col style="width:36%"><col style="width:30%"><col style="width:11%"><col style="width:11%"><col style="width:12%"></colgroup>
        <thead><tr><th>节点</th><th>服务器</th><th>出口</th><th class="num">TTFB</th><th>结论</th></tr></thead>
        <tbody>${rows}</tbody></table></div>
      </details>
    </div>`;
  };

  const paint = () => {
    $('#target-list').className = 'target-stack';
    $('#target-list').innerHTML = list.map((t, i) => `
      <section class="card target-card" data-i="${i}">
        <div class="card-head">
          <h3>${esc(t.name || '（未命名）')}
            ${t.name === 'default' ? '<span class="tag">内置</span>' : ''}
            ${t.enabled === false ? '<span class="tag warn">已停用</span>' : ''}</h3>
          <div class="inline">
            <button class="ghost sm" data-probe="${i}">探测本目标</button>
            <button class="ghost sm" data-edit="${i}">编辑</button>
            ${t.name === 'default' ? '' : `<button class="danger sm" data-del="${i}">删除</button>`}
          </div>
        </div>
        <div class="target-meta">
          <div><span class="k">检测 URL</span><span class="v mono" title="${esc(t.url || '')}">${esc(shortURL(t.url))}</span></div>
          <div><span class="k">判定</span><span class="v" title="${esc(targetCond(t))}">${esc(targetCond(t))}</span></div>
          <div><span class="k">间隔</span><span class="v mono">${esc(t.name === 'default' ? '跟随设置页 ' + probeDefaults.interval : (t.interval || '默认 ' + probeDefaults.interval))}</span></div>
          <div><span class="k">超时</span><span class="v mono">${esc(t.timeout || '默认 ' + probeDefaults.timeout)}</span></div>
          ${(t.fallback && t.fallback.length) ? `<div><span class="k">备用地址</span><span class="v mono">${esc(t.fallback.length + ' 个')}</span></div>` : ''}
          ${(t.download_url) ? `<div><span class="k">测速 URL</span><span class="v mono" title="${esc(t.download_url)}">${esc(shortURL(t.download_url, 48))}</span></div>` : ''}
          ${(t.budget || t.min_healthy) ? `<div><span class="k">预算</span><span class="v mono">${esc(t.budget || probeDefaults.budget)} 条 / 够 ${esc(t.min_healthy || probeDefaults.minHealthy)} 条停</span></div>` : ''}
          ${(t.headers && Object.keys(t.headers).length) ? `<div><span class="k">请求头</span><span class="v">${Object.keys(t.headers).length} 项</span></div>` : ''}
        </div>
        ${probeBlock(probeMap[t.name], t.name)}
      </section>`).join('') || '<div class="empty">还没有目标</div>';

    $('#target-list').querySelectorAll('button[data-edit]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.edit);
        targetDialog(list[i], (out) => {
          list[i] = out;
          paint();
          saver.schedule();
        });
      };
    });
    $('#target-list').querySelectorAll('button[data-del]').forEach((b) => {
      b.onclick = () => {
        const i = Number(b.dataset.del);
        if (!confirm(`删除目标「${list[i].name}」？`)) return;
        list.splice(i, 1);
        paint();
        saver.schedule();
      };
    });
    // 只清这一个目标的结论并重探：目标之间互不干扰。
    $('#target-list').querySelectorAll('button[data-probe]').forEach((b) => {
      b.onclick = async () => {
        const t = list[Number(b.dataset.probe)];
        if (!t) return;
        b.disabled = true;
        b.textContent = '探测中…';
        try {
          await api('/api/probe', { method: 'POST', json: { target: t.name, force: true } });
          toast(`已清空「${t.name}」的旧结论并开始重探，其它目标不受影响`);
        } catch (e) { toast(e.message, true); }
        setTimeout(() => { b.textContent = '探测本目标'; b.disabled = false; }, 4000);
      };
    });
    // 记住每张卡片的展开状态，轮询重绘后按它回填 open。
    $('#target-list').querySelectorAll('details.probe-details').forEach((d) => {
      d.addEventListener('toggle', () => {
        if (d.open) probeOpen.add(d.dataset.t);
        else probeOpen.delete(d.dataset.t);
      });
    });
  };

  main().innerHTML = `
    <div class="page-head">
      <div><h1>探测目标</h1><div class="sub">目标 = 一个检测 URL + 判定条件；每个目标独立判定，各自列出自己通过的路径。</div></div>
      <div class="inline">
        <span class="save-state" id="save-state">已同步</span>
        <button class="ghost sm" id="target-probe">全部探测</button>
        <button class="ghost sm" id="target-add">添加目标</button>
      </div>
    </div>
    <div class="banner info" id="target-note" hidden></div>
    <div class="target-stack" id="target-list"></div>`;

  await loadProbe();
  paint();

  $('#target-probe').onclick = async (ev) => {
    const b = ev.currentTarget;
    if (!confirmAction('全部探测会清空所有目标的旧结论并重探每一个目标，耗时比单个目标长。继续？')) return;
    b.disabled = true;
    b.textContent = '探测中…';
    try {
      await api('/api/probe', { method: 'POST', json: { force: true } });
      toast('已清空全部目标并开始重探，进度会实时显示在每张卡片上');
    } catch (e) { toast(e.message, true); }
    setTimeout(() => { b.textContent = '全部探测'; b.disabled = false; }, 4000);
  };

  // 探测过程与结论都在这页看得见：6 秒刷一次，卡片上的"探测中 x/y"会跟着涨。
  setPoll(async () => { await loadProbe(); paint(); }, 6000);

  $('#target-add').onclick = () => {
    // 名字不能直接用 length+1：删过目标后容易撞名。
    const used = new Set(list.map((t) => t.name));
    let n = list.length + 1;
    while (used.has('target-' + n)) n++;
    targetDialog({
      name: 'target-' + n, url: 'https://www.google.com/generate_204',
      expect_status: '2xx', follow_redirect: true,
    }, (out) => {
      list.push(out);
      paint();
      saver.schedule();
    });
  };

  // 轮询已在上面用 setPoll 挂好，这里再置空会把探测进度刷掉。
}


/* ---------------- 日志 ---------------- */

async function logs() {
  main().innerHTML = `
    <div class="page-head">
      <div><h1>运行日志</h1><div class="sub" id="log-sub">200 行 · 实时追加</div></div>
      <div class="inline">
        <select id="log-lines" style="width:120px">
          <option value="200">200 行</option>
          <option value="500">500 行</option>
          <option value="1000">1000 行</option>
        </select>
        <label class="checkline"><input type="checkbox" id="log-auto" checked> 自动刷新</label>
      </div>
    </div>
    <pre class="log" id="log-box">读取中…</pre>`;

  const load = async () => {
    const lines = $('#log-lines').value;
    const d = await api('/api/logs?lines=' + encodeURIComponent(lines));
    // 标题栏不摆绝对路径：文件名放在鼠标悬停提示里，需要找文件的人自己看得到。
    const sub = $('#log-sub');
    if (sub) {
      sub.textContent = `${$('#log-lines').value} 行 · 实时追加`;
      sub.title = d.file || '';
    }
    const box = $('#log-box');
    const atBottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 40;
    box.textContent = d.text || '（日志为空）';
    if (atBottom) box.scrollTop = box.scrollHeight;
  };

  $('#log-lines').onchange = () => load().catch((e) => toast(e.message, true));
  $('#log-auto').onchange = (e) => {
    if (e.target.checked) setPoll(load, 3000); else setPoll(null, 0);
  };
  await load();
  setPoll(load, 3000);
}

/* ---------------- 初始化引导 ---------------- */

let setupStep = 1;

// 32 位 URL-safe 随机串，用作 API Token（24 字节 base64 去掉填充）。
function randomToken() {
  const b = new Uint8Array(24);
  crypto.getRandomValues(b);
  return btoa(String.fromCharCode(...b)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function setupView(st) {
  document.body.classList.add('setup');
  const nav = $('#nav');
  if (nav) nav.innerHTML = '';
  main().innerHTML = `
    <div class="setup-wrap">
      <div class="setup-head">
        <span class="setup-logo">${logoSVG('setup')}</span>
        <h1>初始化 Seno</h1>
        <div class="muted">没有找到配置文件，先完成基础设置。保存后会直接启动，无需手动重启。</div>
        <div class="setup-warm" id="setup-warm" hidden></div>
      </div>
      <div class="steps"><span class="on"></span><span></span><span></span><span></span><span></span></div>
      <div class="card" id="setup-card"></div>
      <div class="setup-actions">
        <button class="ghost" id="setup-prev">上一步</button>
        <div class="inline">
          <span class="faint" id="setup-step-label">1 / 5</span>
          <button class="primary" id="setup-next">下一步</button>
        </div>
      </div>
    </div>`;

  // 面板端口默认填"你现在正在用的这个端口"，而不是写死 9090：
  // 用 -api 指定 9091 进来时，显示 9090 会让人以为保存后要换端口。
  const apiAddrNow = String((st && st.api) || '');
  const apiPortNow = (apiAddrNow.match(/:(\d+)$/) || ['', '9090'])[1];
  // 只监听 127.0.0.1 / ::1 时，"允许局域网访问"默认不勾，省得用户以为自己已经开了。
  const apiLanNow = !/^(127\.|localhost|\[::1\])/i.test(apiAddrNow);

  const draft = {
    mixed_port: '7890',
    mixed_lan: true,
    api_port: apiPortNow,
    api_lan: apiAddrNow ? apiLanNow : true,
    token: '',
    dns: '223.5.5.5\n119.29.29.29',
    dns_port: '',
    dns_lan: false,
    tun: false,
    builtin: true,
    subs: '',
    manual: '',
    // 服务分流：出厂服务目标默认全选；没传 targets 时保持空数组（后端视为不裁剪）。
    targets: ((st && st.services) || []).map((s) => s.name),
    level: 'info',
    access: true,
    console: true,
    mirror: 'https://gh-proxy.org',
  };

  // 服务分流可勾选的出厂服务目标（由后端按出厂模板给出，避免前后端各写一份名字）。
  const setupServiceList = (st && st.services) || [];
  // 非 Linux 构建没有 TUN：把它画成不可选，别让用户选一个必然启动失败的项。
  const tunSupported = !(st && st.platform && st.platform.tun === false);
  const goos = (st && st.platform && st.platform.goos) || '';
  const tunReason = (st && st.platform && st.platform.tun_reason) || '';

  // 默认端口被系统占了（Windows 保留端口段最常见）时后端会给个替代值，
  // 这里换上并在字段下面说明，用户不用自己去猜哪个端口能用。
  let portHintMsg = '';
  const applyPortHint = (h) => {
    if (!h || !h.bad || !h.suggest) return;
    const key = h.field === 'api' ? 'api_port' : 'mixed_port';
    if (draft[key] !== h.bad) return; // 用户自己改过就不动
    draft[key] = h.suggest;
    portHintMsg = `${h.bad} 在本机被系统占用了（Windows 保留端口段很常见），已自动换成 ${h.suggest}；想用别的端口直接改就行。`;
    const sel = key === 'api_port' ? '#s-api-port' : '#s-mixed-port';
    const input = $(sel);
    if (input) {
      input.value = h.suggest;
      const f = input.closest('.field');
      if (f && !f.querySelector('.port-hint')) {
        const d = document.createElement('div');
        d.className = 'help port-hint';
        d.textContent = portHintMsg;
        f.appendChild(d);
      }
    }
  };

  // 引导期间后端已经在后台预下载 geo 了，这里显示一行状态：
  // 让用户知道"等待被提前消化了"，而不是填完表才开始干等下载。
  (function watchGeoWarm() {
    const tick = async () => {
      const el = document.getElementById('setup-warm');
      if (!el) return; // 已经离开引导页
      try {
        const r = await fetch('/api/setup/state', { cache: 'no-store' });
        const d = await r.json();
        applyPortHint(d.port_hint);
        const w = d.geo_warm;
        if (!w) { el.hidden = true; } else if (w.done && w.err) {
          el.hidden = false;
          el.className = 'setup-warm warn';
          el.innerHTML = '<i class="dot"></i>geo 数据预下载没成功，保存后会改用你填的加速前缀再试';
        } else if (w.done) {
          el.hidden = false;
          el.className = 'setup-warm ok';
          el.innerHTML = `<i class="dot"></i>geo 数据已预下载（${esc(w.mirror || '内置加速源')}），保存后不用再等下载`;
        } else {
          el.hidden = false;
          el.className = w.err ? 'setup-warm warn' : 'setup-warm';
          const s = Math.max(0, Math.round((w.elapsed_ms || 0) / 1000));
          const got = w.bytes ? fmtBytes(w.bytes) : '';
          // 预下载是真的在跑，只是之前只写"测速中"，看不到字节在涨，容易被当成"提交后才开始下"。
          const head = got
            ? `geo 数据正在后台预下载：已下 ${got}${w.mirror ? '（' + esc(w.mirror) + '）' : ''} · ${s} 秒`
            : `geo 数据正在后台预下载（内置加速源测速中，已 ${s} 秒）`;
          el.innerHTML = `<i class="dot"></i>${head}${w.err ? ' · 这一轮没成功，10 秒后重试' : ''}`;
        }
        if (!w || w.done) return;
      } catch (_) { /* 引导服务短暂不可用，继续轮询 */ }
      setTimeout(tick, 1500);
    };
    tick();
  })();

  // 端口 + 是否允许局域网访问：和设置页同一套语义，配置里最终仍拼成 host:port。
  const portField = (id, label, port, lan, help) => `
    <div class="field"><label for="${id}-port">${label}</label>
      <div class="ctl-row">
        <input id="${id}-port" type="number" min="1" max="65535" value="${esc(port)}" placeholder="端口">
        <label class="switchline nowrap"><input type="checkbox" id="${id}-lan" ${lan ? 'checked' : ''}><span class="muted">允许局域网访问</span></label>
      </div>
      ${help ? `<div class="help">${help}</div>` : ''}
    </div>`;

  const stepHTML = () => {
    if (setupStep === 1) {
      return `
        <h3 style="margin-top:0">1. 代理入口</h3>
        ${portField('s-mixed', '混合端口', draft.mixed_port, draft.mixed_lan,
          'HTTP 代理和 SOCKS5 共用这个端口；关掉“允许局域网访问”就只有本机能用。')}
        ${portField('s-api', '面板端口', draft.api_port, draft.api_lan,
          '勾上“允许局域网访问”后手机等设备也能打开面板；这时建议设置下面的 Token。')}
        <div class="field"><label for="s-token">API Token</label>
          <div class="ctl-row">
            <input id="s-token" type="password" value="${esc(draft.token)}" placeholder="留空表示不校验" autocomplete="new-password">
            ${eyeBtn('s-token', false)}
            <button type="button" class="ghost nowrap" id="s-token-gen">随机生成</button>
          </div>
          <div class="help">只在本机用可以留空；给手机或其他电脑用时建议生成一个——它们打开面板要填它，本机始终免填。生成后会自动记到这台浏览器。</div></div>`;
    }
    if (setupStep === 2) {
      return `
        <h3 style="margin-top:0">2. DNS 与 TUN</h3>
        <div class="field"><label for="s-dns">上游 DNS</label>
          <textarea id="s-dns" class="short" placeholder="每行一个">${esc(draft.dns)}</textarea>
          <div class="help">一行一个，不支持 DoH 网址；常用 223.5.5.5、119.29.29.29、8.8.8.8。</div></div>
        <div class="field"><label for="s-dns-port">DNS 监听端口</label>
          <div class="ctl-row">
            <input id="s-dns-port" type="number" min="1" max="65535" value="${esc(draft.dns_port)}" placeholder="端口">
            <label class="switchline nowrap"><input type="checkbox" id="s-dns-lan" ${draft.dns_lan ? 'checked' : ''}><span class="muted">允许局域网访问</span></label>
          </div>
          <div class="help" id="s-dns-help">给局域网设备当 DNS 用时填 53；留空表示不对外提供 DNS。</div></div>
        <div class="field"><label>启用 TUN</label>
          <div class="ctl-row"><label class="switchline nowrap">
            <input type="checkbox" id="s-tun" ${draft.tun ? 'checked' : ''}>
            <span class="muted">接管整机流量</span>
          </label></div>
          <div class="help">${tunSupported
            ? '接管整机 TCP 与 DNS（UDP 只处理 53）。Windows 需要以管理员身份运行 seno，Linux 需要 root；没开的机器直接走混合端口。'
            : `这台机器现在开不了 TUN：${esc(tunReason || '当前构建没有 TUN 协议栈')}。勾了也会照写进配置，启动时按关闭运行并在面板提示；本机流量先走混合端口。`}</div></div>`;
    }
    if (setupStep === 3) {
      return `
      <h3 style="margin-top:0">3. 节点来源</h3>
      <div class="field"><label>内置免费节点</label>
        <div class="ctl-row"><label class="switchline nowrap">
          <input type="checkbox" id="s-builtin" ${draft.builtin ? 'checked' : ''}>
          <span class="muted">启用内置免费节点</span>
        </label></div>
        <div class="help">第三方公开节点，每 6 小时自动更新；稳定性不保证，不想要可以取消，之后在「节点列表 → 来源」里也能随时开关。</div></div>
      <div class="field"><label for="s-subs">我的订阅地址</label>
        <textarea id="s-subs" class="short" placeholder="https://example.com/sub">${esc(draft.subs)}</textarea>
        <div class="help">一行一个，可留空；支持 mihomo / Clash / v2ray 配置与节点链接列表，保存后会自动拉取一次。</div></div>
      <div class="field"><label for="s-manual">手动添加节点</label>
        <textarea id="s-manual" class="short" placeholder="ss://...&#10;vmess://...">${esc(draft.manual)}</textarea>
        <div class="help">一行一个，可留空；临时用几条节点时贴这里，之后能在来源页继续编辑。</div></div>`;
    }
    if (setupStep === 4) {
      return `
        <h3 style="margin-top:0">4. 服务分流（可选）</h3>
        <div class="field">
          <div class="svc-head">
            <label id="s-svc-count">预置服务</label>
            <div class="inline">
              <button type="button" class="ghost" id="s-svc-all">全选</button>
              <button type="button" class="ghost" id="s-svc-none">全不选</button>
            </div>
          </div>
          <div class="svc-list" id="s-svc-list">
            ${setupServiceList.map((s) => `
              <label class="svc-item">
                <input type="checkbox" class="svc-check" value="${esc(s.name)}" ${draft.targets.includes(s.name) ? 'checked' : ''}>
                <span class="svc-body">
                  <span class="svc-name">${esc(s.label)}</span>
                  <span class="svc-desc">${esc(s.desc)}</span>
                  <span class="svc-rules">配套规则：${esc(s.rules)}</span>
                </span>
              </label>`).join('')}
          </div>
          <div class="help">默认全选，勾中的服务会同时配好探测目标和分流规则；不用的取消勾选，能省下探测流量。存活基线（default）始终保留。以后可以在「探测目标」「分流规则」里随时增删改。</div>
        </div>`;
    }
    return `
      <h3 style="margin-top:0">5. 下载与日志</h3>
      <div class="field"><label for="s-mirror">GitHub 加速前缀</label>
        <input id="s-mirror" value="${esc(draft.mirror)}" placeholder="https://gh-proxy.org">
        <div class="help">第一次启动要下 20MB 左右的 geo 数据，内置节点也在 GitHub 上；国内直连常常卡住，这里已默认填好一个公共加速前缀，不想用可以清空。</div></div>
      <div class="field"><label for="s-level">日志级别</label>
        <select id="s-level">
          ${['debug', 'info', 'warn', 'error'].map((l) => `<option ${draft.level === l ? 'selected' : ''}>${l}</option>`).join('')}
        </select>
        <div class="help">日常用 info；排查连接问题时再切 debug。</div></div>
      <div class="field"><label>访问日志</label>
        <div class="inline"><input type="checkbox" id="s-access" ${draft.access ? 'checked' : ''}>
        <span class="muted">每条连接记录一行（域名 / 规则 / 节点 / 耗时）</span></div>
        <div class="help">关掉后「连接明细」和「流量统计」就拿不到新数据。</div></div>
      <div class="field"><label>同时输出到终端</label>
        <div class="inline"><input type="checkbox" id="s-console" ${draft.console ? 'checked' : ''}>
        <span class="muted">前台运行时能在窗口里看到日志</span></div>
        <div class="help">用 systemd 之类后台跑的时候无所谓，前台调试时开着更方便。</div></div>`;
  };

  const readForm = () => {
    if (setupStep === 1) {
      draft.mixed_port = $('#s-mixed-port').value.trim();
      draft.mixed_lan = $('#s-mixed-lan').checked;
      draft.api_port = $('#s-api-port').value.trim();
      draft.api_lan = $('#s-api-lan').checked;
      draft.token = $('#s-token').value.trim();
    } else if (setupStep === 2) {
      draft.dns = $('#s-dns').value.trim();
      draft.dns_port = $('#s-dns-port').value.trim();
      draft.dns_lan = $('#s-dns-lan').checked;
      draft.tun = $('#s-tun').checked;
    } else if (setupStep === 3) {
      draft.builtin = $('#s-builtin').checked;
      draft.subs = $('#s-subs').value.trim();
      draft.manual = $('#s-manual').value.trim();
    } else if (setupStep === 4) {
      draft.targets = Array.from(document.querySelectorAll('#s-svc-list .svc-check'))
        .filter((el) => el.checked)
        .map((el) => el.value);
    } else {
      draft.mirror = $('#s-mirror').value.trim();
      draft.level = $('#s-level').value;
      draft.access = $('#s-access').checked;
      draft.console = $('#s-console').checked;
    }
  };

  const paint = () => {
    $('#setup-card').innerHTML = stepHTML();
    // 换过端口的话，回到第 1 步时把说明也带上，别只在自动替换的那一下出现。
    if (setupStep === 1 && portHintMsg) {
      const f = $('#s-mixed-port') && $('#s-mixed-port').closest('.field');
      if (f && !f.querySelector('.port-hint')) {
        const d = document.createElement('div');
        d.className = 'help port-hint';
        d.textContent = portHintMsg;
        f.appendChild(d);
      }
    }
    $('#setup-step-label').textContent = `${setupStep} / 5`;
    document.querySelectorAll('.steps span').forEach((el, i) => {
      el.className = i < setupStep ? 'on' : '';
    });
    $('#setup-prev').style.visibility = setupStep === 1 ? 'hidden' : 'visible';
    $('#setup-next').textContent = setupStep === 5 ? '保存并启动' : '下一步';
    // Token 一键生成：引导阶段手打一串随机字符纯属折磨。
    const gen = $('#s-token-gen');
    if (gen) gen.onclick = () => {
      draft.token = randomToken();
      const el = $('#s-token');
      el.value = draft.token;
      el.type = 'text'; // 生成后明文一次，方便抄到手机上
      el.focus();
      el.select();
      const eye = $('#setup-card [data-eye="s-token"]');
      if (eye) { eye.innerHTML = ico('eye-off'); eye.title = '隐藏'; eye.setAttribute('aria-label', '隐藏'); }
      toast('已生成随机 Token，保存后自动记到这台浏览器');
    };
    bindEyes($('#setup-card'));
    // TUN 与 DNS 监听是联动的：勾上 TUN 后即使这里留空，进程也会自动在
    // 本机出口地址上监听 53（见 app.Run）。把这条规则直接摆在字段边上。
    const tun = $('#s-tun');
    const help = $('#s-dns-help');
    if (tun && help) {
      const port = $('#s-dns-port');
      const sync = () => {
        if (tun.checked && !tunSupported) {
          // 勾了但这台机器起不了 TUN：别按"DNS 已经跟着 TUN 走"来哄人。
          help.textContent = 'TUN 起不来，DNS 只在本机端口上服务；这一项留空就表示不对外提供 DNS。';
          if (port) port.placeholder = '端口';
        } else if (tun.checked) {
          help.textContent = 'TUN 会自己接管系统解析，这一项填不填都不影响整机解析；想让别的设备也用，才需要填 53。';
          if (port) port.placeholder = '端口';
        } else {
          help.textContent = '给局域网设备当 DNS 用时填 53；留空表示不对外提供 DNS。';
          if (port) port.placeholder = '端口';
        }
      };
      tun.onchange = sync;
      sync();
    }
    // 服务分流：全选 / 全不选与已选计数。
    const svcChecks = Array.from(document.querySelectorAll('#s-svc-list .svc-check'));
    if (svcChecks.length) {
      const syncSvcCount = () => {
        const lbl = $('#s-svc-count');
        if (lbl) lbl.textContent = `预置服务（已选 ${svcChecks.filter((c) => c.checked).length} / ${svcChecks.length}）`;
      };
      svcChecks.forEach((c) => c.addEventListener('change', syncSvcCount));
      const all = $('#s-svc-all');
      if (all) all.onclick = () => { svcChecks.forEach((c) => { c.checked = true; }); syncSvcCount(); };
      const none = $('#s-svc-none');
      if (none) none.onclick = () => { svcChecks.forEach((c) => { c.checked = false; }); syncSvcCount(); };
      syncSvcCount();
    }
  };

  $('#setup-prev').onclick = () => {
    readForm();
    if (setupStep > 1) { setupStep--; paint(); }
  };

  // 端口预检的展示：错误挂到对应输入框下面，改动了就自动清掉，
  // 不用再点一次"下一步"才知道自己改对了没有。
  const clearPortErrors = () => {
    document.querySelectorAll('#setup-card .field-err').forEach((e) => e.remove());
    document.querySelectorAll('#setup-card input.bad').forEach((i) => i.classList.remove('bad'));
  };
  const showPortErrors = (res) => {
    let first = null;
    for (const [key, sel] of [['mixed', '#s-mixed-port'], ['api', '#s-api-port']]) {
      const r = res && res[key];
      const input = $(sel);
      if (!r || r.ok || !input) continue;
      input.classList.add('bad');
      const f = input.closest('.field');
      if (f) {
        const d = document.createElement('div');
        d.className = 'help field-err';
        d.textContent = r.error;
        f.appendChild(d);
      }
      if (!first) first = input;
    }
    if (first) { first.focus(); first.select(); }
  };
  // 输入框是每次 paint() 重建的，所以用事件委托而不是逐个绑定。
  const card = $('#setup-card');
  if (card) {
    card.addEventListener('input', (ev) => {
      const el = ev.target;
      if (!el || !el.id || !/^s-(mixed|api)-port$/.test(el.id)) return;
      el.classList.remove('bad');
      const f = el.closest('.field');
      const e = f && f.querySelector('.field-err');
      if (e) e.remove();
    });
  }

  $('#setup-next').onclick = async () => {
    readForm();
    const btn0 = $('#setup-next');
    if (setupStep < 5) {
      // 第 1 步就把端口查掉：填完四页才说"端口用不了"、还得一路退回第一步改，
      // 是最容易让人放弃的体验。这里只试绑一下，不留占用。
      if (setupStep === 1) {
        clearPortErrors();
        btn0.disabled = true;
        btn0.textContent = '检查中…';
        try {
          const r = await fetch('/api/setup/portcheck', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
              mixed_port: draft.mixed_port, mixed_lan: draft.mixed_lan,
              api_port: draft.api_port, api_lan: draft.api_lan,
            }),
          });
          const d = await r.json().catch(() => ({}));
          if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
          if (!d.ok) { showPortErrors(d); return; }
        } catch (e) {
          toast(e.message, true);
          return;
        } finally {
          btn0.disabled = false;
          btn0.textContent = '下一步';
        }
      }
      setupStep++;
      paint();
      return;
    }
    const btn = $('#setup-next');
    btn.disabled = true;
    btn.textContent = '保存中…';
    try {
      const res = await fetch('/api/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          mixed_port: draft.mixed_port,
          mixed_lan: draft.mixed_lan,
          api_port: draft.api_port,
          api_lan: draft.api_lan,
          token: draft.token,
          dns_servers: draft.dns.split(/[\n,]/).map((s) => s.trim()).filter(Boolean),
          dns_port: draft.dns_port,
          dns_lan: draft.dns_lan,
          tun: draft.tun,
          log_level: draft.level,
          log_access: draft.access,
          log_console: draft.console,
          github_mirror: draft.mirror,
          builtin_nodes: draft.builtin,
          sub_urls: draft.subs.split('\n').map((s) => s.trim()).filter(Boolean),
          manual: draft.manual,
          // 只有后端确实给出了服务列表才传，避免老接口下传空数组把出厂目标全删光。
          ...(setupServiceList.length ? { targets: draft.targets } : {}),
        }),
      }).then(async (r) => {
        const d = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
        return d;
      });
      // 刚设的 token 直接记住；换端口时同源存储不共享，跳转地址里再带一份（#t=）。
      state.token = draft.token;
      if (draft.token) localStorage.setItem('seno_token', draft.token);
      else localStorage.removeItem('seno_token');
      // 面板端口换了：后端已经把新端口占上并在回进度了，直接跳过去等，
      // 别留在老地址上跨源轮询——那个端口马上就不存在了。
      if (res && res.url) {
        const tk = String(draft.token || '').trim();
        location.replace(res.url + (tk ? '#t=' + encodeURIComponent(tk) : '#/overview'));
        return;
      }
      setupBooting(draft);
    } catch (e) {
      toast(e.message, true);
      btn.disabled = false;
      btn.textContent = '保存并启动';
    }
  };

  paint();
  setPoll(null, 0);
  void st;
}

// 引导写盘后的等待页。
//
// 原先这里轮询"当前地址"的 /api/setup/state，次数一过就报"没等到服务就绪"。
// 但引导端口和面板端口一旦不同，旧地址在服务重启后就不存在了，怎么等都不会有回音，
// 用户只能自己回去抄新地址。现在三件事一起做：
//   1. 直接朝"新地址"问进度，跨源也读得到（服务端对 /api/setup/state 放了 CORS）；
//   2. 把服务端真实的启动阶段画出来，卡在哪一步一眼看见；
//   3. 就绪后自动跳过去，Token 用 #t= 带过去，免得新端口上又弹一次输入框。
function setupBooting(draft) {
  // 从新端口冷加载进来的情况也一样：隐藏侧栏菜单，整页只放进度。
  document.body.classList.add('setup');
  const navEl = $('#nav');
  if (navEl) navEl.innerHTML = '';
  const port = String((draft && draft.api_port) || '').trim();
  const host = location.hostname || '127.0.0.1';
  const target = port ? 'http://' + host + ':' + port : location.origin;
  const tok = String((draft && draft.token) || '').trim();
  // 端口没变时是本页同源：只改 hash 不会重新加载，SPA 会一直停在等待页，
  // 所以同源走 reload；跨端口才用 #t= 把 Token 交给新来源。
  const sameOrigin = target === location.origin;
  const url = sameOrigin
    ? location.origin + '/#/overview'
    : target + '/' + (tok ? '#t=' + encodeURIComponent(tok) : '#/overview');
  const t0 = Date.now();
  const secs = () => Math.max(0, Math.round((Date.now() - t0) / 1000));
  // 引导最后一步的「Token 已记住」提示会挂在页面底部，进启动页就收掉。
  clearTimeout(toastTimer);
  const tEl = $('#toast');
  if (tEl) tEl.className = 'toast';

  main().innerHTML = `
    <div class="setup-wrap">
      <div class="setup-head">
        <span class="setup-logo">${logoSVG('setup')}</span>
        <h1>正在启动</h1>
        <div class="muted">配置已写入，Seno 正在启动代理、拉取节点并跑完首轮探测。走到「就绪」会自动跳转，不用手动刷新。</div>
      </div>
      <div class="card boot-card">
        <div class="boot-bar"><i id="boot-bar-fill"></i></div>
        <div class="boot-count" id="boot-count">0/9 步</div>
        <ol class="boot-steps" id="boot-steps"></ol>
        <div class="boot-foot" id="boot-foot">已等待 0 秒 · 正在连接 <span class="mono">${esc(target)}</span></div>
      </div>
    </div>`;

  let stop = false;
  const foot = (html) => { const el = $('#boot-foot'); if (el) el.innerHTML = html; };
  const fmtDur = (ms) => {
    const s = Math.round(ms / 1000);
    return s < 60 ? s + ' 秒' : Math.floor(s / 60) + ' 分 ' + (s % 60) + ' 秒';
  };
  // 进行中的行右边走"已用 12 秒"，结束的行走耗时：光有个转圈看不出是刚起步还是卡死了。
  const rightOf = (s) => {
    if (s.state === 'run') return s.elapsed_ms ? '已用 ' + fmtDur(s.elapsed_ms) : '';
    if (s.state === 'pending') return '';
    // skip = 这一步这次不需要做（引导已校验、geo 已就绪）。明确写"跳过"，
    // 否则灰点跟 pending 长得一样，看着像一直没通过。
    if (s.state === 'skip') return '跳过';
    return s.ms ? (s.ms < 1000 ? s.ms + ' ms' : fmtDur(s.ms)) : '';
  };
  const paintSteps = (snap) => {
    const box = $('#boot-steps');
    if (!box || !snap || !snap.steps) return;
    box.innerHTML = snap.steps.map((s) => `<li class="boot-step ${esc(s.state)}">
        <i class="dot"></i>
        <span class="boot-label">${esc(s.label)}</span>
        <span class="boot-detail">${esc(s.detail || '')}</span>
        <span class="boot-ms">${esc(rightOf(s))}</span>
      </li>`).join('');
    const total = snap.steps.length || 1;
    const done = snap.steps.filter((s) => ['ok', 'warn', 'skip'].includes(s.state)).length;
    const fill = $('#boot-bar-fill');
    if (fill) fill.style.width = Math.round((done / total) * 100) + '%';
    const cnt = $('#boot-count');
    if (cnt) cnt.textContent = done + '/' + total + ' 步';
    // 底部直接点名现在卡在哪一行：比"服务已响应，正在完成最后的启动"有用得多。
    const cur = snap.steps.find((s) => s.state === 'run');
    if (cur) {
      // 这一行已经在上面显示探测进度和已用秒数了，底部只点名"卡在哪一步"，不重复细节。
      foot(`已等待 ${secs()} 秒 · 正在等「${esc(cur.label)}」跑完`);
    }
  };

  let fails = 0; // 连续连不上的次数：用来区分"刚开始起"和"根本没起来"
  let hinted = false; // 90 秒的"怎么还没好"只提示一次，别一直刷屏

  const tick = async () => {
    if (stop) return;
    let snap = null;
    try {
      const r = await fetch(target + '/api/setup/state', { cache: 'no-store' });
      if (!r.ok) throw new Error('HTTP ' + r.status);
      const d = await r.json();
      snap = d.boot || null;
      if (snap) paintSteps(snap);
      if (snap && snap.failed) {
        stop = true;
        foot(`<span class="boot-bad">启动失败：${esc(snap.failed)}</span>`);
        return;
      }
      if (!d.needs_setup && snap && snap.ready) {
        stop = true;
        foot('已就绪，正在跳转…');
        if (sameOrigin) {
          try { if (tok) localStorage.setItem('seno_token', tok); } catch (_) {}
          location.replace(url);
          location.reload();
          return;
        }
        location.replace(url);
        return;
      }
      fails = 0;
      // 有进行中的行时底部已经由 paintSteps 写明在等哪一步，别再覆盖成一句空话。
      const running = snap && snap.steps ? snap.steps.find((s) => s.state === 'run') : null;
      if (!running) foot(`已等待 ${secs()} 秒 · 服务已响应，正在完成最后的启动`);
    } catch (_) {
      // 重启期间旧连接会被拒绝，这是正常的一段，不当错误报。
      // 但连不上超过几秒就得说实话：那多半是进程已经退了（端口被占最常见）。
      fails++;
      if (secs() < 3) {
        foot(`已等待 ${secs()} 秒 · 正在连接 <span class="mono">${esc(target)}</span>`);
      } else if (fails < 6) {
        foot(`已等待 ${secs()} 秒 · 服务还没起来，正在重试 <span class="mono">${esc(target)}</span>`);
      } else {
        foot(`已等待 ${secs()} 秒 · 连不上 <span class="mono">${esc(target)}</span>。`
          + '进程可能已经退出——端口被占用或配置有误都会这样，终端里有具体报错；改完再重新运行一次 seno。');
      }
    }
    // 90 秒是"怎么还没好"的提醒线，不是放弃线：首轮探测节点多时会跑一分多钟，
    // 这时候把人赶去一个还没数据的面板才是真的坑。提醒一次，继续等。
    if (!hinted && Date.now() - t0 > 90000) {
      hinted = true;
      foot(`已等待 ${secs()} 秒，还在跑首轮探测。节点多的时候这一步要一两分钟，`
        + `页面会一直盯着，就绪自动跳转；也可以直接打开 <a href="${esc(url)}">${esc(target)}</a> 先看别的。`);
    }
    setTimeout(tick, 700);
  };
  tick();
}

/* ---------------- 环境诊断 ---------------- */

const DIAG_MARK = {
  ok: { cls: 'ok', text: '正常' },
  warn: { cls: 'warn', text: '提醒' },
  fail: { cls: 'bad', text: '问题' },
  skip: { text: '跳过' },
};

async function doctor() {
  // 环境 chip 的键是给机器看的，展示时换成中文标签。
  const ENV_LABEL = { go: 'Go 版本', os: '系统', time: '本机时间', host: '主机名', dns: '上游 DNS', tun: 'TUN' };
  main().innerHTML = `
    <div class="page-head">
      <div><h1>诊断</h1><div class="sub">配置能不能加载、这台机器撑不撑得住，一次看完。全部只读——唯一的写操作是在数据/日志目录建一个临时文件再删掉。</div></div>
      <div class="inline"><button class="ghost sm" id="diag-run">重新诊断</button></div>
    </div>
    <div class="page-stack">
      <div id="diag-sum"></div>
      <section class="card">
        <div class="card-head">
          <h3>配置文件</h3>
          <span class="faint small">启动时自动跑一遍，不通过就回滚到上一版</span>
        </div>
        <div id="diag-cfg" style="margin-top:10px"><span class="faint small">正在检查…</span></div>
      </section>
      <section class="card">
        <div class="card-head">
          <h3>运行环境</h3>
          <span class="faint small">权限、目录、内存、端口这些硬条件</span>
        </div>
        <div id="diag-env" style="margin-top:10px"><span class="faint small">正在自检…</span></div>
      </section>
    </div>`;

  const run = async () => {
    const sum = $('#diag-sum');
    const cfgBox = $('#diag-cfg');
    const envBox = $('#diag-env');
    sum.innerHTML = '';
    cfgBox.innerHTML = '<span class="faint small">正在检查…</span>';
    envBox.innerHTML = '<span class="faint small">正在自检…</span>';

    // 两份结论并行取：配置走 checks，环境走 doctor，互不依赖。
    const [crep, rep] = await Promise.all([
      api('/api/config/check').catch((e) => ({ error: e.message || String(e) })),
      api('/api/doctor').catch((e) => ({ error: e.message || String(e) })),
    ]);

    if (crep.error) {
      cfgBox.innerHTML = `<div class="banner bad" style="margin:0">检查失败：${esc(crep.error)}</div>`;
    } else {
      // 结论在页面顶部那条总状态上，卡里只给证据（文件 chips + 问题清单）。
      cfgBox.innerHTML = checkHTML(crep, false);
    }
    if (rep.error) {
      envBox.innerHTML = `<div class="banner bad" style="margin:0">诊断失败：${esc(rep.error)}</div>`;
    } else {
      const env = Object.entries(rep.env || {})
        .map(([k, v]) => `<span class="env-chip"><b>${esc(ENV_LABEL[k] || k)}</b>${esc(v)}</span>`).join('');
      // 「配置文件」这一项归上面的配置卡，环境卡只留机器侧的东西，不重复。
      const checks = (rep.checks || []).filter((c) => c.name !== '配置文件');
      const rows = checks.map((c) => {
        const m = DIAG_MARK[c.status] || DIAG_MARK.skip;
        return `<div class="diag-row ${esc(c.status)}">
          <span class="tag ${m.cls}">${m.text}</span>
          <span class="diag-name">${esc(c.name)}</span>
          <span class="diag-detail">${esc(c.detail)}${c.hint ? `<span class="diag-hint">→ ${esc(c.hint)}</span>` : ''}</span>
        </div>`;
      }).join('');
      envBox.innerHTML = `<div class="env-row">${env}</div><div class="diag-list">${rows}</div>`;
    }

    // 总状态：配置有错或环境有 fail 都是红；只有提醒是黄；都没有才绿。
    // 环境侧统计按过滤后的项算，否则会出现"1 项问题"但在列表里找不到对应行。
    const envChecks = rep.error ? [] : (rep.checks || []).filter((c) => c.name !== '配置文件');
    const cfgErr = !crep.error && !crep.ok;
    const envFailN = envChecks.filter((c) => c.status === 'fail').length;
    const envWarnN = envChecks.filter((c) => c.status === 'warn').length;
    const cfgWarn = !crep.error && crep.ok && (crep.issues || []).length > 0;
    // 配置都起不来时，环境的结论没有意义，不再并列报出来。
    if (cfgErr) {
      sum.innerHTML = '<div class="banner bad" style="margin:0">配置有错误，进程起不来</div>';
    } else if (envFailN > 0) {
      sum.innerHTML = `<div class="banner bad" style="margin:0">环境 ${envFailN} 项问题</div>`;
    } else if (cfgWarn || envWarnN > 0) {
      const parts = [cfgWarn ? '配置提醒' : '', envWarnN > 0 ? `环境 ${envWarnN} 项提醒` : ''].filter(Boolean);
      sum.innerHTML = `<div class="banner" style="margin:0">能起来，但有${parts.join(' / ')}</div>`;
    } else {
      sum.innerHTML = '<div class="banner ok" style="margin:0">配置与环境全部正常</div>';
    }
  };

  $('#diag-run').onclick = run;
  await run();
  setPoll(null, 0);
}

/* ---------------- 顶部告警横幅 ---------------- */

// 横幅挂在 #main 的最前面，但每个页面渲染时都会整块重写 main.innerHTML，
// 所以用 MutationObserver 兜住"被冲掉"的情况：一旦不是第一个子节点就重新插回去。
let alertList = [];
const alertDismissed = new Set();

const alertKey = (a) => a.level + '|' + a.title;

function ensureAlertStack() {
  const m = $('#main');
  if (!m) return null;
  let box = $('#alert-stack');
  if (!box) {
    box = document.createElement('div');
    box.id = 'alert-stack';
  }
  if (m.firstElementChild !== box) m.prepend(box);
  return box;
}

function paintAlerts() {
  const box = ensureAlertStack();
  if (!box) return;
  const list = alertList.filter((a) => !alertDismissed.has(alertKey(a)));
  if (!list.length) {
    box.innerHTML = '';
    return;
  }
  box.innerHTML = list.map((a) => `
    <div class="alert-bar ${a.level === 'bad' ? 'bad' : 'warn'}">
      <span class="alert-title">${esc(a.title)}</span>
      ${a.detail ? `<span class="alert-detail">${esc(a.detail)}</span>` : ''}
      <button class="alert-x" type="button" data-k="${esc(alertKey(a))}" title="本次会话不再提示">×</button>
    </div>`).join('');
  box.querySelectorAll('.alert-x').forEach((b) => {
    b.onclick = () => {
      alertDismissed.add(b.dataset.k);
      paintAlerts();
    };
  });
}

async function loadAlerts() {
  try {
    const r = await api('/api/alerts');
    alertList = r.alerts || [];
  } catch (_) {
    // 取不到就当作没有告警：横幅本身不该因为一次请求失败而报错。
    alertList = [];
  }
  paintAlerts();
}

/* ---------------- 流量统计 ---------------- */

// 按节点 / 目标 / 域名看日、周、月消耗。数据来自 traffic_daily 的日聚合，
// 连接一结束就把字节数累加进去，所以这里只有"天"这一种粒度。
async function usage() {
  let cur = 'day';
  let tab = 'nodes';

  main().innerHTML = `
    <div class="page-head">
      <div><h1>流量统计</h1><div class="sub" id="usage-sub">读取中…</div></div>
      <div class="inline">
        <div class="tabs" id="usage-range" style="margin:0">
          <button class="tab on" data-range="day">今天</button>
          <button class="tab" data-range="week">近 7 天</button>
          <button class="tab" data-range="month">近 30 天</button>
        </div>
        <button class="ghost sm" id="usage-refresh">刷新</button>
      </div>
    </div>
    <div id="usage-body"><div class="empty">读取中…</div></div>`;

  const paint = (d) => {
    const body = $('#usage-body');
    if (!body) return;
    const sub = $('#usage-sub');
    if (sub) {
      sub.textContent = d.total > 0
        ? `${d.since}${d.days > 1 ? ' ~ ' + d.until : ''} · ${d.days} 天合计 ${fmtBytes(d.total)}`
        : `${d.since} 起没有流量记录；只会统计真实走代理/直连的连接，探测流量不计入`;
    }
    const max = Math.max(1, ...d.daily.map((x) => x.total));
    const bars = d.daily.map((x) => {
      const upH = (x.up / max) * 100;
      const dnH = (x.down / max) * 100;
      const label = d.days > 14 ? x.day.slice(8) : x.day.slice(5);
      return `<div class="ubar" title="${x.day} · 下行 ${fmtBytes(x.down)} / 上行 ${fmtBytes(x.up)}">
        <div class="ubar-col">
          <i class="up" style="height:${upH.toFixed(1)}%"></i>
          <i class="down" style="height:${dnH.toFixed(1)}%"></i>
        </div>
        <span class="ubar-label">${esc(label)}</span>
      </div>`;
    }).join('');

    const list = tab === 'nodes' ? d.nodes : tab === 'targets' ? d.targets : d.hosts;
    // 占比条以榜上最大的一条为满格：按总量算的话前几名都只有 20% 出头，
    // 一列小方块看不出差距。
    const peak = Math.max(1, ...(list || []).map((r) => r.total));
    const firstCol = tab === 'nodes' ? '节点' : tab === 'targets' ? '目标' : '域名';
    const rows = (list || []).map((r) => `
      <tr>
        <td class="mono" style="max-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(r.key)}">${esc(r.key)}</td>
        <td class="num">${fmtBytes(r.down)}</td>
        <td class="num">${fmtBytes(r.up)}</td>
        <td class="num"><b>${fmtBytes(r.total)}</b></td>
        <td class="share"><span style="width:${(r.total / peak * 100).toFixed(1)}%"></span></td>
      </tr>`).join('');

    body.innerHTML = `
      <div class="grid" style="grid-template-columns:repeat(auto-fit,minmax(170px,1fr))">
        <div class="card stat"><div class="stat-k">合计</div><div class="stat-v">${fmtBytes(d.total)}</div></div>
        <div class="card stat"><div class="stat-k">下行</div><div class="stat-v">${fmtBytes(d.down)}</div></div>
        <div class="card stat"><div class="stat-k">上行</div><div class="stat-v">${fmtBytes(d.up)}</div></div>
        ${d.days > 1 ? `<div class="card stat"><div class="stat-k">日均（${d.days} 天）</div><div class="stat-v">${fmtBytes(d.total / d.days)}</div></div>` : ''}
      </div>
      <div class="card" style="margin-top:14px">
        <div class="card-head" style="margin-bottom:10px">
          <div class="sub">按天汇总</div>
          ${d.daily.length > 1 ? '<div class="legend"><i class="down"></i>下行<i class="up"></i>上行</div>' : ''}
        </div>
        ${d.daily.length > 1
          ? `<div class="ubars">${bars}</div>`
          // 只有一天数据时画柱状图等于画一个孤零零的方块，给一行数字更清楚。
          : `<div class="hint">${esc(d.since)} 累计 ${fmtBytes(d.total)}（下行 ${fmtBytes(d.down)} / 上行 ${fmtBytes(d.up)}）· 到第二天才有对比</div>`}
      </div>
      <div class="tabs" id="usage-tab" style="margin-top:14px">
        <button class="tab ${tab === 'nodes' ? 'on' : ''}" data-tab="nodes">按节点 <b>${d.nodes.length}</b></button>
        <button class="tab ${tab === 'targets' ? 'on' : ''}" data-tab="targets">按目标 <b>${d.targets.length}</b></button>
        <button class="tab ${tab === 'hosts' ? 'on' : ''}" data-tab="hosts">按域名 <b>${d.hosts.length}</b></button>
      </div>
      ${list && list.length ? `
      <div class="table-wrap"><table class="usage-table">
        <colgroup><col><col style="width:110px"><col style="width:110px"><col style="width:110px"><col style="width:120px"></colgroup>
        <thead><tr><th>${firstCol}</th><th>下行</th><th>上行</th><th>合计</th><th>占比</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div>` : '<div class="empty">这段时间没有可归属的流量。</div>'}`;

    $('#usage-tab').querySelectorAll('.tab').forEach((b) => {
      b.onclick = () => { tab = b.dataset.tab; paint(d); };
    });
    $('#usage-tab').querySelectorAll('.tab').forEach((b) => b.classList.toggle('on', b.dataset.tab === tab));
  };

  const load = async () => {
    try {
      const d = await api('/api/usage?range=' + encodeURIComponent(cur));
      paint(d);
    } catch (e) {
      main().innerHTML = `<div class="banner">${esc(e.message)}</div>`;
    }
  };

  $('#usage-range').querySelectorAll('.tab').forEach((b) => {
    b.onclick = () => {
      cur = b.dataset.range;
      $('#usage-range').querySelectorAll('.tab').forEach((x) => x.classList.toggle('on', x.dataset.range === cur));
      load();
    };
  });
  $('#usage-refresh').onclick = () => load();
  await load();
}

/* 品牌区那个图标是"核心连没连上"的状态，不是装饰：
 *   连接图标（绿）= 正在跑；连接图标（黄）= 起来了但首轮探测没跑完；
 *   断开图标（红）= 连不上核心；断开图标（灰）= 还不知道。
 * 图标用 sprite 里自绘的 link / link-off，不用 emoji 或 Unicode 字符。
 * 以前它只在概览页的 load() 里更新，别的页面刷新后永远是灰的，
 * 看着像"没意义"。现在由 shell 自己轮询，任何页面都一致。 */
function paintHealth(st) {
  const box = $('#health-dot');
  const bv = $('#brand-ver');
  if (bv) bv.textContent = (st && st.version) || '';
  if (!box) return;
  const set = (cls, name, title) => {
    box.className = 'brand-health ' + cls;
    box.title = title;
    box.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><use href="#i-${name}"></use></svg>`;
  };
  if (!st) {
    set('bad', 'link-off', '连不上核心：面板还活着，但核心没响应');
    return;
  }
  if (st.warming) {
    set('warn', 'link', '已连接，但还在预热：首轮探测没跑完，现在还不能正常转发');
    return;
  }
  set('ok', 'link', `已连接${st.uptime_sec ? '（已运行 ' + fmtDur(st.uptime_sec) + '）' : ''}`);
}

let healthTimer = 0;
function startHealth() {
  const tick = async () => {
    try {
      paintHealth(await api('/api/status'));
    } catch (e) {
      // 没授权和"核心挂了"是两件事：前者是灰的断开图标 + 说明，别报成红的。
      if (/Token|授权|401|403/.test(String(e && e.message))) {
        const box = $('#health-dot');
        if (box) {
          box.className = 'brand-health';
          box.title = '需要 API Token 才能读到核心状态';
          box.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><use href="#i-link-off"></use></svg>';
        }
        return;
      }
      paintHealth(null);
    }
  };
  tick();
  clearInterval(healthTimer);
  healthTimer = setInterval(tick, 8000);
}

/* ---------------- 路由 ---------------- */

const views = { overview, nodes, conns, usage, rules, targets, logs, settings, doctor };

function route() {
  if (document.body.classList.contains('setup')) return;
  const id = (location.hash.replace(/^#\/?/, '') || 'overview').split('?')[0];
  state.view = id;
  $('#nav').innerHTML = NAV.map((n) => `
    <a href="#/${n.id}" class="${n.id === id ? 'active' : ''}">
      ${ico(n.icon)}<span>${n.name}</span>
    </a>`).join('');
  clearInterval(pollTimer);
  pollFn = null;
  const fn = views[id] || overview;
  Promise.resolve(fn()).catch((e) => {
    if (e.message.includes('Token')) {
      main().innerHTML = '<div class="banner">这台设备还没拿到授权，先在弹窗里填入 API Token。</div>';
      openTokenModal();
      return;
    }
    main().innerHTML = `<div class="banner">加载失败：${esc(e.message)}</div>`;
  });
}

window.__refresh = refresh;
window.addEventListener('hashchange', route);

async function boot() {
  bindToken();
  bindEyes();
  const lg = $('#brand-logo');
  if (lg) lg.innerHTML = LOGO_SVG;
  try {
    const st = await fetch('/api/setup/state').then(async (r) => (r.ok ? r.json() : { needs_setup: false }));
    if (st.needs_setup) {
      // 配置已经写了、只是还没起完（面板端口换过时新地址上看到的就是这个）：
      // 继续显示"正在启动"，别再弹一遍引导表单。
      if (st.booting) { setupBooting({ api_port: location.port, token: state.token }); return; }
      setupView(st);
      return;
    }
  } catch (_) { /* 忽略：老版本没有 setup 端点 */ }
  document.body.classList.remove('setup');
  if (!location.hash) location.hash = '#/overview';
  // 页面内容每轮渲染都会重写 #main，横幅靠观察者把自己插回去。
  const mn = $('#main');
  if (mn) {
    new MutationObserver(() => {
      if (mn.firstElementChild !== document.getElementById('alert-stack')) paintAlerts();
    }).observe(mn, { childList: true });
  }
  loadAlerts();
  setInterval(loadAlerts, 15000);
  await loadAuth();
  // 没拿到授权就先让用户填一次，别等每个接口各自弹一遍。
  if (authInfo && (authInfo.blocked || authInfo.need_token)) openTokenModal();
  startHealth();
  route();
}

boot();
