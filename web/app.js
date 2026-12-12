'use strict';
/* LiteV frontend — vanilla JS, no framework. Talks only to the local Go
   backend on the same origin. */

const $ = (s, r) => (r || document).querySelector(s);
const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));

/* Android 壳加载时带 ?platform=android。平台能力只认这个明确标记，
   不按窗口宽度猜：桌面把窗口缩窄时，摸鱼模式等桌面功能保持原样。
   手机版不做摸鱼模式——开发模式解锁和设置面板在 Android 上都关闭。 */
const IS_ANDROID = new URLSearchParams(window.location.search).get('platform') === 'android';
if (IS_ANDROID) document.body.classList.add('platform-android');

/* 主题预设（Kazumi 式）：每个预设只给一个主色，整窗的底色、面板、
   输入框都由 CSS 用 color-mix 从主色派生（见 style.css），所以换主题
   是整个窗口换肤，不只是按钮变色；自定义颜色走同一套派生。 */
const THEMES = {
  violet: '#7c6cf0', blue: '#4f8ff7', teal: '#2bb3a3',
  rose: '#ef6a8a', orange: '#f08c3a', green: '#58b368',
  plum: '#b45fd0', amber: '#dfa02e',
};
const THEME_NAMES = {
  violet: '紫罗兰', blue: '海蓝', teal: '青绿', green: '草绿',
  rose: '玫瑰粉', orange: '活力橙', plum: '梅子紫', amber: '琥珀金',
};

let settings = null;
let storeData = null;
let currentDetail = null;   // {src, detail}
let playCtx = null;         // {src, detail, line, ep}
let hls = null;
let browseState = { src: '', t: '', pg: 1, pagecount: 1 };

async function api(path, opts) {
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || ('请求失败 ' + res.status));
  return data;
}
function apiPost(path, body) {
  return api(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
  });
}
function toast(msg) {
  const t = $('#toast');
  t.textContent = msg;
  t.classList.remove('hidden');
  clearTimeout(t._h);
  t._h = setTimeout(() => t.classList.add('hidden'), 2600);
}
function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}
function proxyURL(u) { return '/proxy?url=' + encodeURIComponent(u); }
function proxyURLRef(u, referer) {
  return '/proxy?url=' + encodeURIComponent(u) + '&referer=' + encodeURIComponent(referer);
}
function posterURL(pic) {
  if (!pic) return '';
  if (pic.startsWith('http://') || pic.startsWith('https://')) return proxyURL(pic);
  return pic;
}

/* ---------- theme / settings ---------- */
/* 关怀模式三档：轻度 / 中度 / 重度。档位名给左边栏爱心的悬停说明和
   设置页分段选择器用；每档的说明文字随档位变。未知档位一律按轻度
   （后端也会兜底，这里是前端的双保险）：模式第一次打开先落在轻度，
   觉得不够再往上调。 */
const CARE_LEVEL_NAMES = { light: '轻度', medium: '中度', heavy: '重度' };
const CARE_LEVEL_HINTS = {
  light: '字稍大一点，看着更轻松',
  medium: '字变大、按钮变大，看剧不费眼',
  heavy: '字最大、按钮最大，怎么点都点不偏',
};
function careLevel() {
  return CARE_LEVEL_NAMES[settings.careLevel] ? settings.careLevel : 'light';
}
function applySettings() {
  if (!settings) return;
  const color = settings.themeColor === 'custom'
    ? (settings.customColor || THEMES.violet)
    : (THEMES[settings.themeColor] || THEMES.violet);
  document.documentElement.style.setProperty('--accent', color);
  document.documentElement.dataset.theme = settings.dark ? 'dark' : 'light';
  const lvl = careLevel();
  const root = document.documentElement;
  root.classList.toggle('care', !!settings.careMode);
  root.classList.toggle('care-light', !!settings.careMode && lvl === 'light');
  root.classList.toggle('care-medium', !!settings.careMode && lvl === 'medium');
  root.classList.toggle('care-heavy', !!settings.careMode && lvl === 'heavy');
  const careBtn = $('#careBtn');
  if (careBtn) {
    careBtn.setAttribute('aria-pressed', settings.careMode ? 'true' : 'false');
    careBtn.title = settings.careMode
      ? '关怀模式已开启（' + CARE_LEVEL_NAMES[lvl] + '）：字变大、按钮变大，看剧不费眼（点一下关闭）'
      : '关怀模式：让字和按钮变大，看剧不费眼（点一下开启）';
  }
  $$('#careLevels button').forEach(b => b.classList.toggle('active', b.dataset.level === lvl));
  const careHint = $('#careLevelHint');
  if (careHint) careHint.textContent = CARE_LEVEL_HINTS[lvl];
  document.body.classList.toggle('stealth', !IS_ANDROID && !!settings.stealthMode);
  syncFrameDark();
  syncStealth();
}
/* 窗口无边框之后（第 14 轮），DWM 手里只剩一件跟外观有关的事：窗口
   边框和任务栏缩略图边的深浅。把软件自己的深/浅选择报给宿主即可，
   不再有整套颜色探针。无绑定（无头调试）时静悄悄跳过。 */
function syncFrameDark() {
  if (typeof window.litevSetFrameDark !== 'function' || !settings) return;
  try { window.litevSetFrameDark(!!settings.dark); } catch { /* 边框深浅跟不上也没关系 */ }
}
window.addEventListener('load', syncFrameDark);
/* 摸鱼模式 (round 25)：把开关状态报给宿主，宿主据此注册/注销老板键
   全局热键——跟 syncFrameDark 同一个套路。无绑定时静悄悄跳过。 */
function syncStealth() {
  if (IS_ANDROID || typeof window.litevSetStealth !== 'function' || !settings) return;
  try { window.litevSetStealth(!!settings.stealthMode); } catch { /* 老板键跟不上也没关系 */ }
}
window.addEventListener('load', syncStealth);
async function saveSettings(patch) {
  if (IS_ANDROID) patch = Object.assign({}, patch, { devMode: false, stealthMode: false });
  settings = Object.assign({}, settings, patch);
  if (IS_ANDROID) { settings.devMode = false; settings.stealthMode = false; }
  applySettings();
  await apiPost('/api/settings', settings);
}

/* ---------- view switching ---------- */
function showView(name) {
  $$('.view').forEach(v => v.classList.add('hidden'));
  const el = $('#view-' + name);
  if (el) el.classList.remove('hidden');
  $$('#mainNav button').forEach(b => b.classList.toggle('active', b.dataset.nav === name));
  // 播放页把左边栏收成纯图标，给视频让地方；其他页恢复整行。
  $('#shell').classList.toggle('play-view', name === 'play');
  document.body.classList.toggle('view-play-active', name === 'play');
  if (name !== 'play') {
    stopPlayback();
    if (fsOn) setFullscreen(false); // 离开播放页就把全屏两层一起收了
  }
  $('#app').scrollTo(0, 0);
}
$$('#mainNav button').forEach(b => b.addEventListener('click', () => {
  const nav = b.dataset.nav;
  if (nav === 'browse') renderBrowseSources();
  if (nav === 'favorites') renderFavorites();
  if (nav === 'history') renderHistory();
  if (nav === 'sources') renderSourcesPage();
  showView(nav);
}));
$('#logoHome').addEventListener('click', () => { renderHome(); showView('home'); });
/* 开发模式解锁 (round 25)：连点 logo 7 次，仿安卓开发模式的套路。
   解锁前摸鱼模式在设置里根本不存在。点到第 4 次起给倒计时提示，
   免得用户以为在瞎点。关闭走设置里摸鱼面板的「关闭开发模式」
   （round 26 补的：解锁不再是单行道，关掉后连摸鱼一起收起）。 */
let logoClicks = 0, logoClickTimer = 0;
$('#logoHome').addEventListener('click', () => {
  if (IS_ANDROID || !settings) return;
  logoClicks++;
  clearTimeout(logoClickTimer);
  logoClickTimer = setTimeout(() => { logoClicks = 0; }, 2500);
  if (logoClicks < 7) {
    if (!settings.devMode && logoClicks >= 4) toast('再点 ' + (7 - logoClicks) + ' 次启用开发模式');
    return;
  }
  logoClicks = 0;
  if (settings.devMode) { toast('开发模式已经开着啦，关闭在设置 → 摸鱼模式面板里'); return; }
  saveSettings({ devMode: true })
    .then(() => { toast('开发模式已启用：设置里多了「摸鱼模式」'); renderSettingsPage(); })
    .catch(() => {});
});

/* ---------- cards ---------- */
// 默认订阅带来的源不露真名，界面上统一显示「默认源N」（N 按它在
// 默认源列表里的顺序）。只换显示，存的名字、地址、开关都不动；
// 自定义源和别的订阅带来的源照常显示原名。
function srcDisplayName(src) {
  if (!src) return '';
  const defaults = ((storeData && storeData.sources) || []).filter(s => s.subId === 'default-vod');
  const i = defaults.findIndex(s => s.url === src.url);
  return i >= 0 ? '默认源' + (i + 1) : (src.name || '');
}
function makeCard(item, src) {
  const card = document.createElement('div');
  card.className = 'card';
  const poster = document.createElement('div');
  poster.className = 'poster';
  const pic = posterURL(item.vod_pic);
  if (pic) poster.style.backgroundImage = `url("${pic}")`;
  else { poster.classList.add('noimg'); poster.textContent = item.vod_name || ''; }
  if (item.vod_remarks) {
    const rem = document.createElement('span');
    rem.className = 'rem';
    rem.textContent = item.vod_remarks;
    poster.appendChild(rem);
  }
  const name = document.createElement('div');
  name.className = 'name';
  name.textContent = item.vod_name || '';
  name.title = item.vod_name || '';
  const sub = document.createElement('div');
  sub.className = 'sub';
  sub.textContent = [item.type_name, item.vod_year, src ? srcDisplayName(src) : ''].filter(Boolean).join(' · ');
  card.append(poster, name, sub);
  card.addEventListener('click', () => openDetail(src, String(item.vod_id)));
  return card;
}

/* ---------- home ---------- */
// 首页展示二选一：hot 热门推荐 / none 不展示。
// 未知值一律按 hot（后端也会归一化，这里是前端双保险）。
function homeShowOf() {
  const v = settings && settings.homeShow;
  return v === 'none' ? v : 'hot';
}
/* ---------- 观看历史 (v1.0.6) ----------
   历史与续播的唯一数据源是后端 history.json（见后端 history.go）：
   这里只留一份内存镜像，渲染「继续观看」和历史页都从它派生。
   老版本存在 localStorage 里的续播记录在首次启动时一次性导入
   （loadHistory），之后 localStorage 不再参与。 */
