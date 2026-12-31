/* player-plus.test.js —— node 直接跑：node web/player-plus.test.js
 * 覆盖：卡住判定、宽限、恢复成功、nudge、恢复失败换线、冷却、
 * 防循环上限、暂停/seek/拖动/切页不误触发、进度保留（pendingSeek）、
 * 切集重置/换线不重置计数、预载触发条件、播放列表解析。 */
'use strict';
var assert = require('assert');
var pp = require('../web/player-plus.js');
var CFG = pp.PP_CFG;

var passed = 0;
function ok(cond, name) {
  assert.ok(cond, name);
  passed++;
  console.log('ok - ' + name);
}
function eq(a, b, name) {
  assert.strictEqual(a, b, name + ' (got ' + a + ', want ' + b + ')');
  passed++;
  console.log('ok - ' + name);
}

/* 采样构造：默认播放中、可见、时长 3600 */
function sample(pos, extra) {
  var s = {
    visible: true, playing: true, pos: pos, duration: 3600,
    seeking: false, scrubbing: false, hasError: false
  };
  if (extra) for (var k in extra) s[k] = extra[k];
  return s;
}
/* 从 t0 起每秒 tick 一次到 t1，pos 由 posFn(t) 给出，收集动作 */
function run(guard, t0, t1, posFn, extraFn) {
  var actions = [];
  for (var t = t0; t <= t1; t += 1000) {
    var extra = extraFn ? extraFn(t) : null;
    var a = guard.tick(sample(posFn(t), extra), t);
    if (a) actions.push({ t: t, type: a.type, pos: a.pos, reason: a.reason });
  }
  return actions;
}
function types(actions) { return actions.map(function (a) { return a.type; }).join(','); }

/* ---------- 1. 正常播放不触发；冻结满 STALL_MS 判定卡住 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  /* 0~20s 正常前进（宽限 8s 内也在动），20s 后冻结在 120 */
  var acts = run(g, 0, 40000, function (t) {
    return t <= 20000 ? 100 + t / 1000 : 120;
  });
  eq(acts[0].type, 'recover', '冻结后先原地恢复');
  eq(acts[0].t, 20000 + CFG.STALL_MS, '判定时刻 = 最后前进 + STALL_MS');
  eq(acts[0].pos, 120, 'recover 携带当前进度');
})();

/* ---------- 2. 慢首帧：从未前进给长宽限，已出帧维持现参数 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  var acts = run(g, 0, CFG.FIRST_FRAME_GRACE_MS - 1000, function () { return 0; });
  eq(acts.length, 0, '首帧长宽限（20s）内冻结不判定，不误杀慢首帧');
  acts = run(g, CFG.FIRST_FRAME_GRACE_MS, CFG.FIRST_FRAME_GRACE_MS + 2000,
    function () { return 0; });
  eq(types(acts), 'recover', '长宽限过后仍未出帧才进 recover 阶梯');
  eq(acts[0].t, CFG.FIRST_FRAME_GRACE_MS, 'recover 时刻 = 首帧宽限到期');

  /* 已出帧后维持现参数：前进到 5s 后冻结，STALL_MS 后判定，
     不等首帧长宽限 */
  var g2 = pp.createStallGuard();
  g2.reset(0);
  acts = run(g2, 0, 14000, function (t) {
    return t <= 5000 ? 100 + t / 1000 : 105;
  });
  eq(types(acts), 'recover', '出帧后冻结只报 recover');
  eq(acts[0].t, 5000 + CFG.STALL_MS, '出帧后判定 = 最后前进 + STALL_MS（现参数）');
  eq(g2.getState().hasAdvanced, true, '前进过标记 hasAdvanced');

  /* 慢首帧在长宽限内成功出帧，随后冻结按现参数判定 */
  var g3 = pp.createStallGuard();
  g3.reset(0);
  acts = run(g3, 0, 25000, function (t) {
    if (t < 15000) return 0;
    if (t <= 16000) return (t - 14000) / 1000; /* 15s pos1, 16s pos2 */
    return 2;
  });
  eq(types(acts), 'recover', '慢首帧出帧后冻结判定');
  eq(acts[0].t, 16000 + CFG.STALL_MS, '慢首帧出帧后判定不被长宽限拖延');

  /* 换线后同样是首帧未出：长宽限重新算 */
  var g4 = pp.createStallGuard();
  g4.reset(0);
  run(g4, 0, 20000, function (t) { return 100 + t / 1000; });
  g4.noteLineChanged(21000, false);
  acts = run(g4, 21000, 21000 + CFG.FIRST_FRAME_GRACE_MS - 1000,
    function () { return 120; });
  eq(acts.length, 0, '换线后首帧长宽限内不判定');
  acts = run(g4, 21000 + CFG.FIRST_FRAME_GRACE_MS,
    21000 + CFG.FIRST_FRAME_GRACE_MS, function () { return 120; });
  eq(types(acts), 'recover', '换线长宽限到期仍冻结进阶梯');

  /* 首帧等待期间暂停：宽限只计播放时间，回来不立刻误杀 */
  var g5 = pp.createStallGuard();
  g5.reset(0);
  run(g5, 0, 10000, function () { return 0; });
  run(g5, 11000, 60000, function () { return 0; },
    function () { return { playing: false }; });
  acts = run(g5, 61000, 69000, function () { return 0; });
  eq(acts.length, 0, '暂停期间首帧宽限顺延，恢复后不立刻判定');
  acts = run(g5, 70000, 72000, function () { return 0; });
  eq(types(acts), 'recover', '恢复播放后剩余宽限走完才判定');
})();

