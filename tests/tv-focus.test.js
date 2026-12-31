'use strict';
/* TV 焦点引擎纯逻辑自测：node web/tv-focus.test.js
 * 模拟元素矩形序列验证上下左右选焦、边缘、侧栏↔网格、
 * 选集网格行尾绕行、焦点记忆恢复、返回落点决策、滚动跟随增量。
 * DOM 层（真机遥控）不在这里，靠 Scott 真机验收。 */
const assert = require('assert');
const F = require('../web/tv-focus.js');

let passed = 0;
function check(name, fn) {
  fn();
  passed++;
  console.log('ok - ' + name);
}
function rect(left, top, w, h) {
  return { left, top, right: left + w, bottom: top + h };
}

/* 海报网格 3 列 × 3 行，卡 100×150，间距 20，起点 (300,100) */
const grid = [];
for (let row = 0; row < 3; row++) {
  for (let col = 0; col < 3; col++) {
    grid.push(rect(300 + col * 120, 100 + row * 170, 100, 150));
  }
}
// 下标: 0 1 2 / 3 4 5 / 6 7 8

check('网格内上下左右选焦', () => {
  assert.strictEqual(F.pickNext(grid, 4, 'right'), 5);
  assert.strictEqual(F.pickNext(grid, 4, 'left'), 3);
  assert.strictEqual(F.pickNext(grid, 4, 'down'), 7);
  assert.strictEqual(F.pickNext(grid, 4, 'up'), 1);
  assert.strictEqual(F.pickNext(grid, 0, 'right'), 1);
  assert.strictEqual(F.pickNext(grid, 0, 'down'), 3);
  assert.strictEqual(F.pickNext(grid, 8, 'up'), 5);
  assert.strictEqual(F.pickNext(grid, 8, 'left'), 7);
});

check('边缘不乱跳（无候选返回 -1，调用方保持焦点）', () => {
  assert.strictEqual(F.pickNext(grid, 0, 'up'), -1);
  assert.strictEqual(F.pickNext(grid, 0, 'left'), -1);
  assert.strictEqual(F.pickNext(grid, 2, 'right'), -1);
  assert.strictEqual(F.pickNext(grid, 6, 'down'), -1);
  assert.strictEqual(F.pickNext(grid, 8, 'down'), -1);
  assert.strictEqual(F.pickNext(grid, 8, 'right'), -1);
  /* 右边缘按右不许斜跳到下一行中间 */
  assert.strictEqual(F.pickNext(grid, 5, 'right'), -1);
});

check('同行优先于斜对角', () => {
  /* 从 0 按右：1（同行）和 4（斜下）都行，必须选 1 */
  assert.strictEqual(F.pickNext(grid, 0, 'right'), 1);
  /* 从 0 按下：3（同列）和 4（斜）必须选 3 */
  assert.strictEqual(F.pickNext(grid, 0, 'down'), 3);
});

/* 侧栏 + 搜索条 + 网格的真实布局模拟：
 * 侧栏 x 40..240，导航钮高 56 间距 8，y 从 140 起；
 * 搜索框在顶部 x 300..760 y 36..84，搜一下/扫码钮在其右；
 * 网格 x 从 300 起 y 从 140 起。 */
const layout = [
  rect(40, 140, 200, 56),   // 0 首页
  rect(40, 204, 200, 56),   // 1 分类
  rect(40, 268, 200, 56),   // 2 收藏
  rect(40, 332, 200, 56),   // 3 历史
  rect(300, 36, 460, 48),   // 4 搜索框
  rect(772, 36, 110, 48),   // 5 搜一下
  rect(894, 36, 110, 48),   // 6 扫码输入
  rect(300, 140, 150, 225), // 7 卡片行1列1
  rect(470, 140, 150, 225), // 8
  rect(640, 140, 150, 225), // 9
  rect(300, 385, 150, 225), // 10 行2列1
  rect(470, 385, 150, 225), // 11
  rect(640, 385, 150, 225), // 12
];