let historyEntries = [];
function legacyResumeMap() {
  try { return JSON.parse(localStorage.getItem('litv_resume_v1') || '{}'); } catch { return {}; }
}
function resumeMap() {
  const map = {};
  historyEntries.forEach(e => {
    map[e.sourceUrl + '|' + e.vodId] = {
      src: e.sourceUrl, srcName: e.source, id: e.vodId, name: e.name, pic: e.pic,
      line: e.line, ep: e.ep, epName: e.epName, pos: e.pos, ts: (e.updatedAt || 0) * 1000,
    };
  });
  return map;
}
async function loadHistory() {
  try {
    const d = await api('/api/history');
    historyEntries = d.entries || [];
  } catch { historyEntries = []; }
  const legacy = legacyResumeMap();
  const keys = Object.keys(legacy);
  if (!keys.length) return;
  const entries = keys.map(k => {
    const e = legacy[k];
    return {
      sourceUrl: e.src, source: e.srcName, vodId: String(e.id),
      name: e.name, pic: e.pic, line: e.line || 0, ep: e.ep || 0,
      epName: e.epName || '', pos: e.pos || 0,
      updatedAt: Math.floor((e.ts || Date.now()) / 1000),
    };
  });
  try {
    const d = await apiPost('/api/history/import', { entries });
    historyEntries = d.entries || historyEntries;
    localStorage.removeItem('litv_resume_v1');
  } catch { /* 导入失败下次启动再试，localStorage 先留着别丢 */ }
}
function recordHistory(entry) {
  const key = entry.sourceUrl + '|' + entry.vodId;
  historyEntries = [entry]
    .concat(historyEntries.filter(e => (e.sourceUrl + '|' + e.vodId) !== key))
    .slice(0, 200);
  // keepalive: 关窗前最后一笔（beforeunload 里调）也尽量送达。
  fetch('/api/history/record', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(entry),
    keepalive: true,
  }).catch(() => {});
}
function renderHome() {
  // 继续观看
  const entries = Object.values(resumeMap()).sort((a, b) => b.ts - a.ts).slice(0, 12);
  const block = $('#continueBlock');
  if (entries.length) {
    block.classList.remove('hidden');
    const grid = $('#continueGrid');
    grid.innerHTML = '';
    entries.forEach(e => {
      const item = { vod_id: e.id, vod_name: e.name, vod_pic: e.pic, vod_remarks: e.epName || '' };
      // cloneNode 把 makeCard 自带的点击（不带续播落点）剥掉，只留
      // 下面这一个带 line/ep 的——两个都留着的话点一次会发两次
      // 详情请求（复盘里记过的老毛病）。
      const card = makeCard(item, { name: e.srcName, url: e.src }).cloneNode(true);
      card.querySelector('.sub').textContent = `看到 ${Math.floor(e.pos / 60)} 分钟 · ${srcDisplayName({ url: e.src, name: e.srcName })}`;
      card.addEventListener('click', () => openDetail({ name: e.srcName, url: e.src }, e.id, { line: e.line, ep: e.ep, pos: e.pos }));
      // 海报右上角 ✕：不想看/看完了直接关掉这条（与历史页同一个删除
      // 按钮、同一个接口——继续观看本就派生自历史，删了两边一起消失）。
      const del = document.createElement('button');
      del.className = 'hist-del';
      del.type = 'button';
      del.textContent = '✕';
      del.title = '关掉这条';
      del.setAttribute('aria-label', '关掉这条');
      del.addEventListener('click', async ev => {
        ev.stopPropagation();
        try {
          const d = await apiPost('/api/history/remove', { sourceUrl: e.src, vodId: e.id });
          historyEntries = d.entries || [];
          renderHome();
          renderHistory();
        } catch { toast('没关掉，再试一次吧'); }
      });
      card.querySelector('.poster').appendChild(del);
      grid.appendChild(card);
    });
  } else {
    block.classList.add('hidden');
  }
  renderHot();
}

/* ---------- 观看历史页 ---------- */
function renderHistory() {
  const grid = $('#historyGrid');
  grid.innerHTML = '';
  if (!historyEntries.length) {
    grid.innerHTML = '<div class="empty">还没有观看记录，看一集就会记在这里啦</div>';
    return;
  }
  historyEntries.forEach(e => {
    const item = { vod_id: e.vodId, vod_name: e.name, vod_pic: e.pic, vod_remarks: e.epName || '' };
    const card = makeCard(item, { name: e.source, url: e.sourceUrl }).cloneNode(true);
    const when = new Date((e.updatedAt || 0) * 1000);
    const hh = String(when.getHours()).padStart(2, '0');
    const mm = String(when.getMinutes()).padStart(2, '0');
    const whenText = (when.getMonth() + 1) + '月' + when.getDate() + '日 ' + hh + ':' + mm;
    card.querySelector('.sub').textContent =
      [e.epName, '看到 ' + Math.floor((e.pos || 0) / 60) + ' 分钟', srcDisplayName({ url: e.sourceUrl, name: e.source }), whenText]
        .filter(Boolean).join(' · ');
    card.addEventListener('click', () => openDetail({ name: e.source, url: e.sourceUrl }, e.vodId, { line: e.line, ep: e.ep, pos: e.pos }));
    const del = document.createElement('button');
    del.className = 'hist-del';
    del.type = 'button';
    del.textContent = '✕';
    del.title = '删掉这条记录';
    del.setAttribute('aria-label', '删掉这条记录');
    del.addEventListener('click', async ev => {
      ev.stopPropagation();
      try {
        const d = await apiPost('/api/history/remove', { sourceUrl: e.sourceUrl, vodId: e.vodId });
        historyEntries = d.entries || [];
        renderHistory();
        renderHome();
      } catch { toast('没删掉，再试一次吧'); }
    });
    card.querySelector('.poster').appendChild(del);
    grid.appendChild(card);
  });
}
let clearHistoryArmTimer = 0;
$('#clearHistoryBtn').addEventListener('click', async e => {
  const btn = e.currentTarget;
  if (btn.dataset.armed !== '1') {
    btn.dataset.armed = '1';
    btn.textContent = '再点一次确认清空';
    clearTimeout(clearHistoryArmTimer);
    clearHistoryArmTimer = setTimeout(() => {
      btn.dataset.armed = '';
      btn.textContent = '清空历史';
    }, 3000);
    return;
  }
  clearTimeout(clearHistoryArmTimer);
  btn.dataset.armed = '';
  btn.textContent = '清空历史';
  try {
    await apiPost('/api/history/clear', {});
    historyEntries = [];
    renderHistory();
    renderHome();
    toast('历史清干净啦');
  } catch { toast('没清掉，再试一次吧'); }
});

/* 热门推荐：豆瓣热门（电影 5 + 电视剧 5，最多 10 部），一个会话只拉一次。
   拉不到就安安静静地不显示这一块，首页保持干净，不留任何报错文字。 */
let hotPromise = null;
function loadHot() {
  if (!hotPromise) {
    hotPromise = api('/api/hot').then(d => d.items || []).catch(() => []);
  }
  return hotPromise;
}
function renderHot() {
  const block = $('#hotBlock');
  if (homeShowOf() !== 'hot') {
    block.classList.add('hidden');
    return;
  }
  loadHot().then(items => {
    if (!items.length) { block.classList.add('hidden'); return; }
    const grid = $('#hotGrid');
    grid.innerHTML = '';
    items.slice(0, 10).forEach(h => grid.appendChild(makeHotCard(h)));
    block.classList.remove('hidden');
  });
}
function makeHotCard(h) {
  const card = document.createElement('div');
  card.className = 'card';
  const poster = document.createElement('div');
  poster.className = 'poster';
  if (h.cover) {
    poster.style.backgroundImage = `url("${proxyURLRef(h.cover, 'https://movie.douban.com/')}")`;
  } else {
    poster.classList.add('noimg');
    poster.textContent = h.title || '';
  }
  if (h.rate) {
    const rem = document.createElement('span');
    rem.className = 'rem';
    rem.textContent = '★ ' + h.rate;
    poster.appendChild(rem);
  }
  const name = document.createElement('div');
  name.className = 'name';
  name.textContent = h.title || '';
  name.title = h.title || '';
  const sub = document.createElement('div');
  sub.className = 'sub';
  sub.textContent = '豆瓣热门';
  card.append(poster, name, sub);
  card.addEventListener('click', () => {
    $('#searchInput').value = h.title;
    doSearch(h.title);
  });
  return card;
}

/* ---------- search ---------- */
$('#searchForm').addEventListener('submit', ev => {
  ev.preventDefault();
  const kw = $('#searchInput').value.trim();
  if (!kw) { toast('先输个片名嘛'); return; }
  doSearch(kw);
});
async function doSearch(kw) {
  showView('search');
  $('#searchTitle').textContent = '搜「' + kw + '」';
  const box = $('#searchResults');
  box.innerHTML = '<div class="empty">正在挨个源问一遍…</div>';
  try {
    const data = await api('/api/search?wd=' + encodeURIComponent(kw));
    box.innerHTML = '';
    // 没出结果的源收成一条横向小条：一人一个短状态（无响应 / 暂无内容），
    // 不再一人占一整行，更不许把原始报错糊到页面上。
    const strip = document.createElement('div');
    strip.className = 'status-strip';
    const grid = document.createElement('div');
    grid.className = 'grid';
    // 后端已按相关性分档（1 完全一致 / 2 开头命中 / 3 包含 / 4 相近），
    // 这里把各源结果摊平后按档位稳定排序：精确命中永远排最前，
    // 同档保持源顺序，用户仍可自己挑源（不去重）。
    const flat = [];
    (data.groups || []).forEach(g => {
      if (g.status === 'fail') strip.appendChild(statusChip(srcDisplayName(g.source) + ' 无响应'));
      else if (g.status === 'empty') strip.appendChild(statusChip(srcDisplayName(g.source) + ' 暂无内容'));
      (g.items || []).forEach(it => flat.push({ it, source: g.source, seq: flat.length }));
    });
    flat.sort((a, b) => ((a.it.relevance || 4) - (b.it.relevance || 4)) || (a.seq - b.seq));
    flat.forEach(x => grid.appendChild(makeCard(x.it, x.source)));
    const any = flat.length > 0;
    if (strip.children.length) box.appendChild(strip);
    if (data.fallback && any) {
      const n = document.createElement('div');
      n.className = 'search-notice';
      n.textContent = '没找到名字对得上的，下面是各源返回的结果，可能用了别名';
      box.appendChild(n);
    }
    if (any) {
      box.appendChild(grid);
    } else {
      const e = document.createElement('div');
      e.className = 'empty';
      e.textContent = '全网都没翻到，换个名字试试？';
      box.appendChild(e);
    }
    refreshStoreCache();
  } catch (err) {
    box.innerHTML = '<div class="empty">搜索翻车了，待会儿再试试</div>';
  }
}
function statusChip(text) {
  const c = document.createElement('span');
  c.className = 'status-chip';
  c.textContent = text;
  return c;
}

/* ---------- browse ---------- */
function enabledVodSources() {
  return ((storeData && storeData.sources) || []).filter(s => s.kind === 'vod' && s.enabled);
}
function renderBrowseSources() {
  const sel = $('#browseSource');
  const prev = sel.value;
  sel.innerHTML = '';
  enabledVodSources().forEach(s => {
    const o = document.createElement('option');
    o.value = s.url; o.textContent = srcDisplayName(s);
    sel.appendChild(o);
  });
  if (prev && enabledVodSources().some(s => s.url === prev)) sel.value = prev;
  browseState.src = sel.value || '';
  if (browseState.src) loadCategories();
  else { $('#browseCats').innerHTML = ''; $('#browseGrid').innerHTML = '<div class="empty">还没有启用的点播源</div>'; }
}
$('#browseSource').addEventListener('change', e => {
  browseState = { src: e.target.value, t: '', pg: 1, pagecount: 1 };
  loadCategories();
});
async function loadCategories() {
  const cats = $('#browseCats');
  cats.innerHTML = '';
  try {
    const data = await api('/api/categories?src=' + encodeURIComponent(browseState.src));
    const all = [{ type_id: '', type_name: '全部' }].concat(data.categories || []);
    all.forEach(c => {
      const b = document.createElement('button');
      b.textContent = c.type_name;
      b.classList.toggle('active', String(c.type_id) === browseState.t);
      b.addEventListener('click', () => {
        browseState.t = String(c.type_id); browseState.pg = 1;
        $$('#browseCats button').forEach(x => x.classList.toggle('active', x === b));
        loadBrowse();
      });
      cats.appendChild(b);
    });
  } catch { /* 分类拉不到也能直接看全部 */ }
  loadBrowse();
}
async function loadBrowse() {
  const grid = $('#browseGrid');
  grid.innerHTML = '<div class="empty">正在翻…</div>';
  try {
    const src = enabledVodSources().find(s => s.url === browseState.src) || { name: '', url: browseState.src };
    const q = '/api/browse?src=' + encodeURIComponent(browseState.src) +
      '&t=' + encodeURIComponent(browseState.t) + '&pg=' + browseState.pg;
    const data = await api(q);
    browseState.pagecount = data.pagecount || 1;
    const items = data.items || [];
    grid.innerHTML = '';
    if (!items.length) grid.innerHTML = '<div class="empty">这一页是空的</div>';
    items.forEach(it => grid.appendChild(makeCard(it, src)));
    const pager = $('#browsePager');
    pager.innerHTML = '';
    const prev = document.createElement('button'); prev.className = 'mini-btn'; prev.textContent = '上一页';
    prev.disabled = browseState.pg <= 1;
    prev.onclick = () => { browseState.pg--; loadBrowse(); };
    const info = document.createElement('span');
    info.textContent = `第 ${data.page || browseState.pg} / ${browseState.pagecount} 页 · 共 ${data.total} 部`;
    const next = document.createElement('button'); next.className = 'mini-btn'; next.textContent = '下一页';
    next.disabled = browseState.pg >= browseState.pagecount;
    next.onclick = () => { browseState.pg++; loadBrowse(); };
    pager.append(prev, info, next);
  } catch (err) {
    grid.innerHTML = '<div class="empty">' + esc(err.message) + '</div>';
  }
}