/* ---------- 3. 恢复成功：recover 后进度前进 -> recovered，不换线 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 30000, function (t) {
    return t < 29000 ? 120 : 120 + (t - 28000) / 1000; /* 27s recover，29s 恢复前进 */
  });
  eq(types(acts), 'recover,recovered', '恢复成功只报 recovered');
  eq(g.getState().switchCount, 0, '恢复成功不消耗换线次数');
  eq(g.getState().state, 'watching', '恢复后回 watching');
})();

/* ---------- 4. 恢复失败：nudge 过半、到期换线，进度保留 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 39000, function () { return 120; });
  eq(types(acts), 'recover,nudge,switch', '恢复失败阶梯 recover->nudge->switch');
  var sw = acts[2];
  eq(sw.t, 20000 + CFG.STALL_MS + CFG.RECOVER_WAIT_MS, '换线时刻 = 判定 + 恢复等待');
  eq(sw.pos, 120, 'switch 携带冻结进度');
  var plan = pp.planAutoSwitch(sw.pos, 2, function (i) { return '线路' + (i + 1); });
  eq(plan.pendingSeek, 120, 'pendingSeek = 冻结进度（保进度）');
  ok(plan.msg.indexOf('线路3') >= 0, '换线提示含目标线路名');
  eq(pp.planAutoSwitch(0, 1, function () { return '线路2'; }).pendingSeek, null,
    '进度为 0 时不带 pendingSeek');
})();

/* ---------- 5. 冷却：换线后新线出帧又卡，冷却未过不许再换线 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  /* switch1 @32000，冷却到 47000；新线 33~34s 出帧后冻结：
     41000 判定 recover，恢复到期 46000 < 冷却 47000，
     必须等到 47000 才 switch2 */
  var acts = run(g, 21000, 47000, function (t) {
    if (t <= 32000) return 120;
    if (t === 33000) return 121;
    return 122;
  });
  eq(types(acts), 'recover,nudge,switch,recover,nudge,switch', '冷却期阶梯完整');
  eq(acts[2].t, 32000, '第一次换线时刻');
  eq(acts[5].t, 32000 + CFG.COOLDOWN_MS, '第二次换线被冷却推迟到冷却结束');
  eq(g.getState().switchCount, 2, '换线计数累加');

  /* 新线一直不出帧：首帧长宽限到期才 recover，不被冷却/旧参数误杀 */
  var g2 = pp.createStallGuard();
  g2.reset(0);
  run(g2, 0, 20000, function (t) { return 100 + t / 1000; });
  acts = run(g2, 21000, 60000, function () { return 120; });
  eq(types(acts), 'recover,nudge,switch,recover,nudge,switch',
    '新线慢首帧阶梯完整');
  eq(acts[3].t, 32000 + CFG.FIRST_FRAME_GRACE_MS,
    '新线 recover = 换线 + 首帧长宽限');
  eq(acts[5].t, 32000 + CFG.FIRST_FRAME_GRACE_MS + CFG.RECOVER_WAIT_MS,
    '新线 switch = recover + 恢复等待');
})();