check('侧栏与网格之间移动', () => {
  /* 导航钮按右进同高度的卡片，不跳搜索框 */
  assert.strictEqual(F.pickNext(layout, 1, 'right'), 7);
  assert.strictEqual(F.pickNext(layout, 2, 'right'), 7);
  /* 卡片第一列按左回侧栏：落同高度最近的导航钮（卡片中心
   * y=252，离分类钮中心 232 最近，不是首页钮） */
  assert.strictEqual(F.pickNext(layout, 7, 'left'), 1);
  assert.strictEqual(F.pickNext(layout, 10, 'left'), 3);
  /* 侧栏上下走导航 */
  assert.strictEqual(F.pickNext(layout, 0, 'down'), 1);
  assert.strictEqual(F.pickNext(layout, 3, 'up'), 2);
  /* 侧栏最上按上：去搜索框或停住都行，但不许跳到卡片 */
  const up = F.pickNext(layout, 0, 'up');
  assert.ok(up === 4 || up === -1, 'up from nav top -> ' + up);
});

check('搜索条移动', () => {
  assert.strictEqual(F.pickNext(layout, 4, 'right'), 5);
  assert.strictEqual(F.pickNext(layout, 5, 'right'), 6);
  assert.strictEqual(F.pickNext(layout, 6, 'left'), 5);
  /* 搜索框按下进网格第一行，不落侧栏 */
  const down = F.pickNext(layout, 4, 'down');
  assert.ok(down >= 7 && down <= 9, 'down from search -> ' + down);
  /* 网格第一行按上回搜索条 */
  const up = F.pickNext(layout, 8, 'up');
  assert.ok(up >= 4 && up <= 6, 'up from grid -> ' + up);
});

/* 选集网格：小按钮 6 列 × 3 行，80×48 间距 12，起点 (300,400) */
const eps = [];
for (let row = 0; row < 3; row++) {
  for (let col = 0; col < 6; col++) {
    eps.push(rect(300 + col * 92, 400 + row * 60, 80, 48));
  }
}

check('选集网格移动与行尾绕行', () => {
  assert.strictEqual(F.pickNext(eps, 0, 'right'), 1);
  assert.strictEqual(F.pickNext(eps, 0, 'down'), 6);
  assert.strictEqual(F.pickNext(eps, 7, 'up'), 1);
  /* 不开绕行：行尾按右停住 */
  assert.strictEqual(F.pickNext(eps, 5, 'right'), -1);
  /* 开绕行：行尾按右到下一行行首，行首按左回上一行行尾 */
  assert.strictEqual(F.pickNext(eps, 5, 'right', { wrapHorizontal: true }), 6);
  assert.strictEqual(F.pickNext(eps, 11, 'right', { wrapHorizontal: true }), 12);
  assert.strictEqual(F.pickNext(eps, 6, 'left', { wrapHorizontal: true }), 5);
  assert.strictEqual(F.pickNext(eps, 12, 'left', { wrapHorizontal: true }), 11);
  /* 最后一行行尾绕行无下一行，停住 */
  assert.strictEqual(F.pickNext(eps, 17, 'right', { wrapHorizontal: true }), -1);
  assert.strictEqual(F.pickNext(eps, 0, 'left', { wrapHorizontal: true }), -1);
});

check('选集按钮宽度不一：下一行行首不冒充右候选', () => {
  /* 真机冒烟矩形：第1集 249-319，第2集 326-396，
   * 第13集（下一行行首，更宽）249-323，中心比第1集略右 */
  const els = [
    rect(249, 434, 70, 40),   // 0 第1集
    rect(326, 434, 70, 40),   // 1 第2集
    rect(249, 481, 74, 40),   // 2 第13集
    rect(330, 481, 74, 40),   // 3 第14集
  ];
  assert.strictEqual(F.pickNext(els, 0, 'right'), 1);
  assert.strictEqual(F.pickNext(els, 0, 'down'), 2);
  assert.strictEqual(F.pickNext(els, 2, 'right'), 3);
  assert.strictEqual(F.pickNext(els, 2, 'up'), 0);
});

check('分类 chips 行：上下进网格、行内左右', () => {
  const chips = [];
  for (let i = 0; i < 5; i++) chips.push(rect(300 + i * 112, 120, 100, 44));
  const all = chips.concat([rect(300, 200, 150, 225), rect(470, 200, 150, 225)]);
  assert.strictEqual(F.pickNext(all, 0, 'right'), 1);
  assert.strictEqual(F.pickNext(all, 2, 'down'), 6); // 第三 chip 正下方是第二张卡（下标 6）
  assert.strictEqual(F.pickNext(all, 5, 'up'), 0);
});

