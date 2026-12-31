'use strict';
/* LiteV frontend — vanilla JS, no framework. Talks only to the local Go
   backend on the same origin. */

const $ = (s, r) => (r || document).querySelector(s);
const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));

/* Android 壳加载时带 ?platform=android。平台能力只认这个明确标记，
   不按窗口宽度猜：桌面把窗口缩窄时，摸鱼模式等桌面功能保持原样。
   手机版不做摸鱼模式——开发模式解锁和设置面板在 Android 上都关闭。 */
const PLATFORM = new URLSearchParams(window.location.search).get('platform');
const IS_TV = PLATFORM === 'tv';
/* TV 包也是安卓：摸鱼/更新等安卓隐藏逻辑照常生效，TV 再叠一层 */
const IS_ANDROID = PLATFORM === 'android' || IS_TV;
if (IS_ANDROID) document.body.classList.add('platform-android');
if (IS_TV) document.body.classList.add('platform-tv');
/* 壳注入的真实屏幕尺寸/density 只作记录与诊断；TV 缩放由 CSS
   按视口流式计算（style.css .platform-tv），不依赖某台设备参数 */
if (IS_TV) {
  const q = new URLSearchParams(window.location.search);
  window.__MEOW_SCREEN__ = {
    width: +q.get('sw') || 0, height: +q.get('sh') || 0,
    density: +q.get('density') || 0,
  };
}
/* flex gap 是 Chrome 84+，盒子 WebView 83 会静默丢弃、flex 行
   元素贴在一起。实测探测（不靠 UA 猜），不支持才加兜底类，
   CSS 里用 margin 补间距；现代内核零影响。 */
(function detectFlexGap() {
  try {
    const box = document.createElement('div');
    box.style.cssText = 'display:flex;gap:10px;position:absolute;visibility:hidden';
    box.innerHTML = '<i style="width:10px;height:1px"></i><i style="width:10px;height:1px"></i>';
    document.body.appendChild(box);
    const ok = box.children[1].offsetLeft >= 20;
    box.remove();
    if (!ok) document.body.classList.add('no-flex-gap');
  } catch (e) { /* 探测失败就按支持处理，维持现状 */ }
})();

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
let tvArrowLast = null;     // TV 双击跳集：{dir, upAt} 上一次短点按的松开时刻
let tvPress = null;         // TV 方向键当前按压：{dir, downAt, lastAt, chainAt, reps, long, second, timer}
let hls = null;
let browseState = { src: '', t: '', channel: 'latest', channels: [], cursor: 1, hasMore: false, loaded: 0, ids: new Set(), loading: false,
  filters: { sort: 'latest', genre: '', area: '', lang: '', year: '' }, sortAvail: null,
  cats: [], catsExpanded: (() => { try { return localStorage.getItem('meowBrowseCatsExpanded') === '1'; } catch { return false; } })(),
  filtersExpanded: (() => { try { return localStorage.getItem('meowBrowseFiltersExpanded') === '1'; } catch { return false; } })() };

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
/* 安卓返回键分层（test10 审计）：SPA 原来没有页面栈，壳的
   onBackPressed 只能退全屏或退出 app，详情/播放/设置页按返回键
   直接退应用。安卓端维护一个页面栈：顶层标签切换重置栈，
   搜索/详情/播放入栈，页内返回按钮与系统返回键都走弹栈。
   只在安卓启用，桌面 WebView2 的前进/后退行为零改动。 */
const TAB_VIEWS = ['home', 'browse', 'favorites', 'history', 'sources', 'settings'];
let navStack = ['home'];
let currentView = 'home';
function navTrack(name, opts) {
  if (!IS_ANDROID || (opts && opts.fromBack)) return;
  if (name === navStack[navStack.length - 1]) return;
  if (TAB_VIEWS.indexOf(name) >= 0) { navStack = [name]; return; }
  const i = navStack.lastIndexOf(name);
  if (i >= 0) navStack = navStack.slice(0, i + 1); // 页内返回（如播放→详情）
  else navStack.push(name);
}
function renderViewOnReturn(name) {
  if (name === 'home') renderHome();
  else if (name === 'detail' && currentDetail) renderDetail();
  else if (name === 'favorites') renderFavorites();
  else if (name === 'history') renderHistory();
  else if (name === 'sources') renderSourcesPage();
  else if (name === 'settings') renderSettingsPage();
  else if (name === 'browse') renderBrowseSources();
}
/* 壳的 onBackPressed 调用：返回 true 表示已消费（退全屏/关弹窗/
   回上一页），false 表示已在根页、可以退出 app。 */