/* ---------- 6. 防循环上限：达上限 giveup 并停手 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  var acts = run(g, 0, 300000, function () { return 60; });
  var switches = acts.filter(function (a) { return a.type === 'switch'; });
  var giveups = acts.filter(function (a) { return a.type === 'giveup'; });
  eq(switches.length, CFG.MAX_AUTO_SWITCHES, '自动换线次数封顶 MAX_AUTO_SWITCHES');
  eq(giveups.length, 1, '达上限只 giveup 一次');
  eq(giveups[0].reason, 'cap', 'giveup 原因 cap');
  eq(acts[acts.length - 1].type, 'giveup', 'giveup 后不再有任何动作（停手）');
  eq(g.getState().exhausted, true, '进入 exhausted');
})();

/* ---------- 7. 无候选线：noteSwitchFailed 后停手 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 32000, function () { return 120; });
  eq(acts[acts.length - 1].type, 'switch', '先发出 switch');
  g.noteSwitchFailed(); /* 浏览器侧 autoSwitchCandidate 返回 null */
  acts = run(g, 33000, 90000, function () { return 120; });
  eq(acts.length, 0, '无候选线后停手，不再判定');
})();

/* ---------- 8. 手动暂停不误触发；恢复播放后重新计时 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 60000, function () { return 120; },
    function () { return { playing: false }; });
  eq(acts.length, 0, '暂停期间冻结不判定');
  acts = run(g, 61000, 66000, function () { return 120; });
  eq(acts.length, 0, '恢复播放后 STALL_MS 内不判定（重新计时）');
  acts = run(g, 67000, 69000, function () { return 120; });
  eq(types(acts), 'recover', '恢复播放后冻结满 STALL_MS 才判定');
})();

/* ---------- 9. seek / 拖动 / 切页 / 致命错误不误触发 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  g.noteSeek(21000); /* 用户 seek 到 300，缓冲中 */
  var acts = run(g, 21000, 27000, function () { return 300; });
  eq(acts.length, 0, 'seek 后宽限+判定窗内不误触发');
  acts = run(g, 28000, 29000, function () { return 300; });
  eq(types(acts), 'recover', 'seek 后冻结满 STALL_MS 仍判定（真卡）');

  var g2 = pp.createStallGuard();
  g2.reset(0);
  run(g2, 0, 20000, function (t) { return 100 + t / 1000; });
  acts = run(g2, 21000, 60000, function () { return 120; },
    function () { return { scrubbing: true }; });
  eq(acts.length, 0, '拖动进度期间不判定');
  acts = run(g2, 61000, 100000, function () { return 120; },
    function () { return { visible: false }; });
  eq(acts.length, 0, '退出播放页不判定');
  acts = run(g2, 101000, 140000, function () { return 120; },
    function () { return { hasError: true }; });
  eq(acts.length, 0, '致命错误归 showPlayError，自救不插手');
  acts = run(g2, 141000, 180000, function () { return 120; },
    function () { return { seeking: true }; });
  eq(acts.length, 0, 'seeking 期间不判定');
})();

/* ---------- 9b. nudge seek 的 seeking 样本不打回 recovering ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 27000, function () { return 120; });
  eq(types(acts), 'recover', '先进入 recovering');
  /* nudge 微调 seek 慢：seeking 样本持续数秒，不许打回 watching */
  acts = run(g, 28000, 35000, function () { return 120; },
    function () { return { seeking: true }; });
  eq(acts.length, 0, 'seeking 期间不产生新动作');
  eq(g.getState().state, 'recovering', 'seeking 样本不打回 recovering');
  /* seeked 后仍冻结：阶梯继续 nudge -> switch，不重走 recover */
  acts = run(g, 36000, 40000, function () { return 120; });
  eq(types(acts), 'nudge,switch', 'seek 后阶梯继续升，不微调循环');

  /* 暂停仍取消 recovering（用户介入） */
  var g2 = pp.createStallGuard();
  g2.reset(0);
  run(g2, 0, 20000, function (t) { return 100 + t / 1000; });
  run(g2, 21000, 27000, function () { return 120; });
  run(g2, 28000, 30000, function () { return 120; },
    function () { return { playing: false }; });
  eq(g2.getState().state, 'watching', '暂停取消 recovering');
})();

/* ---------- 10. 大跳变（键盘快进）与临近片尾不误触发 ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  var acts = run(g, 21000, 26000, function () { return 180; }); /* 跳 +60 后缓冲 */
  eq(acts.length, 0, '大跳变按 seek 处理不判定');

  var g2 = pp.createStallGuard();
  g2.reset(0);
  run(g2, 0, 20000, function (t) { return 3579 + t / 1000; });
  acts = run(g2, 21000, 60000, function () { return 3599; }); /* 距片尾 1s 冻结 */
  eq(acts.length, 0, '临近片尾冻结不判定，等 ended');
})();