/* ---------- detail ---------- */
/* 线路里的条目分三种：
   - 'single'：只有 1 个条目 —— 没有可选项，不渲染选择器（更不许把
     孤零零一个「HD」糊在标题上），详情页只给一个播放按钮；
   - 'quality'：≥2 个条目且名字全是清晰度标签 —— 它们是清晰度不是集数，
     按「清晰度」选择器渲染；
   - 'episodes'：正经集数（第01集 之类），照常渲染选集网格。 */
const QUALITY_NAMES = new Set([
  'HD', 'SD', '720P', '1080P', '2160P', '4K',
  '蓝光', '高清', '超清', '标清', '正片', '完整版',
]);
function isQualityName(name) {
  return QUALITY_NAMES.has(String(name == null ? '' : name).trim().toUpperCase());
}
function lineKind(line) {
  const eps = (line && line.episodes) || [];
  if (eps.length <= 1) return 'single';
  if (eps.every(e => isQualityName(e.name))) return 'quality';
  return 'episodes';
}
// 线路名只给人看的统一叫法：源站给的原始代码（hnyun、hnm3u8 之类）
// 用户看不懂，界面上一律按顺序显示「线路1 / 线路2 / …」；原始代码
// 只留在 chip 的 title 悬停提示里供排查。纯展示层替换——线路的
// 身份、顺序、切换与续播记录仍按原始数据走，不受影响。
function lineLabel(idx) { return '线路' + (idx + 1); }
// 只有正经集数名才值得拼进播放标题；清晰度标签和孤集都不拼。
function epDisplayName(detail, lineIdx, epIdx) {
  const line = (detail.lines || [])[lineIdx];
  if (!line || lineKind(line) !== 'episodes') return '';
  const ep = line.episodes[epIdx];
  return ep ? ep.name : '';
}

/* ---------- 线路探测 ----------
   CMS 的线路很不靠谱：一部片子的「线路1」经常是早就死掉的 CDN，
   能播的反而是后面某条。打开详情时并行探一遍每条线路的第一集
   （走后端 /api/probe，只探活、不下载内容），探完之后：
   - 活着的线路排前面，死掉的沉底、变灰、标「· 无响应」；
   - 还没开播时默认选第一条活着的线路（自动播放顶替、播放出错时
     的一键切换都用这个结论）；
   - 全部探不通时不折腾——保持原顺序，探测可能误杀，绝不拦播放。
   结论按 (源, 片子) 缓存，新鲜期 5 分钟，过期重探。线路的身份永远是原始
   下标：排序只影响显示顺序，切换与续播逻辑一律按原始下标走。 */
const probeCache = new Map(); // key -> {done, states: Map<lineIdx, bool>}
function probeKeyFor(src, detail) { return src.url + '|' + String(detail.vod_id); }
function probeEntryFor(src, detail) {
  if (!src || !detail) return null;
  return probeCache.get(probeKeyFor(src, detail)) || null;
}
function lineProbeState(src, detail, li) {
  const e = probeEntryFor(src, detail);
  if (!e || !e.done) return undefined;
  return e.states.get(li);
}
// 探测结论能不能拿来排序：探完、多条线路、且至少一条活着。
// 全军覆没时返回 false —— 保持原样，别把每条都标死吓唬人。
function probeVerdictUsable(src, detail) {
  const lines = (detail && detail.lines) || [];
  if (lines.length < 2) return false;
  const e = probeEntryFor(src, detail);
  if (!e || !e.done) return false;
  return lines.some((_, li) => e.states.get(li) === true);
}
// 显示顺序（原始下标数组）：活着的在前（组内保持原顺序），
// 死掉的沉底。结论不可用时就是原始顺序。
function lineDisplayOrder(src, detail) {
  const lines = (detail && detail.lines) || [];
  const idx = lines.map((_, li) => li);
  if (!probeVerdictUsable(src, detail)) return idx;
  const e = probeEntryFor(src, detail);
  return idx.filter(li => e.states.get(li) !== false)
    .concat(idx.filter(li => e.states.get(li) === false));
}
// 探死且应当沉底变灰的线路集合（结论不可用时为空集）。
function deadLineSet(src, detail) {
  const dead = new Set();
  if (!probeVerdictUsable(src, detail)) return dead;
  const e = probeEntryFor(src, detail);
  (detail.lines || []).forEach((_, li) => { if (e.states.get(li) === false) dead.add(li); });
  return dead;
}
// 第一条活着、且在 epIdx 处有条目的线路（可排除一条）；没有返回 null。
function firstOkLineWithEp(src, detail, epIdx, excludeIdx) {
  const e = probeEntryFor(src, detail);
  if (!e || !e.done) return null;
  for (const li of lineDisplayOrder(src, detail)) {
    if (li === excludeIdx) continue;
    if (e.states.get(li) === true && detail.lines[li].episodes.length > epIdx) return li;
  }
  return null;
}
const PROBE_TTL_MS = 5 * 60 * 1000;
function ensureProbes(src, detail) {
  if (!src || !detail || !(detail.lines || []).length) return;
  const key = probeKeyFor(src, detail);
  // 结论只新鲜 5 分钟（v1.0.6 修「探活结果不刷新」）：过期后重新
  // 探一遍——线路会恢复、也会新坏，一次结论用一整个会话不靠谱。
  // 正在探的（done=false）不打断。
  const existing = probeCache.get(key);
  if (existing && (!existing.done || Date.now() - existing.ts < PROBE_TTL_MS)) return;
  const entry = { done: false, ts: Date.now(), states: new Map() };
  probeCache.set(key, entry);
  const jobs = (detail.lines || []).map((line, li) => {
    const ep0 = line.episodes && line.episodes[0];
    if (!ep0 || !ep0.url) { entry.states.set(li, false); return Promise.resolve(); }
    return fetch('/api/probe?url=' + encodeURIComponent(ep0.url))
      .then(async r => {
        if (!r.ok) return false; // 探测接口都拒了的地址，播放多半也没戏
        const d = await r.json().catch(() => null);
        return d ? !!d.ok : true; // 接口自己抽风时不冤枉线路
      })
      .catch(() => true) // 连探测接口都连不上，更不能怪线路
      .then(ok => entry.states.set(li, ok));
  });
  Promise.all(jobs).then(() => {
    entry.done = true;
    onProbesDone(src, detail);
  });
}
// 探测落地后刷新还停在这部片子上的界面：详情页重排线路，
// 播放页只刷新 chip 顺序与样式——正在播的线路绝不在这里动。
function onProbesDone(src, detail) {
  if (!currentDetail || currentDetail.src !== src || currentDetail.detail !== detail) return;
  if (!$('#view-detail').classList.contains('hidden')) renderDetail();
  if (playCtx && playCtx.detail === detail && !$('#view-play').classList.contains('hidden')) renderPlaySide();
}

let detailAutoPlay = null;
async function openDetail(src, id, autoplay) {
  detailAutoPlay = autoplay || null;
  showView('detail');
  const body = $('#detailBody');
  body.innerHTML = '<div class="empty">正在拿详情…</div>';
  try {
    const detail = await api('/api/detail?src=' + encodeURIComponent(src.url) + '&id=' + encodeURIComponent(id));
    currentDetail = { src, detail };
    renderDetail();
    if (detailAutoPlay) {
      let { line, ep } = detailAutoPlay;
      const wantPos = detailAutoPlay.pos;
      detailAutoPlay = null;
      // 探测结论还在（同一会话里看过这部片子）：原定线路若已探死，
      // 默认播放就落到第一条活着且有同一集的线路上，别让用户对着
      // 死线路干等。没有缓存结论时按原样播，不自作主张。
      if (lineProbeState(src, detail, line) === false) {
        const alt = firstOkLineWithEp(src, detail, ep, line);
        if (alt != null) line = alt;
      }
      if (detail.lines[line] && detail.lines[line].episodes[ep]) {
        // 从历史/继续观看点进来的，把上次进度直接交给 startPlay
        // （pendingSeek 优先于一切落点逻辑）：startPlay 里按线路
        // 匹配续播记录的老路子，遇上探活换线就落空、进度丢失
        // （Si 首测实锤）。点名续播就该按点名的位置落座。
        if (wantPos > 5) pendingSeek = wantPos;
        startPlay(line, ep);
      }
    }
  } catch (err) {
    body.innerHTML = '<div class="empty">' + esc(err.message) + '</div>';
  }
}
$('#detailBack').addEventListener('click', () => showView('home'));
function renderDetail() {
  const { src, detail } = currentDetail;
  const body = $('#detailBody');
  body.innerHTML = '';
  const head = document.createElement('div');
  head.className = 'detail-head';
  const poster = document.createElement('div');
  poster.className = 'poster';
  const pic = posterURL(detail.vod_pic);
  if (pic) poster.style.backgroundImage = `url("${pic}")`;
  const meta = document.createElement('div');
  meta.className = 'detail-meta';
  const rows = [
    ['类型', [detail.type_name, detail.vod_year, detail.vod_area].filter(Boolean).join(' · ')],
    ['状态', detail.vod_remarks],
    ['主演', detail.vod_actor],
    ['导演', detail.vod_director],
    ['来源', srcDisplayName(src)],
  ].filter(r => r[1]);
  meta.innerHTML = `<h2 style="margin-top:0">${esc(detail.vod_name)}</h2>` +
    rows.map(r => `<p>${esc(r[0])}：<b>${esc(r[1])}</b></p>`).join('');
  const favBtn = document.createElement('button');
  favBtn.className = 'mini-btn';
  favBtn.textContent = '收藏';
  updateFavBtn(favBtn);
  favBtn.addEventListener('click', async () => {
    try {
      const res = await apiPost('/api/favorites/toggle', {
        sourceUrl: src.url, source: src.name, vodId: String(detail.vod_id),
        name: detail.vod_name, pic: detail.vod_pic, remarks: detail.vod_remarks,
      });
      toast(res.favorited ? '收藏好啦' : '取消收藏了');
      updateFavBtn(favBtn, res.favorited);
    } catch (e) { toast(e.message); }
  });
  meta.appendChild(favBtn);
  if (detail.vod_content) {
    const desc = document.createElement('div');
    desc.className = 'detail-desc';
    desc.textContent = detail.vod_content;
    meta.appendChild(desc);
  }
  head.append(poster, meta);
  body.appendChild(head);

  const multiLine = (detail.lines || []).length >= 2;
  // 探测结论可用时按「活着在前、死的沉底」排；否则原始顺序。
  // li 始终是原始下标——按钮点的还是原来那条线路。
  const order = lineDisplayOrder(src, detail);
  const dead = deadLineSet(src, detail);
  order.forEach(li => {
    const line = detail.lines[li];
    const kind = lineKind(line);
    const isDead = dead.has(li);
    const h = document.createElement('h3');
    h.style.marginTop = '20px';
    if (!multiLine) {
      // 只有一条线路：标题里不出现线路名（同播放页规则）。
      if (kind === 'quality') h.textContent = '清晰度';
      else if (kind === 'episodes') h.textContent = '选集（' + line.episodes.length + ' 集）';
      // 'single' 不需要标题，下面的播放按钮自己会说话
    }
    else if (kind === 'quality') { h.textContent = lineLabel(li) + ' · 清晰度'; h.title = line.from; }
    else if (kind === 'single') { h.textContent = lineLabel(li); h.title = line.from; }
    else { h.textContent = lineLabel(li) + '（' + line.episodes.length + ' 集）'; h.title = line.from; }
    // （上面三支的 title 是原始线路代码，仅作悬停提示供排查）
    if (isDead) {
      // 探死的线路：标题点明无响应并整体变灰，沉底由 order 负责。
      if (h.textContent) h.textContent += ' · 无响应';
      h.classList.add('line-dead');
    }
    if (h.textContent) body.appendChild(h);
    const grid = document.createElement('div');
    grid.className = 'ep-grid';
    if (kind === 'single') {
      // 没有可选项就不摆选择器，只留一个干干净净的播放按钮。
      const b = document.createElement('button');
      b.textContent = '▶ 播放';
      if (isDead) b.classList.add('dead');
      b.addEventListener('click', () => startPlay(li, 0));
      grid.appendChild(b);
    } else {
      line.episodes.forEach((ep, ei) => {
        const b = document.createElement('button');
        b.textContent = ep.name;
        if (isDead) b.classList.add('dead');
        b.addEventListener('click', () => startPlay(li, ei));
        grid.appendChild(b);
      });
    }
    body.appendChild(grid);
  });
  if (!detail.lines || !detail.lines.length) {
    const e = document.createElement('div');
    e.className = 'empty';
    e.textContent = '这个源没给播放地址，换个源试试吧';
    body.appendChild(e);
  }
  // 渲染完就并行探活；结论回来后 onProbesDone 会重排这里。
  ensureProbes(src, detail);
}
async function updateFavBtn(btn, known) {
  let fav = known;
  if (fav === undefined) {
    try {
      const data = await api('/api/favorites');
      fav = (data.favorites || []).some(f => f.sourceUrl === currentDetail.src.url && f.vodId === String(currentDetail.detail.vod_id));
    } catch { fav = false; }
  }
  btn.textContent = fav ? '已收藏 ♥' : '收藏';
}

