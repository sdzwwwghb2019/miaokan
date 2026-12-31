/* player-plus.js —— 喵看 v1.1 播放层增补（classic script，在 app.js 之后加载）
 *
 * 三件事：
 *  1. 卡顿自救：播放中进度数秒不前进判定卡住 → 先原地恢复
 *     （hls.startLoad + 必要时微调 seek），恢复失败自动换可用线路
 *     同一集保进度（复用 app.js 的 deadLinesThisPlay /
 *     autoSwitchCandidate / switchLineKeepPos / pendingPlayMsg）。
 *  2. 下一集预载：接近片尾且当前缓冲稳定时，解析下一集 m3u8 并
 *     预取首分片头部。诚实说明：它暖的是本地代理到 CDN 的连接、
 *     DNS/TLS 和 CDN 边缘缓存（若分片 URL 不带一次性 token），
 *     字节本身不进 hls.js 缓冲，下一集开播时仍要重新请求——
 *     只是大概率命中边缘缓存、省掉建连，首帧更快；不保证。
 *  3. 全屏控制条隐藏的 JS 侧：触摸第一次点按只唤出不暂停、
 *     拖动进度时不隐藏（CSS 侧在 player-plus.css）。
 *  4. 安卓手机全屏横滑快进（时间提示，无预览图；返回退全屏
 *     由壳 onBackPressed + app.js meowHandleBack 已有链路承担，
 *     手机全屏退出按钮在 player-plus.css 隐藏）。
 *
 * 兼容：TV WebView Chrome 83 —— 不用 ?. / ?? / 逻辑赋值等新语法。
 * 纯判定逻辑（卡顿状态机 / 预载条件 / 播放列表解析）与 DOM 解耦，
 * node 下可 require 本文件跑 player-plus.test.js。
 */