/* ---------- 11. 切集重置计数；换线不重置；手动换线解 exhausted ---------- */
(function () {
  var g = pp.createStallGuard();
  g.reset(0);
  run(g, 0, 20000, function (t) { return 100 + t / 1000; });
  run(g, 21000, 32000, function () { return 120; }); /* switch 1 次 */
  eq(g.getState().switchCount, 1, '换线后计数 1');
  g.noteLineChanged(33000, true);
  eq(g.getState().switchCount, 1, '自动换线不重置计数');
  g.noteLineChanged(34000, false);
  eq(g.getState().switchCount, 1, '手动换线不重置计数');
  g.reset(35000); /* 切集 */
  eq(g.getState().switchCount, 0, '切集重置计数');
  eq(g.getState().exhausted, false, '切集解除 exhausted');
  eq(g.getState().cooldownUntil, 0, '切集/同集重进重置冷却');
  eq(g.getState().hasAdvanced, false, '重进回到首帧未出状态');

  var g2 = pp.createStallGuard();
  g2.reset(0);
  run(g2, 0, 300000, function () { return 60; }); /* 打满上限 giveup */
  eq(g2.getState().exhausted, true, '打满后 exhausted');
  g2.noteLineChanged(301000, false); /* 用户手动换线 */
  eq(g2.getState().exhausted, false, '手动换线解除 exhausted');
  eq(g2.getState().switchCount, CFG.MAX_AUTO_SWITCHES, '但计数不重置');
  var acts = run(g2, 302000, 340000, function () { return 60; });
  eq(types(acts), 'recover,nudge,giveup',
    '手动换线后只给恢复机会，仍卡则再次 giveup 不循环换线');
})();

/* ---------- 12. 预载触发条件 ---------- */
(function () {
  function dec(extra) {
    var s = {
      hasNext: true, done: false, playing: true, stalled: false,
      remaining: 80, bufferedAhead: 30, isTV: false
    };
    if (extra) for (var k in extra) s[k] = extra[k];
    return pp.preloadDecision(s);
  }
  eq(dec(), true, '剩余80s+缓冲30s 触发预载');
  eq(dec({ remaining: CFG.PRELOAD_LEAD_S }), true, '剩余=上限触发');
  eq(dec({ remaining: CFG.PRELOAD_LEAD_S + 1 }), false, '剩余太早不预载');
  eq(dec({ remaining: 5 }), false, '剩余<=5s 不预载（来不及）');
  eq(dec({ remaining: NaN }), false, '时长未知不预载');
  eq(dec({ bufferedAhead: CFG.PRELOAD_BUFFERED_S - 1 }), false, '当前缓冲不足不抢带宽');
  eq(dec({ stalled: true }), false, '当前卡顿不预载');
  eq(dec({ playing: false }), false, '暂停不预载');
  eq(dec({ done: true }), false, '同一集只预载一次');
  eq(dec({ hasNext: false }), false, '无下一集不预载');
  eq(dec({ isTV: true, remaining: 80, bufferedAhead: 60 }), false, 'TV 更晚触发');
  eq(dec({ isTV: true, remaining: CFG.PRELOAD_LEAD_TV_S, bufferedAhead: 20 }), false,
    'TV 要求更多当前缓冲');
  eq(dec({ isTV: true, remaining: CFG.PRELOAD_LEAD_TV_S, bufferedAhead: CFG.PRELOAD_BUFFERED_TV_S }),
    true, 'TV 满足降档条件触发');
  eq(dec({ autoNext: false }), false, '关连播不预载');
  eq(dec({ autoNext: true }), true, '开连播正常预载');
})();

/* ---------- 13. 播放列表解析（代理改写后的文本） ---------- */
(function () {
  var master = '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\n/proxy?url=http%3A%2F%2Fcdn%2Fv.m3u8&referer=x\n';
  var pl = pp.parsePlaylist(master);
  eq(pl.isMaster, true, 'master 识别');
  ok(pl.variantUri.indexOf('/proxy?url=') === 0, 'variant URI 取出');

  var media = '#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\n/proxy?url=seg1.ts\n#EXTINF:6.0,\n/proxy?url=seg2.ts\n';
  pl = pp.parsePlaylist(media);
  eq(pl.isMaster, false, 'media 识别');
  eq(pl.segmentUri, '/proxy?url=seg1.ts', '首分片 URI');
  eq(pl.mapUri, null, '无 EXT-X-MAP 时 mapUri 为 null');

  var fmp4 = '#EXTM3U\n#EXT-X-MAP:URI="/proxy?url=init.mp4"\n#EXTINF:6.0,\n/proxy?url=seg1.m4s\n';
  pl = pp.parsePlaylist(fmp4);
  eq(pl.mapUri, '/proxy?url=init.mp4', 'EXT-X-MAP 初始化分片 URI');
  eq(pl.segmentUri, '/proxy?url=seg1.m4s', 'fMP4 首分片 URI');

  pl = pp.parsePlaylist('');
  eq(pl.segmentUri, null, '空文本安全返回');
})();