/* ---------- player ---------- */
function resumeKey(src, id) { return src.url + '|' + id; }
function saveResume(pos) {
  if (!playCtx) return;
  const { src, detail, line, ep } = playCtx;
  recordHistory({
    sourceUrl: src.url, source: src.name, vodId: String(detail.vod_id),
    name: detail.vod_name, pic: detail.vod_pic,
    line, ep, epName: epDisplayName(detail, line, ep),
    pos: Math.floor(pos || 0), updatedAt: Math.floor(Date.now() / 1000),
  });
}
function stopPlayback() {
  const v = $('#video');
  if (playCtx) saveResume(v.currentTime);
  if (hls) { hls.destroy(); hls = null; }
  v.pause();
  v.removeAttribute('src');
  v.load();
}
/* 一次性进度传递：出错提示里点「换到线路N」时，把当前进度交给
   下一次 startPlay，落点后接着播。普通选集/切线不设它。 */
let pendingSeek = null;
/* 本次播放（同一部片子、同一集）里已经致命失败过的线路：自动换线
   时排除它们，免得在两条死线之间来回跳。换集/换片时在 startPlay
   里清空。 */
let deadLinesThisPlay = new Set();
/* 自动换线的一句话说明：startPlay 会重写 playMsg，先存这里，
   startPlay 落笔后盖回去。 */
let pendingPlayMsg = null;
// 自动换线的候选：优先探测确认活着的；探测还没结论（或没有活线）
// 时，顺显示顺序找一条本集没试过的——总比停在死线上强。
function autoSwitchCandidate() {
  if (!playCtx) return null;
  const { src, detail, ep, line } = playCtx;
  const ok = firstOkLineWithEp(src, detail, ep, line);
  if (ok != null && !deadLinesThisPlay.has(ok)) return ok;
  for (const li of lineDisplayOrder(src, detail)) {
    if (li === line || deadLinesThisPlay.has(li)) continue;
    if (detail.lines[li].episodes.length > ep) return li;
  }
  return null;
}
// 播放出致命错误时（v1.0.6 改自动换线）：先带着进度自动换到一条
// 没失败过的线路接着播；实在没线可换，才停下来报错（并保留原来
// 的一键切换按钮，指向探测确认活着的那条）。
function showPlayError(details) {
  const msg = $('#playMsg');
  if (!playCtx) {
    msg.textContent = '播放出了点问题（' + details + '），换个线路或集数试试';
    return;
  }
  deadLinesThisPlay.add(playCtx.line);
  const alt = autoSwitchCandidate();
  if (alt != null) {
    pendingPlayMsg = '这条线路播不了（' + details + '），已经自动换到' + lineLabel(alt) + ' 接着播';
    switchLineKeepPos(alt);
    return;
  }
  msg.textContent = '播放出了点问题（' + details + '），换个线路或集数试试';
  const manual = firstOkLineWithEp(playCtx.src, playCtx.detail, playCtx.ep, playCtx.line);
  if (manual == null) return;
  const b = document.createElement('button');
  b.className = 'mini-btn switch-line-btn';
  b.textContent = '换到' + lineLabel(manual);
  b.addEventListener('click', () => switchLineKeepPos(manual));
  msg.append(' ', b);
}
// 切到另一条线路的同一集，并把当前进度带过去接着播；
// 从没播起来过（进度为 0）时就按新线路的默认落点走。
function switchLineKeepPos(lineIdx) {
  if (!playCtx) return;
  const pos = $('#video').currentTime || 0;
  pendingSeek = pos > 0 ? pos : null;
  startPlay(lineIdx, playCtx.ep);
}
function startPlay(lineIdx, epIdx) {
  if (!currentDetail) return;
  const { src, detail } = currentDetail;
  const line = detail.lines[lineIdx];
  if (!line || !line.episodes[epIdx]) return;
  if (!playCtx || playCtx.detail !== detail || playCtx.ep !== epIdx) deadLinesThisPlay = new Set();
  playCtx = { src, detail, line: lineIdx, ep: epIdx };
  showView('play');
  const epName = epDisplayName(detail, lineIdx, epIdx);
  $('#playTitle').textContent = epName ? detail.vod_name + ' · ' + epName : detail.vod_name;
  $('#playMsg').textContent = lineLabel(lineIdx) + '（' + srcDisplayName(src) + '）';
  if (pendingPlayMsg) { $('#playMsg').textContent = pendingPlayMsg; pendingPlayMsg = null; }
  renderPlaySide();

  const v = $('#video');
  stopPlaybackKeepCtx();
  ensureProbes(src, detail);
  const saved = resumeMap()[resumeKey(src, String(detail.vod_id))];
  const url = proxyURL(line.episodes[epIdx].url);
  // 换线续播带来的进度优先于续播记录与片头跳过。
  const seek = pendingSeek;
  pendingSeek = null;
  const startAt = (seek != null && seek > 0)
    ? seek
    : (saved && saved.line === lineIdx && saved.ep === epIdx && saved.pos > 5)
      ? saved.pos
      : (settings.skipIntro || 0);

  if (window.Hls && Hls.isSupported()) {
    hls = new Hls({ maxBufferLength: 60 });
    hls.loadSource(url);
    hls.attachMedia(v);
    hls.on(Hls.Events.MANIFEST_PARSED, () => {
      if (startAt > 0) v.currentTime = startAt;
      v.play().catch(() => {});
    });
    hls.on(Hls.Events.ERROR, (ev, data) => {
      if (data.fatal) showPlayError(data.details);
    });
  } else if (v.canPlayType('application/vnd.apple.mpegurl')) {
    v.src = url;
    v.addEventListener('loadedmetadata', () => { if (startAt > 0) v.currentTime = startAt; }, { once: true });
    v.play().catch(() => {});
  } else {
    $('#playMsg').textContent = '这个浏览器不支持 HLS 播放';
  }
  v.playbackRate = settings.playRate || 1;
  $('#rateSel').value = String(settings.playRate || 1);
  $('#autoNextChk').checked = !!settings.autoNext;
  // 每集开始把键盘焦点放回正文（blur 掉当前焦点元素）：换集会重建
  // 侧栏按钮，焦点容易乱跑——粘在按钮上时空格会去"按按钮"，粘在
  // 「退出全屏」上甚至会退出全屏。注意不要钉到 video 上：浏览器会
  // 把焦点画进自带控件里，全屏按钮上常驻一个焦点框，看着像粘住
  // （Si 发现的）。焦点回正文时谁都不会被空格激活，空格 / 方向键
  // 全归捕获阶段的接管处理，不靠焦点。
  if (document.activeElement && document.activeElement !== document.body) {
    document.activeElement.blur();
  }
}
function stopPlaybackKeepCtx() {
  const v = $('#video');
  if (hls) { hls.destroy(); hls = null; }
  v.pause();
  v.removeAttribute('src');
  v.load();
}
function renderPlaySide() {
  const linesBox = $('#playLines');
  linesBox.innerHTML = '';
  // 只有一条线路时不摆线路切换（和孤集不显示「HD」一个道理：单个就
  // 安安静静，多了才给选择）。≥2 条才渲染切换 chip。
  const multiLine = playCtx.detail.lines.length >= 2;
  linesBox.classList.toggle('hidden', !multiLine);
  if (multiLine) {
    // 探测结论可用时活着的 chip 在前、死的沉底变灰；正在播的那条
    // 只是位置和样式变，绝不因为重排被换掉（li 仍是原始下标）。
    const dead = deadLineSet(playCtx.src, playCtx.detail);
    lineDisplayOrder(playCtx.src, playCtx.detail).forEach(li => {
      const line = playCtx.detail.lines[li];
      const b = document.createElement('button');
      b.textContent = lineLabel(li) + (dead.has(li) ? ' · 无响应' : '');
      b.title = line.from; // 原始线路代码只作悬停提示，供排查
      b.classList.toggle('active', li === playCtx.line);
      b.classList.toggle('dead', dead.has(li));
      b.addEventListener('click', () => startPlay(li, Math.min(playCtx.ep, line.episodes.length - 1)));
      linesBox.appendChild(b);
    });
  }
  const eps = $('#playEps');
  eps.innerHTML = '';
  const line = playCtx.detail.lines[playCtx.line];
  const kind = lineKind(line);
  // 侧栏只在真有东西可摆时出现：多线路有切换 chip、多集/多清晰度有
  // 按钮。单线路＋孤集（典型如电影）时两边都空，整个侧栏藏掉，视频
  // 贴满整行——留一个 300px 的空框在右边太难看（Si 2026-12-08）。
  const sideEmpty = !multiLine && kind === 'single';
  var playSideEl = document.querySelector('.play-side');
  if (playSideEl) playSideEl.classList.toggle('hidden', sideEmpty);
  if (kind === 'quality') {
    const lab = document.createElement('div');
    lab.className = 'side-label';
    lab.textContent = '清晰度';
    eps.appendChild(lab);
  }
  if (kind !== 'single') {
    line.episodes.forEach((ep, ei) => {
      const b = document.createElement('button');
      b.textContent = ep.name;
      b.classList.toggle('active', ei === playCtx.ep);
      b.addEventListener('click', () => startPlay(playCtx.line, ei));
      eps.appendChild(b);
    });
  }
  // 上一集/下一集只对正经集数有意义；清晰度切换走上面的按钮，孤集直接禁用。
  $('#prevEp').disabled = kind !== 'episodes' || playCtx.ep <= 0;
  $('#nextEp').disabled = kind !== 'episodes' || playCtx.ep >= line.episodes.length - 1;
}
$('#playBack').addEventListener('click', () => {
  if (currentDetail) renderDetail(); // 带上探测结论的最新排法再回去
  showView('detail');
});
$('#rateSel').addEventListener('change', e => {
  const v = parseFloat(e.target.value) || 1;
  $('#video').playbackRate = v;
  saveSettings({ playRate: v }).catch(() => {});
});
$('#autoNextChk').addEventListener('change', e => {
  saveSettings({ autoNext: e.target.checked }).catch(() => {});
});
$('#prevEp').addEventListener('click', () => { if (playCtx && playCtx.ep > 0) startPlay(playCtx.line, playCtx.ep - 1); });
$('#nextEp').addEventListener('click', () => {
  if (playCtx && playCtx.ep < playCtx.detail.lines[playCtx.line].episodes.length - 1) startPlay(playCtx.line, playCtx.ep + 1);
});
const video = $('#video');
video.addEventListener('ended', () => {
  if (playCtx && settings.autoNext) {
    const line = playCtx.detail.lines[playCtx.line];
    if (lineKind(line) === 'episodes' && playCtx.ep < line.episodes.length - 1) {
      startPlay(playCtx.line, playCtx.ep + 1);
      return;
    }
  }
  toast('这一集看完啦');
});
setInterval(() => { if (playCtx && !video.paused && video.currentTime > 0) saveResume(video.currentTime); }, 5000);
window.addEventListener('beforeunload', () => { if (playCtx) saveResume(video.currentTime); });