check('焦点记忆：精确找回 / 同名就近 / 序号兜底', () => {
  const mem = F.createMemory();
  const before = [
    { key: 'card:甲|2024#0', base: 'card:甲|2024', occurrence: 0, index: 0 },
    { key: 'card:乙|2024#0', base: 'card:乙|2024', occurrence: 0, index: 1 },
    { key: 'card:丙|2024#0', base: 'card:丙|2024', occurrence: 0, index: 2 },
  ];
  mem.remember('home', before[1]);
  /* 列表重渲染、顺序变了：按 key 找回乙 */
  const after = [before[2], before[0], before[1]];
  let hit = F.resolveMemory(mem.recall('home'), after);
  assert.strictEqual(hit.index, 2);
  assert.strictEqual(hit.exact, true);
  /* 乙被删了：按原序号就近落（丙顶上来了） */
  hit = F.resolveMemory(mem.recall('home'), [before[0], before[2]]);
  assert.strictEqual(hit.index, 1);
  assert.strictEqual(hit.exact, false);
  /* 同名选集多条线路：序号最近的那个 */
  const epDesc = { key: 'button:ep-grid:第3集#1', base: 'button:ep-grid:第3集', occurrence: 1, index: 9 };
  const epNow = [
    { key: 'button:ep-grid:第3集#0', base: 'button:ep-grid:第3集', occurrence: 0, index: 2 },
    { key: 'button:ep-grid:第3集#2', base: 'button:ep-grid:第3集', occurrence: 2, index: 14 },
  ];
  hit = F.resolveMemory(epDesc, epNow);
  assert.strictEqual(hit.index, 0); // |0-1|=1 与 |2-1|=1 平局取先
  /* 空列表不崩 */
  assert.strictEqual(F.resolveMemory(epDesc, []), null);
  assert.strictEqual(F.resolveMemory(null, epNow), null);
  /* 记忆按视图隔离 */
  assert.strictEqual(mem.recall('browse'), null);
});

check('返回落点决策', () => {
  /* 侧栏切标签：焦点在导航钮上有效，不抢 */
  assert.strictEqual(F.decideRestore('home', 'browse', true, true, false), 'keep');
  /* 详情回列表（返回键）：落记忆的原卡片 */
  assert.strictEqual(F.decideRestore('detail', 'home', false, true, true), 'memory');
  assert.strictEqual(F.decideRestore('detail', 'search', true, true, true), 'memory');
  /* 新进详情：落第一个选集，不用上部片的记忆 */
  assert.strictEqual(F.decideRestore('home', 'detail', false, true, false), 'detail-first');
  /* 播放回详情走 detail-ep 专用路（DOM 层覆盖），决策层给 memory */
  assert.strictEqual(F.decideRestore('play', 'detail', false, true, true), 'memory');
  /* 进播放页：焦点有效就别动（app.js 已落当前集） */
  assert.strictEqual(F.decideRestore('detail', 'play', true, false, false), 'keep');
  assert.strictEqual(F.decideRestore('detail', 'play', false, false, false), 'play-default');
  /* 无记忆无焦点：视图内第一个 */
  assert.strictEqual(F.decideRestore('home', 'favorites', false, false, false), 'first');
});

check('滚动跟随增量', () => {
  const cont = { left: 0, top: 0, right: 1000, bottom: 600, width: 1000, height: 600 };
  /* 已露全：不动 */
  assert.deepStrictEqual(
    F.computeScrollDelta({ left: 100, top: 100, right: 250, bottom: 325, width: 150, height: 225 }, cont, 32),
    { dx: 0, dy: 0 });
  /* 下方露半截：向下滚到露全+边距 */
  let d = F.computeScrollDelta(
    { left: 100, top: 500, right: 250, bottom: 725, width: 150, height: 225 }, cont, 32);
  assert.strictEqual(d.dy, 725 - 600 + 32);
  /* 上方被裁：向上滚 */
  d = F.computeScrollDelta(
    { left: 100, top: -80, right: 250, bottom: 145, width: 150, height: 225 }, cont, 32);
  assert.strictEqual(d.dy, -80 - 0 - 32);
  /* 选集侧栏横向不滚、纵向跟随（窄容器） */
  const side = { left: 700, top: 0, right: 1000, bottom: 600, width: 300, height: 600 };
  d = F.computeScrollDelta(
    { left: 720, top: 580, right: 980, bottom: 628, width: 260, height: 48 }, side, 32);
  assert.strictEqual(d.dy, 628 - 600 + 32);
  assert.strictEqual(d.dx, 0);
});