/* ---------- 14. playlist 字节上限（流式读超限弃） ---------- */
function fakeResp(chunks, contentLength) {
  var i = 0;
  return {
    headers: {
      get: function (name) {
        return name === 'content-length' && contentLength != null
          ? String(contentLength) : null;
      }
    },
    body: {
      getReader: function () {
        return {
          read: function () {
            if (i >= chunks.length) return Promise.resolve({ done: true });
            return Promise.resolve({ done: false, value: chunks[i++] });
          },
          cancel: function () { i = chunks.length; }
        };
      }
    }
  };
}

/* ---------- 安卓全屏横滑快进：换算 / 阈值 / 方向 / 提示 ---------- */
(function () {
  eq(pp.swipeSpanS(2700), 90, '45 分钟一集整屏约 90 秒');
  eq(pp.swipeSpanS(7200), 180, '2 小时电影整屏封顶 180 秒');
  eq(pp.swipeSpanS(600), 60, '10 分钟短片整屏下限 60 秒');
  eq(pp.swipeSpanS(0), 0, '无时长不给幅度');
  var plan = pp.swipePlan(750, 400, 800, 2700); /* 半屏右滑 */
  eq(plan.delta, 45, '半屏右滑 +45 秒');
  eq(plan.target, 795, '落点 13:15');
  eq(pp.swipeHudText(plan), '13:15（+45秒）', '提示文案目标时间+秒数');
  plan = pp.swipePlan(750, -400, 800, 2700);
  eq(plan.delta, -45, '半屏左滑 -45 秒');
  eq(pp.swipeHudText(plan), '11:45（-45秒）', '快退提示文案');
  plan = pp.swipePlan(30, -800, 800, 2700);
  eq(plan.target, 0, '左滑夹到片头');
  eq(plan.delta, -30, '夹边后 delta 按实际落点报');
  plan = pp.swipePlan(2690, 800, 800, 2700);
  eq(plan.target, 2700, '右滑夹到片尾');
  eq(plan.delta, 10, '片尾夹边 delta 按实际落点报');
  ok(pp.swipePlan(100, 10, 800, 2700).delta < CFG.SWIPE_MIN_SEEK_S,
    '微小滑动 delta 低于跳转阈值（松手不跳）');
  eq(pp.swipePlan(100, 100, 0, 2700), null, '宽度为 0 不出计划');
  eq(pp.swipePlan(100, 100, 800, NaN), null, '时长未知不出计划');
  eq(pp.swipeDirection(10, 2), 'pending', '未达 24px 阈值不锁定');
  eq(pp.swipeDirection(30, 5), 'horizontal', '横向占优锁定快进');
  eq(pp.swipeDirection(-30, 5), 'horizontal', '左滑同样锁定');
  eq(pp.swipeDirection(5, 40), 'vertical', '竖滑不触发快进');
  eq(pp.swipeDirection(30, 25), 'pending', '斜滑横向优势不足不锁定');
  eq(pp.fmtTime(3725), '1:02:05', '超过一小时提示带小时位');
})();