/* Player chrome auto-fade: while a video is playing, fade the title and
   controls back after a few idle seconds (video is the hero); any mouse
   movement or pause brings them right back. */
let idleTimer = null;
function armIdleFade() {
  clearTimeout(idleTimer);
  var playLayoutEl = document.querySelector('.play-layout');
  if (playLayoutEl) playLayoutEl.classList.remove('idle');
  idleTimer = setTimeout(() => {
    if (playCtx && !video.paused && !video.ended) {
      var playLayoutEl2 = document.querySelector('.play-layout');
      if (playLayoutEl2) playLayoutEl2.classList.add('idle');
    }
  }, 2600);
}
document.addEventListener('mousemove', () => {
  if (playCtx && !$('#view-play').classList.contains('hidden')) armIdleFade();
});
video.addEventListener('pause', () => {
  clearTimeout(idleTimer);
  var playLayoutEl = document.querySelector('.play-layout');
  if (playLayoutEl) playLayoutEl.classList.remove('idle');
});
video.addEventListener('play', armIdleFade);

/* ---------- window chrome: our own title zone (round 14) ----
   The window is frameless; the sidebar and the header strip are the
   title bar. Empty areas of either strip drag the window — the
   mousedown goes to the host binding, which hands the gesture to the
   OS as a caption grab (drag, aero snap and un-maximize-on-drag all
   come from the system, like a real caption). A double click on the
   same areas toggles maximize (mousedown detail === 2 is where the
   second click shows up; the first click's drag has already ended).
   The min/max/close buttons at the strip's right end call the same
   host. The maximize glyph mirrors the real window state: the toggle
   binding reports it, and a debounced re-check on window resize
   catches state changes the page didn't start (snap, drag-to-top).
   Without the bindings (headless dev) the buttons hide and dragging
   simply does nothing. */
let winMaxState = false;
function paintWinMax() {
  document.body.classList.toggle('win-max', winMaxState);
  const b = $('#winMaxBtn');
  if (b) {
    b.title = winMaxState ? '还原' : '最大化';
    b.setAttribute('aria-label', b.title);
  }
}
async function refreshWinMax() {
  if (typeof window.litevWinIsMaximized !== 'function') return;
  try { winMaxState = !!(await window.litevWinIsMaximized()); paintWinMax(); } catch { /* 没宿主就不管 */ }
}
async function toggleWinMax() {
  if (typeof window.litevWinToggleMaximize !== 'function') return;
  try { winMaxState = !!(await window.litevWinToggleMaximize()); paintWinMax(); } catch { /* 同上 */ }
}
$('#winMinBtn').addEventListener('click', () => {
  if (typeof window.litevWinMinimize === 'function') window.litevWinMinimize();
});
$('#winMaxBtn').addEventListener('click', toggleWinMax);
$('#winCloseBtn').addEventListener('click', () => {
  if (typeof window.litevWinClose === 'function') window.litevWinClose();
});
let winResizeTimer = null;
window.addEventListener('resize', () => {
  clearTimeout(winResizeTimer);
  winResizeTimer = setTimeout(refreshWinMax, 120);
});
function bindWinDrag(el) {
  if (!el) return;
  el.addEventListener('mousedown', e => {
    if (e.button !== 0) return;
    if (e.target.closest('button, input, select, textarea, a, form')) return;
    // logo 不是拖动区：它是连点 7 次解锁开发模式的靶子 (round 25)。
    // 留在拖动区里，连点会被 detail===2 当成"双击标题栏"触发最大化，
    // click 也数不上——Si 真机实测到的是窗口放大、解锁无反应。
    if (e.target.closest('#logoHome')) return;
    if (typeof window.litevWinDrag !== 'function') return;
    if (e.detail === 2) { toggleWinMax(); return; }
    window.litevWinDrag();
  });
}
bindWinDrag($('#titlebar'));
bindWinDrag($('#sidebar'));

/* ---------- fullscreen: window layer + layout layer, always in sync ----
   One gesture must do the whole job: the Go host binding
   (litevToggleFullscreen) makes the app window borderless-cover the
   monitor, AND the fs-mode CSS class switches the page into a
   video-only layout (everything else hidden, video inset:0). The old
   behaviour — window fullscreen with the video still letterboxed in
   the app layout, needing a second click on the video's own expand
   control — is exactly what this fixes. setFullscreen(on) is the ONLY
   way in or out (toolbar button, floating exit button, double click,
   F key, Escape, the patched standard APIs), so the two layers and
   the button label can never drift apart. Without the binding
   (headless dev), fall back to native element fullscreen on the
   player container; the layout layer still applies. */
let fsOn = false;
function syncFSUI() {
  document.body.classList.toggle('fs-mode', fsOn);
  $('#fsBtn').textContent = fsOn ? '退出全屏' : '全屏';
  if (fsOn) {
    armIdleFade();
  } else {
    clearTimeout(idleTimer);
    var playLayoutEl = document.querySelector('.play-layout');
  if (playLayoutEl) playLayoutEl.classList.remove('idle');
  }
}
async function setFullscreen(on) {
  on = !!on;
  if (on === fsOn) { syncFSUI(); return; }
  fsOn = on; // set state first: events fired by the calls below see it settled
  let hostHandled = false;
  if (IS_ANDROID && window.MeowWatchAndroid) {
    // 安卓壳接管方向+沉浸式系统栏；WebView 里 requestFullscreen
    // 没有宿主接应，只会留下一圈黑边和状态栏（test3 真机反馈）。
    try { window.MeowWatchAndroid.setFullscreen(on); hostHandled = true; }
    catch { /* 桥失灵就落回原生全屏 */ }
  }
  if (typeof window.litevToggleFullscreen === 'function') {
    try { await window.litevToggleFullscreen(on); hostHandled = true; }
    catch { /* 绑定失灵就落回原生全屏 */ }
  }
  if (!hostHandled) {
    const wrap = document.querySelector('.video-wrap');
    try {
      if (on && wrap && document.fullscreenElement !== wrap) await wrap.requestFullscreen();
      else if (!on && document.fullscreenElement) await document.exitFullscreen();
    } catch { /* 没有原生全屏可用也没关系，布局层已经切换 */ }
  }
  syncFSUI();
}
function toggleFullscreen() { setFullscreen(!fsOn); }
window.meowSetFullscreen = setFullscreen; // 安卓返回键先退全屏走这里
function togglePlay() {
  if (video.paused || video.ended) {
    const p = video.play();
    if (p && p.catch) p.catch(() => { /* 自动播放被拦下时静默，画面停在暂停态即可 */ });
  } else {
    video.pause();
  }
}
/* 方向键快进 / 快退：一次 5 秒（主流播放器的惯例），两头夹紧，
   不越过片头片尾。 */
function seekBy(delta) {
  if (!isFinite(video.duration) || video.duration <= 0) return;
  video.currentTime = Math.min(Math.max(0, video.currentTime + delta), video.duration);
}
/* 按住 / 连点方向键时把多次跳跃合并成一次：每跳一次到没缓冲的
   位置都要重新拉数据，连续跳会互相打断、画面反复冻住（看着像
   暂停）。第一下立即跳，之后 300ms 内的按键只累加，停手时一次
   跳完——总距离不变，拉数据的次数从 N 次变 1 次。 */
let seekAccum = 0, seekTimer = null;
function flushSeek() {
  seekTimer = null;
  if (!seekAccum) return;
  const d = seekAccum;
  seekAccum = 0;
  seekBy(d);
}
function seekKey(delta) {
  const burst = seekTimer !== null || seekAccum !== 0;
  seekAccum += delta;
  if (!burst) {
    flushSeek(); // 第一跳立即生效，手感不拖
    seekTimer = setTimeout(flushSeek, 300);
    return;
  }
  clearTimeout(seekTimer);
  seekTimer = setTimeout(flushSeek, 300);
}
/* 上下方向键调音量：一步 5%，按住连发连续增减；调高时顺带取消
   静音。音量没有进度条那样的常驻可视反馈，借 toast 当 OSD 报
   一下当前百分比（连按只刷新同一条，不刷屏）。 */
function volumeBy(delta) {
  const v = Math.min(1, Math.max(0, Math.round((video.volume + delta) * 100) / 100));
  video.volume = v;
  if (v > 0) video.muted = false;
  toast('音量 ' + Math.round(v * 100) + '%');
}
try {
  const origReq = Element.prototype.requestFullscreen;
  Element.prototype.requestFullscreen = function () {
    if (typeof window.litevToggleFullscreen === 'function') {
      setFullscreen(true);
      return Promise.resolve();
    }
    return origReq ? origReq.apply(this, arguments) : Promise.resolve();
  };
  const origExit = Document.prototype.exitFullscreen;
  Document.prototype.exitFullscreen = function () {
    if (typeof window.litevToggleFullscreen === 'function' && fsOn) {
      setFullscreen(false);
      return Promise.resolve();
    }
    return origExit ? origExit.apply(this, arguments) : Promise.resolve();
  };
} catch { /* 补丁打不上也没关系，还有全屏按钮和快捷键 */ }
/* 原生全屏退出兜底：自家控制条上线后，页面里已经没有任何入口能
   把元素送进浏览器原生全屏（自带控件已移除，requestFullscreen
   也被上面的补丁改道到宿主全屏）。这里只留一道保险：万一哪条
   路径让元素进了原生全屏又被退出，窗口层和布局层跟着一起收，
   绝不留半吊子状态（v1.0.2 时代出现过退出全屏后界面还停在
   全屏布局的串状态）。 */
