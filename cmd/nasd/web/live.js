// The live monitor: processor, memory and network, and a row for each volume.
// It stands on the home page as a widget and in the window of the monitor.
import { h, bytes } from './core.js';
import { curve, hear } from './feed.js';

const ROWS = 3; // storage in the widget before its owner makes it larger
const HEALTH = { degraded: ['已降級', 'bad'], failed: ['無法使用', 'bad'], rebuilding: ['重建中', 'warn'], changing: ['變更中', 'warn'] };

// Which units to show when there is room for n: those in trouble, then the
// busiest. One that is shown keeps its place until another is clearly busier,
// and all of them stay in the order of the list.
export function choose(units, n, busy, shown) {
  if (units.length <= n) return units;
  const worth = u => u.h === 'failed' || u.h === 'degraded' ? Infinity : (busy.get(u.id) || 0) * (shown.has(u.id) ? 2 : 1) + (shown.has(u.id) ? 2e5 : 0);
  const best = new Set(units.map((u, i) => [worth(u), i, u]).sort((a, b) => a[0] === b[0] ? a[1] - b[1] : b[0] - a[0]).slice(0, n).map(x => x[2]));
  return units.filter(u => best.has(u));
}

// inWidget: the box around it opens the monitor, and says how many rows fit.
export function liveCard(inWidget) {
  const say = (name, get, o) => ({ name, val: h('b', { class: 'num' }), sub: h('span', { class: 'small dim num' }), cv: curve(get, o) });
  const cpu = say('處理器', [s => s.cpu], { top: 100 }), ram = say('記憶體', [s => s.mem / s.of * 100, s => s.swapOf > 0 ? s.swap / s.swapOf * 100 : null], { top: 100 }), net = say('網路', [s => s.rx, s => s.tx]);
  const state = h('span', { class: 'small dim' }, '連線中…');
  const disks = h('span', { class: 'live-disks' }), more = h('span', { class: 'live-more small dim num' });
  const el = h('div', { class: inWidget ? 'live' : 'live in-win' },
    h('span', { class: 'live-top' }, h('b', {}, '系統監控'), state),
    [cpu, ram, net].map(p => h('span', { class: 'live-p' }, h('span', { class: 'live-n' }, h('span', { class: 'small dim' }, p.name), p.val), p.cv, p.sub)), disks);

  // ---- storage: a row for each volume, the system disk and every other disk
  const rows = new Map(), busy = new Map();
  let units = [], shown = new Set(), limit = inWidget ? 0 : Infinity, chosen = 0, sign = '';
  function row(u) {
    const io = (cls, name) => { const b = h('span', { class: 'num' }); return [h('span', { class: 'live-io small' }, h('span', { class: 'key' + cls }), h('span', { class: 'dim' }, name + ' '), b), b]; };
    const [rd, r] = io('', '讀取'), [wr, w] = io(' b', '寫入');
    const p = { name: h('b', {}, u.n), tag: h('span', { class: 'tag' }), cv: curve([s => s.by.get(u.id)?.r, s => s.by.get(u.id)?.w], { least: 1e6 }), r, w, sum: h('b', { class: 'live-sum num' }), bar: h('i'), use: h('span', { class: 'small dim num' }) };
    p.meter = h('span', { class: 'meter' }, p.bar);
    p.el = h('span', { class: 'live-d' }, h('span', { class: 'live-dn' }, p.name, p.tag), p.cv, rd, wr, p.sum, h('span', { class: 'live-use' }, p.meter, p.use));
    return p;
  }
  // limit 0 is the usual number; one more row takes no more room than the line that says so.
  const room = () => limit || (units.length === ROWS + 1 ? ROWS + 1 : ROWS);
  function arrange() {
    const now = choose(units, room(), busy, shown), key = now.map(u => u.id).join('|') + '/' + (units.length - now.length);
    chosen = performance.now();
    if (key === sign) return;
    sign = key;
    shown = new Set(now.map(u => u.id));
    for (const id of rows.keys()) if (!shown.has(id)) rows.delete(id);
    disks.replaceChildren(...now.map(u => { if (!rows.has(u.id)) rows.set(u.id, row(u)); return rows.get(u.id).el; }));
    if (!units.length) disks.append(h('span', { class: 'live-more small dim' }, '沒有硬碟'));
    if (units.length > now.length) disks.append(more);
    fill();
  }
  function fill() {
    let left = 0, rest = 0;
    for (const u of units) {
      const p = rows.get(u.id);
      if (!p) { left++; rest += u.r + u.w; continue; }
      const off = u.h === 'failed', [t, c] = HEALTH[u.h] || ['', ''];
      p.name.textContent = u.n;
      p.tag.textContent = t; p.tag.className = 'tag ' + c; p.tag.hidden = !t;
      p.r.textContent = off ? '－' : bytes(u.r) + '/s';
      p.w.textContent = off ? '－' : bytes(u.w) + '/s';
      p.sum.textContent = off ? '無法使用' : bytes(u.r + u.w) + '/s';
      const pc = u.s > 0 && u.u >= 0 ? u.u / u.s * 100 : -1;
      p.meter.hidden = pc < 0; p.meter.className = 'meter' + (pc > 95 ? ' bad' : pc > 85 ? ' warn' : '');
      p.bar.style.width = Math.max(0, Math.min(100, pc)) + '%';
      p.use.textContent = pc >= 0 ? bytes(u.u) + '／' + bytes(u.s) : u.s > 0 ? '共 ' + bytes(u.s) : '';
    }
    more.replaceChildren(h('b', {}, '還有 ' + left + ' 個'), h('span', { class: 'live-rest' }, '，合計 ' + bytes(rest) + '/s，按下看全部'));
  }
  el.limit = n => { if (n !== limit) { limit = n; arrange(); } };

  hear(el, s => {
    if (!s) { state.textContent = '重新連線中…'; return; }
    state.textContent = '即時';
    cpu.val.textContent = s.cpu.toFixed(1) + '%';
    cpu.sub.textContent = s.temp ? '溫度 ' + s.temp + '°C' : '\u00a0';
    ram.val.textContent = (s.mem / s.of * 100).toFixed(1) + '%';
    ram.sub.replaceChildren(h('span', {}, bytes(s.mem) + '／' + bytes(s.of)), h('span', {}, s.swapOf > 0 && h('span', { class: 'key b' }), 'SWAP ' + (s.swapOf > 0 ? bytes(s.swap) + '／' + bytes(s.swapOf) : '未啟用')));
    net.val.textContent = bytes(s.rx + s.tx) + '/s';
    net.sub.textContent = '下載 ' + bytes(s.rx) + '/s　上傳 ' + bytes(s.tx) + '/s';
    const same = s.units.length === units.length && s.units.every((u, i) => u.id === units[i].id && u.h === units[i].h);
    units = s.units;
    for (const u of units) busy.set(u.id, (busy.get(u.id) ?? 0) * .975 + (u.r + u.w) * .025); // over about ten seconds
    if (!same) for (const id of busy.keys()) if (!s.by.has(id)) busy.delete(id);
    if (!same || !sign || performance.now() - chosen > 5000) arrange();
    fill();
  });
  return el;
}