/* ---------- 横滑手势事件序列：直接滑 / 长按后滑 / 长按不滑 ---------- */
(function () {
  function seq(events) {
    var g = pp.createSwipeGesture();
    return events.map(function (e) {
      if (e[0] === 'start') return g.start(e[1]).type;
      if (e[0] === 'move') return g.move(e[1]);
      if (e[0] === 'end') return g.end(e[1]).type;
      if (e[0] === 'cancel') return g.cancel().type;
      if (e[0] === 'menu') return g.contextMenu().prevent;
      throw new Error('bad event ' + e[0]);
    });
  }
  var S = { x: 400, y: 200, t: 0, eligible: true, tapWake: false };
  /* 直接横滑：锁定 -> HUD -> 松手跳转 */
  var r = seq([['start', S],
    ['move', { x: 440, y: 205, t: 80, pos: 750 }],
    ['move', { x: 800, y: 205, t: 200, pos: 750 }],
    ['end', { t: 220 }]]);
  eq(r[1].type, 'lock', '直接横滑锁定');
  eq(r[1].longPress, false, '直接横滑非长按');
  eq(r[1].rebasePos, undefined, '直接横滑不换基准');
  eq(r[2].type, 'hud', '锁定后滑动出 HUD');
  eq(r[3], 'seek', '直接横滑松手跳转');
  /* 长按 500ms 后横滑：contextmenu 被拦、序列不断、锁定换基准 */
  r = seq([['start', S],
    ['menu'],
    ['move', { x: 405, y: 202, t: 500, pos: 750.5 }],
    ['move', { x: 800, y: 205, t: 700, pos: 750.7 }],
    ['end', { t: 720 }]]);
  eq(r[1], true, '长按 contextmenu 拦截保序列');
  eq(r[2].type, 'pending', '长按停留小抖动不锁定');
  eq(r[2].longPress, true, '停留 500ms 记长按');
  eq(r[3].type, 'lock', '长按后横滑锁定快进');
  eq(r[3].rebasePos, 750.7, '长按锁定以当前进度为基准');
  eq(r[4], 'seek', '长按后横滑松手跳转');
  /* 长按不滑松手：不暂停不误触 */
  r = seq([['start', S], ['menu'], ['end', { t: 600 }]]);
  eq(r[2], 'none', '长按不滑松手无动作');
  /* 长按后竖滑：不触发 */
  r = seq([['start', S],
    ['move', { x: 405, y: 300, t: 600, pos: 750 }],
    ['end', { t: 650 }]]);
  eq(r[1].type, 'vertical', '长按后竖滑判竖向');
  eq(r[2], 'none', '长按后竖滑松手无动作');
  /* 短点按画面：切换播放；idle 轻点：只唤出 */
  r = seq([['start', S], ['end', { t: 120 }]]);
  eq(r[1], 'tap', '短点按切换播放');
  r = seq([['start', { x: 400, y: 200, t: 0, eligible: true, tapWake: true }],
    ['end', { t: 120 }]]);
  eq(r[1], 'wake', 'idle 轻点只唤出不暂停');
  /* idle 长按不滑：不唤出不暂停 */
  r = seq([['start', { x: 400, y: 200, t: 0, eligible: true, tapWake: true }],
    ['end', { t: 600 }]]);
  eq(r[1], 'none', 'idle 长按不滑无动作');
  /* 取消不跳转；第二根手指取消 */
  r = seq([['start', S],
    ['move', { x: 800, y: 205, t: 150, pos: 750 }],
    ['cancel']]);
  eq(r[2], 'none', 'touchcancel 不跳转');
  var g = pp.createSwipeGesture();
  g.start(S);
  eq(g.start(S).type, 'dead', '第二根手指取消手势');
  eq(g.end({ t: 100 }).type, 'none', '取消后松手无动作');
})();

var enc = new TextEncoder();
Promise.all([
  pp.readTextCapped(fakeResp([enc.encode('#EXTM3U\n'), enc.encode('seg.ts\n')]), 1024)
    .then(function (text) {
      eq(text, '#EXTM3U\nseg.ts\n', 'playlist 上限内流式读完整');
    }),
  pp.readTextCapped(fakeResp([enc.encode('x'.repeat(600)), enc.encode('y'.repeat(600))]), 1024)
    .then(function () { ok(false, 'playlist 流式超限应弃'); },
      function (e) { eq(e.message, 'playlist-too-large', 'playlist 流式超限弃'); }),
  pp.readTextCapped(fakeResp([enc.encode('x')], CFG.PRELOAD_PLAYLIST_MAX_BYTES + 1),
    CFG.PRELOAD_PLAYLIST_MAX_BYTES)
    .then(function () { ok(false, 'Content-Length 超限应弃'); },
      function (e) { eq(e.message, 'playlist-too-large', 'Content-Length 超 256KB 直接弃'); }),
  pp.readTextCapped({
    headers: { get: function () { return null; } },
    body: null,
    text: function () { return Promise.resolve('z'.repeat(2048)); }
  }, 1024).then(function () { ok(false, '无流式读超限应弃'); },
    function (e) { eq(e.message, 'playlist-too-large', '无流式读退回 text 后复核上限'); })
]).then(function () {
  console.log('\n全部通过：' + passed + ' 条断言');
}).catch(function (e) {
  console.error(e);
  process.exit(1);
});