document.addEventListener('fullscreenchange', () => {
  if (!document.fullscreenElement && fsOn) setFullscreen(false);
});
$('#fsBtn').addEventListener('click', toggleFullscreen);
/* 播放页里任何按钮被点过之后立刻还焦点：焦点粘在按钮上，后续空格
   就成了"再按一次这个按钮"（粘在退出全屏上最坑）。点完就 blur，
   焦点回正文，配合 startPlay 里每集一次的焦点释放双保险。 */
$('#view-play').addEventListener('click', e => {
  const b = e.target && e.target.closest ? e.target.closest('button') : null;
  if (b) b.blur();
});

/* ---------- 自家播放控制条 ------------------------------------------
   替代浏览器自带控件（video 已去掉 controls 属性）。自带控件的
   全屏按钮只撑满窗口、焦点会陷进它的影子 DOM（空格去按全屏
   按钮、方向键和页面抢、焦点框常驻），页面全管不住；自家条的
   每个元素都是普通页面元素：按钮点完 blur、滑杆拖完 blur，
   键盘全部走捕获阶段接管，全屏只有一个入口（setFullscreen）。 */
const svgPlayIcon = '<svg class="nav-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M8 5v14l11-7z"/></svg>';
const svgPauseIcon = '<svg class="nav-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M7 5v14M17 5v14"/></svg>';
const svgVolIcon = '<svg class="nav-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 10v4h3l5 4V6l-5 4H4z"/><path d="M16 9a4 4 0 010 6"/></svg>';
const svgMuteIcon = '<svg class="nav-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 10v4h3l5 4V6l-5 4H4z"/><path d="M16 9l6 6M22 9l-6 6"/></svg>';
const pbSeek = $('#pbSeek'), pbVol = $('#pbVol'), pbTime = $('#pbTime');
let pbScrubbing = false;
function fmtTime(s) {
  if (!isFinite(s) || s < 0) s = 0;
  s = Math.floor(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), ss = s % 60;
  return (h ? h + ':' + String(m).padStart(2, '0') : String(m)) + ':' + String(ss).padStart(2, '0');
}
function paintRange(el, pct) {
  pct = Math.min(100, Math.max(0, pct));
  el.style.background = 'linear-gradient(90deg, #fff ' + pct + '%, rgba(255,255,255,.35) ' + pct + '%)';
}
function syncVolIcon() {
  $('#pbMute').innerHTML = (video.muted || video.volume === 0) ? svgMuteIcon : svgVolIcon;
}
function syncPlayerBar() {
  const d = video.duration, t = video.currentTime;
  if (!pbScrubbing && isFinite(d) && d > 0) {
    pbSeek.max = d;
    pbSeek.value = t;
    paintRange(pbSeek, t / d * 100);
  }
  pbTime.textContent = fmtTime(t) + ' / ' + fmtTime(d);
  $('#pbPlay').innerHTML = (video.paused || video.ended) ? svgPlayIcon : svgPauseIcon;
  var videoWrapEl = document.querySelector('.video-wrap');
  if (videoWrapEl) videoWrapEl.classList.toggle('paused', video.paused || video.ended);
}
video.addEventListener('timeupdate', syncPlayerBar);
video.addEventListener('loadedmetadata', syncPlayerBar);
video.addEventListener('durationchange', syncPlayerBar);
video.addEventListener('play', syncPlayerBar);
video.addEventListener('pause', syncPlayerBar);
video.addEventListener('ended', syncPlayerBar);
video.addEventListener('click', togglePlay);
$('#pbPlay').addEventListener('click', togglePlay);
$('#pbFs').addEventListener('click', toggleFullscreen);
/* 画中画 (round 24, 问题 2 路线一)：先试浏览器原生 PiP。WebView2 对
   requestPictureInPicture 的支持没准数，所以失败不装没事发生——
   playMsg 明说没弹出来，Si 一眼能回报路线一通不通；不通就走路线二
   自制迷你模式。 */
$('#pbPip').addEventListener('click', async e => {
  e.currentTarget.blur();
  if (IS_ANDROID && window.MeowWatchAndroid) {
    // Android WebView 不支持 HTML5 PiP，走原生画中画（壳层桥）。
    try {
      if (window.MeowWatchAndroid.enterPip()) return;
    } catch { /* 落到下面报不支持 */ }
    $('#playMsg').textContent = '这台设备不支持画中画';
    return;
  }
  const v = $('#video');
  try {
    if (document.pictureInPictureElement) await document.exitPictureInPicture();
    else if (v.requestPictureInPicture) await v.requestPictureInPicture();
    else $('#playMsg').textContent = '当前环境不支持画中画';
  } catch {
    $('#playMsg').textContent = '画中画没弹出来（可能是不支持，或视频还没加载好）';
  }
});
$('#video').addEventListener('enterpictureinpicture', () => $('#pbPip').classList.add('active'));
$('#video').addEventListener('leavepictureinpicture', () => $('#pbPip').classList.remove('active'));
pbSeek.addEventListener('input', () => {
  pbScrubbing = true;
  const d = video.duration;
  if (isFinite(d) && d > 0) {
    paintRange(pbSeek, +pbSeek.value / d * 100);
    pbTime.textContent = fmtTime(+pbSeek.value) + ' / ' + fmtTime(d);
  }
});
pbSeek.addEventListener('change', () => {
  const t = +pbSeek.value;
  if (isFinite(t)) video.currentTime = t;
  pbScrubbing = false;
  pbSeek.blur();
});
pbVol.addEventListener('input', () => {
  const v = +pbVol.value;
  video.volume = v / 100;
  if (v > 0) video.muted = false;
  paintRange(pbVol, v);
  syncVolIcon();
});
pbVol.addEventListener('change', () => pbVol.blur());
$('#pbMute').addEventListener('click', () => { video.muted = !video.muted; syncVolIcon(); });
video.addEventListener('volumechange', () => {
  if (document.activeElement !== pbVol) {
    const v = video.muted ? 0 : Math.round(video.volume * 100);
    pbVol.value = v;
    paintRange(pbVol, v);
  }
  syncVolIcon();
});
paintRange(pbVol, 100);
syncVolIcon();
syncPlayerBar();
$('#fsExitBtn').addEventListener('click', () => setFullscreen(false));
video.addEventListener('dblclick', toggleFullscreen);
/* 播放键（空格 + 左右方向键）在捕获阶段就由播放页接管（先于一切
   目标元素处理）：以前放在冒泡阶段，焦点停在按钮上时浏览器会抢先
   把空格当"按下这个按钮"——停在「退出全屏」上就成了空格退全屏；
   方向键同理，焦点在倍速下拉上时还会去改倍速。捕获阶段拦下并
   阻断传播，这些键只做播放该做的事；按钮改用回车触发，鼠标
   点击不受影响。 */
function playerKeyOwned(e) {
  if ($('#view-play').classList.contains('hidden')) return false;
  const tag = (e.target && e.target.tagName) || '';
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return false;
  if (e.target && e.target.isContentEditable) return false;
  return e.code === 'Space' || e.key === ' ' || e.key === 'ArrowLeft' || e.key === 'ArrowRight'
    || e.key === 'ArrowUp' || e.key === 'ArrowDown';
}
document.addEventListener('keydown', e => {
  if (!playerKeyOwned(e)) return;
  e.preventDefault();
  e.stopPropagation();
  if (e.key === 'ArrowLeft') seekKey(-5);
  else if (e.key === 'ArrowRight') seekKey(5);
  else if (e.key === 'ArrowUp') volumeBy(0.05);
  else if (e.key === 'ArrowDown') volumeBy(-0.05);
  else if (!e.repeat) togglePlay();
}, true);
document.addEventListener('keyup', e => {
  // keyup 只需要兜空格（按钮的空格激活发生在松开时）；方向键无此问题。
  if (!playerKeyOwned(e)) return;
  if (!(e.code === 'Space' || e.key === ' ')) return;
  e.preventDefault();
  e.stopPropagation();
}, true);
document.addEventListener('keydown', e => {
  if ($('#view-play').classList.contains('hidden')) return;
  const tag = (e.target && e.target.tagName) || '';
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
  if (e.target && e.target.isContentEditable) return;
  if (e.key === 'f' || e.key === 'F') {
    e.preventDefault();
    toggleFullscreen();
  } else if (e.key === 'Escape' && fsOn) {
    setFullscreen(false);
  }
});
/* ---------- favorites ---------- */
async function renderFavorites() {
  const grid = $('#favGrid');
  grid.innerHTML = '<div class="empty">正在翻收藏夹…</div>';
  try {
    const data = await api('/api/favorites');
    const favs = data.favorites || [];
    grid.innerHTML = '';
    if (!favs.length) { grid.innerHTML = '<div class="empty">还没有收藏哦～看到喜欢的，点个收藏放进来吧</div>'; return; }
    favs.forEach(f => {
      const item = { vod_id: f.vodId, vod_name: f.name, vod_pic: f.pic, vod_remarks: f.remarks };
      grid.appendChild(makeCard(item, { name: f.source, url: f.sourceUrl }));
    });
  } catch (e) {
    grid.innerHTML = '<div class="empty">收藏没拉到：' + esc(e.message) + '</div>';
  }
}

