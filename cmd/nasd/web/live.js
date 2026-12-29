// The live monitor on the home page. The NAS sends new numbers four times a
// second; the curves move with every frame of the screen in between.
import { h, bytes } from './core.js';

const SPAN = 60000, LAG = 350; // what a curve shows, and how far it runs behind

// ---- the numbers: one connection for as long as el is on the page and seen.
// on.line gets each line of /api/live, with x: when it happened by the clock of
// this page. on.reset: what came before does not go on. Returns how to stop.
export function feed(el, on) {
  let skew = null, ctl = null, wait = 1000, timer = 0;
  async function listen() {
    if (ctl || !el.isConnected || document.hidden) return;
    const c = ctl = new AbortController();
    try {
      const r = await fetch('/api/live', { headers: { 'X-NAS': '1' }, signal: c.signal });
      if (!r.ok) { if (r.status === 401) document.dispatchEvent(new Event('signed-out')); if (r.status === 401 || r.status === 403) wait = 0; throw new Error(); }
      const rd = r.body.getReader(), dec = new TextDecoder();
      for (let rest = ''; ;) {
        const { done, value } = await rd.read();
        if (done) break;
        const l = (rest + dec.decode(value, { stream: true })).split('\n');
        rest = l.pop();
        l.forEach(x => x && line(JSON.parse(x)));
        wait = 1000;
      }
    } catch { /* below */ }
    if (ctl === c) ctl = null;
    if (!el.isConnected || document.hidden || !wait) return;
    on.state('重新連線中…');
    clearTimeout(timer);
    timer = setTimeout(listen, wait);
    wait = Math.min(wait * 2, 15000);
  }
  function line(s) {
    const off = performance.now() - s.t;
    // The clocks differ; the quickest line tells by how much.
    if (skew === null || off < skew || off - skew > 3000) { if (skew !== null && off - skew > 3000) on.reset(); skew = off; }
    s.x = s.t + skew;
    on.line(s);
  }
  function seen() { if (document.hidden) { ctl?.abort(); ctl = null; } else { skew = null; on.reset(); listen(); } }
  document.addEventListener('visibilitychange', seen);
  requestAnimationFrame(listen);
  return () => { ctl?.abort(); document.removeEventListener('visibilitychange', seen); };
}
// keep adds a line and forgets what no curve shows any more.
export function keep(data, s) {
  data.push(s);
  while (data.length > 2 && data[1].x < s.x - SPAN - 2000) data.shift();
}
// curve draws one line for each get: what it says for a line of data, up to top.
export function curve(cv, data, css, now, top, ...get) {
  const w = cv.clientWidth, hh = cv.clientHeight, q = devicePixelRatio || 1;
  if (!w) return;
  if (cv.width !== Math.round(w * q) || cv.height !== Math.round(hh * q)) { cv.width = Math.round(w * q); cv.height = Math.round(hh * q); }
  const g = cv.getContext('2d');
  g.setTransform(q, 0, 0, q, 0, 0);
  g.clearRect(0, 0, w, hh);
  get.forEach((f, n) => {
    const pt = [];
    for (let i = 0; i < data.length; i++) {
      const a = data[i], b = data[i - 1];
      let x = a.x, v = f(a);
      if (x > now) { if (!b || b.x > now) break; v = f(b) + (v - f(b)) * (now - b.x) / (x - b.x); x = now; }
      pt.push([w - (now - x) / SPAN * w, hh - 2 - Math.min(1, v / top) * (hh - 4)]);
      if (x === now) break;
    }
    if (pt.length < 2) return;
    g.beginPath();
    pt.forEach(([x, y], i) => i ? g.lineTo(x, y) : g.moveTo(x, y));
    g.strokeStyle = css[n]; g.lineWidth = 1.8; g.lineJoin = 'round'; g.stroke();
    g.lineTo(pt[pt.length - 1][0], hh); g.lineTo(pt[0][0], hh); g.closePath();
    g.globalAlpha = .13; g.fillStyle = css[n]; g.fill(); g.globalAlpha = 1;
  });
}

// ---- storage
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

export function liveCard(onopen) {
  const say = name => ({ name, val: h('b', { class: 'num' }), sub: h('span', { class: 'small dim num' }), cv: h('canvas', { 'aria-hidden': 'true' }) });
  const cpu = say('處理器'), ram = say('記憶體'), net = say('網路');
  const state = h('span', { class: 'small dim' }, '連線中…');
  const disks = h('span', { class: 'live-disks' }), more = h('span', { class: 'live-more small dim num' });
  const el = h(onopen ? 'button' : 'div', onopen ? { class: 'live', 'aria-label': '系統監控，按下開啟詳細資料', onclick: onopen } : { class: 'live in-win' },
    h('span', { class: 'live-top' }, h('b', {}, '系統監控'), state),
    [cpu, ram, net].map(p => h('span', { class: 'live-p' }, h('span', { class: 'live-n' }, h('span', { class: 'small dim' }, p.name), p.val), p.cv, p.sub)), disks);

  // ---- storage: a row for each volume, the system disk and every other disk
  const rows = new Map(), busy = new Map();
  let units = [], shown = new Set(), limit = onopen ? 0 : Infinity, chosen = 0, sign = '', lines = 0;
  function row(u) {
    const io = (cls, name) => { const b = h('span', { class: 'num' }); return [h('span', { class: 'live-io small' }, h('span', { class: 'key' + cls }), h('span', { class: 'dim' }, name + ' '), b), b]; };
    const [rd, r] = io('', '讀取'), [wr, w] = io(' b', '寫入');
    const p = { name: h('b', {}, u.n), tag: h('span', { class: 'tag' }), cv: h('canvas', { 'aria-hidden': 'true' }), r, w, sum: h('b', { class: 'live-sum num' }), bar: h('i'), use: h('span', { class: 'small dim num' }), top: 1e6 };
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
    if (lines !== (lines = disks.children.length)) el.dispatchEvent(new Event('rows'));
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
  // For the widget: how many rows there are, and room for only so many.
  el.count = () => units.length;
  el.limit = n => { if (n !== limit) { limit = n; arrange(); } };

  const data = [];
  function add(s) {
    s.by = new Map((s.units ||= []).map(u => [u.id, u]));
    keep(data, s);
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
  }
  let top = 1e5;
  function frame() {
    if (!el.isConnected) { stop(); return; }
    requestAnimationFrame(frame);
    if (!data.length) return;
    const now = performance.now() - LAG, st = getComputedStyle(el), css = [st.getPropertyValue('--acc').trim(), '#c77700'];
    const glide = (at, f, least) => at + (Math.max(least, ...data.map(f)) * 1.15 - at) * .12; // the scale glides too
    top = glide(top, s => Math.max(s.rx, s.tx), 1e5);
    curve(cpu.cv, data, css, now, 100, s => s.cpu);
    curve(ram.cv, data, css, now, 100, s => s.mem / s.of * 100, ...(data.at(-1).swapOf > 0 ? [s => s.swapOf > 0 ? s.swap / s.swapOf * 100 : 0] : []));
    curve(net.cv, data, css, now, top, s => s.rx, s => s.tx);
    for (const [id, p] of rows) {
      const r = s => s.by.get(id)?.r ?? 0, w = s => s.by.get(id)?.w ?? 0;
      p.top = glide(p.top, s => Math.max(r(s), w(s)), 1e6);
      curve(p.cv, data, css, now, p.top, r, w);
    }
  }
  const stop = feed(el, { line: add, state: t => { state.textContent = t; }, reset: () => { data.length = 0; } });
  requestAnimationFrame(frame);
  return el;
}
