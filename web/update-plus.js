'use strict';
/* 喵看 v1.1 更新增强（在 app.js 之后加载，协调者在 index.html 里接线：
   <link rel="stylesheet" href="update-plus.css"> 放在 style.css 后，
   <script src="update-plus.js"></script> 放在 app.js 后）。
 *
 * 两件事：
 * 1. 安卓手机版在线更新：app.js 的 checkUpdate 在安卓上直接报「通道
 *    还没开通」，这里接管它——查 version.json 的 android 块、和壳里
 *    的 versionCode 比、下载走后端同一套断点续传/双源/慢速换源/哈希
 *    校验，下载完交给壳调系统安装器覆盖安装。TV（platform=tv）
 *    完全不碰，仍 U 盘更新。
 * 2. 桌面/安卓下载进度补一个速度显示（后端 status 新增 speedBps）。
 *
 * 与 app.js 的关系：只覆写 checkUpdate / pollUpdateStatus 两个全局
 * 函数（app.js 内部按名字调用，覆写后自动走新版），其余借用现成的
 * api/apiPost/toast/settings/更新弹窗 DOM，不复制逻辑。 */
(function () {
  var IS_PHONE = (typeof PLATFORM !== 'undefined' && PLATFORM === 'android');
  var bridge = window.MeowWatchAndroid || null;

  /* ---------- 2. 进度速度（全平台） ---------- */
  var origPoll = window.pollUpdateStatus;
  if (typeof origPoll === 'function') {
    window.pollUpdateStatus = async function () {
      await origPoll();
      try {
        var st = await api('/api/update/status');
        if (st.phase === 'downloading' && st.speedBps > 0) {
          var el = document.querySelector('#updProgText');
          if (el && el.textContent && el.textContent.indexOf('MB/s') < 0) {
            el.textContent += ' · ' + (st.speedBps / 1048576).toFixed(2) + ' MB/s';
          }
        }
      } catch (e) { /* 速度只是锦上添花，查不到不打扰 */ }
    };
  }

  if (!IS_PHONE) return; /* 桌面到此为止；TV 也不进安卓更新 */

  /* ---------- 1. 安卓在线更新 ---------- */
  var mwAndroid = null;      // version.json 的 android 块
  var mwPhase = 'idle';      // idle|downloading|install|permission|error
  var mwPollTimer = 0;
  var origCheckUpdate = window.checkUpdate;

  function mwBridgeReady() {
    return bridge && typeof bridge.appVersionCode === 'function'
      && typeof bridge.installUpdate === 'function';
  }

  function mwSetPhase(phase, msg) {
    mwPhase = phase;
    var now = $('#updNow'), cancel = $('#updCancel'),
      prog = $('#updProgress'), err = $('#updError');
    err.textContent = phase === 'error' ? (msg || '下载失败，请去官方下载') : '';
    if (phase === 'downloading') {
      prog.classList.remove('hidden');
      cancel.classList.remove('hidden');
      now.disabled = true; now.textContent = '下载中…';
    } else if (phase === 'install') {
      prog.classList.remove('hidden');
      cancel.classList.add('hidden');
      now.disabled = false; now.textContent = '立即安装';
    } else if (phase === 'permission') {
      prog.classList.remove('hidden');
      cancel.classList.add('hidden');
      now.disabled = false; now.textContent = '去开启安装权限';
      $('#updProgText').textContent =
        '更新包已下载好。还差一步：允许喵看安装应用，开启后回来点「立即安装」。';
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

  function mwStopPoll() {
    if (mwPollTimer) { clearInterval(mwPollTimer); mwPollTimer = 0; }
  }

  async function mwPoll() {
    var st;
    try { st = await api('/api/update/status'); } catch (e) { return; }
    if (st.phase === 'downloading') {
      var pct = st.total > 0 ? Math.floor(st.downloaded / st.total * 100) : 0;
      $('#updBar').style.width = pct + '%';
      $('#updProgText').textContent = '正在从 ' +
        (UPD_SOURCE_LABELS[st.source] || st.source || '') + ' 下载：' +
        (st.downloaded / 1048576).toFixed(1) + ' / ' +
        (st.total / 1048576).toFixed(1) + ' MB（' + pct + '%）' +
        (st.speedBps > 0 ? ' · ' + (st.speedBps / 1048576).toFixed(2) + ' MB/s' : '');
    } else if (st.phase === 'ready' && st.kind === 'apk') {
      mwStopPoll();
      $('#updBar').style.width = '100%';
      $('#updProgText').textContent = '下载完成，点「立即安装」覆盖安装（数据不会丢）。';
      mwSetPhase('install');
    } else if (st.phase === 'error') {
      mwStopPoll();
      mwSetPhase('error', '下载失败，请去官方下载');
    } else if (st.phase === 'available') { /* 取消后回到待下载 */
      mwStopPoll();
      mwSetPhase('idle');
    }
  }

  function mwOpenModal(am) {
    $('#updTitle').textContent = '发现新版本 v' + am.version;
    $('#updMeta').textContent = (am.size
      ? (am.size / 1048576).toFixed(1) + ' MB · ' : '') + '安卓版';
    $('#updNotes').textContent = am.notes || '';
    var box = $('#updSources');
    box.innerHTML = '';
    (am.downloads || []).forEach(function (d, i) {
      var lab = document.createElement('label');
      lab.className = 'chk';
      lab.style.marginRight = '14px';
      var rb = document.createElement('input');
      rb.type = 'radio'; rb.name = 'updSource'; rb.value = d.source;
      if (i === 0) rb.checked = true;
      lab.appendChild(rb);
      lab.appendChild(document.createTextNode(
        ' ' + (UPD_SOURCE_LABELS[d.source] || d.source)));
      box.appendChild(lab);
    });
    $('#updNoAuto').checked = !!settings && settings.autoUpdate === false;
    mwSetPhase('idle');
    $('#updateModal').classList.remove('hidden');
  }

  async function mwCheckUpdate(manual) {
    if (!mwBridgeReady()) {
      if (manual) toast('这个版本还不支持在线更新，请去官方下载');
      return null;
    }
    var data;
    try {
      data = await api('/api/update/check' + (manual ? '?force=1' : ''));
    } catch (e) {
      if (manual) toast('更新失败，请去官方下载');
      return null;
    }
    var verEl = $('#setVersion');
    if (verEl) verEl.textContent = '当前版本 v' + bridge.appVersionName();
    var am = data && data.latest && data.latest.android;
    /* 三种状态分清，别把占位块误报成「已是最新」：
       - android 块缺失/信息不全（占位块 size=0、sha256 空、
         downloads 空就是这种）→ 更新还没开通；
       - 块完整但 versionCode 不比当前新 → 已是最新；
       - 块完整且更新 → 弹窗。 */
    var complete = am && am.version && am.versionCode > 0
      && am.size > 0 && am.sha256 && String(am.sha256).length === 64
      && (am.downloads || []).length > 0;
    var usable = complete && am.versionCode > bridge.appVersionCode();
    if (usable) {
      mwAndroid = am;
      mwOpenModal(am);
    } else if (manual) {
      if (data && data.error) toast('更新失败，请去官方下载');
      else if (!complete) toast('安卓版在线更新还没开通，请去官方下载');
      else toast('已经是最新版啦（v' + bridge.appVersionName() + '）');
    }
    return data;
  }

  /* 接管 app.js 的检查入口（设置页按钮按名字调用 checkUpdate）。 */
  window.checkUpdate = function (manual) { return mwCheckUpdate(manual); };

  /* 设置页版本号先填壳里的真实版本，别等查一次更新才显示
     （app.js 只在桌面 updInfo 到手后填，手机上一直是「…」）。 */
  if (mwBridgeReady()) {
    var verEl0 = $('#setVersion');
    if (verEl0) verEl0.textContent = '当前版本 v' + bridge.appVersionName();
  }

  /* 弹窗按钮：克隆替换掉 app.js 绑的桌面版处理（仅安卓手机走到
     这里，桌面/TV 的按钮原样不动）。 */
  function mwRebind(id, handler) {
    var old = document.querySelector(id);
    if (!old) return;
    var fresh = old.cloneNode(true);
    old.parentNode.replaceChild(fresh, old);
    fresh.addEventListener('click', handler);
  }
  mwRebind('#updNow', async function () {
    if (mwPhase === 'permission') {
      if (bridge && typeof bridge.openInstallPermissionSettings === 'function') {
        bridge.openInstallPermissionSettings();
      }
      mwSetPhase('install'); /* 回来后点「立即安装」再走一遍权限检查 */
      return;
    }
    if (mwPhase === 'install') {
      $('#updProgText').textContent = '正在打开系统安装器…';
      bridge.installUpdate();
      return;
    }
    var sel = document.querySelector('input[name="updSource"]:checked');
    mwSetPhase('downloading');
    try {
      await apiPost('/api/update/android/start', { source: sel ? sel.value : '', platform: 'android' });
    } catch (e) {
      mwSetPhase('error', '启动下载失败');
      return;
    }
    mwStopPoll();
    mwPollTimer = setInterval(mwPoll, 600);
    mwPoll();
  });
  mwRebind('#updCancel', async function () {
    try { await apiPost('/api/update/cancel', {}); } catch (e) { /* 轮询收尾 */ }
  });
  mwRebind('#updLater', function () {
    mwStopPoll();
    $('#updateModal').classList.add('hidden');
  });

  /* 壳的安装结果回调。 */
  window.meowUpdateResult = function (ok, message) {
    if (ok && message === 'installing') {
      $('#updProgText').textContent = '系统安装器已打开，按提示完成安装即可。';
      return;
    }
    if (!ok && message === 'need-permission') {
      mwSetPhase('permission');
      return;
    }
    if (!ok && message) {
      mwSetPhase('error', message);
    }
  };

  /* 启动后静默查一次（app.js 的自动检查在安卓上被 IS_ANDROID 挡住，
     这里补上同样的节奏：等 settings 就绪、尊重自动检查开关）。 */
  var mwAutoTries = 0;
  var mwAutoTimer = setInterval(function () {
    mwAutoTries++;
    if (typeof settings !== 'undefined' && settings) {
      clearInterval(mwAutoTimer);
      if (settings.autoUpdate !== false && !updTried) {
        updTried = true;
        setTimeout(function () { mwCheckUpdate(false); }, 3000);
      }
    } else if (mwAutoTries > 60) {
      clearInterval(mwAutoTimer);
    }
  }, 500);

  /* 供协调者/真机排查确认接管已生效（控制台可见，不影响界面）。 */
  window.__meowUpdatePlus = { android: true, origCheckUpdate: !!origCheckUpdate };
})();