/* ---------- sources page ---------- */
async function refreshStoreCache() {
  storeData = await api('/api/store');
  return storeData;
}
async function renderSourcesPage() {
  try { await refreshStoreCache(); } catch (e) { toast(e.message); return; }
  renderSubs();
  renderSourceList('vod', $('#vodSourceList'));
  // 两个按钮的状态联动（设计稿定版）：
  // 恢复默认：默认订阅不在 → 亮起；已在 → 灰掉。
  // 重置：还有东西可清 → 亮起；全空 → 灰掉。
  $('#restoreDefaultBtn').disabled = !!storeData.defaultPresent;
  $('#resetBtn').disabled = !storeData.hasAny;
}
function renderSubs() {
  const box = $('#subList');
  box.innerHTML = '';
  const subs = (storeData && storeData.subscriptions) || [];
  if (!subs.length) {
    box.innerHTML = '<div class="empty">一个订阅都没有，空空如也～</div>';
    return;
  }
  subs.forEach(sub => {
    const row = document.createElement('div');
    row.className = 'sub-row';
    const count = ((storeData && storeData.sources) || []).filter(s => s.subId === sub.id).length;
    row.innerHTML = `<div class="grow"><div>${esc(sub.name)}
      ${sub.isDefault ? '<span class="tag">官方默认</span>' : ''} <span class="tag">${count} 个源</span></div></div>`;
    const del = document.createElement('button');
    del.className = 'mini-btn';
    del.textContent = '删掉';
    del.addEventListener('click', async () => {
      try {
        storeData = await apiPost('/api/subscriptions/remove', { id: sub.id });
        toast('订阅删掉啦，它带来的源也一起走了');
        renderSourcesPage();
      } catch (e) { toast(e.message); }
    });
    row.appendChild(del);
    box.appendChild(row);
  });
}
function renderSourceList(kind, box) {
  box.innerHTML = '';
  const list = ((storeData && storeData.sources) || []).filter(s => s.kind === kind);
  if (!list.length) { box.innerHTML = '<div class="empty">空空如也</div>'; return; }
  // 失效的排后面
  const sorted = list.slice().sort((a, b) => (a.status === 'fail') - (b.status === 'fail'));
  sorted.forEach(src => {
    const row = document.createElement('div');
    row.className = 'src-row';
    const dot = document.createElement('span');
    dot.className = 'dot' + (src.status === 'ok' ? ' ok' : src.status === 'fail' ? ' fail' : '');
    const grow = document.createElement('div');
    grow.className = 'grow';
    grow.innerHTML = `<div>${esc(srcDisplayName(src))} ${src.custom ? '<span class="tag">自定义</span>' : ''}</div>`;
    const sw = document.createElement('label');
    sw.className = 'switch';
    const chk = document.createElement('input');
    chk.type = 'checkbox';
    chk.checked = src.enabled;
    chk.addEventListener('change', async () => {
      try {
        storeData = await apiPost('/api/sources/toggle', { url: src.url, enabled: chk.checked });
        toast(chk.checked ? '启用啦' : '先禁用着');
        renderSourcesPage();
      } catch (e) { toast(e.message); chk.checked = !chk.checked; }
    });
    const track = document.createElement('span');
    track.className = 'track';
    sw.append(chk, track);
    row.append(dot, grow, sw);
    if (src.custom) {
      const del = document.createElement('button');
      del.className = 'mini-btn';
      del.textContent = '删除';
      del.addEventListener('click', async () => {
        try {
          storeData = await apiPost('/api/sources/custom/remove', { url: src.url });
          renderSourcesPage();
        } catch (e) { toast(e.message); }
      });
      row.appendChild(del);
    }
    box.appendChild(row);
  });
}
$('#subForm').addEventListener('submit', async ev => {
  ev.preventDefault();
  const url = $('#subUrl').value.trim();
  if (!url) { toast('先粘贴订阅地址嘛'); return; }
  $('#subMsg').textContent = '正在拉取订阅…';
  try {
    storeData = await apiPost('/api/subscriptions/add', {
      url, name: $('#subName').value.trim(),
    });
    $('#subMsg').textContent = '订阅加好啦';
    $('#subUrl').value = ''; $('#subName').value = '';
    renderSourcesPage();
  } catch (e) { $('#subMsg').textContent = e.message; }
});
$('#refreshSubs').addEventListener('click', async () => {
  $('#subMsg').textContent = '正在刷新全部订阅…';
  try {
    const res = await apiPost('/api/subscriptions/refresh', {});
    storeData = res.store;
    const bad = (res.results || []).filter(r => !r.ok);
    $('#subMsg').textContent = bad.length
      ? '刷新完啦，有 ' + bad.length + ' 个订阅没拉动（旧源先留着）：' + bad.map(b => b.name).join('、')
      : '全部刷新好啦';
    renderSourcesPage();
  } catch (e) { $('#subMsg').textContent = e.message; }
});
$('#customForm').addEventListener('submit', async ev => {
  ev.preventDefault();
  try {
    storeData = await apiPost('/api/sources/custom', {
      name: $('#customName').value.trim(), url: $('#customUrl').value.trim(),
    });
    $('#customMsg').textContent = '加好啦';
    $('#customName').value = ''; $('#customUrl').value = '';
    renderSourcesPage();
  } catch (e) { $('#customMsg').textContent = e.message; }
});
$('#restoreDefaultBtn').addEventListener('click', async () => {
  try {
    storeData = await apiPost('/api/sources/restore-default', {});
    toast('官方默认源请回来啦');
    renderSourcesPage();
  } catch (e) { toast(e.message); }
});
$('#resetBtn').addEventListener('click', () => $('#resetModal').classList.remove('hidden'));
$('#resetCancel').addEventListener('click', () => $('#resetModal').classList.add('hidden'));
$('#resetConfirm').addEventListener('click', async () => {
  try {
    storeData = await apiPost('/api/sources/reset', {});
    $('#resetModal').classList.add('hidden');
    toast('清干净啦，现在是空空如也的状态');
    renderSourcesPage();
  } catch (e) { toast(e.message); }
});

/* ---------- 配置备份（导入/导出） ---------- */
/* 选文件、存文件都得弹系统文件框，只能走宿主绑定（无头调试时没有
   绑定，就老实提示要在软件窗口里用）。导出：绑定弹保存框选好位置，
   把后端打好的 zip 写过去，回来一句可 toast 的话；用户取消则安安
   静静返回空，一个字都不弹。导入：先过软件自己的确认弹窗，绑定
   再弹打开框选文件，后端校验＋整体替换，成功返回 'imported'，
   前端把全局状态整个重拉一遍。 */
$('#exportCfgBtn').addEventListener('click', async () => {
  if (typeof window.litevExportConfig !== 'function') { toast('这个功能要在软件窗口里用哦'); return; }
  $('#backupMsg').textContent = '';
  try {
    const msg = await window.litevExportConfig();
    if (msg) toast(msg);
  } catch (e) { toast(e.message || '导出失败啦，再试一次吧'); }
});
$('#importCfgBtn').addEventListener('click', () => $('#importModal').classList.remove('hidden'));
$('#importCancel').addEventListener('click', () => $('#importModal').classList.add('hidden'));
$('#importConfirm').addEventListener('click', async () => {
  $('#importModal').classList.add('hidden');
  if (typeof window.litevImportConfig !== 'function') { toast('这个功能要在软件窗口里用哦'); return; }
  try {
    const r = await window.litevImportConfig();
    if (r === 'imported') {
      await reinitAfterImport();
      toast('导入好啦，欢迎回来');
    }
  } catch (e) { toast(e.message || '导入失败啦，再试一次吧'); }
});
/* 导入成功后把全局状态整个重拉：设置重应用、源列表重新同步，再把
   用户大概率会看的几页顺手重渲（源管理页正是他站着的地方）。走的
   都是平时就在用的拉取函数，等于把启动流程的数据部分又跑了一遍。 */
async function reinitAfterImport() {
  try {
    settings = await api('/api/settings');
    if (IS_ANDROID) { settings.devMode = false; settings.stealthMode = false; }
    applySettings();
    await refreshStoreCache();
    await loadHistory();
  } catch (e) { toast('导入后刷新出了点问题：' + e.message); }
  renderSettingsPage();
  renderHome();
  renderSourcesPage();
}

/* ---------- 播放氛围光 (round 22, 方案 B) ---------- */
/* 借鉴 Mineradio「播放页舞台化」的思路：每 160ms 把 video 当前帧缩画
   到一张 48x27 的小 canvas 上，CSS 再把它放大、高斯模糊、垫在视频框
   身后向四周溢出，成一层随画面变色的柔光。关键取巧：只显示这张
   canvas、从不读取它的像素——跨域画面会把 canvas 标记为"已污染"，
   但污染只拦读取，不拦显示，所以绝大多数源都能出光。抽帧反复失败
   （个别源/浏览器策略）就本会话关掉，绝不影响播放本身。暂停时停在
   最后一帧，光定格不闪；全屏和离开播放页时光自动收起。 */
const ambient = { fails: 0, dead: false };
function ambientTick() {
  const c = $('#ambientGlow');
  const bg = $('#ambientBg');
  if (!c && !bg) return;
  const v = $('#video');
  const want = settings && settings.ambientGlow !== false && !ambient.dead
    && playCtx && !$('#view-play').classList.contains('hidden')
    && !document.body.classList.contains('fs-mode')
    && v && v.readyState >= 2 && v.videoWidth > 0;
  if (!want) {
    if (c) c.classList.remove('on');
    if (bg) bg.classList.remove('on');
    return;
  }
  if (!v.paused && !v.ended) {
    try {
      if (c) c.getContext('2d').drawImage(v, 0, 0, c.width, c.height);
      if (bg) bg.getContext('2d').drawImage(v, 0, 0, bg.width, bg.height);
      ambient.fails = 0;
    } catch {
      if (++ambient.fails >= 3) {
        ambient.dead = true;
        if (c) c.classList.remove('on');
        if (bg) bg.classList.remove('on');
        return;
      }
    }
  }
  if (c) c.classList.add('on');
  if (bg) bg.classList.add('on');
}
setInterval(ambientTick, 160);

/* ---------- settings page ---------- */
/* 两类设置，两种生效方式：
   - 即改即生效：主题色、自定义颜色、深浅色、关怀档位——saveSettings
     一落盘，applySettings 就把整窗重paint了，没有第二步；
   - 表单类（播放默认、首页）：改动先攒在控件里（草稿），「应用并
     生效」按钮亮起提醒，点它才统一落盘 + 全局重应用。这一类里有
     结构性设置（首页热门展示、打开软件先看）——它们以前只在启动
     时读，改完不重启跟没改一样，这正是应用按钮要根治的毛病。 */
let settingsDirty = false;
function markSettingsDirty() {
  settingsDirty = true;
  const b = $('#applySettingsBtn');
  if (b) b.classList.add('dirty');
  const h = $('#applySettingsHint');
  if (h) h.textContent = '改动先记下啦，点一下才生效';
}
function clearSettingsDirty() {
  settingsDirty = false;
  const b = $('#applySettingsBtn');
  if (b) b.classList.remove('dirty');
  const h = $('#applySettingsHint');
  if (h) h.textContent = '';
}
// 表单类设置的控件值互转：应用时以控件当前值为准收齐（数字框改完
// 没失焦也不会漏）；渲染时从 settings 回填。
function readSettingsForm() {
  return {
    playRate: parseFloat($('#setRate').value) || 1,
    autoNext: $('#setAutoNext').checked,
    skipIntro: Math.max(0, parseInt($('#setSkip').value) || 0),
    homeView: $('#setHomeView').value || 'home',
    homeShow: $('#setHomeShow').value || 'hot',
  };
}
function writeSettingsForm(v) {
  $('#setRate').value = String(v.playRate || 1);
  $('#setAutoNext').checked = !!v.autoNext;
  $('#setSkip').value = v.skipIntro || 0;
  $('#setHomeView').value = v.homeView || 'home';
  $('#setHomeShow').value = (v.homeShow === 'none') ? v.homeShow : 'hot';
}
function renderSettingsPage() {
  // 有没应用的草稿时（比如刚改完片头秒数又点了主题色块触发重渲），
  // 草稿不能被冲掉：先收起来，回填完再盖回去。
  const draft = settingsDirty ? readSettingsForm() : null;
  const sw = $('#themeSwatches');
  sw.innerHTML = '';
  Object.entries(THEMES).forEach(([key, color]) => {
    const b = document.createElement('button');
    b.style.background = color;
    b.title = THEME_NAMES[key] || key;
    b.classList.toggle('active', settings.themeColor === key);
    b.addEventListener('click', () => { saveSettings({ themeColor: key }).then(renderSettingsPage); });
    sw.appendChild(b);
  });
  const customBtn = document.createElement('button');
  customBtn.style.background = settings.customColor || '#888';
  customBtn.title = '自定义';
  customBtn.classList.toggle('active', settings.themeColor === 'custom');
  customBtn.addEventListener('click', () => { saveSettings({ themeColor: 'custom' }).then(renderSettingsPage); });
  sw.appendChild(customBtn);
  $('#customColor').value = settings.customColor || '#7c6cf0';
  $('#darkChk').checked = !!settings.dark;
  $('#ambientChk').checked = settings.ambientGlow !== false;
  $('#stealthPanel').classList.toggle('hidden', IS_ANDROID || !settings.devMode);
  $('#stealthChk').checked = !IS_ANDROID && !!settings.stealthMode;
  $('#autoUpdateChk').checked = settings.autoUpdate !== false;
  if (updInfo) $('#setVersion').textContent = '当前版本 v' + updInfo.current;
  // 自动检查关着的时候，进设置页也不能把更新窗弹出来（v1.0.6 修）：
  // 这里的兜底检查只在自动检查开着、且启动时还没查成时才补查。
  else if (!IS_ANDROID && !updTried && settings.autoUpdate !== false) { updTried = true; checkUpdate(false); }
  refreshHistoryDirUI();
  writeSettingsForm(settings);
  if (draft) writeSettingsForm(draft);
  else clearSettingsDirty();
}
$('#customColor').addEventListener('input', e => {
  saveSettings({ themeColor: 'custom', customColor: e.target.value }).catch(() => {});
});
$('#darkChk').addEventListener('change', e => saveSettings({ dark: e.target.checked }).catch(() => {}));
$('#ambientChk').addEventListener('change', e => saveSettings({ ambientGlow: e.target.checked }).catch(() => {}));
$('#stealthChk').addEventListener('change', e => {
  saveSettings({ stealthMode: e.target.checked }).catch(() => {});
});
/* 关闭开发模式 (round 26)：连摸鱼一起关——saveSettings 的
   applySettings 会 syncStealth 注销老板键，后端也强制 devMode 关
   ⇒ stealthMode 关。面板随 renderSettingsPage 隐藏，跟从没解锁
   过一样。（画中画已与摸鱼解绑，不受这里影响。） */
