'use strict';
/* 喵看 TV 焦点引擎 + 扫码输入入口（v1.1 队列第 9、10 项）。
 *
 * 加载方式（协调者接线）：index.html 里 app.js 之后加
 *   <link rel="stylesheet" href="tv-focus.css">（head 里即可）
 *   <script src="tv-focus.js"></script>（紧跟 app.js）
 * 只在 IS_TV（?platform=tv）时生效，桌面/手机零影响。
 *
 * 与现有按键的分工（先查清再接管，不破坏播放页）：
 * - 播放页无浮层时方向键/OK 全归 app.js 的 playerKeyOwned 捕获
 *   接管（左右短按快进、双击跳集、长按加速、上下音量、OK 暂停），
 *   本引擎完全让路，一个键都不拦。
 * - 播放页有弹窗/浮层（.modal / .play-overlay 未 hidden）时
 *   app.js 主动放行方向键，本引擎只在浮层内部做空间导航。
 * - 浏览/详情/搜索/收藏/历史/设置等非播放页：方向键归本引擎
 *   按几何位置选焦；确认键卡片与分类 chips 已有 app.js 委托
 *   处理，本引擎不重复触发，只补普通按钮/复选框/Logo 的
 *   DPAD_CENTER（部分 WebView 不生成 click）。
 * - 文本输入框里左右键先走光标，顶到头/尾再空间移动；上下键
 *   直接空间移动（去结果/侧栏）。select 方向键空间移动，
 *   OK 打开原生下拉。
 *
 * 焦点记忆与返回落点：
 * - 每个视图记住最后聚焦的元素（稳定描述符：id / data-nav /
 *   卡片名+副标题 / 文本+同名序号），切回来或返回时落回原处；
 *   元素被重渲染换掉也能按描述符找回，找不回按原序号就近落。
 * - 详情回列表落原卡片；播放回详情落选集（优先协调者若给
 *   选集按钮加 data-line/data-ep 则按 playCtx 精确落，否则按
 *   详情页记住的选集按钮、再退到同名集数按钮）。
 * - 焦点丢失（重渲染把焦点元素删了、搜索提交后 blur 等）自动
 *   恢复，遥控永远有落点；到边不乱跳、不丢焦点。
 *
 * Chrome 83 兼容：不用 ?. / ?? / 逻辑赋值 / inset /
 * scroll-behavior:smooth / :focus-visible。滚动跟随手动算
 * scrollTop，不依赖 scrollIntoView 的 options 行为。
 *
 * 纯几何/记忆/决策逻辑抽成可测函数，node 自测见 tv-focus.test.js。
 */