check('按键识别（方向键 + DPAD_CENTER）', () => {
  assert.strictEqual(F.directionFromKey({ key: 'ArrowLeft' }), 'left');
  assert.strictEqual(F.directionFromKey({ keyCode: 40 }), 'down');
  assert.strictEqual(F.directionFromKey({ key: 'Enter' }), null);
  assert.ok(F.isConfirmKey({ key: 'Enter' }));
  assert.ok(F.isConfirmKey({ keyCode: 23 }));
  assert.ok(F.isConfirmKey({ keyCode: 66 }));
  assert.ok(!F.isConfirmKey({ key: ' ' }));
});

check('纵向列亲和：上下优先本列，左右跨列自由', () => {
  /* 按真机冒烟矩形（1280×720）：侧栏导航在上、关怀钮在底，
   * 卡片两行在内容区，搜索条在内容区顶部 */
  function zr(left, top, w, h, zone) {
    const r = rect(left, top, w, h); r.zone = zone; return r;
  }
  const els = [
    zr(46, 32, 173, 49, 'sidebar'),    // 0 logo
    zr(46, 81, 173, 41, 'sidebar'),    // 1 首页
    zr(46, 166, 173, 41, 'sidebar'),   // 2 收藏
    zr(46, 251, 173, 41, 'sidebar'),   // 3 设置
    zr(46, 568, 173, 41, 'sidebar'),   // 4 关怀模式
    zr(243, 24, 292, 36, 'main'),      // 5 搜索框
    zr(249, 144, 124, 232, 'main'),    // 6 卡片行1列1
    zr(249, 392, 124, 232, 'main'),    // 7 卡片行2列1
  ];
  /* 关怀钮按上回侧栏（设置），不斜跳卡片 */
  assert.strictEqual(F.pickNext(els, 4, 'up'), 3);
  /* 设置按下到关怀钮（同列纵贯），不跳卡片 */
  assert.strictEqual(F.pickNext(els, 3, 'down'), 4);
  /* 卡片顶行按上回搜索框，不斜跳收藏 */
  assert.strictEqual(F.pickNext(els, 6, 'up'), 5);
  /* 搜索框按下进卡片，不落 logo/导航 */
  assert.strictEqual(F.pickNext(els, 5, 'down'), 6);
  /* 左右跨列不受罚：关怀钮按右进卡片行2，卡片按左回侧栏 */
  assert.strictEqual(F.pickNext(els, 4, 'right'), 7);
  assert.strictEqual(F.pickNext(els, 7, 'left'), 4);
  assert.strictEqual(F.pickNext(els, 0, 'right'), 5); // logo 按右到搜索框
});

check('pickNearest 兜底', () => {
  assert.strictEqual(F.pickNearest(grid, { x: 350, y: 175 }), 0);
  assert.strictEqual(F.pickNearest(grid, { x: 590, y: 515 }), 8);
});

check('扫码 poll 退避：异常状态不紧循环、失败露重新生成', () => {
  /* done/expired 立即处理 */
  assert.strictEqual(F.qrPollDecision({ state: 'done', text: '片名' }, 0, 10).action, 'done');
  assert.strictEqual(F.qrPollDecision({ state: 'expired' }, 0, 10).action, 'expired');
  assert.strictEqual(F.qrPollDecision({ state: 'closed' }, 0, 10).action, 'expired');
  /* waiting 真长轮询住（>=1s）立即续 poll；瞬间返回补足 1s */
  let d = F.qrPollDecision({ state: 'waiting' }, 0, 20000);
  assert.strictEqual(d.action, 'retry');
  assert.strictEqual(d.delayMs, 0);
  assert.strictEqual(d.abnormal, false);
  d = F.qrPollDecision({ state: 'waiting' }, 0, 120);
  assert.strictEqual(d.delayMs, 880);
  /* 异常状态（未知 state / done 无文本 / 空响应）退避 1s */
  for (const bad of [{ state: 'weird' }, { state: 'done' }, {}, null]) {
    d = F.qrPollDecision(bad, 0, 10);
    assert.strictEqual(d.action, 'retry');
    assert.strictEqual(d.abnormal, true);
    assert.strictEqual(d.delayMs, 1000);
  }
  /* 连续异常达上限转 fail（DOM 层露重新生成按钮） */
  assert.strictEqual(F.qrPollDecision({ state: 'weird' }, 5, 10).action, 'fail');
  /* 请求失败同样 1s 退避、达上限 fail */
  assert.deepStrictEqual(F.qrPollFailureDecision(0), { action: 'retry', delayMs: 1000 });
  assert.strictEqual(F.qrPollFailureDecision(5).action, 'fail');
});

console.log('\n' + passed + ' 组全过');