$('#devModeOffBtn').addEventListener('click', () => {
  saveSettings({ devMode: false, stealthMode: false })
    .then(() => { renderSettingsPage(); toast('开发模式已关闭，摸鱼模式也一起收起来了'); })
    .catch(() => {});
});

/* ---------- 观看历史保存位置 (v1.0.6) ---------- */
/* 手机上改保存位置不方便（没有文件夹选择器），Android 端整块隐藏，
   历史照常存在应用私有目录；桌面版保持原样。 */
async function refreshHistoryDirUI() {
  if (IS_ANDROID) return;
  const el = $('#historyDirText');
  if (!el) return;
  try {
    const d = await api('/api/history');
    historyEntries = d.entries || historyEntries;
    el.textContent = d.dir + (d.isDefault ? '（默认位置）' : '');
    const resetBtn = $('#resetHistoryDirBtn');
    if (resetBtn) resetBtn.disabled = !!d.isDefault;
  } catch { /* 历史拿不到不影响设置页其他部分 */ }
}
async function setHistoryDir(dir) {
  const msg = $('#historyDirMsg');
  if (msg) msg.textContent = '正在搬家…';
  try {
    const d = await apiPost('/api/history/dir', { dir });
    historyEntries = d.entries || [];
    if (msg) msg.textContent = dir
      ? '搬好啦，记录都在新位置的 MeowWatch_history 文件夹里，旧位置已经清掉'
      : '搬好啦，历史已经回到默认位置';
    refreshHistoryDirUI();
    renderHome();
  } catch (e) {
    if (msg) msg.textContent = e.message;
  }
}
$('#pickHistoryDirBtn').addEventListener('click', async () => {
  if (IS_ANDROID) return;
  if (typeof window.litevPickFolder !== 'function') {
    toast('这个环境里没法弹窗选文件夹');
    return;
  }
  let path = '';
  try { path = await window.litevPickFolder(); } catch { path = ''; }
  if (path) setHistoryDir(path); // 取消选择就什么都不变
});
$('#resetHistoryDirBtn').addEventListener('click', () => { if (!IS_ANDROID) setHistoryDir(''); });

/* ---------- 在线更新 (round 27) ----------
   启动后（或打开设置时）静默查一次版本清单：有新版才弹窗，查不到
   就当无事发生。下载在后端跑（断点续传＋双源切换＋哈希校验），
   这里只负责弹窗、进度条和最后的换装重启。 */
let updInfo = null, updTried = false, updPollTimer = 0;
const UPD_SOURCE_LABELS = { github: 'GitHub', gitee: '国内镜像（Gitee）' };

async function checkUpdate(manual) {
  if (IS_ANDROID) {
    if (manual) toast('安卓版更新通道还没开通');
    return null;
  }
  let data;
  try {
    data = await api('/api/update/check' + (manual ? '?force=1' : ''));
  } catch {
    if (manual) toast('更新失败，请去官方下载');
    return null;
  }
  updInfo = data;
  const verEl = $('#setVersion');
  if (verEl) verEl.textContent = '当前版本 v' + data.current;
  if (data.available && data.latest) openUpdateModal(data.latest);
  else if (manual) {
    // 失败原因（404、超时、清单格式不对……）只记后端日志，界面上
    // 一律一句话：用户不需要看技术细节（Si 2026-12-08）。
    if (data.error) toast('更新失败，请去官方下载');
    else toast('已经是最新版啦（v' + data.current + '）');
  }
  return data;
}

function openUpdateModal(m) {
  $('#updTitle').textContent = (updInfo && updInfo.current === m.version)
    ? '发现同版本修复包 v' + m.version
    : '发现新版本 v' + m.version;
  $('#updMeta').textContent = (m.date || '') + (m.size ? ' · ' + (m.size / 1048576).toFixed(1) + ' MB' : '');
  $('#updNotes').textContent = m.notes || '';
  const box = $('#updSources');
  box.innerHTML = '';
  (m.downloads || []).forEach((d, i) => {
    const lab = document.createElement('label');
    lab.className = 'chk';
    lab.style.marginRight = '14px';
    const rb = document.createElement('input');
    rb.type = 'radio'; rb.name = 'updSource'; rb.value = d.source;
    if (i === 0) rb.checked = true;
    lab.appendChild(rb);
    lab.appendChild(document.createTextNode(' ' + (UPD_SOURCE_LABELS[d.source] || d.source)));
    box.appendChild(lab);
  });
  $('#updNoAuto').checked = !!settings && settings.autoUpdate === false;
  updSetPhase('idle');
  $('#updateModal').classList.remove('hidden');
}

function updSetPhase(phase, msg) {
  const now = $('#updNow'), cancel = $('#updCancel'), prog = $('#updProgress'), err = $('#updError');
  err.textContent = phase === 'error' ? (msg || '下载失败，请去官方下载') : '';
  if (phase === 'downloading') {
    prog.classList.remove('hidden');
    cancel.classList.remove('hidden');
    now.disabled = true; now.textContent = '下载中…';
  } else if (phase === 'error') {
    prog.classList.add('hidden');
    cancel.classList.add('hidden');
    now.disabled = false; now.textContent = '重试';
  } else {
    prog.classList.add('hidden');
    cancel.classList.add('hidden');
    now.disabled = false; now.textContent = '立即更新';
    $('#updBar').style.width = '0';
    $('#updProgText').textContent = '';
  }
}

function stopUpdPoll() { if (updPollTimer) { clearInterval(updPollTimer); updPollTimer = 0; } }

async function pollUpdateStatus() {
  let st;
  try { st = await api('/api/update/status'); } catch { return; }
  if (st.phase === 'downloading') {
    const pct = st.total > 0 ? Math.floor(st.downloaded / st.total * 100) : 0;
    $('#updBar').style.width = pct + '%';
    $('#updProgText').textContent = '正在从 ' + (UPD_SOURCE_LABELS[st.source] || st.source || '') + ' 下载：' +
      (st.downloaded / 1048576).toFixed(1) + ' / ' + (st.total / 1048576).toFixed(1) + ' MB（' + pct + '%）';
  } else if (st.phase === 'ready') {
    stopUpdPoll();
    $('#updBar').style.width = '100%';
    $('#updProgText').textContent = '下载完成，正在重启到新版本…';
    $('#updCancel').classList.add('hidden');
    try { await apiPost('/api/update/apply', {}); }
    catch { updSetPhase('error', '换装失败，软件所在文件夹可能不可写'); }
  } else if (st.phase === 'error') {
    stopUpdPoll();
    updSetPhase('error', '下载失败，请去官方下载');
  } else if (st.phase === 'available') { // 取消后回到待下载
    stopUpdPoll();
    updSetPhase('idle');
  }
}

$('#updLater').addEventListener('click', () => { stopUpdPoll(); $('#updateModal').classList.add('hidden'); });
$('#updCancel').addEventListener('click', async () => { try { await apiPost('/api/update/cancel', {}); } catch { /* 状态轮询会收尾 */ } });
$('#updNow').addEventListener('click', async () => {
  const sel = document.querySelector('input[name="updSource"]:checked');
  updSetPhase('downloading');
  try { await apiPost('/api/update/start', { source: sel ? sel.value : '' }); }
  catch { updSetPhase('error', '启动下载失败'); return; }
  stopUpdPoll();
  updPollTimer = setInterval(pollUpdateStatus, 600);
  pollUpdateStatus();
});
$('#updNoAuto').addEventListener('change', e => {
  saveSettings({ autoUpdate: !e.target.checked })
    .then(() => { $('#autoUpdateChk').checked = !e.target.checked; })
    .catch(() => {});
});
$('#autoUpdateChk').addEventListener('change', e => saveSettings({ autoUpdate: e.target.checked }).catch(() => {}));
$('#checkUpdateBtn').addEventListener('click', () => checkUpdate(true));
var officialSiteBtn = $('#officialSiteBtn');
if (officialSiteBtn) officialSiteBtn.addEventListener('click', () => {
  if (typeof window.litevOpenOfficialSite === 'function') {
    try { window.litevOpenOfficialSite(); } catch { /* 打不开就算了 */ }
  }
});
$$('#careLevels button').forEach(b => b.addEventListener('click', () => {
  saveSettings({ careLevel: b.dataset.level }).catch(() => {});
}));
$('#careBtn').addEventListener('click', () => saveSettings({ careMode: !settings.careMode }).catch(() => {}));
/* 表单类控件只改草稿、点亮应用按钮，不直接落盘（见上方说明）。 */
$('#setRate').addEventListener('change', markSettingsDirty);
$('#setAutoNext').addEventListener('change', markSettingsDirty);
$('#setSkip').addEventListener('input', markSettingsDirty);
$('#setSkip').addEventListener('change', markSettingsDirty);
$('#setHomeView').addEventListener('change', markSettingsDirty);
$('#setHomeShow').addEventListener('change', markSettingsDirty);
/* 「应用并生效」：把整页设置收齐落盘，再全局重应用——结构类设置
   （首页热门展示、打开软件先看）在这里重建，不用重启软件。 */
$('#applySettingsBtn').addEventListener('click', async () => {
  const prevHomeView = settings.homeView || 'home';
  try {
    await saveSettings(readSettingsForm()); // 落盘 + applySettings（主题/关怀/边框深浅）
    clearSettingsDirty();
    renderHome(); // 首页按新设置重渲：热门展示立刻出现/消失
    const hv = settings.homeView || 'home';
    if (hv !== prevHomeView) {
      if (hv === 'favorites') { renderFavorites(); showView('favorites'); }
      else showView('home');
    }
    toast('好啦，已经生效');
  } catch (e) { toast(e.message); }
});
$$('#mainNav button').forEach(b => b.addEventListener('click', () => {
  if (b.dataset.nav === 'settings') renderSettingsPage();
}));

/* ---------- boot ---------- */
(async function boot() {
  try {
    settings = await api('/api/settings');
    if (IS_ANDROID) { settings.devMode = false; settings.stealthMode = false; }
    applySettings();
    await refreshStoreCache();
    await loadHistory();
  } catch (e) {
    toast('启动出了点问题：' + e.message);
    settings = { themeColor: 'violet', dark: true, playRate: 1, autoNext: true, skipIntro: 0, homeView: 'home', careMode: false, careLevel: 'light' };
    applySettings();
  }
  // 无宿主（无头/普通浏览器调试）时窗口按钮没有意义，藏起来。
  if (typeof window.litevWinClose !== 'function') document.body.classList.add('no-host-chrome');
  refreshWinMax();
  renderHome();
  const hv = settings.homeView || 'home';
  if (hv === 'favorites') { renderFavorites(); showView('favorites'); }
  else showView('home');
  // 在线更新 (round 27)：开着自动检查就启动 3 秒后悄悄查一次，
  // 有新版才弹窗，查不到就当无事发生。
  if (!IS_ANDROID && settings.autoUpdate !== false) { updTried = true; setTimeout(() => checkUpdate(false), 3000); }
})();