(function (root) {
  /* ================= 纯逻辑（node 可测） ================= */

  function normalizeRect(r) {
    return {
      left: r.left, top: r.top, right: r.right, bottom: r.bottom,
      cx: (r.left + r.right) / 2, cy: (r.top + r.bottom) / 2,
      width: r.right - r.left, height: r.bottom - r.top,
      zone: r.zone || null
    };
  }

  function intervalGap(a1, a2, b1, b2) {
    if (a2 < b1) return b1 - a2;
    if (b2 < a1) return a1 - b2;
    return 0;
  }

  /* 候选评分：主轴（边缘间隙 + 中心距×0.5）+ 垂直轴间隙×3
   * + 垂直中心差×0.1。只用边缘间隙会让纵向重叠的斜候选主轴
   * 记 0 分（关怀按钮按上跳回卡片而不是侧栏导航）；只用中心
   * 距又会让搜索框按右斜落到正下方卡片而不是「搜一下」，
   * 两者各取一半（冒烟实测调的）。垂直间隙权重高，保证
   * 同行/同列优先于斜对角。方向上中心不严格越过当前中心
   * 的直接淘汰，到边无候选返回 null（调用方保持焦点）。
   * 方向过滤还要求候选中心越过当前元素边缘（容差 4px）：
   * 选集按钮宽度不一，下一行行首中心可能比当前略右，只看
   * 中心会被误判成右候选（第1集按右跳第13集，冒烟实测）。 */
  function scoreCandidate(cur, cand, dir) {
    var primary, perpGap, perpCenter;
    if (dir === 'right') {
      if (cand.cx <= cur.cx + 1 || cand.cx <= cur.right - 4) return null;
      primary = Math.max(0, cand.left - cur.right) + (cand.cx - cur.cx) * 0.5;
      perpGap = intervalGap(cur.top, cur.bottom, cand.top, cand.bottom);
      perpCenter = Math.abs(cand.cy - cur.cy);
    } else if (dir === 'left') {
      if (cand.cx >= cur.cx - 1 || cand.cx >= cur.left + 4) return null;
      primary = Math.max(0, cur.left - cand.right) + (cur.cx - cand.cx) * 0.5;
      perpGap = intervalGap(cur.top, cur.bottom, cand.top, cand.bottom);
      perpCenter = Math.abs(cand.cy - cur.cy);
    } else if (dir === 'down') {
      if (cand.cy <= cur.cy + 1 || cand.cy <= cur.bottom - 4) return null;
      primary = Math.max(0, cand.top - cur.bottom) + (cand.cy - cur.cy) * 0.5;
      perpGap = intervalGap(cur.left, cur.right, cand.left, cand.right);
      perpCenter = Math.abs(cand.cx - cur.cx);
    } else if (dir === 'up') {
      if (cand.cy >= cur.cy - 1 || cand.cy >= cur.top + 4) return null;
      primary = Math.max(0, cur.top - cand.bottom) + (cur.cy - cand.cy) * 0.5;
      perpGap = intervalGap(cur.left, cur.right, cand.left, cand.right);
      perpCenter = Math.abs(cand.cx - cur.cx);
    } else {
      return null;
    }
    return primary + perpGap * 3 + perpCenter * 0.1;
  }

  /* 纵向移动的列亲和：侧栏与内容区是两个纵向列，上下应优先
   * 留在本列（关怀按钮按上回侧栏导航、卡片顶行按上回搜索条，
   * 而不是斜跳到另一列几何更近的元素）。左右跨列是正常路径，
   * 不罚。zone 由 DOM 层标注（sidebar / main），纯逻辑只认
   * rect.zone 是否相同。 */
  var ZONE_PENALTY = 400;

  /* pickNext(rects, currentIndex, dir, opts) -> 下一个下标或 -1。
   * opts.wrapHorizontal：选集/分类这种多行小按钮网格，行尾按右
   * 绕到下一行行首、行首按左绕到上一行行尾（纯几何选不到，
   * 因为目标中心在反方向）。海报网格不开，到边停住。 */
  function pickNext(rects, currentIndex, dir, opts) {
    if (!rects || currentIndex < 0 || currentIndex >= rects.length) return -1;
    var norm = rects.map(normalizeRect);
    var cur = norm[currentIndex];
    var best = -1, bestScore = Infinity;
    for (var i = 0; i < norm.length; i++) {
      if (i === currentIndex) continue;
      var s = scoreCandidate(cur, norm[i], dir);
      if (s === null) continue;
      if ((dir === 'up' || dir === 'down') && cur.zone && norm[i].zone &&
          cur.zone !== norm[i].zone) {
        s += (opts && opts.zonePenalty) || ZONE_PENALTY;
      }
      if (s < bestScore - 0.001) { bestScore = s; best = i; }
    }
    if (best >= 0) return best;
    if (opts && opts.wrapHorizontal && (dir === 'right' || dir === 'left')) {
      var wrap = -1;
      for (var j = 0; j < norm.length; j++) {
        if (j === currentIndex) continue;
        var c = norm[j];
        if (dir === 'right') {
          if (c.top < cur.bottom - 1) continue; // 只去下一行
          if (wrap < 0 || c.top < norm[wrap].top - 1 ||
              (Math.abs(c.top - norm[wrap].top) <= 1 && c.left < norm[wrap].left)) wrap = j;
        } else {
          if (c.bottom > cur.top + 1) continue; // 只去上一行
          if (wrap < 0 || c.bottom > norm[wrap].bottom + 1 ||
              (Math.abs(c.bottom - norm[wrap].bottom) <= 1 && c.right > norm[wrap].right)) wrap = j;
        }
      }
      return wrap;
    }
    return -1;
  }

  function pickNearest(rects, point) {
    var best = -1, bestDist = Infinity;
    for (var i = 0; i < rects.length; i++) {
      var r = normalizeRect(rects[i]);
      var dx = r.cx - point.x, dy = r.cy - point.y;
      var d = dx * dx + dy * dy;
      if (d < bestDist) { bestDist = d; best = i; }
    }
    return best;
  }

  /* 焦点记忆：按视图存描述符 {key, base, occurrence, index}。
   * resolve 在当前描述符列表里找落点：精确 key > 同 base 最近
   * 序号 > 原序号就近（clamp）。返回 {index, exact} 或 null。 */
  function createMemory() {
    var store = {};
    return {
      remember: function (view, desc) { if (view && desc) store[view] = desc; },
      recall: function (view) { return store[view] || null; },
      forget: function (view) { delete store[view]; },
      clear: function () { store = {}; }
    };
  }

  function resolveMemory(desc, descriptors) {
    if (!desc || !descriptors || !descriptors.length) return null;
    var i;
    for (i = 0; i < descriptors.length; i++) {
      if (descriptors[i].key === desc.key) return { index: i, exact: true };
    }
    var best = -1, bestDiff = Infinity;
    for (i = 0; i < descriptors.length; i++) {
      if (descriptors[i].base === desc.base) {
        var diff = Math.abs((descriptors[i].occurrence || 0) - (desc.occurrence || 0));
        if (diff < bestDiff) { bestDiff = diff; best = i; }
      }
    }
    if (best >= 0) return { index: best, exact: false };
    var idx = desc.index || 0;
    if (idx < 0) idx = 0;
    if (idx >= descriptors.length) idx = descriptors.length - 1;
    return { index: idx, exact: false };
  }

  /* 视图切换后焦点落哪：keep（焦点还有效，别抢）/ memory（回
   * 上次位置）/ detail-first（新进详情落第一个选集/播放钮）/
   * play-default（进播放页由 app.js 落当前集，本引擎只兜底）/
   * first（视图内第一个可聚焦）。 */
  function decideRestore(prevView, nextView, focusValid, hasMemory, viaBack) {
    if (!nextView) return 'keep';
    if (nextView === 'play') return focusValid ? 'keep' : 'play-default';
    if (focusValid && !viaBack) return 'keep';
    if (nextView === 'detail' && prevView !== 'play') return 'detail-first';
    if (hasMemory) return 'memory';
    return 'first';
  }

  /* 元素在滚动容器里露全需要的滚动增量（带边距）。已露全返回 0。 */
  function computeScrollDelta(elRect, contRect, margin) {
    var dx = 0, dy = 0;
    if (elRect.height <= contRect.height - margin * 2) {
      if (elRect.top < contRect.top + margin) dy = elRect.top - contRect.top - margin;
      else if (elRect.bottom > contRect.bottom - margin) {
        dy = elRect.bottom - contRect.bottom + margin;
      }
    } else if (elRect.top < contRect.top) {
      dy = elRect.top - contRect.top; /* 太高装不下边距：露顶 */
    } else if (elRect.bottom > contRect.bottom) {
      dy = Math.min(elRect.bottom - contRect.bottom, elRect.top - contRect.top);
    }
    if (elRect.width <= contRect.width - margin * 2) {
      if (elRect.left < contRect.left + margin) dx = elRect.left - contRect.left - margin;
      else if (elRect.right > contRect.right - margin) {
        dx = elRect.right - contRect.right + margin;
      }
    } else if (elRect.left < contRect.left) {
      dx = elRect.left - contRect.left;
    } else if (elRect.right > contRect.right) {
      dx = Math.min(elRect.right - contRect.right, elRect.left - contRect.left);
    }
    return { dx: dx, dy: dy };
  }

  function directionFromKey(e) {
    if (!e) return null;
    if (e.key === 'ArrowLeft' || e.keyCode === 37) return 'left';
    if (e.key === 'ArrowRight' || e.keyCode === 39) return 'right';
    if (e.key === 'ArrowUp' || e.keyCode === 38) return 'up';
    if (e.key === 'ArrowDown' || e.keyCode === 40) return 'down';
    return null;
  }

  function isConfirmKey(e) {
    if (!e) return false;
    if (e.key === 'Enter') return true;
    var kc = e.keyCode || e.which || 0;
    return kc === 13 || kc === 23 || kc === 66;
  }

  /* 扫码长轮询决策（纯逻辑）：done/expired 立即处理；waiting
   * 正常继续，但服务端若瞬间返回（没真长轮询住）补足到 1 秒
   * 再 poll，不紧循环；异常状态（未知 state / done 无文本）
   * 退避 1 秒重试，连续异常达上限转 fail（DOM 层露重新生成）。
   * failures 只计异常/失败次数，waiting 正常返回时清零。 */
  var QR_POLL_MIN_MS = 1000;
  var QR_POLL_MAX_FAILURES = 5;
  function qrPollDecision(data, failures, elapsedMs) {
    var state = data && data.state;
    if (state === 'done' && data.text) return { action: 'done', delayMs: 0 };
    if (state === 'expired' || state === 'closed') {
      return { action: 'expired', delayMs: 0 };
    }
    if (state === 'waiting') {
      var elapsed = elapsedMs || 0;
      return {
        action: 'retry', abnormal: false,
        delayMs: elapsed >= QR_POLL_MIN_MS ? 0 : QR_POLL_MIN_MS - elapsed
      };
    }
    if ((failures || 0) >= QR_POLL_MAX_FAILURES) {
      return { action: 'fail', abnormal: true, delayMs: 0 };
    }
    return { action: 'retry', abnormal: true, delayMs: QR_POLL_MIN_MS };
  }
  function qrPollFailureDecision(failures) {
    if ((failures || 0) >= QR_POLL_MAX_FAILURES) {
      return { action: 'fail', delayMs: 0 };
    }
    return { action: 'retry', delayMs: QR_POLL_MIN_MS };
  }

  var api = {
    normalizeRect: normalizeRect,
    qrPollDecision: qrPollDecision,
    qrPollFailureDecision: qrPollFailureDecision,
    scoreCandidate: scoreCandidate,
    pickNext: pickNext,
    pickNearest: pickNearest,
    createMemory: createMemory,
    resolveMemory: resolveMemory,
    decideRestore: decideRestore,
    computeScrollDelta: computeScrollDelta,
    directionFromKey: directionFromKey,
    isConfirmKey: isConfirmKey
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  if (root) root.MeowTvFocus = api;

  /* ================= DOM 层（仅 TV） ================= */
  if (typeof document === 'undefined') return;
  var isTV = false;
  try {
    isTV = (typeof IS_TV !== 'undefined' && IS_TV) ||
      new URLSearchParams(window.location.search).get('platform') === 'tv';
  } catch (err) { isTV = false; }
  if (!isTV) return;

  var memory = createMemory();
  var currentViewName = null;
  var viaBack = false;
  var pending = null;      // {view, mode, until} 等异步内容到达再落焦
  var preModalEl = null;   // 弹窗打开前的焦点元素
  var openModalEl = null;
  var userMovedAt = 0;

  function $(s, r) { return (r || document).querySelector(s); }
  function $$(s, r) { return Array.from((r || document).querySelectorAll(s)); }

  function visibleViewName() {
    var views = $$('.view');
    for (var i = 0; i < views.length; i++) {
      if (!views[i].classList.contains('hidden')) {
        return views[i].id.replace(/^view-/, '');
      }
    }
    return null;
  }

  function openModal() {
    var modals = $$('.modal, .play-overlay');
    for (var i = 0; i < modals.length; i++) {
      if (!modals[i].classList.contains('hidden')) return modals[i];
    }
    return null;
  }

  function isVisible(el) {
    if (!el || el.disabled) return false;
    if (el.closest && el.closest('.hidden')) return false;
    var r = el.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) return false;
    var cs = window.getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden') return false;
    return true;
  }

  /* 热门卡片 makeHotCard 没给 tabIndex，clone 卡片带属性；
   * 统一补齐，卡片一律遥控可达。 */
  function ensureCardsFocusable() {
    $$('.card:not([tabindex])').forEach(function (c) { c.tabIndex = 0; });
    var logo = $('#logoHome');
    if (logo && !logo.hasAttribute('tabindex')) {
      logo.tabIndex = 0;
      logo.setAttribute('role', 'button');
      logo.setAttribute('aria-label', '回首页');
    }
  }

  var FOCUSABLE = 'button, input, select, textarea, a[href], [tabindex]';

  function collectCandidates(scope) {
    ensureCardsFocusable();
    var els = $$(FOCUSABLE, scope || document.body);
    return els.filter(function (el) {
      if (el.tabIndex < 0) return false;
      var type = (el.getAttribute('type') || '').toLowerCase();
      if (type === 'hidden' || type === 'color' || type === 'file' || type === 'range') return false;
      /* 历史卡的删除钮嵌在卡里，进空间池会让右移先落删除钮，
       * 每张卡多一步且危险；TV 删单条暂走「清空历史」，
       * 长按删除留作后续（报告里注明）。 */
      if (el.classList.contains('hist-del')) return false;
      if (el.hasAttribute('data-tv-skip')) return false;
      if (el.closest && el.closest('.win-controls')) return false;
      return isVisible(el);
    });
  }

  function rectOf(el) {
    var r = el.getBoundingClientRect();
    var zone = (el.closest && el.closest('#sidebar')) ? 'sidebar' : 'main';
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, zone: zone };
  }

  function viewOf(el) {
    var v = el && el.closest ? el.closest('.view') : null;
    return v ? v.id.replace(/^view-/, '') : null;
  }

  /* 稳定描述符：重渲染后还能找回同一元素。 */
  function describe(el, candidates) {
    var base;
    if (el.id) base = 'id:' + el.id;
    else if (el.dataset && el.dataset.nav) base = 'nav:' + el.dataset.nav;
    else if (el.classList.contains('card')) {
      var name = $('.name', el), sub = $('.sub', el);
      base = 'card:' + (name ? name.textContent.trim() : '') +
        '|' + (sub ? sub.textContent.trim() : '');
    } else if (el.dataset && el.dataset.line !== undefined && el.dataset.ep !== undefined) {
      base = 'ep:' + el.dataset.line + ':' + el.dataset.ep;
    } else {
      var text = (el.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 40);
      var label = el.getAttribute('aria-label') || el.title || '';
      base = el.tagName.toLowerCase() + ':' + (el.className || '') + ':' + (text || label);
    }
    var occurrence = 0, index = -1, seen = 0;
    if (candidates) {
      for (var i = 0; i < candidates.length; i++) {
        if (candidates[i] === el) { index = i; occurrence = seen; }
        else if (describeBase(candidates[i]) === base) seen++;
      }
    }
    return {
      key: base + '#' + occurrence, base: base,
      occurrence: occurrence, index: index < 0 ? 0 : index
    };
  }
  function describeBase(el) {
    /* describe 的轻量版，只算 base（避免递归算 occurrence） */
    if (el.id) return 'id:' + el.id;
    if (el.dataset && el.dataset.nav) return 'nav:' + el.dataset.nav;
    if (el.classList.contains('card')) {
      var name = $('.name', el), sub = $('.sub', el);
      return 'card:' + (name ? name.textContent.trim() : '') +
        '|' + (sub ? sub.textContent.trim() : '');
    }
    if (el.dataset && el.dataset.line !== undefined && el.dataset.ep !== undefined) {
      return 'ep:' + el.dataset.line + ':' + el.dataset.ep;
    }
    var text = (el.textContent || '').trim().replace(/\s+/g, ' ').slice(0, 40);
    var label = el.getAttribute('aria-label') || el.title || '';
    return el.tagName.toLowerCase() + ':' + (el.className || '') + ':' + (text || label);
  }

  function describeAll(candidates) {
    var bases = candidates.map(describeBase);
    var counts = {};
    return candidates.map(function (el, i) {
      var base = bases[i];
      var occurrence = counts[base] || 0;
      counts[base] = occurrence + 1;
      return { key: base + '#' + occurrence, base: base,
        occurrence: occurrence, index: i };
    });
  }

  function rememberEl(el) {
    var view = viewOf(el);
    if (!view || view === 'play') return;
    var scope = $('#view-' + view);
    var candidates = scope ? collectCandidates(scope) : [];
    memory.remember(view, describe(el, candidates));
  }

  function ensureVisible(el) {
    var node = el.parentElement;
    while (node && node !== document.body) {
      var cs = window.getComputedStyle(node);
      var scrollableY = (cs.overflowY === 'auto' || cs.overflowY === 'scroll') &&
        node.scrollHeight > node.clientHeight;
      var scrollableX = (cs.overflowX === 'auto' || cs.overflowX === 'scroll') &&
        node.scrollWidth > node.clientWidth;
      if (scrollableY || scrollableX) {
        var er = el.getBoundingClientRect();
        var cr = node.getBoundingClientRect();
        var d = computeScrollDelta(
          { left: er.left, top: er.top, right: er.right, bottom: er.bottom,
            width: er.width, height: er.height },
          { left: cr.left, top: cr.top, right: cr.right, bottom: cr.bottom,
            width: cr.width, height: cr.height },
          32);
        if (scrollableY && d.dy) node.scrollTop += d.dy;
        if (scrollableX && d.dx) node.scrollLeft += d.dx;
      }
      node = node.parentElement;
    }
  }

  function focusEl(el) {
    if (!el) return false;
    try { el.focus({ preventScroll: true }); }
    catch (err) { el.focus(); }
    ensureVisible(el);
    return document.activeElement === el;
  }

  function focusValid() {
    var el = document.activeElement;
    if (!el || el === document.body) return false;
    return isVisible(el);
  }

  function firstInView(view) {
    var scope = $('#view-' + view);
    if (!scope) return null;
    var candidates = collectCandidates(scope);
    /* 详情/播放的返回钮不算「第一个内容」，优先内容本身 */
    for (var i = 0; i < candidates.length; i++) {
      if (!candidates[i].classList.contains('back-btn')) return candidates[i];
    }
    return candidates[0] || null;
  }

  function detailFirst() {
    var ep = $('#view-detail .ep-grid button:not(.dead)') ||
      $('#view-detail .ep-grid button');
    return ep || firstInView('detail');
  }

  /* 播放回详情落选集：data-line/data-ep 精确 > 记忆 > 同名集 */
  function detailEpTarget() {
    var ctx = null;
    try { if (typeof playCtx !== 'undefined') ctx = playCtx; } catch (err) { ctx = null; }
    if (ctx) {
      var exact = $('#view-detail .ep-grid button[data-line="' + ctx.line +
        '"][data-ep="' + ctx.ep + '"]');
      if (exact) return exact;
    }
    var scope = $('#view-detail');
    var candidates = scope ? collectCandidates(scope) : [];
    var desc = memory.recall('detail');
    if (desc && candidates.length) {
      var hit = resolveMemory(desc, describeAll(candidates));
      if (hit && hit.exact) return candidates[hit.index];
    }
    if (ctx && ctx.detail && ctx.detail.lines[ctx.line]) {
      var ep = ctx.detail.lines[ctx.line].episodes[ctx.ep];
      if (ep && ep.name) {
        var btns = $$('#view-detail .ep-grid button');
        for (var i = 0; i < btns.length; i++) {
          if (btns[i].textContent.trim() === String(ep.name).trim()) return btns[i];
        }
      }
    }
    return null;
  }

  function attemptRestore() {
    if (!pending) return;
    if (visibleViewName() !== pending.view) { pending = null; return; }
    var target = null, settled = true;
    if (pending.mode === 'detail-first') {
      target = detailFirst();
      /* 详情还在加载（只有返回钮/空提示）就等内容到达 */
      if (target && target.classList.contains('back-btn') &&
          Date.now() < pending.until) settled = false;
    } else if (pending.mode === 'detail-ep') {
      target = detailEpTarget();
      if (!target && Date.now() < pending.until) settled = false;
      if (!target) target = detailFirst();
    } else if (pending.mode === 'memory') {
      var scope = $('#view-' + pending.view);
      var candidates = scope ? collectCandidates(scope) : [];
      var desc = memory.recall(pending.view);
      if (candidates.length && desc) {
        var hit = resolveMemory(desc, describeAll(candidates));
        if (hit && hit.exact) target = candidates[hit.index];
        else if (Date.now() < pending.until) settled = false; /* 等异步列表回来 */
        else if (hit) target = candidates[hit.index];
      } else if (Date.now() < pending.until) settled = false;
    } else if (pending.mode === 'play-default') {
      target = $('#view-play .ep-list button.active') || $('#pbPlay') ||
        firstInView('play');
    } else { /* first */
      target = firstInView(pending.view);
      if (!target && Date.now() < pending.until) settled = false;
    }
    if (target) {
      focusEl(target);
      if (settled) pending = null;
      return;
    }
    if (!settled) {
      /* 内容没到先给个临时落点（当前导航钮），内容到了再挪过去；
       * 用户一旦按方向键，pending 取消，不跟用户抢。 */
      if (!focusValid()) {
        var nav = $('#mainNav button.active') || $('#mainNav button');
        if (nav) focusEl(nav);
      }
      return;
    }
    pending = null;
    if (!focusValid()) {
      var fallback = $('#mainNav button.active') || $('#mainNav button');
      if (fallback) focusEl(fallback);
    }
  }

  function scheduleRestore(view, mode, waitMs) {
    pending = { view: view, mode: mode, until: Date.now() + (waitMs || 1500) };
    attemptRestore();
  }

  function onViewTransition(prev, next) {
    var mode = decideRestore(prev, next, focusValid(),
      !!memory.recall(next), viaBack);
    viaBack = false;
    if (next === 'detail' && prev === 'play') mode = 'detail-ep';
    if (mode === 'keep') { pending = null; return; }
    scheduleRestore(next, mode, next === 'search' ? 4000 : 2000);
  }

  function onModalChange(modal) {
    if (modal && modal !== openModalEl) {
      openModalEl = modal;
      if (document.activeElement && document.activeElement !== document.body &&
          !modal.contains(document.activeElement)) {
        preModalEl = document.activeElement;
      }
      var candidates = collectCandidates(modal);
      if (candidates.length) focusEl(candidates[0]);
    } else if (!modal && openModalEl) {
      openModalEl = null;
      if (pending) {
        /* 已有落焦计划（如扫码完成跳搜索），不回弹窗前位置 */
      } else if (preModalEl && document.contains(preModalEl) && isVisible(preModalEl)) {
        focusEl(preModalEl);
      } else if (!focusValid()) {
        var view = visibleViewName();
        if (view && view !== 'play') {
          scheduleRestore(view, memory.recall(view) ? 'memory' : 'first', 800);
        }
      }
      preModalEl = null;
    }
  }

  var checkTimer = null;
  function scheduleCheck() {
    if (checkTimer) return;
    checkTimer = setTimeout(function () {
      checkTimer = null;
      ensureCardsFocusable();
      var view = visibleViewName();
      var modal = openModal();
      if (modal !== openModalEl) onModalChange(modal);
      if (view !== currentViewName) {
        var prev = currentViewName;
        currentViewName = view;
        if (!modal) {
          if (pending && pending.view === view) attemptRestore();
          else onViewTransition(prev, view);
        }
        return;
      }
      if (pending) { attemptRestore(); return; }
      /* 焦点丢失兜底：重渲染删掉焦点元素、搜索 blur 后结果
       * 还没回来等。播放页不兜底（app.js 管），弹窗开着不兜底。 */
      if (!modal && view && view !== 'play' && !focusValid() &&
          Date.now() - userMovedAt > 50) {
        scheduleRestore(view, memory.recall(view) ? 'memory' : 'first', 1200);
      }
    }, 30);
  }

  /* ================= 按键接管 ================= */

  function moveFocus(dir) {
    var modal = openModal();
    var scope = modal || document.body;
    var candidates = collectCandidates(scope);
    if (!candidates.length) return;
    var current = document.activeElement;
    var idx = candidates.indexOf(current);
    if (idx < 0) {
      /* 焦点不在池子里（body/已删元素）：先恢复落点 */
      var view = visibleViewName();
      if (modal) { focusEl(candidates[0]); return; }
      if (view) scheduleRestore(view, memory.recall(view) ? 'memory' : 'first', 800);
      return;
    }
    var wrap = !!(current.closest &&
      current.closest('.ep-grid, .chips'));
    var next = pickNext(candidates.map(rectOf), idx, dir,
      { wrapHorizontal: wrap });
    if (next < 0) {
      /* 到边：不跳、不丢焦点，轻抖一下给反馈 */
      current.classList.remove('tv-edge-shake');
      void current.offsetWidth;
      current.classList.add('tv-edge-shake');
      setTimeout(function () { current.classList.remove('tv-edge-shake'); }, 200);
      return;
    }
    focusEl(candidates[next]);
  }

  function caretPassThrough(el, dir) {
    if (!el || (dir !== 'left' && dir !== 'right')) return false;
    var tag = el.tagName;
    if (tag !== 'INPUT' && tag !== 'TEXTAREA') return false;
    var type = (el.getAttribute('type') || 'text').toLowerCase();
    if (tag === 'INPUT' && type !== 'text' && type !== 'search' &&
        type !== 'number' && type !== 'tel' && type !== 'url') return false;
    try {
      var start = el.selectionStart, end = el.selectionEnd;
      if (start === null || start === undefined) return false;
      if (dir === 'left') return start > 0;
      return end < (el.value || '').length;
    } catch (err) { return false; }
  }

  document.addEventListener('keydown', function (e) {
    var view = visibleViewName();
    var modal = openModal();
    /* 播放页无浮层：方向键/OK 全归播放器，本引擎让路 */
    if (view === 'play' && !modal) return;

    var dir = directionFromKey(e);
    if (dir) {
      if (caretPassThrough(document.activeElement, dir)) return;
      e.preventDefault();
      e.stopPropagation();
      pending = null;
      userMovedAt = Date.now();
      moveFocus(dir);
      return;
    }
    if (isConfirmKey(e) && !e.repeat) {
      var el = document.activeElement;
      if (!el || el === document.body) return;
      /* 卡片与分类 chips 已有 app.js 委托处理，别双触发 */
      if (el.closest && el.closest('.card')) return;
      if (el.closest && el.closest('#browseCats')) return;
      var tag = el.tagName;
      var type = (el.getAttribute('type') || '').toLowerCase();
      var clickable = tag === 'BUTTON' || tag === 'A' ||
        el.getAttribute('role') === 'button' ||
        (tag === 'INPUT' && (type === 'checkbox' || type === 'radio' ||
          type === 'button' || type === 'submit'));
      if (!clickable) return; /* 文本框回车提交、select 开下拉走原生 */
      e.preventDefault();
      e.stopPropagation();
      pending = null;
      userMovedAt = Date.now();
      el.click();
      return;
    }
    if (e.key === 'Escape' && modal) {
      e.preventDefault();
      if (window.meowHandleBack) window.meowHandleBack();
    }
  }, true);

  document.addEventListener('focusin', function (e) {
    var el = e.target;
    if (!el || el === document.body) return;
    rememberEl(el);
    /* 选集/卡片滚动跟随：app.js startPlay 落焦当前集时也走这里，
     * play-side 自动滚到当前集。只在露不全时滚，不抢鼠标用户。 */
    ensureVisible(el);
  });

  document.addEventListener('click', function (e) {
    var el = e.target && e.target.closest
      ? e.target.closest('.card, button') : null;
    if (el) rememberEl(el);
  }, true);

  /* 返回键包装：扫码浮层打开时先关会话；其余标记 viaBack，
   * 视图切换后按记忆落焦（详情回原卡片、播放回选集）。 */
  var origHandleBack = window.meowHandleBack;
  window.meowHandleBack = function () {
    if (typeof qrState !== 'undefined' && qrState && qrState.open) { closeQrInput(); return true; }
    viaBack = true;
    var handled = origHandleBack ? origHandleBack() : false;
    setTimeout(function () { viaBack = false; }, 400);
    return handled;
  };

  /* ================= 扫码输入入口与浮层 ================= */

  var qrState = {
    open: false, generation: 0, abort: null,
    countdownTimer: null, expiresAt: 0
  };
  var qrEls = {};

  function buildQrUI() {
    var form = $('#searchForm');
    if (form && !$('#qrInputBtn')) {
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.id = 'qrInputBtn';
      btn.className = 'qr-input-btn';
      btn.textContent = '扫码输入';
      btn.title = '手机扫码输入片名';
      btn.addEventListener('click', openQrInput);
      form.appendChild(btn);
    }
    if (!$('#qrInputModal')) {
      var modal = document.createElement('div');
      modal.id = 'qrInputModal';
      modal.className = 'modal hidden';
      modal.innerHTML =
        '<div class="modal-card qr-card">' +
          '<h3 class="qr-title">手机扫码输入</h3>' +
          '<div class="qr-code" id="qrCodeBox"></div>' +
          '<p class="qr-url" id="qrUrlText"></p>' +
          '<p class="hint qr-status" id="qrStatusText">正在生成二维码…</p>' +
          '<div class="btn-row qr-actions">' +
            '<button type="button" id="qrRegenBtn" class="hidden">重新生成</button>' +
            '<button type="button" id="qrCloseBtn">关闭</button>' +
          '</div>' +
        '</div>';
      document.body.appendChild(modal);
      qrEls.modal = modal;
      qrEls.code = $('#qrCodeBox', modal);
      qrEls.url = $('#qrUrlText', modal);
      qrEls.status = $('#qrStatusText', modal);
      qrEls.regen = $('#qrRegenBtn', modal);
      qrEls.close = $('#qrCloseBtn', modal);
      qrEls.regen.addEventListener('click', startQrSession);
      qrEls.close.addEventListener('click', closeQrInput);
    }
  }

  function qrApi(path, opts) {
    return fetch(path, opts).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (data) {
        if (!res.ok) throw new Error(data.error || ('请求失败 ' + res.status));
        return data;
      });
    });
  }

  function openQrInput() {
    buildQrUI();
    qrState.open = true;
    qrEls.modal.classList.remove('hidden');
    startQrSession();
  }

  function startQrSession() {
    var gen = ++qrState.generation;
    qrEls.regen.classList.add('hidden');
    qrEls.code.innerHTML = '';
    qrEls.url.textContent = '';
    qrEls.status.textContent = '正在生成二维码…';
    focusEl(qrEls.close);
    qrApi('/api/qr-input/start', { method: 'POST' }).then(function (data) {
      if (!qrState.open || gen !== qrState.generation) return;
      qrEls.code.innerHTML = data.svg || '';
      qrEls.url.textContent = data.url || '';
      qrState.expiresAt = (data.expiresAt || 0) * 1000;
      var extra = '';
      if (data.lanIPs && data.lanIPs.length > 1) {
        extra = '（打不开可试试把地址换成 ' + data.lanIPs.slice(1).join(' / ') + '，端口不变）';
      }
      qrEls.status.textContent = '手机和电视连同一个 Wi-Fi，扫码输片名' + extra;
      startQrCountdown(gen);
      pollQrSession(gen, 0);
    }).catch(function (err) {
      if (!qrState.open || gen !== qrState.generation) return;
      qrEls.status.textContent = err.message || '生成失败，再试一次';
      qrEls.regen.textContent = '重试';
      qrEls.regen.classList.remove('hidden');
      focusEl(qrEls.regen);
    });
  }

  function startQrCountdown(gen) {
    stopQrCountdown();
    var tick = function () {
      if (!qrState.open || gen !== qrState.generation) return;
      var remain = Math.round((qrState.expiresAt - Date.now()) / 1000);
      if (remain <= 0) return; /* 过期由 poll 结果驱动界面 */
      var base = qrEls.status.textContent.replace(/（\d+ 秒后过期）$/, '');
      qrEls.status.textContent = base + '（' + remain + ' 秒后过期）';
    };
    tick();
    qrState.countdownTimer = setInterval(tick, 1000);
  }

  function stopQrCountdown() {
    if (qrState.countdownTimer) {
      clearInterval(qrState.countdownTimer);
      qrState.countdownTimer = null;
    }
  }

  function qrShowRegen(statusText) {
    stopQrCountdown();
    qrEls.status.textContent = statusText;
    qrEls.regen.textContent = '重新生成';
    qrEls.regen.classList.remove('hidden');
    focusEl(qrEls.regen);
  }

  function pollQrSession(gen, failures) {
    if (!qrState.open || gen !== qrState.generation) return;
    var controller = null;
    var opts = {};
    if (typeof AbortController !== 'undefined') {
      controller = new AbortController();
      opts.signal = controller.signal;
      qrState.abort = controller;
    }
    var startedAt = Date.now();
    qrApi('/api/qr-input/poll?wait=20', opts).then(function (data) {
      if (!qrState.open || gen !== qrState.generation) return;
      var decision = qrPollDecision(data, failures, Date.now() - startedAt);
      if (decision.action === 'done') {
        finishQrInput(data.text);
      } else if (decision.action === 'expired') {
        qrShowRegen('二维码过期啦，重新生成一个吧');
      } else if (decision.action === 'fail') {
        qrShowRegen('扫码状态不对劲，重新生成一个吧');
      } else {
        /* waiting/异常状态退避后再 poll，不紧循环 */
        var nextFailures = decision.abnormal ? failures + 1 : 0;
        if (decision.delayMs > 0) {
          setTimeout(function () { pollQrSession(gen, nextFailures); },
            decision.delayMs);
        } else {
          pollQrSession(gen, nextFailures);
        }
      }
    }).catch(function () {
      if (!qrState.open || gen !== qrState.generation) return;
      var decision = qrPollFailureDecision(failures);
      if (decision.action === 'fail') {
        qrShowRegen('和电视的连接断了，重新生成试试');
        return;
      }
      setTimeout(function () { pollQrSession(gen, failures + 1); },
        decision.delayMs);
    });
  }

  function finishQrInput(text) {
    closeQrOverlayOnly();
    qrApi('/api/qr-input/close', { method: 'POST' }).catch(function () {});
    var input = $('#searchInput');
    if (input) {
      input.value = text;
      input.blur();
    }
    if (typeof doSearch === 'function') {
      doSearch(text);
      /* 结果异步回来，落焦第一张卡 */
      scheduleRestore('search', 'first', 5000);
    } else if (input) {
      var form = $('#searchForm');
      if (form && form.requestSubmit) form.requestSubmit();
    }
  }

  function closeQrOverlayOnly() {
    qrState.open = false;
    qrState.generation++;
    stopQrCountdown();
    if (qrState.abort) {
      try { qrState.abort.abort(); } catch (err) { /* 已结束 */ }
      qrState.abort = null;
    }
    if (qrEls.modal) qrEls.modal.classList.add('hidden');
  }

  function closeQrInput() {
    closeQrOverlayOnly();
    qrApi('/api/qr-input/close', { method: 'POST' }).catch(function () {});
    var btn = $('#qrInputBtn');
    if (btn) focusEl(btn);
  }

  /* ================= 初始化 ================= */

  function init() {
    buildQrUI();
    ensureCardsFocusable();
    currentViewName = visibleViewName();
    var observer = new MutationObserver(scheduleCheck);
    observer.observe(document.body, {
      childList: true, subtree: true,
      attributes: true, attributeFilter: ['class']
    });
    /* 初始落焦：等首页内容异步回来落第一张卡，先落导航钮占位 */
    if (currentViewName && currentViewName !== 'play') {
      scheduleRestore(currentViewName, 'first', 4000);
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }

  api.openQrInput = openQrInput;
  api.closeQrInput = closeQrInput;
  api.moveFocus = moveFocus;
})(typeof window !== 'undefined' ? window : null);