window.meowHandleBack = function () {
  if (typeof fsOn !== 'undefined' && fsOn) { setFullscreen(false); return true; }
  const modal = $$('.modal').find(m => !m.classList.contains('hidden'));
  if (modal) { modal.classList.add('hidden'); return true; }
  if (navStack.length > 1) {
    navStack.pop();
    const target = navStack[navStack.length - 1];
    showView(target, { fromBack: true });
    renderViewOnReturn(target);
    return true;
  }
  /* TV 首页再按返回才退出，且要连按两次防误按（方案定版） */
  if (IS_TV) {
    const now = Date.now();
    if (now - (window.__meowTvBackAt || 0) > 2000) {
      window.__meowTvBackAt = now;
      toast('再按一次返回退出喵看');
      return true;
    }
  }
  return false;
};
function showView(name, opts) {
  /* TV 不显示源管理（默认源后台更新）；入口已隐藏，这里再兜底
     拦住任何残留路径跳进源管理页 */
  if (IS_TV && name === 'sources') name = 'home';
  navTrack(name, opts);
  currentView = name;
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
function srcIdentityKey(u) {
  const t = String(u || '').trim();
  try {
    const p = new URL(t);
    return p.host.toLowerCase() + p.pathname.replace(/\/+$/, '') + p.search;
  } catch (e) { return t.replace(/\/+$/, ''); }
}
function srcDisplayName(src) {
  if (!src) return '';
  if (src.defaultIndex) return '默认源' + src.defaultIndex;
  /* 解密失败保留下来的密文名字绝不露面（后端已遮蔽，这里双保险） */
  if (src.name && String(src.name).indexOf('mw1:') === 0) return '默认源';
  // 历史/收藏里只有地址和旧名字：按地址身份（忽略 http/https 与
  // 尾斜杠差异）对回默认源，重复添加的默认源也不露真名。
  const key = srcIdentityKey(src.url);
  const hit = ((storeData && storeData.sources) || []).find(s => s.defaultIndex && srcIdentityKey(s.url) === key);
  return hit ? '默认源' + hit.defaultIndex : (src.name || '');
}
function cardQuality(item) {
  const text = ((item.vod_remarks || '') + ' ' + (item.vod_name || '')).toUpperCase();
  const m = text.match(/4K|2160P|1080P|720P|480P|蓝光|超清|高清/);
  return m ? m[0] : '';
}
function makeCard(item, src) {
  const card = document.createElement('div');
  card.className = 'card';
  const poster = document.createElement('div');
  poster.className = 'poster';
  const pic = posterURL(item.vod_pic);
  if (pic) {
    poster.style.backgroundImage = `url("${pic}")`;
    /* 海报地址失效时背景图静默空白（TV0 首页空白海报）：探一次，
       失败就换成片名占位，不再留空框。浏览器缓存同址，不重复下载。 */
    const probe = new Image();
    probe.onerror = () => {
      poster.style.backgroundImage = '';
      poster.classList.add('noimg');
      if (!poster.querySelector('.rem')) poster.textContent = item.vod_name || '';
      else {
        const t = document.createElement('span');
        t.textContent = item.vod_name || '';
        poster.insertBefore(t, poster.firstChild);
      }
    };
    probe.src = pic;
  }
  else { poster.classList.add('noimg'); poster.textContent = item.vod_name || ''; }
  if (item.vod_remarks) {
    const rem = document.createElement('span');
    rem.className = 'rem';
    rem.textContent = item.vod_remarks;
    poster.appendChild(rem);
  }
  /* 卡面角标（厂长形态）：左上清晰度（解析不到退类型名），右上评分。
     只露源真给了的，解析不到就不露，不糊弄。 */
  const quality = cardQuality(item);
  const badgeText = quality || (item.type_name || '').trim();
  if (badgeText && badgeText.length <= 8) {
    const b = document.createElement('span');
    b.className = 'card-badge badge-tl';
    b.textContent = badgeText;
    poster.appendChild(b);
  }
  const score = parseFloat(item.vod_score);
  if (score > 0) {
    const b = document.createElement('span');
    b.className = 'card-badge badge-score';
    b.textContent = score.toFixed(1);
    poster.appendChild(b);
  }
  const name = document.createElement('div');
  name.className = 'name';
  name.textContent = item.vod_name || '';
  name.title = item.vod_name || '';
  const sub = document.createElement('div');
  sub.className = 'sub';
  sub.textContent = [item.type_name, item.vod_year, src ? srcDisplayName(src) : ''].filter(Boolean).join(' · ');
  card.append(poster, name, sub);
  if (IS_TV) card.tabIndex = 0; /* 遥控焦点可达（TV2 引擎前的地基） */
  /* 点海报直接进播放页自动开播（详情同页下方）；TV 冻结线保持
     原详情页流程。 */
  card.addEventListener('click', () => openDetail(src, String(item.vod_id), IS_TV ? null : 'auto'));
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
/* 清空/删除历史时正在播的那部：本次播放会话内不再写回历史
   （5 秒定时保存与 beforeunload 都会把刚清掉的记录复活）。
   离开播放（stopPlayback）后解除，下次播放照常记录。 */
let historySuppressedKey = null;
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
          if (playCtx && playCtx.src.url === e.src && String(playCtx.detail.vod_id) === String(e.id)) {
            historySuppressedKey = e.src + '|' + String(e.id);
          }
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
        if (playCtx && playCtx.src.url === e.sourceUrl && String(playCtx.detail.vod_id) === String(e.vodId)) {
          historySuppressedKey = e.sourceUrl + '|' + String(e.vodId);
        }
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
    if (playCtx) historySuppressedKey = playCtx.src.url + '|' + String(playCtx.detail.vod_id);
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
/* 豆瓣海报在 img1/2/3/9.doubanio.com 几台镜像上都有同一张图，
   某台线路不通（挂梯子时常见）就只缺那几张。原址先试，失败
   逐台换镜像重试，全失败才退片名占位，不留空框。 */
function doubanCoverURLs(cover) {
  const urls = [cover];
  const m = cover.match(/^https:\/\/img\d+\.doubanio\.com\//);
  if (m) {
    for (const n of [1, 2, 3, 9]) {
      const u = cover.replace(/^https:\/\/img\d+\.doubanio\.com\//,
        `https://img${n}.doubanio.com/`);
      if (!urls.includes(u)) urls.push(u);
    }
  }
  return urls;
}
function makeHotCard(h) {
  const card = document.createElement('div');
  card.className = 'card';
  const poster = document.createElement('div');
  poster.className = 'poster';
  if (h.cover) {
    const urls = doubanCoverURLs(h.cover);
    let i = 0;
    const tryNext = () => {
      if (i >= urls.length) {
        poster.style.backgroundImage = '';
        poster.classList.add('noimg');
        if (!poster.querySelector('.rem')) poster.textContent = h.title || '';
        else {
          const t = document.createElement('span');
          t.textContent = h.title || '';
          poster.insertBefore(t, poster.firstChild);
        }
        return;
      }
      const proxied = proxyURLRef(urls[i++], 'https://movie.douban.com/');
      const probe = new Image();
      probe.onload = () => { poster.style.backgroundImage = `url("${proxied}")`; };
      probe.onerror = tryNext;
      probe.src = proxied;
    };
    tryNext();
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

/* TV 浏览页：焦点在卡片上按确认键进详情。委托监听，继续观看/
   历史页 cloneNode 出来的卡片也覆盖；删除钮是 button，自己处理。 */
document.addEventListener('keydown', e => {
  if (!IS_TV || e.repeat) return;
  if (!$('#view-play').classList.contains('hidden')) return;
  const t = e.target;
  if (!t || t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT') return;
  const card = t.closest ? t.closest('.card') : null;
  if (!card || t.closest('button')) return;
  if (e.key === 'Enter' || e.key === ' ' || e.keyCode === 23 || e.keyCode === 66) {
    e.preventDefault();
    card.click();
  }
});

/* ---------- search ---------- */
$('#searchForm').addEventListener('submit', ev => {
  ev.preventDefault();
  const kw = $('#searchInput').value.trim();
  if (!kw) { toast('先输个片名嘛'); return; }
  if (IS_TV) $('#searchInput').blur(); /* 收起系统键盘，别挡结果 */
  doSearch(kw);
});
/* 渐进式搜索（test8）：后端 NDJSON 逐源推送，快源先渲染、慢源补入
   后整体重排（相关性档位稳定排序，精确命中永远最前，同档源顺序）。
   零相关条目（忽略关键词的源返回的最新列表）先扣在 reserve 里不
   展示；全部源问完仍无一条相关结果时才 fallback 展示并提示可能
   用了别名——和旧版整包逻辑的判定一致，只是判定推迟到流结束。
   状态小条：无响应即时出现，暂无内容等流结束再定（fallback 时
   那些源其实有结果上屏，不能先标暂无）。 */
let searchSeq = 0;
async function doSearch(kw) {
  const mySeq = ++searchSeq;
  showView('search');
  $('#searchTitle').textContent = '搜「' + kw + '」';
  const box = $('#searchResults');
  box.innerHTML = '';
  const progress = document.createElement('div');
  progress.className = 'empty';
  progress.textContent = '正在挨个源问一遍…';
  const strip = document.createElement('div');
  strip.className = 'status-strip';
  const notice = document.createElement('div');
  notice.className = 'search-notice hidden';
  const grid = document.createElement('div');
  grid.className = 'grid';
  box.append(progress, strip, notice, grid);

  const relevant = [];   // relevance 1..4，上屏
  const reserve = [];    // relevance 0，扣押待 fallback 判定
  const emptyNames = []; // 流结束时定暂无内容
  let total = 0, answered = 0, seq = 0;

  const render = () => {
    const flat = relevant.slice().sort((a, b) =>
      ((a.it.relevance || 4) - (b.it.relevance || 4)) ||
      (a.srcIdx - b.srcIdx) || (a.seq - b.seq));
    grid.innerHTML = '';
    flat.forEach(x => grid.appendChild(makeCard(x.it, x.source)));
  };
  const onGroup = (idx, g) => {
    answered++;
    if (g.status === 'fail') {
      strip.appendChild(statusChip(srcDisplayName(g.source) + ' 无响应'));
    }
    let kept = 0;
    (g.items || []).forEach(it => {
      const entry = { it, source: g.source, srcIdx: idx, seq: seq++ };
      if (!it.relevance) reserve.push(entry); // 0 或缺失都算零相关，扣押
      else { relevant.push(entry); kept++; }
    });
    if (g.status !== 'fail' && kept === 0) emptyNames.push(srcDisplayName(g.source));
    if (relevant.length) {
      progress.textContent = answered < total
        ? '已找到 ' + relevant.length + ' 条，还在问剩下的源（' + answered + '/' + total + '）…'
        : '';
      progress.classList.toggle('hidden', answered >= total);
      render();
    } else if (total) {
      progress.textContent = '正在挨个源问一遍…（' + answered + '/' + total + '）';
    }
  };
  const finish = () => {
    progress.classList.add('hidden');
    const fallback = relevant.length === 0 && reserve.length > 0;
    if (fallback) {
      reserve.sort((a, b) => (a.srcIdx - b.srcIdx) || (a.seq - b.seq));
      grid.innerHTML = '';
      reserve.forEach(x => grid.appendChild(makeCard(x.it, x.source)));
      notice.textContent = '没找到名字对得上的，下面是各源返回的结果，可能用了别名';
      notice.classList.remove('hidden');
    } else {
      emptyNames.forEach(n => strip.appendChild(statusChip(n + ' 暂无内容')));
      if (!relevant.length) {
        const e = document.createElement('div');
        e.className = 'empty';
        e.textContent = '全网都没翻到，换个名字试试？';
        box.appendChild(e);
      }
    }
    refreshStoreCache();
  };

  try {
    const res = await fetch('/api/search?stream=1&wd=' + encodeURIComponent(kw));
    if (!res.ok || !res.body || !res.body.getReader) throw new Error('stream unavailable');
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buf = '';
    for (;;) {
      const { done, value } = await reader.read();
      if (mySeq !== searchSeq) { reader.cancel().catch(() => {}); return; }
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      let nl;
      while ((nl = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        const msg = JSON.parse(line);
        if (msg.total != null) total = msg.total;
        else if (msg.group) onGroup(msg.index || 0, msg.group);
      }
    }
    if (mySeq !== searchSeq) return;
    finish();
  } catch (err) {
    if (mySeq !== searchSeq) return;
    // 流式通道不可用（老后端/无头环境）：退回整包接口，行为同旧版。
    try {
      const data = await api('/api/search?wd=' + encodeURIComponent(kw));
      total = (data.groups || []).length;
      (data.groups || []).forEach((g, i) => {
        if (data.fallback) (g.items || []).forEach(it => { it.relevance = it.relevance || 4; });
        onGroup(i, g);
      });
      finish();
    } catch (e2) {
      box.innerHTML = '<div class="empty">搜索翻车了，待会儿再试试</div>';
    }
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
  else { browseState.cats = []; browseState.catsSrc = ''; $('#browseCats').innerHTML = ''; $('#browseGrid').innerHTML = '<div class="empty">还没有启用的点播源</div>'; }
}
function resetBrowseCursor() {
  browseState.cursor = 1; browseState.hasMore = false;
  browseState.loaded = 0; browseState.ids = new Set();
}
$('#browseSource').addEventListener('change', e => {
  // 换源：筛选全重置（各源字段口径不一），长尾分类回全部；
  // 频道保持不变（频道是统一导航，换源不换频道；新源没有该
  // 频道时 loadCategories 里回落「最新」）。
  browseState.src = e.target.value; browseState.t = '';
  browseState.filters = { sort: 'latest', genre: '', area: '', lang: '', year: '' };
  browseState.sortAvail = null;
  resetBrowseCursor();
  renderBrowseFilters();
  loadCategories();
});
/* 分类筛选行（朋友对比竞品提出）：排序/类型/地区/语言/年份，
   每行横滑，手机竖屏不挤爆。切分类保留年份/地区/语言/排序，
   类型与分类重叠故重置。 */
const FILTER_ROWS = [
  { key: 'sort', label: '排序', options: [['latest', '最新'], ['hot', '最热'], ['score', '好评']] },
  { key: 'genre', label: '类型', options: [['', '全部类型'], ['喜剧', '喜剧'], ['爱情', '爱情'], ['动作', '动作'], ['科幻', '科幻'], ['剧情', '剧情'], ['悬疑', '悬疑'], ['恐怖', '恐怖'], ['战争', '战争'], ['犯罪', '犯罪'], ['奇幻', '奇幻'], ['动画', '动画'], ['纪录', '纪录']] },
  { key: 'area', label: '地区', options: [['', '全部地区'], ['大陆', '大陆'], ['香港', '香港'], ['台湾', '台湾'], ['美国', '美国'], ['日本', '日本'], ['韩国', '韩国'], ['英国', '英国'], ['法国', '法国'], ['泰国', '泰国'], ['印度', '印度']] },
  { key: 'lang', label: '语言', options: [['', '全部语言'], ['国语', '国语'], ['英语', '英语'], ['粤语', '粤语'], ['日语', '日语'], ['韩语', '韩语'], ['泰语', '泰语']] },
];
function yearOptions() {
  const now = new Date().getFullYear();
  const opts = [['', '全部年份']];
  for (let y = now; y > now - 10; y--) opts.push([String(y), String(y)]);
  opts.push(['older:' + (now - 10), '更早']);
  return opts;
}
/* 筛选折叠（细筛后置）：默认只露排序行 +「筛选」按钮，已选
   类型/地区/语言/年份以摘要露在按钮上（喜剧·2026），点开才
   显示四行。手机竖屏与桌面都折叠（2026-12-16 形态优化：桌面
   也先看到海报）；TV 冻结不动。展开状态存 localStorage。 */
function browseFiltersCollapsible() {
  if (IS_TV) return false;
  if (IS_ANDROID) return window.matchMedia('(max-width: 720px)').matches;
  return true;
}
function browseFilterSummary() {
  const f = browseState.filters;
  const parts = [f.genre, f.area, f.lang,
    f.year ? (f.year.indexOf('older:') === 0 ? '更早' : f.year) : ''];
  return parts.filter(Boolean).join('·');
}
function renderBrowseFilters() {
  const box = $('#browseFilters');
  if (!box) return;
  box.innerHTML = '';
  const collapsible = browseFiltersCollapsible();
  const rows = FILTER_ROWS.concat([{ key: 'year', label: '年份', options: yearOptions() }]);
  rows.forEach(row => {
    if (collapsible && !browseState.filtersExpanded && row.key !== 'sort') return;
    const div = document.createElement('div');
    div.className = 'chips filter-row';
    const lab = document.createElement('span');
    lab.className = 'filter-label'; lab.textContent = row.label;
    div.appendChild(lab);
    row.options.forEach(([val, text]) => {
      const b = document.createElement('button');
      b.textContent = text;
      b.classList.toggle('active', browseState.filters[row.key] === val);
      if (row.key === 'sort' && val !== 'latest' && browseState.sortAvail && !browseState.sortAvail[val]) {
        b.disabled = true;
        b.title = '这个源没提供' + (val === 'hot' ? '热度' : '评分') + '数据';
      }
      b.addEventListener('click', () => {
        if (browseState.filters[row.key] === val) return;
        browseState.filters[row.key] = val;
        resetBrowseCursor();
        renderBrowseFilters();
        loadBrowse(true);
      });
      div.appendChild(b);
    });
    if (row.key === 'sort' && collapsible) {
      const toggle = document.createElement('button');
      toggle.className = 'filters-toggle';
      const summary = browseFilterSummary();
      toggle.innerHTML = '';
      toggle.appendChild(document.createTextNode(
        browseState.filtersExpanded ? '收起筛选' : '筛选'));
      if (summary) {
        const s = document.createElement('span');
        s.className = 'filter-summary';
        s.textContent = ' · ' + summary;
        toggle.appendChild(s);
      }
      toggle.appendChild(document.createTextNode(
        browseState.filtersExpanded ? ' ▴' : ' ▾'));
      toggle.setAttribute('aria-expanded', browseState.filtersExpanded ? 'true' : 'false');
      if (summary) toggle.classList.add('has-summary');
      toggle.addEventListener('click', () => {
        browseState.filtersExpanded = !browseState.filtersExpanded;
        try { localStorage.setItem('meowBrowseFiltersExpanded', browseState.filtersExpanded ? '1' : '0'); } catch { /* 存不了就只管本次 */ }
        renderBrowseFilters();
      });
      div.appendChild(toggle);
    }
    box.appendChild(div);
  });
}
/* 横竖屏/窗口宽度跨过手机断点时，筛选行折叠形态跟着切换 */
if (window.matchMedia) {
  const mq = window.matchMedia('(max-width: 720px)');
  const onMq = () => renderBrowseFilters();
  if (mq.addEventListener) mq.addEventListener('change', onMq);
  else if (mq.addListener) mq.addListener(onMq);
}
/* 分类标签墙折叠（Si 反馈：默认源约 60 个标签铺 5 行太乱）：
   默认只露「全部」+ 主类（电影/连续剧/综艺/动漫，源里有才显示）
   + 当前选中分类（长尾分类选了也要看得见）+「更多分类」按钮；
   点开显示全部。展开状态存 localStorage，下次进分类页保持。 */
/* 主类别名：各源分类命名不统一（默认源2 就叫「电影片/综艺节目/
   动画片」一类），只认标准名会让折叠行只剩「全部/连续剧」。
   每组按顺序找第一个源里有的，精确匹配（trim 后），不做包含
   匹配——「动作片」不能冒充电影、「国产剧」不能冒充连续剧。 */
const BROWSE_MAIN_CATS = [
  ['电影', '电影片', '影片'],
  ['连续剧', '电视剧', '剧集'],
  ['综艺', '综艺节目'],
  ['动漫', '动画', '动画片'],
];
/* 频道行（统一一级导航）：可用性由后端按源分类映射算好下发，
   前端只渲染；源没有的频道直接隐藏。点频道清掉长尾分类，
   点长尾分类清掉频道——两者是同一层级的两种选法。 */
function renderBrowseChannels() {
  const box = $('#browseChannels');
  if (!box) return;
  box.innerHTML = '';
  (browseState.channels || []).filter(c => c.available).forEach(c => {
    const b = document.createElement('button');
    b.textContent = c.name;
    b.classList.toggle('active', browseState.channel === c.key && !browseState.t);
    b.addEventListener('click', () => {
      if (browseState.channel === c.key && !browseState.t) return;
      browseState.channel = c.key;
      browseState.t = '';
      browseState.filters.genre = '';
      resetBrowseCursor();
      renderBrowseChannels();
      renderBrowseCats(null);
      renderBrowseFilters();
      loadBrowse(true);
    });
    box.appendChild(b);
  });
}
function renderBrowseCats(focusWhat) {
  const box = $('#browseCats');
  const all = browseState.cats;
  box.innerHTML = '';
  box.classList.toggle('cats-expanded', browseState.catsExpanded);
  let visible = all;
  if (!browseState.catsExpanded) {
    visible = [];
    const seen = new Set();
    const push = c => { if (c && !seen.has(String(c.type_id))) { seen.add(String(c.type_id)); visible.push(c); } };
    push(all[0]); /* 全部 */
    BROWSE_MAIN_CATS.forEach(aliases => {
      for (const name of aliases) {
        const hit = all.find(c => String(c.type_name).trim() === name);
        if (hit) { push(hit); break; }
      }
    });
    push(all.find(c => String(c.type_id) === browseState.t)); /* 选中分类不藏 */
  }
  let focusBtn = null;
  visible.forEach(c => {
    const b = document.createElement('button');
    b.textContent = c.type_name;
    b.dataset.tid = String(c.type_id);
    b.classList.toggle('active', String(c.type_id) === browseState.t &&
      (browseState.t !== '' || !browseState.channel || browseState.channel === 'latest'));
    b.addEventListener('click', () => {
      const hadFocus = document.activeElement === b;
      browseState.t = String(c.type_id);
      browseState.channel = browseState.t ? '' : 'latest'; /* 全部=最新频道；长尾分类退出频道 */
      renderBrowseChannels();
      browseState.filters.genre = '';
      resetBrowseCursor();
      renderBrowseCats(hadFocus ? 'selected' : null);
      renderBrowseFilters();
      loadBrowse(true);
    });
    if (focusWhat === 'selected' && String(c.type_id) === browseState.t) focusBtn = b;
    box.appendChild(b);
  });
  if (all.length > visible.length || browseState.catsExpanded) {
    const more = document.createElement('button');
    more.className = 'cats-toggle';
    more.textContent = browseState.catsExpanded ? '收起 ▴' : '更多分类 ▾';
    more.setAttribute('aria-expanded', browseState.catsExpanded ? 'true' : 'false');
    more.addEventListener('click', () => {
      browseState.catsExpanded = !browseState.catsExpanded;
      try { localStorage.setItem('meowBrowseCatsExpanded', browseState.catsExpanded ? '1' : '0'); } catch { /* 存不了就只管本次 */ }
      renderBrowseCats('toggle');
    });
    if (focusWhat === 'toggle') focusBtn = more;
    box.appendChild(more);
  }
  /* 重渲染后把焦点还给原按钮，遥控/键盘不用重新找位置 */
  if (focusBtn) focusBtn.focus();
}
/* TV 遥控确认键：按钮本身可聚焦（原生 tabindex），但 DPAD_CENTER
   在部分 WebView 不生成 click，委托补一刀；preventDefault 挡掉
   Enter 的原生 click，避免双触发。 */
$('#browseCats').addEventListener('keydown', e => {
  if (!IS_TV || e.repeat) return;
  const b = e.target.closest ? e.target.closest('button') : null;
  if (!b) return;
  if (e.key === 'Enter' || e.keyCode === 23 || e.keyCode === 66) {
    e.preventDefault();
    b.click();
  }
});
async function loadCategories() {
  const srcAtStart = browseState.src;
  renderBrowseFilters();
  try {
    const data = await api('/api/categories?src=' + encodeURIComponent(srcAtStart));
    if (browseState.src !== srcAtStart) return; /* 已换源，旧响应作废 */
    browseState.catsSrc = srcAtStart;
    browseState.cats = [{ type_id: '', type_name: '全部' }].concat(data.categories || []);
    browseState.channels = data.channels || [];
    /* 换源后原选中分类不存在（或源改了分类）→ 回全部，不错乱 */
    if (!browseState.cats.some(c => String(c.type_id) === browseState.t)) browseState.t = '';
    /* 频道在新源不可用 → 回落最新；频道可用就保持（换源不换频道） */
    if (browseState.channel && browseState.channel !== 'latest' &&
        !browseState.channels.some(c => c.key === browseState.channel && c.available)) {
      browseState.channel = 'latest';
    }
    renderBrowseChannels();
    renderBrowseCats(null);
  } catch {
    /* 分类拉不到也能直接看全部；但别的源的旧标签墙不能留着误点 */
    if (browseState.catsSrc !== srcAtStart) {
      browseState.cats = []; browseState.t = ''; browseState.channels = [];
      $('#browseCats').innerHTML = '';
      renderBrowseChannels();
    }
  }
  resetBrowseCursor();
  loadBrowse(true);
}
async function loadBrowse(reset) {
  if (browseState.loading) return;
  browseState.loading = true;
  const grid = $('#browseGrid');
  const pager = $('#browsePager');
  if (reset) grid.innerHTML = '<div class="empty">正在翻…</div>';
  try {
    const src = enabledVodSources().find(s => s.url === browseState.src) || { name: '', url: browseState.src };
    const f = browseState.filters;
    const q = '/api/browse?src=' + encodeURIComponent(browseState.src) +
      '&t=' + encodeURIComponent(browseState.t) +
      '&channel=' + encodeURIComponent(browseState.t ? '' : (browseState.channel || '')) +
      '&pg=' + browseState.cursor +
      '&sort=' + encodeURIComponent(f.sort) + '&genre=' + encodeURIComponent(f.genre) +
      '&area=' + encodeURIComponent(f.area) + '&lang=' + encodeURIComponent(f.lang) +
      '&year=' + encodeURIComponent(f.year);
    const data = await api(q);
    if (data.sortAvail) {
      const changed = JSON.stringify(data.sortAvail) !== JSON.stringify(browseState.sortAvail);
      browseState.sortAvail = data.sortAvail;
      if (changed) renderBrowseFilters();
    }
    browseState.hasMore = !!data.hasMore;
    browseState.cursor = data.nextPg || 0;
    const items = (data.items || []).filter(it => {
      const id = String(it.vod_id);
      if (browseState.ids.has(id)) return false;
      browseState.ids.add(id);
      return true;
    });
    if (reset) grid.innerHTML = '';
    items.forEach(it => grid.appendChild(makeCard(it, src)));
    browseState.loaded += items.length;
    if (!browseState.loaded) {
      grid.innerHTML = '<div class="empty">' + (browseState.hasMore
        ? '这一段没筛到符合的，点下面加载更多继续往后找'
        : '没有符合筛选的片子，换个条件试试') + '</div>';
    }
    pager.innerHTML = '';
    const info = document.createElement('span');
    let note = '已加载 ' + browseState.loaded + ' 部';
    if (data.filtered) note += ' · 已往后筛 ' + (data.scanned || 1) + ' 页源数据';
    if ((f.sort === 'hot' || f.sort === 'score') && browseState.sortAvail && !browseState.sortAvail[f.sort]) {
      note += ' · 该源未提供' + (f.sort === 'hot' ? '热度' : '评分') + '数据，按最新显示';
    }
    info.textContent = note;
    pager.appendChild(info);
    if (browseState.hasMore) {
      const more = document.createElement('button');
      more.className = 'mini-btn'; more.textContent = '加载更多';
      more.onclick = () => loadBrowse(false);
      pager.appendChild(more);
    }
  } catch (err) {
    if (reset) grid.innerHTML = '<div class="empty">' + esc(err.message) + '</div>';
    else toast(err.message);
  } finally {
    browseState.loading = false;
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
  const alive = idx.filter(li => e.states.get(li) !== false);
  // v1.1 选线探速：活线组内按探测延迟升序（无延迟数据保持原序，sort 稳定）
  if (e.ms) alive.sort((a, b) => (e.ms.has(a) ? e.ms.get(a) : 1e9) - (e.ms.has(b) ? e.ms.get(b) : 1e9));
  return alive.concat(idx.filter(li => e.states.get(li) === false));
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
  if (!src || !detail || !(detail.lines || []).length) return null;
  const key = probeKeyFor(src, detail);
  // 结论只新鲜 5 分钟（v1.0.6 修「探活结果不刷新」）：过期后重新
  // 探一遍——线路会恢复、也会新坏，一次结论用一整个会话不靠谱。
  // 正在探的（done=false）不打断。
  const existing = probeCache.get(key);
  if (existing && (!existing.done || Date.now() - existing.ts < PROBE_TTL_MS)) return existing;
  const entry = { done: false, ts: Date.now(), states: new Map(), ms: new Map(), promise: null };
  probeCache.set(key, entry);
  const jobs = (detail.lines || []).map((line, li) => {
    const ep0 = line.episodes && line.episodes[0];
    if (!ep0 || !ep0.url) { entry.states.set(li, false); return Promise.resolve(); }
    return fetch('/api/probe?url=' + encodeURIComponent(ep0.url) + '&src=' + encodeURIComponent(src.url))
      .then(async r => {
        if (!r.ok) return false; // 探测接口都拒了的地址，播放多半也没戏
        const d = await r.json().catch(() => null);
        if (d && typeof d.ms === 'number') entry.ms.set(li, d.ms); // v1.1 探速：活线按延迟排序
        return d ? !!d.ok : true; // 接口自己抽风时不冤枉线路
      })
      .catch(() => true) // 连探测接口都连不上，更不能怪线路
      .then(ok => entry.states.set(li, ok));
  });
  entry.promise = Promise.all(jobs).then(() => {
    entry.done = true;
    onProbesDone(src, detail);
  });
  return entry;
}
/* 首播选线有界等待：探完即走，最多等 timeoutMs——探测结论（活线+
   延迟排序）真正参与第一次选线，而不是播起来了才排好。超时就按
   已有信息选（pickAutoPlay 对未探完的结论本就保守），绝不无限等。 */
function waitForProbes(src, detail, timeoutMs) {
  const entry = ensureProbes(src, detail);
  if (!entry || entry.done || !entry.promise) return Promise.resolve();
  if (((detail && detail.lines) || []).length < 2) return Promise.resolve();
  return Promise.race([
    entry.promise,
    new Promise(resolve => setTimeout(resolve, timeoutMs)),
  ]);
}
// 探测落地后刷新还停在这部片子上的界面：详情页重排线路，
// 播放页只刷新 chip 顺序与样式——正在播的线路绝不在这里动。
function onProbesDone(src, detail) {
  if (!currentDetail || currentDetail.src !== src || currentDetail.detail !== detail) return;
  if (!$('#view-detail').classList.contains('hidden')) renderDetail();
  if (playCtx && playCtx.detail === detail && !$('#view-play').classList.contains('hidden')) renderPlaySide();
}

let detailAutoPlay = null;
let playReturnView = 'home'; /* 同页播放的返回落点（列表页） */
/* 自动选线：有续播记录按记录（线路已探死则换同集活线），否则
   探测排序第一条（活线在前）第一集。用户主路径只点海报。 */
function pickAutoPlay(src, detail) {
  const lines = detail.lines || [];
  if (!lines.length) return null;
  const saved = resumeMap()[resumeKey(src, String(detail.vod_id))];
  if (saved && lines[saved.line] && lines[saved.line].episodes[saved.ep]) {
    let line = saved.line;
    if (lineProbeState(src, detail, line) === false) {
      const alt = firstOkLineWithEp(src, detail, saved.ep, line);
      if (alt != null) line = alt;
    }
    return { line, ep: saved.ep, pos: saved.pos };
  }
  for (const li of lineDisplayOrder(src, detail)) {
    if (lines[li].episodes.length) return { line: li, ep: 0, pos: 0 };
  }
  return null;
}
let openDetailSeq = 0;
async function openDetail(src, id, autoplay) {
  const mySeq = ++openDetailSeq;
  const wantAutoPlay = autoplay || null;
  detailAutoPlay = wantAutoPlay;
  if (currentView !== 'detail' && currentView !== 'play') playReturnView = currentView;
  /* 详情播放同页（非 TV）：点海报直接进播放页，详情信息在播放页
     下方；TV 冻结线保持原详情页流程。无播放地址时回落详情页
     说明原因。 */
  const directPlay = !IS_TV && !!autoplay;
  if (directPlay) {
    showView('play');
    $('#playTitle').textContent = '正在拿详情…';
    $('#playMsg').textContent = '';
    $('#playDetailInfo').innerHTML = '';
    $('#playLines').innerHTML = '';
    $('#playEps').innerHTML = '';
  } else {
    showView('detail');
    $('#detailBody').innerHTML = '<div class="empty">正在拿详情…</div>';
  }
  /* 竞态防护：等详情/探测期间用户切走（点别的片子会让 seq 过期，
     点导航离开播放/详情页会让 currentView 变样）就整单放弃，
     绝不把人拽回来误播。 */
  const stillCurrent = () => mySeq === openDetailSeq &&
    (currentView === 'play' || currentView === 'detail');
  try {
    const detail = await api('/api/detail?src=' + encodeURIComponent(src.url) + '&id=' + encodeURIComponent(id));
    if (!stillCurrent()) return;
    currentDetail = { src, detail };
    ensureProbes(src, detail);
    let target = null;
    if (wantAutoPlay === 'auto') {
      /* 有续播记录的按记录走、不等探测（续播落点不受选线影响）；
         没记录才有界等探速结论（最多 2.5 秒，探完即走），让
         第一次就选上活着且最快的线路。 */
      const saved = resumeMap()[resumeKey(src, String(detail.vod_id))];
      const hasResume = saved && detail.lines[saved.line] &&
        detail.lines[saved.line].episodes[saved.ep];
      if (!hasResume) {
        if (directPlay) $('#playMsg').textContent = '正在选最快的线路…';
        await waitForProbes(src, detail, 2500);
        if (!stillCurrent()) return;
      }
      target = pickAutoPlay(src, detail);
    } else if (wantAutoPlay) {
      let { line, ep } = wantAutoPlay;
      const wantPos = wantAutoPlay.pos;
      /* 探测结论还在（同一会话里看过这部片子）：原定线路若已探死，
         默认播放就落到第一条活着且有同一集的线路上，别让用户对着
         死线路干等。没有缓存结论时按原样播，不自作主张。 */
      if (lineProbeState(src, detail, line) === false) {
        const alt = firstOkLineWithEp(src, detail, ep, line);
        if (alt != null) line = alt;
      }
      if (detail.lines[line] && detail.lines[line].episodes[ep]) {
        target = { line, ep, pos: wantPos };
      }
    }
    if (mySeq === openDetailSeq) detailAutoPlay = null;
    if (target) {
      /* 从历史/继续观看点进来的，把上次进度直接交给 startPlay
         （pendingSeek 优先于一切落点逻辑）：startPlay 里按线路
         匹配续播记录的老路子，遇上探活换线就落空、进度丢失
         （Si 首测实锤）。点名续播就该按点名的位置落座。 */
      if (target.pos > 5) pendingSeek = target.pos;
      startPlay(target.line, target.ep);
      return;
    }
    /* 没得播（源没给播放地址）：回落详情页说明，不留在空播放页 */
    if (directPlay && IS_ANDROID && navStack[navStack.length - 1] === 'play') navStack.pop();
    renderDetail();
    showView('detail');
  } catch (err) {
    if (!stillCurrent()) return;
    detailAutoPlay = null;
    if (directPlay) {
      $('#playTitle').textContent = '';
      $('#playMsg').textContent = err.message;
    } else {
      $('#detailBody').innerHTML = '<div class="empty">' + esc(err.message) + '</div>';
    }
  }
}
$('#detailBack').addEventListener('click', () => {
  if (IS_ANDROID && window.meowHandleBack()) return;
  showView('home');
});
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
      b.dataset.line = li; b.dataset.ep = 0; // TV 焦点引擎精确落集
      if (isDead) b.classList.add('dead');
      b.addEventListener('click', () => startPlay(li, 0));
      grid.appendChild(b);
    } else {
      line.episodes.forEach((ep, ei) => {
        const b = document.createElement('button');
        b.textContent = ep.name;
        b.dataset.line = li; b.dataset.ep = ei; // TV 焦点引擎精确落集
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
  if (historySuppressedKey === src.url + '|' + String(detail.vod_id)) return;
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
  historySuppressedKey = null;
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
  linesExpanded = true; /* 失败时把换线入口展开，不让用户找 */
  renderPlaySide();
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
  linesExpanded = true; /* 失败时把换线入口展开，不让用户找 */
  renderPlaySide();
  const manual = firstOkLineWithEp(playCtx.src, playCtx.detail, playCtx.ep, playCtx.line);
  if (manual == null || deadLinesThisPlay.has(manual)) return;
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
/* 播放页同页详情：简介/主演/评分/收藏在播放器下方，桌面右侧栏
   选集、手机选集在播放器下方（play-layout 响应式已有）。 */
let playInfoKey = '';
function renderPlayInfo() {
  if (!currentDetail) return;
  const { src, detail } = currentDetail;
  const key = src.url + '|' + String(detail.vod_id);
  if (key === playInfoKey) return;
  playInfoKey = key;
  const box = $('#playDetailInfo');
  box.innerHTML = '';
  const rows = [
    ['评分', parseFloat(detail.vod_score) > 0 ? parseFloat(detail.vod_score).toFixed(1) : ''],
    ['类型', [detail.type_name, detail.vod_year, detail.vod_area].filter(Boolean).join(' · ')],
    ['状态', detail.vod_remarks],
    ['主演', detail.vod_actor],
    ['导演', detail.vod_director],
    ['来源', srcDisplayName(src)],
  ].filter(r => r[1]);
  const meta = document.createElement('div');
  meta.className = 'play-detail-meta';
  meta.innerHTML = rows.map(r => `<p>${esc(r[0])}：<b>${esc(r[1])}</b></p>`).join('');
  box.appendChild(meta);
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
      toast(res.favorited ? '收藏好了' : '取消收藏了');
      updateFavBtn(favBtn, res.favorited);
    } catch (e) { toast(e.message); }
  });
  box.appendChild(favBtn);
  if (detail.vod_content) {
    const desc = document.createElement('div');
    desc.className = 'detail-desc';
    desc.textContent = detail.vod_content;
    box.appendChild(desc);
  }
}
function startPlay(lineIdx, epIdx) {
  if (!currentDetail) return;
  const { src, detail } = currentDetail;
  const line = detail.lines[lineIdx];
  if (!line || !line.episodes[epIdx]) return;
  if (!playCtx || playCtx.detail !== detail || playCtx.ep !== epIdx) deadLinesThisPlay = new Set();
  if (!playCtx || playCtx.detail !== detail) linesExpanded = false;
  historySuppressedKey = null; // 用户主动点播 = 重新开始记录
  tvArrowLast = null; // 切集（含片尾自动下一集）后双击状态清零，防叠跳两集
  if (tvPress) { clearTimeout(tvPress.timer); tvPress = null; }
  playCtx = { src, detail, line: lineIdx, ep: epIdx };
  showView('play');
  const epName = epDisplayName(detail, lineIdx, epIdx);
  $('#playTitle').textContent = epName ? detail.vod_name + ' · ' + epName : detail.vod_name;
  /* 藏线路：正常播放不报线路名，只露来源；线路只在失败/换线时出现 */
  $('#playMsg').textContent = srcDisplayName(src) ? '来源：' + srcDisplayName(src) : '';
  if (pendingPlayMsg) { $('#playMsg').textContent = pendingPlayMsg; pendingPlayMsg = null; }
  renderPlayInfo();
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
    hls = new Hls(IS_TV ? { maxBufferLength: 30, capLevelToPlayerSize: true } : { maxBufferLength: 60 });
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
  if (IS_TV) {
    /* TV 焦点要有落点：当前集按钮（侧栏重建后旧焦点已失效），
       没有侧栏就落播放钮。OK/方向键走捕获接管，不靠焦点。 */
    const cur = document.querySelector('#playEps button.active') || $('#pbPlay');
    if (cur) cur.focus();
  } else if (document.activeElement && document.activeElement !== document.body) {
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
let linesExpanded = false;
function renderPlaySide() {
  const linesBox = $('#playLines');
  linesBox.innerHTML = '';
  // 藏线路：只有一条线路时不露任何线路 UI；多线路收进「换线」
  // 次级入口，默认折叠，点开才摆线路 chip。TV 冻结线保持原样
  // （chip 直接露，遥控少走一步）。
  const multiLine = playCtx.detail.lines.length >= 2;
  linesBox.classList.toggle('hidden', !multiLine);
  if (multiLine) {
    const dead = deadLineSet(playCtx.src, playCtx.detail);
    const panel = document.createElement('div');
    panel.className = 'chips lines-panel';
    // 探测结论可用时活着的 chip 在前、死的沉底变灰；正在播的那条
    // 只是位置和样式变，绝不因为重排被换掉（li 仍是原始下标）。
    lineDisplayOrder(playCtx.src, playCtx.detail).forEach(li => {
      const line = playCtx.detail.lines[li];
      const b = document.createElement('button');
      b.textContent = lineLabel(li) + (dead.has(li) ? ' · 无响应' : '');
      b.title = line.from; // 原始线路代码只作悬停提示，供排查
      b.classList.toggle('active', li === playCtx.line);
      b.classList.toggle('dead', dead.has(li));
      b.addEventListener('click', () => startPlay(li, Math.min(playCtx.ep, line.episodes.length - 1)));
      panel.appendChild(b);
    });
    if (IS_TV) {
      linesBox.appendChild(panel);
    } else {
      const toggle = document.createElement('button');
      toggle.className = 'mini-btn lines-toggle';
      toggle.textContent = linesExpanded ? '收起线路 ▴' : '换线 ▾';
      toggle.setAttribute('aria-expanded', linesExpanded ? 'true' : 'false');
      toggle.addEventListener('click', () => { linesExpanded = !linesExpanded; renderPlaySide(); });
      linesBox.appendChild(toggle);
      panel.classList.toggle('hidden', !linesExpanded);
      linesBox.appendChild(panel);
    }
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
      b.dataset.line = playCtx.line; b.dataset.ep = ei; // TV 焦点引擎精确落集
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
  if (IS_ANDROID && window.meowHandleBack()) return;
  if (IS_TV) {
    if (currentDetail) renderDetail(); // 带上探测结论的最新排法再回去
    showView('detail');
    return;
  }
  /* 同页播放：返回直接回列表（来时那页），不再绕详情页 */
  showView(playReturnView || 'home');
  renderViewOnReturn(playReturnView || 'home');
});
$('#playBack').textContent = IS_TV ? '← 返回详情' : '← 返回';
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
   movement or pause brings them right back.
   TV（2026-12-16 真机反馈全屏进度条不隐藏）：遥控无 hover 概念，
   但盒子指针常驻画面上会让 .video-wrap:hover 把控制条顶回来
   （CSS 里 platform-tv 的 idle 规则压过 hover）；JS 侧 TV 单独
   计时 3 秒，任意遥控按键先唤出再重置计时（不吞按键动作），
   暂停/缓冲/报错/弹窗打开时常显。桌面/手机维持原 2.6 秒逻辑。 */
let idleTimer = null;
let tvChromeHold = false; /* TV：缓冲/报错期间钉住控制条 */
function tvOverlayOpen() {
  return $$('.modal, .play-overlay').some(m => !m.classList.contains('hidden'));
}
function showPlayerChrome() {
  var playLayoutEl = document.querySelector('.play-layout');
  if (playLayoutEl) playLayoutEl.classList.remove('idle');
}
function armIdleFade() {
  clearTimeout(idleTimer);
  showPlayerChrome();
  if (IS_TV && (tvChromeHold || video.paused || video.ended)) return;
  idleTimer = setTimeout(() => {
    if (!playCtx || video.paused || video.ended) return;
    if (IS_TV && (tvChromeHold || tvOverlayOpen())) {
      /* 浮层/缓冲期间不隐藏；轮询复查，浮层关掉后约 1 秒内
         恢复隐藏计时（关浮层的按键本身也会重新 arm） */
      idleTimer = setTimeout(armIdleFade, 1000);
      return;
    }
    var playLayoutEl2 = document.querySelector('.play-layout');
    if (playLayoutEl2) playLayoutEl2.classList.add('idle');
  }, IS_TV ? 3000 : 2600);
}
document.addEventListener('mousemove', () => {
  if (playCtx && !$('#view-play').classList.contains('hidden')) armIdleFade();
});
if (IS_TV) {
  /* 任意遥控按键（方向/OK/返回/菜单/媒体键）先唤出控制条并
     重置计时；只 arm 不拦截，OK 暂停、左右快进等动作照常执行，
     第一次按键不被吞。捕获阶段注册但不 stopPropagation。 */
  document.addEventListener('keydown', () => {
    if (playCtx && !$('#view-play').classList.contains('hidden')) armIdleFade();
  }, true);
  video.addEventListener('waiting', () => { tvChromeHold = true; armIdleFade(); });
  video.addEventListener('stalled', () => { tvChromeHold = true; armIdleFade(); });
  video.addEventListener('error', () => { tvChromeHold = true; armIdleFade(); });
  video.addEventListener('playing', () => { tvChromeHold = false; armIdleFade(); });
}
video.addEventListener('pause', () => {
  clearTimeout(idleTimer);
  showPlayerChrome();
});
video.addEventListener('ended', () => {
  if (!IS_TV) return; /* 桌面/手机维持原行为 */
  clearTimeout(idleTimer);
  showPlayerChrome();
});
video.addEventListener('play', armIdleFade);

/* 安卓常亮（test7 审计）：竖屏小窗播放也要防息屏，不只全屏。
   播放中请求常亮，暂停/播完释放；全屏的常亮由壳独立持有，
   两边任一成立屏幕就不睡。桌面无此桥，静默跳过。 */
function setKeepScreenOn(on) {
  if (!IS_ANDROID || !window.MeowWatchAndroid
      || typeof window.MeowWatchAndroid.setKeepScreenOn !== 'function') return;
  try { window.MeowWatchAndroid.setKeepScreenOn(on); } catch (e) { /* 旧壳无此方法 */ }
}
video.addEventListener('playing', () => setKeepScreenOn(true));
video.addEventListener('pause', () => setKeepScreenOn(false));
video.addEventListener('ended', () => setKeepScreenOn(false));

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
  } else if (IS_TV) {
    armIdleFade(); /* TV 退全屏后播放中仍按 3 秒隐藏 */
  } else {
    clearTimeout(idleTimer);
    var playLayoutEl = document.querySelector('.play-layout');
    if (playLayoutEl) playLayoutEl.classList.remove('idle');
    /* 安卓手机退全屏兜底（Scott 2026-12-30 截图：退全屏后播放页
       像滚到视频下方、布局乱）：方向恢复/系统栏回来需要时间，
       页面重排后把主滚动区滚回顶部，保证视频在首屏。立即一帧
       + 旋转落定后再补一次；只限手机端，桌面/TV 不动。 */
    if (IS_ANDROID && !IS_TV) {
      var scrollPlayTop = function () {
        var mainEl = document.querySelector('main');
        if (mainEl) mainEl.scrollTop = 0;
      };
      if (window.requestAnimationFrame) requestAnimationFrame(scrollPlayTop);
      setTimeout(scrollPlayTop, 400);
    }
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
/* TV 双击左右键跳集（2026-12-16 Si 真机反馈片尾连点右键无效——
   此前双击跳集未实现，连按只是被 seekKey 合并成快进，片尾夹紧
   后毫无反应）。方案定版：双击右=下一集、双击左=上一集，单击
   仍 ±5 秒。取舍：单击立即快进不等待判定（手感不拖），450ms 内（手机遥控 App 连点比实体遥控慢，窗口放宽）
   第二下同向改判跳集——第一下的 5 秒快进随切集自然覆盖，不回滚。
   长按连发（repeat）只快进不算双击。片尾 ended 状态同样生效；
   自动下一集已先跳走时 startPlay 已清状态，第二下只算新一集的
   单击快进，不叠跳两集。桌面/手机不走这里。 */
function tvJumpEpisode(dir) {
  if (!playCtx) return;
  const line = playCtx.detail.lines[playCtx.line];
  const eps = (line && line.episodes) || [];
  const target = playCtx.ep + dir;
  if (lineKind(line) !== 'episodes' || target < 0 || target >= eps.length) {
    toast(dir > 0 ? '已是最后一集' : '已是第一集');
    return;
  }
  /* 取消第一下攒下的待刷快进，免得落到新一集上 */
  clearTimeout(seekTimer);
  seekTimer = null;
  seekAccum = 0;
  const saved = resumeMap()[resumeKey(playCtx.src, String(playCtx.detail.vod_id))];
  startPlay(playCtx.line, target);
  /* 历史/续播立刻落到新一集（有该集旧进度则保留，否则从片头记） */
  saveResume(saved && saved.line === playCtx.line && saved.ep === target && saved.pos > 5
    ? saved.pos : (settings.skipIntro || 0));
  armIdleFade(); /* 控制条唤出，播放后 3 秒自动隐藏 */
  const epName = epDisplayName(playCtx.detail, playCtx.line, target);
  toast(epName ? '已切到 ' + epName : (dir > 0 ? '下一集' : '上一集'));
}
/* 长按快进（跳广告）：步进随按住时长加速，目标不越过已缓冲
   范围（方案既定：不硬跳未加载段）。seekKey 的合并机制会把
   连发累加、停手一次跳完；这里只负责算步长与缓冲夹紧。 */
function tvLongSeek(dir, heldMs) {
  const step = heldMs < 1000 ? 5 : heldMs < 2500 ? 10 : 15;
  if (dir > 0 && video.buffered && video.buffered.length) {
    let bufEnd = 0;
    for (let i = 0; i < video.buffered.length; i++) {
      if (video.buffered.end(i) > bufEnd) bufEnd = video.buffered.end(i);
    }
    const target = video.currentTime + seekAccum + step;
    if (bufEnd > video.currentTime && target > bufEnd) {
      const room = Math.floor(bufEnd - video.currentTime - seekAccum);
      if (room > 0) seekKey(room);
      toast('快进至 ' + fmtTime(Math.min(bufEnd, video.duration || bufEnd)) + '（缓冲边缘）');
      return;
    }
  }
  seekKey(dir * step);
  const t = Math.min(Math.max(0, video.currentTime + seekAccum), video.duration || 0);
  toast((dir > 0 ? '快进至 ' : '快退至 ') + fmtTime(t));
}
/* 按压状态机（2026-12-16 Si 真机反馈：非全屏长按右键跳广告
   误触跳集）。旧逻辑只看两次 keydown 间隔——长按时遥控连发
   若 repeat 标记不可靠（手机遥控 App / WebView 83 均可能把
   连发报成普通 keydown），第二下落在 450ms 窗口内就被判
   双击跳集。新逻辑用按压时长区分：双击只认两次短点按
   （keydown→keyup <250ms），跳集在第二次松开时触发；任一
   次按压超过 250ms（定时器判定，不依赖 keyup/repeat 到达）
   或出现 repeat，立即转长按：取消跳集候选、持续加速快进，
   松开后也不留候选，紧跟的短按不跳集。keyup 丢失时靠
   250ms 定时器转长按、下一记 keydown 按长按续发处理。
   2026-12-19 Si 真机反馈长按仍概率误跳：离散连发间隔
   130~260ms 时，每记连发都被当「keyup 丢失的第二下」重置
   260ms 定时器，长按判定永不触发，松开时按最后一次重置
   算短按、second 又在，连发抖动决定跳不跳。修法：按压链
   保留最初按下时刻 chainAt，连发重置不刷新长按计时基准，
   链龄满 250ms 立即转长按；hold 中 keyup+keydown 快速
   反弹（间隔 <=50ms 且前段已按 >=150ms）按同一长按链续，
   不冒充双击第二下。 */
function tvPressLong() {
  if (!tvPress || tvPress.long) return;
  tvPress.long = true;
  tvPress.second = false;
  tvArrowLast = null;
}
function tvArrowKey(dir, repeat) {
  const now = Date.now();
  if (tvPress && tvPress.dir === dir) {
    /* 同键未松开又来 keydown：repeat 连发，或 repeat 标记丢失的
       离散连发，或 keyup 丢失后的第二下点按。间隔 <130ms 是
       连发节奏；已转长按的一律长按续发；只有未转长按且间隔
       够开，才可能是 keyup 丢失的第二下短点按。 */
    if (!repeat && !tvPress.long && now - tvPress.lastAt >= 130
        && now - tvPress.chainAt < 250) {
      clearTimeout(tvPress.timer);
      const second = !!(tvArrowLast && tvArrowLast.dir === dir && now - tvArrowLast.upAt <= 450)
        || tvPress.second;
      const chainAt = tvPress.chainAt; /* 链龄不刷新：定时器按链首算 */
      tvPress = { dir, downAt: now, lastAt: now, chainAt, reps: tvPress.reps + 1,
        long: false, second,
        timer: setTimeout(tvPressLong, Math.max(0, chainAt + 260 - now)) };
      seekKey(dir * 5);
      return;
    }
    tvPress.lastAt = now;
    tvPressLong();
    tvLongSeek(dir, now - tvPress.chainAt);
    return;
  }
  if (repeat) { /* 无按压记录的连发（keyup/首下丢失）：按长按处理 */
    tvPress = { dir, downAt: now - 300, lastAt: now, chainAt: now - 300, reps: 1,
      long: true, second: false, timer: null };
    tvArrowLast = null;
    tvLongSeek(dir, 300);
    return;
  }
  if (tvPress) clearTimeout(tvPress.timer);
  let second = !!(tvArrowLast && tvArrowLast.dir === dir && now - tvArrowLast.upAt <= 450);
  let chainAt = now;
  if (second && now - tvArrowLast.upAt <= 50
      && tvArrowLast.upAt - tvArrowLast.downAt >= 150) {
    /* hold 中按键反弹：前段已按够久、间隔又极短，是同一长按
       链的抖动不是双击第二下，链龄接着前段算。 */
    second = false;
    chainAt = tvArrowLast.downAt;
  }
  tvPress = { dir, downAt: now, lastAt: now, chainAt, reps: 0, long: false, second,
    timer: setTimeout(tvPressLong, Math.max(0, chainAt + 260 - now)) };
  seekKey(dir * 5); /* 单击立即快进，不等双击判定 */
}
function tvArrowKeyUp(dir) {
  if (!tvPress || tvPress.dir !== dir) return;
  const now = Date.now();
  const held = now - tvPress.downAt;
  const wasLong = tvPress.long || held >= 250
    || (tvPress.reps > 0 && now - tvPress.chainAt >= 250);
  const second = tvPress.second;
  const chainAt = tvPress.chainAt;
  clearTimeout(tvPress.timer);
  tvPress = null;
  if (wasLong) { tvArrowLast = null; return; } /* 长按松开不留候选 */
  if (second) { tvArrowLast = null; tvJumpEpisode(dir); return; }
  tvArrowLast = { dir, upAt: now, downAt: chainAt };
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
  if (IS_TV) return; /* TV 焦点不能丢：blur 后遥控导航从头来 */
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
if (IS_TV) pbSeek.tabIndex = -1; /* 进度走左右键，滑杆不抢焦点 */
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
  if (IS_TV) return; /* TV 版没有画中画（按钮已隐藏，双保险） */
  if (IS_ANDROID && window.MeowWatchAndroid) {
    // Android WebView 不支持 HTML5 PiP，走原生画中画（壳层桥）。
    // 把视频真实尺寸和屏幕位置传给壳：比例对了，大窗才是满画
    // 面而不是黑边；窗口大小本身归系统管（双击档位/双指缩放）。
    try {
      const v = $('#video');
      const r = v.getBoundingClientRect();
      const dpr = window.devicePixelRatio || 1;
      const ok = window.MeowWatchAndroid.enterPip(
        v.videoWidth || 16, v.videoHeight || 9,
        Math.round(r.left * dpr), Math.round(r.top * dpr),
        Math.round(r.right * dpr), Math.round(r.bottom * dpr));
      if (ok) return;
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
/* 安卓手机全屏左上角返回钮（Scott 2026-12-30，仿 B站）：复用
   fs-exit 按钮与既有点击链（退全屏停播放页），只换文案为「←」；
   显隐在 player-plus.css（暂停/唤出显示、播放 idle 隐藏）。
   桌面/TV 文案与位置不变。 */
if (IS_ANDROID && !IS_TV) {
  const fsExitBtnEl = $('#fsExitBtn');
  fsExitBtnEl.textContent = '←';
  fsExitBtnEl.setAttribute('aria-label', '退出全屏');
  fsExitBtnEl.title = '退出全屏';
}
video.addEventListener('dblclick', toggleFullscreen);
/* 播放键（空格 + 左右方向键）在捕获阶段就由播放页接管（先于一切
   目标元素处理）：以前放在冒泡阶段，焦点停在按钮上时浏览器会抢先
   把空格当"按下这个按钮"——停在「退出全屏」上就成了空格退全屏；
   方向键同理，焦点在倍速下拉上时还会去改倍速。捕获阶段拦下并
   阻断传播，这些键只做播放该做的事；按钮改用回车触发，鼠标
   点击不受影响。 */
/* TV 遥控确认键（OK 键）：进 WebView 后各家盒子给的键值不一，
   常见有 Enter / NumpadEnter / MediaPlayPause，keyCode 则有
   13（回车）、23（DPAD_CENTER）、66（ENTER）、85
   （MEDIA_PLAY_PAUSE）。TV1 真机实测方向键能到 JS、OK 键
   点了不暂停——因为旧逻辑只认空格。只在 TV 播放页接管，
   浏览页确认键选焦点、桌面回车激活按钮都不受影响。 */
function isTvConfirmKey(e) {
  if (!IS_TV) return false;
  if (e.key === 'Enter' || e.key === 'MediaPlayPause'
    || e.key === 'MediaPlay' || e.key === 'MediaPause') return true;
  if (e.code === 'Enter' || e.code === 'NumpadEnter') return true;
  const kc = e.keyCode || e.which || 0;
  return kc === 13 || kc === 23 || kc === 66 || kc === 85;
}
function playerKeyOwned(e) {
  if ($('#view-play').classList.contains('hidden')) return false;
  const tag = (e.target && e.target.tagName) || '';
  const isArrow = e.key === 'ArrowLeft' || e.key === 'ArrowRight'
    || e.key === 'ArrowUp' || e.key === 'ArrowDown';
  /* TV 非全屏播放中焦点可能落在进度/音量滑杆或选集按钮上：
     方向键一律走播放控制，不让滑杆抢键或焦点乱跳；选集浮层/
     弹窗打开时除外（那时方向键要走焦点选择）。 */
  if (IS_TV && isArrow) {
    if (typeof tvOverlayOpen === 'function' && tvOverlayOpen()) return false;
    if (tag === 'TEXTAREA' || (e.target && e.target.isContentEditable)) return false;
    return true;
  }
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return false;
  if (e.target && e.target.isContentEditable) return false;
  return e.code === 'Space' || e.key === ' ' || e.key === 'ArrowLeft' || e.key === 'ArrowRight'
    || e.key === 'ArrowUp' || e.key === 'ArrowDown' || isTvConfirmKey(e);
}
document.addEventListener('keydown', e => {
  if (!playerKeyOwned(e)) return;
  e.preventDefault();
  e.stopPropagation();
  if (IS_TV && typeof armIdleFade === 'function') armIdleFade(); /* 遥控唤出控制条 */
  if (e.key === 'ArrowLeft') { if (IS_TV) tvArrowKey(-1, e.repeat); else seekKey(-5); }
  else if (e.key === 'ArrowRight') { if (IS_TV) tvArrowKey(1, e.repeat); else seekKey(5); }
  else if (e.key === 'ArrowUp') volumeBy(0.05);
  else if (e.key === 'ArrowDown') volumeBy(-0.05);
  else if (!e.repeat) {
    /* MediaPlay/MediaPause 是定向键，只往对应状态切；其余
       （空格/OK/MediaPlayPause）都是暂停-播放切换 */
    if (e.key === 'MediaPlay') { if (video.paused) togglePlay(); }
    else if (e.key === 'MediaPause') { if (!video.paused) togglePlay(); }
    else togglePlay();
  }
}, true);
document.addEventListener('keyup', e => {
  // keyup 兜空格（按钮空格激活在松开时）与 TV 确认键，
  // 防止焦点按钮被激活造成双重动作。TV 方向键松开还要结算
  // 点按/长按状态机（短双击在第二次松开时跳集）。
  if (IS_TV && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
    && !$('#view-play').classList.contains('hidden')) {
    e.preventDefault();
    e.stopPropagation();
    tvArrowKeyUp(e.key === 'ArrowLeft' ? -1 : 1);
    return;
  }
  if (!playerKeyOwned(e)) return;
  if (!(e.code === 'Space' || e.key === ' ' || isTvConfirmKey(e))) return;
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
/* 安卓桥是异步回调式（系统文件选择器选完才回来），包成 Promise
   和桌面绑定同形：导出 resolve 一句可 toast 的话（取消为空），
   导入 resolve 'imported'（取消为空），失败 reject 带人话。 */
let backupPending = null;
window.meowBackupResult = (ok, msg) => {
  if (!backupPending) return;
  const p = backupPending;
  backupPending = null;
  if (ok) p.resolve(msg);
  else if (!msg) p.resolve(''); // 用户取消，安安静静
  else p.reject(new Error(msg));
};
function androidBackup(kind) {
  return new Promise((resolve, reject) => {
    backupPending = { resolve, reject };
    try {
      if (kind === 'export') window.MeowWatchAndroid.exportConfig();
      else window.MeowWatchAndroid.importConfig();
    } catch (e) {
      backupPending = null;
      reject(e);
    }
  });
}
const hasAndroidBackup = () => IS_ANDROID && window.MeowWatchAndroid
  && typeof window.MeowWatchAndroid.exportConfig === 'function';
if (IS_ANDROID) {
  const hint = document.querySelector('#configBackupPanel .hint');
  if (hint) hint.textContent = '把你的源、收藏和设置打包存到文件管理里，换手机也不怕。';
}
$('#exportCfgBtn').addEventListener('click', async () => {
  $('#backupMsg').textContent = '';
  try {
    let msg;
    if (hasAndroidBackup()) msg = await androidBackup('export');
    else if (typeof window.litevExportConfig === 'function') msg = await window.litevExportConfig();
    else { toast('这个功能要在软件窗口里用哦'); return; }
    if (msg) toast(msg);
  } catch (e) { toast(e.message || '导出失败啦，再试一次吧'); }
});
$('#importCfgBtn').addEventListener('click', () => $('#importModal').classList.remove('hidden'));
$('#importCancel').addEventListener('click', () => $('#importModal').classList.add('hidden'));
$('#importConfirm').addEventListener('click', async () => {
  $('#importModal').classList.add('hidden');
  try {
    let r;
    if (hasAndroidBackup()) r = await androidBackup('import');
    else if (typeof window.litevImportConfig === 'function') r = await window.litevImportConfig();
    else { toast('这个功能要在软件窗口里用哦'); return; }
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
/* 安卓氛围光默认关（test7 审计）：每 160ms 抽帧+大面积 blur 在手机
   上耗电发热。配置里 ambientGlow 缺省为开且分不清「用户开的」还是
   「默认的」，所以安卓端以本机 opt-in 标记为准：用户在设置里亲手
   打开过才跑；桌面维持原默认开。 */
function ambientEnabled() {
  if (!settings || settings.ambientGlow === false) return false;
  if (!IS_ANDROID) return true;
  try { return localStorage.getItem('meowAmbientAndroid') === '1'; }
  catch (e) { return false; }
}
function ambientTick() {
  const c = $('#ambientGlow');
  const bg = $('#ambientBg');
  if (!c && !bg) return;
  const v = $('#video');
  const want = ambientEnabled() && !ambient.dead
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
  if (IS_TV) customBtn.style.display = 'none'; /* TV 无自定义取色，色块一并藏 */
  customBtn.style.background = settings.customColor || '#888';
  customBtn.title = '自定义';
  customBtn.classList.toggle('active', settings.themeColor === 'custom');
  customBtn.addEventListener('click', () => { saveSettings({ themeColor: 'custom' }).then(renderSettingsPage); });
  sw.appendChild(customBtn);
  $('#customColor').value = settings.customColor || '#7c6cf0';
  $('#darkChk').checked = !!settings.dark;
  $('#ambientChk').checked = ambientEnabled();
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
$('#ambientChk').addEventListener('change', e => {
  if (IS_ANDROID) {
    try {
      if (e.target.checked) localStorage.setItem('meowAmbientAndroid', '1');
      else localStorage.removeItem('meowAmbientAndroid');
    } catch (err) { /* dom storage 不可用时本次会话仍按开关走 */ }
  }
  saveSettings({ ambientGlow: e.target.checked }).catch(() => {});
});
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
  /* 后端启动后会静默刷新默认订阅（24 小时节流，TV 同样）：源列表
     可能在开机后几秒被换新，这里悄悄重拉两次缓存跟上（只换数据，
     不打断正在看的页面；首页顺手重渲继续观看的来源名）。 */
  [6000, 25000].forEach(ms => setTimeout(() => {
    refreshStoreCache()
      .then(() => { if (currentView === 'home') renderHome(); })
      .catch(() => {});
  }, ms));
})();