(function () {
  'use strict';

  /* ---------------- 参数（真机验收后只改这里） ---------------- */
  var PP_CFG = {
    TICK_MS: 1000,            /* 巡检间隔 */
    STALL_MS: 7000,           /* 播放中进度无前进达此毫秒数判定卡住 */
    RECOVER_WAIT_MS: 5000,    /* 原地恢复等待；过半先微调 seek，到期仍卡则换线 */
    START_GRACE_MS: 8000,     /* 切集/换线后宽限（落点缓冲），期间不判定 */
    FIRST_FRAME_GRACE_MS: 20000, /* 从未前进过（慢首帧）时的更长宽限，之后才进阶梯 */
    SEEK_GRACE_MS: 4000,      /* seek/拖动结束后宽限 */
    COOLDOWN_MS: 15000,       /* 自动换线后冷却：期间可恢复、不可再换线 */
    MAX_AUTO_SWITCHES: 3,     /* 同一集自动换线次数上限（切集重置，换线不重置） */
    ADVANCE_EPS: 0.2,         /* 进度前进超过此秒数算「在动」 */
    PRELOAD_LEAD_S: 90,       /* 剩余秒数 <= 此值开始预载（桌面/安卓） */
    PRELOAD_LEAD_TV_S: 45,    /* TV 弱机更晚触发 */
    PRELOAD_BUFFERED_S: 15,   /* 当前已缓冲前方秒数下限（不跟当前播放抢带宽） */
    PRELOAD_BUFFERED_TV_S: 25,
    PRELOAD_HEAD_BYTES: 512 * 1024,   /* 首分片预取字节上限 */
    PRELOAD_HEAD_BYTES_TV: 192 * 1024,
    PRELOAD_MAX_ATTEMPTS: 2,  /* 同一集预载最多尝试次数（卡顿中止后可重试一次） */
    PRELOAD_TIMEOUT_MS: 15000,
    PRELOAD_PLAYLIST_MAX_BYTES: 256 * 1024, /* playlist 文本上限，流式读超限即弃 */
    SWIPE_LOCK_PX: 24,        /* 横滑锁定阈值：|dx| 达此且明显横向才算滑动快进 */
    SWIPE_MIN_SEEK_S: 2,      /* 松手时 |delta| 小于此秒数不跳转（防误触） */
    SWIPE_LONG_PRESS_MS: 300  /* 长按画面再滑同样进快进；长按不滑松手不暂停 */
  };

  /* ---------------- 安卓全屏横滑快进（纯逻辑） ----------------
     整屏横滑幅度随片长微调：span = 片长/30，夹在 60~180 秒。
     45 分钟一集整屏约 90 秒（半屏 45 秒）；2 小时电影整屏 180 秒；
     10 分钟短片整屏 60 秒。只做时间提示，不做预览图（Scott 定）。 */
  function ppSwipeSpanS(duration) {
    if (!isFinite(duration) || duration <= 0) return 0;
    return Math.min(180, Math.max(60, duration / 30));
  }
  function ppSwipePlan(startPos, dxPx, widthPx, duration) {
    if (!isFinite(duration) || duration <= 0 || !(widthPx > 0)) return null;
    var span = ppSwipeSpanS(duration);
    var delta = Math.round(dxPx / widthPx * span);
    var target = Math.min(duration, Math.max(0, startPos + delta));
    /* 夹到片头/片尾时 delta 按实际落点报，提示与跳转一致 */
    delta = Math.round(target - startPos);
    return { span: span, delta: delta, target: target };
  }
  /* 方向判定：未达阈值 pending；横向明显占优 horizontal；
     竖向占优 vertical（不触发快进，交给系统/页面原行为）。 */
  function ppSwipeDirection(dxPx, dyPx, cfgIn) {
    var cfg = cfgIn || PP_CFG;
    var ax = Math.abs(dxPx), ay = Math.abs(dyPx);
    if (ax < cfg.SWIPE_LOCK_PX && ay < cfg.SWIPE_LOCK_PX) return 'pending';
    if (ax >= cfg.SWIPE_LOCK_PX && ax > ay * 1.5) return 'horizontal';
    if (ay >= cfg.SWIPE_LOCK_PX && ay >= ax) return 'vertical';
    return 'pending';
  }
  function ppFmtTime(sec) {
    if (!isFinite(sec) || sec < 0) sec = 0;
    sec = Math.floor(sec);
    var h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), ss = sec % 60;
    function pad(n) { return (n < 10 ? '0' : '') + n; }
    return (h ? h + ':' + pad(m) : String(m)) + ':' + pad(ss);
  }
  function ppSwipeHudText(plan) {
    if (!plan) return '';
    var sign = plan.delta > 0 ? '+' : '';
    return ppFmtTime(plan.target) + '（' + sign + plan.delta + '秒）';
  }
  /* 横滑手势状态机（纯逻辑，事件序列可模拟自测）：
     直接横滑与「长按画面停留再横滑」都进快进。长按期间 WebView
     可能派发 contextmenu 并 touchcancel 打断序列，DOM 侧靠
     touchstart preventDefault + contextmenu 拦截 + 壳关长按保住
     序列；状态机本身不设停留超时，长按多久再滑都认。
     长按后才锁定时以锁定刻的播放位置为基准（rebasePos），
     免得停留期间播掉的几秒算进快进量。
     end 动作：seek=松手跳转 / wake=idle 轻点只唤出 /
     tap=短点按切换播放 / none=长按不滑、竖滑、取消，均不误触。 */
  function ppCreateSwipeGesture(cfgIn) {
    var cfg = {};
    var k;
    for (k in PP_CFG) cfg[k] = PP_CFG[k];
    if (cfgIn) for (k in cfgIn) cfg[k] = cfgIn[k];
    var st = null;
    function heldMs(t) { return st ? Math.max(0, t - st.startT) : 0; }
    return {
      start: function (o) {
        if (st) { /* 第二根手指：取消本次，不误跳 */
          st.dead = true; st.locked = false; st.tapWake = false;
          return { type: 'dead' };
        }
        st = {
          startX: o.x, startY: o.y, startT: o.t,
          eligible: !!o.eligible, tapWake: !!o.tapWake,
          locked: false, dead: !o.eligible, rebased: false
        };
        return { type: st.dead ? 'dead' : 'pending' };
      },
      /* 长按菜单事件：手势进行中一律拦下，序列不被打断 */
      contextMenu: function () { return { prevent: !!st && !st.dead }; },
      move: function (o) {
        if (!st || st.dead) return { type: 'ignore' };
        var dx = o.x - st.startX, dy = o.y - st.startY;
        var longPress = heldMs(o.t) >= cfg.SWIPE_LONG_PRESS_MS;
        if (!st.locked) {
          var dir = ppSwipeDirection(dx, dy, cfg);
          if (dir === 'vertical') {
            st.dead = true; st.tapWake = false;
            return { type: 'vertical', dx: dx, dy: dy, longPress: longPress };
          }
          if (dir !== 'horizontal') {
            return { type: 'pending', dx: dx, dy: dy, longPress: longPress };
          }
          st.locked = true; st.tapWake = false;
          var out = { type: 'lock', dx: dx, dy: dy, longPress: longPress };
          if (longPress && !st.rebased && isFinite(o.pos)) {
            st.rebased = true;
            out.rebasePos = o.pos;
          }
          return out;
        }
        return { type: 'hud', dx: dx, dy: dy, longPress: longPress };
      },
      end: function (o) {
        if (!st) return { type: 'none' };
        var held = heldMs(o.t);
        var longPress = held >= cfg.SWIPE_LONG_PRESS_MS;
        var type = 'none';
        if (!st.dead && st.locked) type = 'seek';
        else if (!st.dead && !longPress && st.tapWake) type = 'wake';
        else if (!st.dead && !longPress && st.eligible) type = 'tap';
        st = null;
        return { type: type, heldMs: held, longPress: longPress };
      },
      cancel: function () {
        var was = !!st;
        st = null;
        return { type: 'none', wasActive: was };
      },
      active: function () { return !!st; },
      locked: function () { return !!st && st.locked; }
    };
  }

  /* ---------------- 卡顿状态机（纯逻辑） ----------------
   * tick(sample, nowMs) -> action | null
   * sample: {visible, playing, pos, duration, seeking, scrubbing, hasError}
   * action: {type:'recover'|'nudge'|'switch'|'giveup'|'recovered', pos, ...}
   * 状态：watching -> recovering -> (recovered 回 watching |
   *        switch 换线回 watching | giveup 进 exhausted 停手)
   */
  function ppCreateStallGuard(cfgIn) {
    var cfg = {};
    var k;
    for (k in PP_CFG) cfg[k] = PP_CFG[k];
    if (cfgIn) for (k in cfgIn) cfg[k] = cfgIn[k];

    var st = {
      state: 'watching', switchCount: 0, lastPos: null, lastAdvanceAt: 0,
      graceUntil: 0, cooldownUntil: 0, recoverStartAt: 0, nudged: false,
      expectOwnSwitch: false, exhausted: false,
      hasAdvanced: false, firstFrameUntil: 0, lastTickAt: null
    };

    /* 切集/换片/同集重进：全部重置（含换线计数、exhausted、冷却）。
       首帧从未前进前给 FIRST_FRAME_GRACE_MS 长宽限（慢首帧不误杀），
       一旦前进过就回到 START_GRACE/STALL_MS 现参数。 */
    function reset(now) {
      st.state = 'watching'; st.switchCount = 0; st.lastPos = null;
      st.lastAdvanceAt = now; st.graceUntil = now + cfg.START_GRACE_MS;
      st.cooldownUntil = 0; st.nudged = false;
      st.expectOwnSwitch = false; st.exhausted = false;
      st.hasAdvanced = false;
      st.firstFrameUntil = now + cfg.FIRST_FRAME_GRACE_MS;
      st.lastTickAt = now;
    }
    /* 换线（own=本状态机发起的自动换线；手动/致命错误换线 own=false）：
       计数不重置；手动换线解除 exhausted（用户介入，给恢复机会，
       但计数已达上限时恢复失败仍会 giveup，不会无限循环）。
       新线同样是「首帧未出」状态，重新给长宽限。 */
    function noteLineChanged(now, own) {
      st.state = 'watching'; st.lastPos = null; st.nudged = false;
      st.hasAdvanced = false;
      st.firstFrameUntil = now + cfg.FIRST_FRAME_GRACE_MS;
      st.lastAdvanceAt = now; st.lastTickAt = now;
      if (!own) st.exhausted = false;
      if (now + cfg.START_GRACE_MS > st.graceUntil) {
        st.graceUntil = now + cfg.START_GRACE_MS;
      }
    }
    function noteSeek(now) {
      if (st.state === 'recovering') st.state = 'watching';
      st.lastPos = null; st.lastAdvanceAt = now; st.nudged = false;
      if (now + cfg.SEEK_GRACE_MS > st.graceUntil) {
        st.graceUntil = now + cfg.SEEK_GRACE_MS;
      }
      /* 首帧还没出就 seek（续播落点/用户拖动）：落点缓冲也算首帧
         等待，至少给 START_GRACE_MS，不让原 deadline 把它掐掉。 */
      if (!st.hasAdvanced &&
          now + cfg.START_GRACE_MS > st.firstFrameUntil) {
        st.firstFrameUntil = now + cfg.START_GRACE_MS;
      }
    }
    /* switch 动作发出后却无候选线可换：停手，等用户手动处理 */
    function noteSwitchFailed() {
      st.expectOwnSwitch = false; st.state = 'exhausted'; st.exhausted = true;
    }
    function consumeOwnSwitch() {
      var v = st.expectOwnSwitch; st.expectOwnSwitch = false; return v;
    }

    function tick(s, now) {
      var dt = st.lastTickAt == null ? 0 : Math.max(0, now - st.lastTickAt);
      st.lastTickAt = now;
      /* 暂停/拖动/seek 中/不在播放页/已有致命错误（归 showPlayError 管）：
         一律不判定，并把「最后前进时刻」推到现在，恢复播放后重新计时，
         绝不误触发。seeking/scrubbing 样本不打回 recovering：nudge
         微调 seek 慢过抑制窗口时若被打回 watching，阶梯永远升不到
         换线、只会微调循环（用户 seek 由 noteSeek 事件路径取消）。
         只有暂停（!playing）才取消 recovering。首帧宽限只计播放
         时间：暂停/seek/切页期间把 deadline 顺延，回来不立刻误杀。 */
      if (!s.visible || !s.playing || s.seeking || s.scrubbing || s.hasError) {
        if (st.state === 'recovering' && !s.playing) {
          st.state = 'watching'; st.nudged = false;
        }
        if (!st.hasAdvanced && st.state === 'watching') {
          st.firstFrameUntil += dt;
        }
        st.lastPos = s.pos; st.lastAdvanceAt = now;
        return null;
      }
      if (st.exhausted) { st.lastPos = s.pos; st.lastAdvanceAt = now; return null; }
      if (st.lastPos == null) { st.lastPos = s.pos; return null; }

      var delta = s.pos - st.lastPos;
      if (delta > cfg.ADVANCE_EPS && delta < 3) {
        st.hasAdvanced = true; /* 出过帧，之后维持现参数 */
        st.lastPos = s.pos; st.lastAdvanceAt = now;
        if (st.state === 'recovering') {
          st.state = 'watching'; st.nudged = false;
          return { type: 'recovered', pos: s.pos };
        }
        return null;
      }
      if (delta >= 3 || delta < -0.5) {
        /* 没收到 seek 事件的大跳变（键盘快进合并、片头跳过落点等）：
           按 seek 处理，不判定。 */
        noteSeek(now);
        st.lastPos = s.pos;
        return null;
      }
      /* 进度冻结（delta 在 [-0.5, EPS] 内）。不更新 lastPos：
         极慢倍速下小步前进可累积越过 EPS 被识别为在动。 */
      if (s.duration && isFinite(s.duration) && s.duration - s.pos < 2) {
        return null; /* 临近片尾，等 ended/自动下一集 */
      }
      if (st.state === 'watching') {
        if (!st.hasAdvanced) {
          /* 慢首帧：长宽限内不判卡死，到期仍冻结才进阶梯 */
          if (now < st.firstFrameUntil) return null;
          st.state = 'recovering'; st.recoverStartAt = now; st.nudged = false;
          return { type: 'recover', pos: s.pos };
        }
        if (now < st.graceUntil) return null;
        if (now - st.lastAdvanceAt >= cfg.STALL_MS) {
          st.state = 'recovering'; st.recoverStartAt = now; st.nudged = false;
          return { type: 'recover', pos: s.pos };
        }
        return null;
      }
      if (st.state === 'recovering') {
        var elapsed = now - st.recoverStartAt;
        if (!st.nudged && elapsed >= cfg.RECOVER_WAIT_MS / 2) {
          st.nudged = true;
          return { type: 'nudge', pos: s.pos };
        }
        if (elapsed >= cfg.RECOVER_WAIT_MS) {
          if (now < st.cooldownUntil) return null; /* 冷却中，先等 */
          if (st.switchCount >= cfg.MAX_AUTO_SWITCHES) {
            st.state = 'exhausted'; st.exhausted = true;
            return { type: 'giveup', pos: s.pos, reason: 'cap' };
          }
          st.switchCount++;
          st.state = 'watching'; st.expectOwnSwitch = true; st.nudged = false;
          st.cooldownUntil = now + cfg.COOLDOWN_MS;
          st.graceUntil = now + cfg.START_GRACE_MS;
          /* 新线首帧未出：同样给长宽限（noteLineChanged 会再刷一次） */
          st.hasAdvanced = false;
          st.firstFrameUntil = now + cfg.FIRST_FRAME_GRACE_MS;
          st.lastPos = null; st.lastAdvanceAt = now;
          return { type: 'switch', pos: s.pos, switchCount: st.switchCount };
        }
      }
      return null;
    }

    return {
      tick: tick, reset: reset, noteLineChanged: noteLineChanged,
      noteSeek: noteSeek, noteSwitchFailed: noteSwitchFailed,
      consumeOwnSwitch: consumeOwnSwitch,
      getState: function () {
        return {
          state: st.state, switchCount: st.switchCount,
          exhausted: st.exhausted, expectOwnSwitch: st.expectOwnSwitch,
          hasAdvanced: st.hasAdvanced, cooldownUntil: st.cooldownUntil,
          firstFrameUntil: st.firstFrameUntil
        };
      }
    };
  }

  /* 自动换线的落点计划（纯逻辑，供自测核 pendingSeek 值）：
     浏览器侧实际由 switchLineKeepPos 读 currentTime 写 pendingSeek，
     与此计划一致（pos>0 才带进度）。 */
  function ppPlanAutoSwitch(pos, altIdx, labelFn) {
    return {
      pendingSeek: pos > 0 ? pos : null,
      msg: '这条线路卡住了，已经自动换到' + labelFn(altIdx) + ' 接着播'
    };
  }

  /* ---------------- 下一集预载判定（纯逻辑） ----------------
   * sample: {hasNext, done, playing, stalled, remaining, bufferedAhead,
   *          isTV, autoNext}
   */
  function ppPreloadDecision(s, cfgIn) {
    var cfg = cfgIn || PP_CFG;
    if (s.autoNext === false) return false; /* 关连播不预载 */
    if (!s.hasNext || s.done || !s.playing || s.stalled) return false;
    if (!isFinite(s.remaining) || s.remaining <= 5) return false;
    var lead = s.isTV ? cfg.PRELOAD_LEAD_TV_S : cfg.PRELOAD_LEAD_S;
    var need = s.isTV ? cfg.PRELOAD_BUFFERED_TV_S : cfg.PRELOAD_BUFFERED_S;
    return s.remaining <= lead && s.bufferedAhead >= need;
  }

  /* playlist 文本带字节上限地读：Content-Length 已超限直接弃；
     流式读累计超限取消并弃（防异常源给超大文本吃内存/带宽）。
     无流式读的老内核退回 text() 后按字节数复核。 */
  function ppReadTextCapped(resp, capBytes) {
    var cap = capBytes || PP_CFG.PRELOAD_PLAYLIST_MAX_BYTES;
    var len = null;
    try {
      if (resp.headers && resp.headers.get) {
        len = parseInt(resp.headers.get('content-length'), 10);
      }
    } catch (e) { len = null; }
    if (len && isFinite(len) && len > cap) {
      return Promise.reject(new Error('playlist-too-large'));
    }
    if (!resp.body || !resp.body.getReader) {
      return resp.text().then(function (text) {
        var bytes = text.length;
        try {
          if (typeof TextEncoder !== 'undefined') {
            bytes = new TextEncoder().encode(text).length;
          }
        } catch (e) {}
        if (bytes > cap) throw new Error('playlist-too-large');
        return text;
      });
    }
    var reader = resp.body.getReader();
    var decoder = (typeof TextDecoder !== 'undefined')
      ? new TextDecoder('utf-8') : null;
    var got = 0;
    var out = '';
    function pump() {
      return reader.read().then(function (res) {
        if (res.done) {
          if (decoder) out += decoder.decode();
          return out;
        }
        got += res.value ? res.value.length : 0;
        if (got > cap) {
          try { reader.cancel(); } catch (e) {}
          throw new Error('playlist-too-large');
        }
        if (decoder && res.value) out += decoder.decode(res.value, { stream: true });
        return pump();
      });
    }
    return pump();
  }

  /* 解析（已经过本地代理改写的）m3u8 文本：
     master -> 第一个 variant URI；media -> 首分片 URI 与 EXT-X-MAP
     初始化分片 URI（fMP4 时有）。URI 均为可直接 fetch 的 /proxy?... */
  function ppParsePlaylist(text) {
    var out = { isMaster: false, variantUri: null, segmentUri: null, mapUri: null };
    if (!text) return out;
    var lines = String(text).split(/\r?\n/);
    var i, ln;
    for (i = 0; i < lines.length; i++) {
      ln = lines[i].replace(/^\s+|\s+$/g, '');
      if (!ln) continue;
      if (ln.indexOf('#EXT-X-STREAM-INF') === 0) { out.isMaster = true; continue; }
      if (ln.indexOf('#EXT-X-MAP:') === 0) {
        var m = /URI="([^"]+)"/.exec(ln);
        if (m) out.mapUri = m[1];
        continue;
      }
      if (ln.charAt(0) === '#') continue;
      if (out.isMaster && !out.variantUri) { out.variantUri = ln; continue; }
      if (!out.segmentUri) out.segmentUri = ln;
      if (out.variantUri && out.segmentUri) break;
    }
    return out;
  }

  /* node 自测出口；浏览器里 module 不存在，跳过 */
  if (typeof module !== 'undefined' && module.exports) {
    module.exports = {
      PP_CFG: PP_CFG,
      createStallGuard: ppCreateStallGuard,
      planAutoSwitch: ppPlanAutoSwitch,
      preloadDecision: ppPreloadDecision,
      parsePlaylist: ppParsePlaylist,
      readTextCapped: ppReadTextCapped,
      swipeSpanS: ppSwipeSpanS,
      swipePlan: ppSwipePlan,
      swipeDirection: ppSwipeDirection,
      swipeHudText: ppSwipeHudText,
      createSwipeGesture: ppCreateSwipeGesture,
      fmtTime: ppFmtTime
    };
  }

  /* ================= 浏览器侧 =================
     app.js 顶层 let/const/function 在后续 classic script 里可按名
     访问；本文件只在 app.js 已加载（playCtx 已声明）时启动。 */
  if (typeof document === 'undefined' || typeof playCtx === 'undefined') return;

  var ppVideo = document.getElementById('video');
  var ppSeekEl = document.getElementById('pbSeek');
  if (!ppVideo) return;

  var ppGuard = ppCreateStallGuard();
  var ppWaiting = false;       /* waiting/stalled 事件置位，playing 清除 */
  var ppLastEpKey = null;
  var ppLastLine = null;
  var ppScrubHold = false;
  var ppSwipeHold = false; /* 横滑快进中：巡检样本按 scrubbing 处理 */
  var ppWasVisible = false;

  ppVideo.addEventListener('waiting', function () { ppWaiting = true; ppAbortPreload(); });
  ppVideo.addEventListener('stalled', function () { ppWaiting = true; ppAbortPreload(); });
  ppVideo.addEventListener('playing', function () { ppWaiting = false; });
  ppVideo.addEventListener('canplay', function () { ppWaiting = false; });
  /* 自家 nudge 微调 seek 不算用户 seek：不能因此取消 recovering，
     否则恢复阶梯永远升不到换线。抑制窗口延到 seeked 事件（seek
     慢时固定 1.5 秒窗口会过期、seeked 被误认用户 seek 打回
     watching 形成微调循环）；10 秒上限防 seeked 丢失时永久抑制。 */
  var ppOwnSeekUntil = 0;
  var ppOwnSeekPending = false;
  function ppIsOwnSeek() {
    if (!ppOwnSeekPending) return false;
    if (Date.now() > ppOwnSeekUntil) { ppOwnSeekPending = false; return false; }
    return true;
  }
  ppVideo.addEventListener('seeking', function () {
    if (!ppIsOwnSeek() && Date.now() > ppOwnSeekUntil) {
      ppGuard.noteSeek(Date.now());
    }
  });
  ppVideo.addEventListener('seeked', function () {
    if (ppIsOwnSeek()) {
      ppOwnSeekPending = false;
      ppOwnSeekUntil = Date.now() + 500; /* 巡检样本滞后一拍的余量 */
      return;
    }
    if (Date.now() > ppOwnSeekUntil) ppGuard.noteSeek(Date.now());
  });

  function ppEpKey() {
    if (!playCtx) return null;
    return playCtx.src.url + '|' + String(playCtx.detail.vod_id) + '|' + playCtx.ep;
  }
  function ppPlayVisible() {
    var v = document.getElementById('view-play');
    return !!playCtx && !!v && !v.classList.contains('hidden');
  }
  function ppBufferedAhead() {
    var pos = ppVideo.currentTime || 0;
    var b = ppVideo.buffered;
    if (!b) return 0;
    for (var i = 0; i < b.length; i++) {
      if (b.start(i) <= pos + 0.5 && b.end(i) > pos) return b.end(i) - pos;
    }
    return 0;
  }

  /* ---- 卡顿动作执行 ---- */
  function ppDoRecover() {
    /* 原地恢复第一步：让 hls.js 继续拉流（加载停滞/网络抖动后
       startLoad 是官方推荐的续拉手段，已在拉时近似无操作）；
       再确保处于播放意图。静默执行，不打扰用户。 */
    try { if (typeof hls !== 'undefined' && hls && hls.startLoad) hls.startLoad(); } catch (e) {}
    var p = ppVideo.play();
    if (p && p.catch) p.catch(function () {});
  }
  function ppDoNudge(pos) {
    /* 恢复过半仍冻结：前方已有缓冲数据时微调 seek 0.1 秒踢醒
       解码器；没缓冲说明是网络侧问题，再续拉一次，不乱跳。 */
    if (ppBufferedAhead() > 1 && isFinite(ppVideo.duration)) {
      ppOwnSeekPending = true;
      ppOwnSeekUntil = Date.now() + 10000; /* seeked 到达即解除，见上 */
      try { ppVideo.currentTime = Math.min(pos + 0.1, ppVideo.duration); } catch (e) {}
    } else {
      try { if (typeof hls !== 'undefined' && hls && hls.startLoad) hls.startLoad(); } catch (e) {}
    }
  }
  function ppDoGiveup(reason) {
    var fs = document.body.classList.contains('fs-mode');
    var msg = reason === 'cap'
      ? '这条线路一直卡，自动换线多次也没救回来，手动换条线路试试'
      : '所有线路都试过了还是卡，换个集数或稍后再试';
    if (fs) msg += '（退出全屏后在右侧换线）';
    var el = document.getElementById('playMsg');
    if (el) el.textContent = msg;
    toast(msg);
    /* 展开线路入口，不让用户找（与 showPlayError 失败路径一致） */
    try {
      linesExpanded = true;
      if (typeof renderPlaySide === 'function' && playCtx) renderPlaySide();
    } catch (e) {}
  }
  function ppDoSwitch(pos) {
    if (!playCtx) { ppGuard.noteSwitchFailed(); return; }
    deadLinesThisPlay.add(playCtx.line);
    var alt = autoSwitchCandidate();
    if (alt == null) {
      ppGuard.noteSwitchFailed();
      ppDoGiveup('no-candidate');
      return;
    }
    var plan = ppPlanAutoSwitch(pos, alt, lineLabel);
    pendingPlayMsg = plan.msg;
    toast(plan.msg); /* 全屏时 playMsg 不可见，toast 兜底告知 */
    switchLineKeepPos(alt); /* 内部读 currentTime 写 pendingSeek 保进度 */
  }

  /* ---- 下一集预载执行 ---- */
  var ppPreloadCtl = null;     /* 当前预载的 AbortController */
  var ppPreloadKey = null;     /* 正在预载的 key */
  var ppPreloadDone = {};      /* key -> true（成功或尝试耗尽） */
  var ppPreloadTries = {};     /* key -> 已尝试次数 */

  function ppAbortPreload() {
    if (ppPreloadCtl) {
      try { ppPreloadCtl.abort(); } catch (e) {}
      ppPreloadCtl = null; ppPreloadKey = null;
    }
  }
  function ppFetchText(url, signal) {
    return fetch(url, { signal: signal }).then(function (r) {
      if (!r.ok) throw new Error('http ' + r.status);
      return ppReadTextCapped(r, PP_CFG.PRELOAD_PLAYLIST_MAX_BYTES);
    });
  }
  /* 预取分片头部：Range 请求 + 流式读满上限即断开（代理侧随
     客户端断开取消上游，不会把整段拉完）。 */
  function ppFetchHead(url, capBytes, signal) {
    return fetch(url, {
      signal: signal,
      headers: { Range: 'bytes=0-' + (capBytes - 1) }
    }).then(function (r) {
      if (!r.ok && r.status !== 206) throw new Error('http ' + r.status);
      if (!r.body || !r.body.getReader) {
        /* 老内核无流式读：只暖连接就断开，绝不整段下载 */
        throw new Error('no-reader');
      }
      var reader = r.body.getReader();
      var got = 0;
      function pump() {
        return reader.read().then(function (res) {
          if (res.done) return got;
          got += res.value ? res.value.length : 0;
          if (got >= capBytes) {
            try { reader.cancel(); } catch (e) {}
            return got;
          }
          return pump();
        });
      }
      return pump();
    });
  }
  function ppStartPreload(key, nextUrl) {
    ppPreloadTries[key] = (ppPreloadTries[key] || 0) + 1;
    var ctl = (typeof AbortController !== 'undefined') ? new AbortController() : null;
    ppPreloadCtl = ctl; ppPreloadKey = key;
    var signal = ctl ? ctl.signal : undefined;
    /* 超时只 abort 自己这一轮：旧预载被中止后 timer 可能晚于新
       预载启动才触发，无条件 ppAbortPreload 会误杀新预载。 */
    var timer = setTimeout(function () {
      if (ppPreloadKey === key && ppPreloadCtl === ctl) ppAbortPreload();
    }, PP_CFG.PRELOAD_TIMEOUT_MS);
    var cap = IS_TV ? PP_CFG.PRELOAD_HEAD_BYTES_TV : PP_CFG.PRELOAD_HEAD_BYTES;

    ppFetchText(proxyURL(nextUrl), signal).then(function (text) {
      var pl = ppParsePlaylist(text);
      if (pl.isMaster && pl.variantUri) {
        return ppFetchText(pl.variantUri, signal).then(function (t2) {
          return ppParsePlaylist(t2);
        });
      }
      return pl;
    }).then(function (pl) {
      var jobs = [];
      /* fMP4 初始化分片先暖（小），再暖首分片头部；共用字节上限量级 */
      if (pl.mapUri) jobs.push(ppFetchHead(pl.mapUri, Math.min(cap, 128 * 1024), signal));
      if (pl.segmentUri) jobs.push(ppFetchHead(pl.segmentUri, cap, signal));
      if (!jobs.length) throw new Error('no-segment');
      return Promise.all(jobs);
    }).then(function () {
      ppPreloadDone[key] = true; /* 同一集只预载一次 */
    }).catch(function () {
      /* 失败/被卡顿中止：静默。尝试次数耗尽才标记 done，
         否则缓冲稳定后巡检会再试一次。 */
      if ((ppPreloadTries[key] || 0) >= PP_CFG.PRELOAD_MAX_ATTEMPTS) {
        ppPreloadDone[key] = true;
      }
    }).then(function () {
      clearTimeout(timer);
      if (ppPreloadKey === key && ppPreloadCtl === ctl) {
        ppPreloadCtl = null; ppPreloadKey = null;
      }
    });
  }
  function ppMaybePreload(now) {
    /* 关连播不预载；播放中关掉连播也把正在跑的预载停掉 */
    var autoNext = (typeof settings !== 'undefined' && settings)
      ? settings.autoNext : true;
    if (autoNext === false) { ppAbortPreload(); return; }
    if (!playCtx || ppPreloadCtl) return;
    var line = playCtx.detail.lines[playCtx.line];
    if (!line || lineKind(line) !== 'episodes') return;
    if (playCtx.ep + 1 >= line.episodes.length) return;
    var key = ppEpKey() + '|' + playCtx.line + '->' + (playCtx.ep + 1);
    var dur = ppVideo.duration;
    var decision = ppPreloadDecision({
      hasNext: true,
      done: !!ppPreloadDone[key],
      playing: !ppVideo.paused && !ppVideo.ended,
      stalled: ppWaiting || ppGuard.getState().state === 'recovering',
      remaining: isFinite(dur) ? dur - ppVideo.currentTime : NaN,
      bufferedAhead: ppBufferedAhead(),
      isTV: IS_TV,
      autoNext: autoNext
    });
    if (decision) ppStartPreload(key, line.episodes[playCtx.ep + 1].url);
  }

  /* ---- 巡检主循环 ---- */
  function ppTick() {
    var now = Date.now();
    var visible = ppPlayVisible();
    if (!visible) {
      ppAbortPreload(); /* 退出播放页取消预载 */
      if (ppWasVisible) {
        /* 离开播放页：自救停手状态清零（switchCount/exhausted/
           cooldown），同集重进重新给机会，不被上一轮停手钉死。
           清 ppLastEpKey 后重进还会再 reset 一次，首帧宽限从
           重进时刻算。 */
        ppGuard.reset(now);
        ppLastEpKey = null; ppLastLine = null;
      }
      ppWasVisible = false;
      ppGuard.tick({
        visible: false, playing: false, pos: ppVideo.currentTime || 0,
        duration: ppVideo.duration, seeking: false, scrubbing: false,
        hasError: false
      }, now);
      if (!playCtx) { ppLastEpKey = null; ppLastLine = null; }
      return;
    }
    ppWasVisible = true;
    var epKey = ppEpKey();
    if (epKey !== ppLastEpKey) {
      /* 切集/换片：计数重置，旧预载取消 */
      ppAbortPreload();
      ppGuard.reset(now);
      ppLastEpKey = epKey;
      ppLastLine = playCtx.line;
    } else if (playCtx.line !== ppLastLine) {
      /* 换线：计数不重置；区分自家自动换线与手动换线 */
      ppAbortPreload();
      ppGuard.noteLineChanged(now, ppGuard.consumeOwnSwitch());
      ppLastLine = playCtx.line;
    }
    var scrubbing = ppScrubHold || ppSwipeHold ||
      (typeof pbScrubbing !== 'undefined' && pbScrubbing);
    var action = ppGuard.tick({
      visible: true,
      playing: !ppVideo.paused && !ppVideo.ended,
      pos: ppVideo.currentTime || 0,
      duration: ppVideo.duration,
      seeking: !!ppVideo.seeking && !ppIsOwnSeek() &&
        Date.now() > ppOwnSeekUntil,
      scrubbing: scrubbing,
      hasError: !!ppVideo.error
    }, now);
    if (action) {
      if (action.type === 'recover') { ppAbortPreload(); ppDoRecover(); }
      else if (action.type === 'nudge') ppDoNudge(action.pos);
      else if (action.type === 'switch') ppDoSwitch(action.pos);
      else if (action.type === 'giveup') ppDoGiveup(action.reason);
      /* recovered：静默，不打扰 */
    }
    ppMaybePreload(now);
  }
  /* 同集同线重新 startPlay（点当前集/当前线路重播）：epKey 与
     line 都没变，巡检的切集/换线分支不会触发，自救的
     switchCount/exhausted/cooldown 会残留把新一轮钉死——在这里
     拦一层，确认是同集同线重进就 reset。换线（自动/手动）line
     不同，不进这里，计数保留走 noteLineChanged。 */
  if (typeof startPlay === 'function') {
    var ppOrigStartPlay = startPlay;
    startPlay = function (lineIdx, epIdx) {
      var beforeKey = ppEpKey();
      var targetKey = null;
      try {
        if (typeof currentDetail !== 'undefined' && currentDetail) {
          targetKey = currentDetail.src.url + '|' +
            String(currentDetail.detail.vod_id) + '|' + epIdx;
        }
      } catch (e) { targetKey = null; }
      var sameEpSameLine = !!beforeKey && beforeKey === targetKey &&
        !!playCtx && playCtx.line === lineIdx && ppLastEpKey === beforeKey;
      var ret = ppOrigStartPlay.apply(this, arguments);
      if (sameEpSameLine && playCtx && playCtx.line === lineIdx &&
          ppEpKey() === beforeKey) {
        ppAbortPreload();
        ppGuard.reset(Date.now());
        ppLastEpKey = beforeKey;
        ppLastLine = lineIdx;
        ppWasVisible = true;
      }
      return ret;
    };
  }
  setInterval(ppTick, PP_CFG.TICK_MS);

  /* ---- 安卓手机全屏横滑快进 + 触摸唤出 ----
     只在手机版（platform=android，非 TV）全屏启用；非全屏不启用
     （小窗横滑易与页面滚动/选集操作打架，快进走进度条）。
     手势：单指横滑锁定（24px 且横向占优）后中央显示时间提示，
     松手跳转；竖滑不触发；起点在控制条/按钮/滑杆上不接管，
     进度条拖动照常。滑动中不暂停、不唤出控制条：idle 时滑动
     保持 idle，控制条可见时滑动保持可见、松手重新计时。
     idle 时轻点仍是「只唤出不暂停」：点按判定推迟到松手，
     确认不是滑动才唤出（原行为是 touchstart 即唤出）。
     跳转走用户 seek 路径：noteSeek 给卡顿自救 4 秒宽限，
     滑动期间样本 scrubbing=true，不误触发自救换线。 */
  var ppSuppressClickUntil = 0;
  var ppWrap = document.querySelector('.video-wrap');
  var ppSwipe = null;
  var ppSwipeHud = null;
  function ppIsPhone() {
    return typeof IS_ANDROID !== 'undefined' && IS_ANDROID &&
      !(typeof IS_TV !== 'undefined' && IS_TV);
  }
  function ppSwipeEligible(e) {
    if (!ppIsPhone()) return false;
    if (!document.body.classList.contains('fs-mode')) return false;
    if (!ppPlayVisible()) return false;
    if (!isFinite(ppVideo.duration) || ppVideo.duration <= 0) return false;
    var t = e.target;
    if (t && t.closest &&
        t.closest('.player-bar, button, input, select, textarea, a')) return false;
    return true;
  }
  function ppSwipeShowHud(plan) {
    if (!ppWrap) return;
    if (!ppSwipeHud) {
      ppSwipeHud = document.createElement('div');
      ppSwipeHud.className = 'swipe-seek-hud';
      ppSwipeHud.setAttribute('aria-hidden', 'true');
      ppWrap.appendChild(ppSwipeHud);
    }
    ppSwipeHud.textContent = (plan.delta < 0 ? '◀◀ ' : '▶▶ ') +
      ppSwipeHudText(plan);
    ppSwipeHud.classList.add('on');
  }
  function ppSwipeHideHud() {
    if (ppSwipeHud) ppSwipeHud.classList.remove('on');
  }
  function ppSwipeFinish(commit, release) {
    var sw = ppSwipe;
    ppSwipe = null;
    ppSwipeHold = false;
    ppSwipeHideHud();
    if (!sw) return;
    var act = commit && release ? release.type : 'none';
    /* 合格手势的 touchstart 已 preventDefault 吞掉合成 click；
       再压 800ms 兜底，免得个别 WebView 仍派发 click 二次暂停 */
    if (sw.eligible || sw.tapWake) ppSuppressClickUntil = Date.now() + 800;
    if (act === 'seek' && sw.plan &&
        Math.abs(sw.plan.delta) >= PP_CFG.SWIPE_MIN_SEEK_S) {
      ppGuard.noteSeek(Date.now());
      try { ppVideo.currentTime = sw.plan.target; } catch (err) {}
    } else if (act === 'wake') {
      armIdleFade(); /* idle 轻点：只唤出控制条，不暂停 */
    } else if (act === 'tap') {
      /* 短点按画面切换播放（原 video click 行为，click 已被吞）；
         长按不滑走 none，不暂停不误触 */
      if (typeof togglePlay === 'function') togglePlay();
      else if (ppVideo.paused || ppVideo.ended) ppVideo.play();
      else ppVideo.pause();
    }
    /* 控制条状态恢复：滑动前 idle 就保持 idle（不唤出）；
       可见则重新计时淡出。轻点唤出已在上面 arm。 */
    if (sw.locked && !sw.wasIdle && !ppVideo.paused && !ppVideo.ended) {
      armIdleFade();
    }
  }
  if (ppWrap) {
    ppWrap.addEventListener('touchstart', function (e) {
      if (!document.body.classList.contains('fs-mode')) return;
      var layout = document.querySelector('.play-layout');
      var idle = !!(layout && layout.classList.contains('idle'));
      if (ppSwipe) { /* 第二根手指落下：取消本次滑动（捏合等不误跳） */
        ppSwipe.gesture.start({ x: 0, y: 0, t: Date.now(),
          eligible: false, tapWake: false });
        ppSwipe.dead = true;
        ppSwipe.locked = false;
        ppSwipe.tapWake = false;
        ppSwipeHold = false;
        ppSwipeHideHud();
        return;
      }
      if (e.touches.length !== 1) return;
      var touch = e.touches[0];
      var eligible = ppSwipeEligible(e);
      if (!eligible && !(idle && !ppVideo.paused && !ppVideo.ended)) return;
      var tapWake = idle && !ppVideo.paused && !ppVideo.ended;
      ppSwipe = {
        id: touch.identifier, startX: touch.clientX, startY: touch.clientY,
        startPos: ppVideo.currentTime || 0,
        duration: ppVideo.duration,
        width: ppWrap.clientWidth || window.innerWidth || 1,
        locked: false, dead: !eligible, plan: null,
        wasIdle: idle, eligible: eligible,
        tapWake: tapWake,
        gesture: ppCreateSwipeGesture()
      };
      ppSwipe.gesture.start({ x: touch.clientX, y: touch.clientY,
        t: Date.now(), eligible: eligible, tapWake: tapWake });
      if (eligible || tapWake) {
        /* 合格起点一律 preventDefault：不只 idle。控制条可见时
           若放行，长按画面会触发 WebView 长按菜单/contextmenu
           并 touchcancel 打断序列，长按后再滑就没反应（Scott
           真机反馈）。吞掉合成 click 后，短点按在 touchend
           按状态机动作补 togglePlay/唤出，长按不滑不误触。 */
        ppSuppressClickUntil = Date.now() + 800;
        e.preventDefault();
      }
    }, { passive: false, capture: true });
    ppWrap.addEventListener('touchmove', function (e) {
      var sw = ppSwipe;
      if (!sw || sw.dead) return;
      var touch = null;
      for (var i = 0; i < e.touches.length; i++) {
        if (e.touches[i].identifier === sw.id) touch = e.touches[i];
      }
      if (!touch) return;
      var mv = sw.gesture.move({ x: touch.clientX, y: touch.clientY,
        t: Date.now(), pos: ppVideo.currentTime || 0 });
      if (mv.type === 'vertical') {
        sw.dead = true; /* 竖滑不触发，控制条状态不动 */
        sw.tapWake = false;
        return;
      }
      if (mv.type === 'pending' || mv.type === 'ignore') return;
      if (mv.type === 'lock') {
        sw.locked = true;
        sw.tapWake = false;
        ppSwipeHold = true;
        ppSuppressClickUntil = Date.now() + 800;
        /* 长按停留后才锁定：以当前播放位置为快进基准 */
        if (isFinite(mv.rebasePos)) sw.startPos = mv.rebasePos;
        /* 滑动期间钉住当前控制条状态：清 idle 计时，
           不唤出也不淡出，松手再恢复 */
        try {
          if (typeof idleTimer !== 'undefined' && idleTimer) {
            clearTimeout(idleTimer);
            idleTimer = null;
          }
        } catch (err) {}
      }
      e.preventDefault();
      sw.plan = ppSwipePlan(sw.startPos, mv.dx, sw.width, sw.duration);
      if (sw.plan) ppSwipeShowHud(sw.plan);
    }, { passive: false, capture: true });
    ppWrap.addEventListener('touchend', function (e) {
      if (!ppSwipe) return;
      for (var i = 0; i < e.changedTouches.length; i++) {
        if (e.changedTouches[i].identifier === ppSwipe.id) {
          ppSwipeFinish(true, ppSwipe.gesture.end({ t: Date.now() }));
          return;
        }
      }
    }, { passive: true, capture: true });
    ppWrap.addEventListener('touchcancel', function (e) {
      if (!ppSwipe) return;
      for (var i = 0; i < e.changedTouches.length; i++) {
        if (e.changedTouches[i].identifier === ppSwipe.id) {
          ppSwipe.gesture.cancel();
          ppSwipeFinish(false); /* 取消不跳转 */
          return;
        }
      }
    }, { passive: true, capture: true });
    /* 长按画面时 WebView 派发的 contextmenu 一律拦下（手机全屏、
       非控制条区域），否则菜单弹出并取消触摸序列。控制条/按钮
       区域不拦，进度条拖动不受影响。 */
    ppWrap.addEventListener('contextmenu', function (e) {
      if (!ppIsPhone()) return;
      if (!document.body.classList.contains('fs-mode')) return;
      var t = e.target;
      if (t && t.closest &&
          t.closest('.player-bar, button, input, select, textarea, a')) return;
      e.preventDefault();
      e.stopPropagation();
    }, { capture: true });
  }
  document.addEventListener('click', function (e) {
    /* 手机全屏触摸层（.touch-shield，见 player-plus.css）盖住 video
       接管点按，合成 click 的 target 变成触摸层：抑制窗口内照样
       吞掉，免得与 touchend 的点按动作重复切换播放。 */
    var onShield = !!(e.target && e.target.classList &&
      e.target.classList.contains('touch-shield'));
    if (Date.now() < ppSuppressClickUntil &&
        (e.target === ppVideo || onShield)) {
      ppSuppressClickUntil = 0;
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    /* 手势不合格时（如片长未知、还在加载）touchstart 没 preventDefault，
       点按只剩 click：触摸层挡住了 video 的 click，这里转发切换
       播放，保持原「点画面暂停/继续」行为。触摸层只在手机全屏
       显示，桌面/TV/非全屏不会走到这。 */
    if (onShield && ppIsPhone() &&
        document.body.classList.contains('fs-mode')) {
      e.preventDefault();
      e.stopPropagation();
      if (typeof togglePlay === 'function') togglePlay();
      else if (ppVideo.paused || ppVideo.ended) ppVideo.play();
      else ppVideo.pause();
    }
  }, true);

  /* ---- 拖动进度时不隐藏 ----
     触摸拖动不产生 mousemove，app.js 的 idle 计时可能在拖动中
     到期把控制条藏掉。按住/拖动期间钉住控制条，松手后重新计时。
     只靠 400ms 轮询摘 idle 会闪烁（idleTimer 到期藏、轮询再摘），
     所以 hold 时直接清掉 app.js 的 idleTimer，松手 armIdleFade
     重新计时。 */
  var ppScrubTimer = null;
  function ppClearIdleTimer() {
    try {
      if (typeof idleTimer !== 'undefined' && idleTimer) {
        clearTimeout(idleTimer);
        idleTimer = null;
      }
    } catch (e) {}
  }
  function ppHoldChrome() {
    ppScrubHold = true;
    ppClearIdleTimer();
    showPlayerChrome();
    if (ppScrubTimer) return;
    ppScrubTimer = setInterval(function () {
      if (ppScrubHold) { ppClearIdleTimer(); showPlayerChrome(); }
    }, 400);
  }
  /* ended 非 TV 摘 idle：app.js 的 ended 处理只在 TV 清 idleTimer，
     桌面/手机播完控制条可能还被 idle 藏着（全屏更明显）。连播
     跳下一集时 play 事件会重新 arm，不受影响。 */
  ppVideo.addEventListener('ended', function () {
    if (typeof IS_TV !== 'undefined' && IS_TV) return;
    ppClearIdleTimer();
    showPlayerChrome();
  });
  function ppReleaseChrome() {
    if (!ppScrubHold && !ppScrubTimer) return;
    ppScrubHold = false;
    if (ppScrubTimer) { clearInterval(ppScrubTimer); ppScrubTimer = null; }
    armIdleFade();
  }
  if (ppSeekEl) {
    ppSeekEl.addEventListener('pointerdown', ppHoldChrome);
    ppSeekEl.addEventListener('touchstart', ppHoldChrome, { passive: true });
    ppSeekEl.addEventListener('input', ppHoldChrome);
    ppSeekEl.addEventListener('change', ppReleaseChrome);
  }
  window.addEventListener('pointerup', ppReleaseChrome);
  window.addEventListener('touchend', ppReleaseChrome);
  window.addEventListener('touchcancel', ppReleaseChrome);
})();
