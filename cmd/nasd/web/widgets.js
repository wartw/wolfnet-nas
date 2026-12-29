// Widgets on the home page: each has its own switch, a place on the grid of
// the icons and a size. All of them draw from one stream of numbers.
import { h, api, icon, bytes, menuAt } from './core.js';
import { hear, curve, volsOf } from './feed.js';
import { liveCard } from './live.js';
import { plan } from './views.js';

const PAD = 28, COL = 118, ROW = 120, GX = 14; // the grid of .home.placed in app.css
const phone = () => matchMedia('(max-width:720px)').matches;
const calm = matchMedia('(prefers-reduced-motion:reduce)');
const fit = (v, lo, hi) => Math.max(lo, Math.min(v, hi));
const rate = n => bytes(n) + '/s', pc = n => n.toFixed(0) + '%';

// ---- what they are made of ----
const live = (el, fn) => hear(el, s => { if (s) fn(s); });
const line = (name, val) => { const b = h('b', { class: 'num' }); return live(h('span', { class: 'w-line' }, h('span', { class: 'small dim' }, name), b), s => { b.textContent = val(s); }); };
const sub = fn => { const e = h('span', { class: 'small dim num w-sub' }); return live(e, s => { e.textContent = fn(s); }); };
const level = v => 'meter' + (v > 95 ? ' bad' : v > 85 ? ' warn' : '');
const bar = (name, val, p) => { const i = h('i'), m = h('div', { class: 'meter' }, i); return h('div', { class: 'w-bar' }, line(name, val), live(m, s => { const v = p(s); i.style.width = v + '%'; m.className = level(v); })); };
const cores = () => { const e = h('div', { class: 'w-cores' }); return live(e, s => { const l = s.cores || []; while (e.children.length < l.length) e.append(h('span', {}, h('i'))); l.forEach((c, i) => { e.children[i].firstChild.style.height = c + '%'; }); }); };
// What does not change by the second is asked for once a minute, once for all.
const kept = new Map();
function slow(path, draw) {
  const box = h('div', { class: 'w-slow' });
  let k = kept.get(path);
  if (!k) kept.set(path, k = { at: 0, d: null, ask: null });
  const show = () => box.replaceChildren(...[k.error ? h('span', { class: 'small dim' }, '讀不到資料') : k.d ? draw(k.d) : h('span', { class: 'small dim' }, '讀取中…')].flat(4).filter(Boolean));
  const look = async () => {
    if (Date.now() - k.at > 5000 && !k.ask) k.ask = api(path).then(d => { k.d = d; k.error = null; }, e => { k.error = e; }).finally(() => { k.at = Date.now(); k.ask = null; });
    if (k.ask) { await k.ask; show(); }
  };
  let seen = false;
  const go = () => { if (box.isConnected) { seen = true; if (!document.hidden) look(); } else if (seen) { clearInterval(t); document.removeEventListener('nas-changed', go); } };
  const t = setInterval(go, 60000);
  document.addEventListener('nas-changed', go);
  show(); requestAnimationFrame(go);
  return box;
}

// All in one: as many rows for the volumes as fit into the height.
const whole = (w, hh) => { const c = liveCard(true); c.limit(phone() ? 0 : Math.max(1, Math.floor((hh * ROW - 20 - 136) / (w > 5 ? 34 : 64)))); return c; };

// ---- what there is ----
const volKind = n => { const of = s => volsOf(s).find(v => v.name === n) || { r: 0, w: 0 }; return { id: 'vol:' + n, name: n + ' 讀寫', about: '這個儲存空間的即時讀寫速度', w: 2, h: 1, min: 2, max: [4, 3], open: 'monitor', need: 'monitor',
  body: (w, hh) => [line(n, s => rate(of(s).r + of(s).w)), curve([s => of(s).r, s => of(s).w], { least: 1e6 }), hh > 1 && sub(s => '讀取 ' + rate(of(s).r) + '　寫入 ' + rate(of(s).w))] }; };
const clock = t => { const d = new Date(t), n = new Date(), days = Math.round((new Date(n.getFullYear(), n.getMonth(), n.getDate()) - new Date(d.getFullYear(), d.getMonth(), d.getDate())) / 864e5); return days < 1 ? d.toLocaleTimeString('zh-TW', { hour: '2-digit', minute: '2-digit', hour12: false }) : days === 1 ? '昨天' : (d.getMonth() + 1) + '/' + d.getDate(); };
const day = t => { const d = new Date(t), c = clock(t); return c.includes(':') ? '今天 ' + c : c + ' ' + d.toLocaleTimeString('zh-TW', { hour: '2-digit', minute: '2-digit', hour12: false }); };
const fixed = [
  { id: 'live', name: '系統總覽', about: '處理器、記憶體、網路和每個儲存空間合在一起', w: 6, h: 2, min: 4, max: [8, 4], open: 'monitor', need: 'monitor', body: (w, hh) => hh > 1 ? whole(w, hh) : [h('div', { class: 'w-four' },
    [[() => line('處理器', s => pc(s.cpu)), [s => s.cpu], { top: 100 }, s => s.temp ? s.temp + '°C' : '\u00a0'], [() => line('記憶體', s => pc(s.mem / s.of * 100)), [s => s.mem / s.of * 100], { top: 100 }, s => bytes(s.mem) + '／' + bytes(s.of)], [() => line('網路', s => rate(s.rx + s.tx)), [s => s.rx, s => s.tx], {}, s => '下載 ' + rate(s.rx)], [() => line('硬碟', s => rate(s.r + s.w)), [s => s.r, s => s.w], { least: 1e6 }, s => '讀取 ' + rate(s.r)]]
      .map(([l, get, o, t]) => h('div', { class: 'w-part' }, l(), curve(get, o), hh > 1 && sub(t))))] },
  { id: 'cpu', name: '處理器', about: '使用率、溫度，放大後看每個核心', w: 2, h: 1, min: 2, max: [4, 3], open: 'monitor', need: 'monitor', body: (w, hh) => [line('處理器', s => pc(s.cpu)), curve([s => s.cpu], { top: 100 }), hh > 1 && cores(), hh > 1 && sub(s => [s.cores && s.cores.length + ' 個核心', s.temp && s.temp + '°C'].filter(Boolean).join('，'))] },
  { id: 'ram', name: '記憶體和 SWAP', about: '用了多少，放大後看變化', w: 2, h: 1, min: 2, max: [4, 3], open: 'monitor', need: 'monitor', body: (w, hh) => [bar('記憶體', s => bytes(s.mem) + '／' + bytes(s.of), s => s.mem / s.of * 100), bar('SWAP', s => s.swapOf ? bytes(s.swap) + '／' + bytes(s.swapOf) : '沒有', s => s.swapOf ? s.swap / s.swapOf * 100 : 0), hh > 1 && curve([s => s.mem / s.of * 100], { top: 100 })] },
  { id: 'net', name: '網路', about: '即時上傳和下載速度', w: 2, h: 1, min: 2, max: [4, 3], open: 'monitor', need: 'monitor', body: (w, hh) => [line('網路', s => rate(s.rx + s.tx)), curve([s => s.rx, s => s.tx]), hh > 1 && sub(s => '下載 ' + rate(s.rx) + '　上傳 ' + rate(s.tx))] },
  { id: 'space', name: '儲存空間容量', about: '每個儲存空間還剩多少', w: 2, h: 1, min: 2, max: [4, 2], open: 'storage', need: 'monitor', body: (w, hh) => slow('volumes', l => l.length ? l.slice(0, hh * 2).map(v => { const p = v.size ? v.used / v.size * 100 : 0; return h('div', { class: 'w-bar' }, h('span', { class: 'w-line' }, h('span', { class: 'small dim w-sub' }, v.name), h('b', { class: 'num' }, '剩 ' + bytes(v.avail))), h('div', { class: level(p) }, h('i', { style: 'width:' + p + '%' }))); }) : h('span', { class: 'small dim' }, '還沒有儲存空間')) },
  { id: 'backup', name: '備份狀態', about: '最近一次備份的結果和下一次的時間', w: 2, h: 1, min: 2, max: [4, 2], open: 'backup', need: 'admin', body: () => slow('tasks', l => {
    const b = l.filter(t => (t.type === 'backup' || t.type === 'sync') && t.enabled), last = t => new Date(t.lastRun).getFullYear() < 2000 ? 0 : +new Date(t.lastRun), ran = b.filter(last).sort((x, y) => last(y) - last(x)), bad = ran.find(t => !t.lastOK), t = bad || ran[0] || b[0];
    return [h('span', { class: 'w-line' }, h('span', { class: 'small dim' }, '備份'), t && h('span', { class: 'tag ' + (bad ? 'bad' : ran.length ? 'ok' : '') }, bad ? '失敗' : ran.length ? '成功' : '還沒執行')), t ? [h('b', { class: 'w-sub' }, (last(t) ? day(t.lastRun) + '，' : '') + t.name), h('span', { class: 'small dim w-sub' }, '時間：' + plan(t.schedule))] : h('span', { class: 'small dim' }, '還沒有備份到雲端或其他機器的工作')];
  }) },
  { id: 'events', name: '最近事件', about: '最新的通知和異常', w: 3, h: 2, min: 2, max: [4, 3], open: 'logs', need: 'monitor', body: (w, hh) => [h('span', { class: 'small dim' }, '最近事件'), slow('events', l => l.length ? h('ul', { class: 'w-list' }, [...l].sort((a, b) => new Date(b.t) - new Date(a.t)).slice(0, hh === 1 ? 2 : hh * 3 - 1).map(e => h('li', { title: e.msg, class: e.level === 'error' ? 'bad' : e.level === 'warn' ? 'warn' : '' }, h('span', { class: 'dim small num' }, clock(e.t)), h('span', {}, e.msg)))) : h('span', { class: 'small dim' }, '沒有事件'))] },
];

// The kinds that this person may see. A volume has its own, and one that is
// on the home page stays there while its volume is away.
export function kindsFor(me, vols) {
  const may = k => me.admin || k.need === 'monitor' && me.manage.includes('monitor'), on = (me.desk.widgets || []).filter(w => w.id.startsWith('vol:')).map(w => w.id.slice(4));
  const at = fixed.findIndex(k => k.id === 'space');
  return [...fixed.slice(0, at), ...[...new Set([...vols, ...on])].map(volKind), ...fixed.slice(at)].filter(may);
}
export const paint = (k, w, hh) => { const b = k.body(w, hh); return h('div', { class: 'w-body k-' + k.id.split(':')[0] + (Array.isArray(b) || !b.matches('.live') ? '' : ' whole') }, b); };

// The one widget of earlier versions, as this browser remembers it.
export function before(user) {
  const n = { id: 'live', x: 0, y: 0, w: 6, h: 2, p: 0 };
  try {
    const o = JSON.parse(localStorage.getItem('nas-live:' + user)) || {};
    if (Number.isFinite(o.x) && Number.isFinite(o.y)) {
      n.x = Math.max(0, Math.round((o.x - PAD) / COL)); n.y = Math.max(0, Math.round((o.y - PAD) / ROW));
      if (Number.isFinite(o.w)) n.w = fit(Math.round(o.w / COL), 4, 8);
      if (Number.isFinite(o.h)) n.h = fit(Math.round(o.h / ROW), 1, 4);
    }
    if (o.mini) { n.w = 4; n.h = 1; }
  } catch { /* nothing was kept */ }
  return n;
}

// ---- on the home page ----
const hit = (a, b) => a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;

// me.desk.widgets holds what is on the page; kinds() what there is.
export function board(home, { me, kinds, save, open, gallery }) {
  const els = new Map(), ghost = h('div', { class: 'ghost', hidden: true }), desk = me.desk;
  let busy = null, skip = false;
  home.append(ghost);
  const kind = id => kinds().find(k => k.id === id);
  const sorted = () => [...desk.widgets].sort((a, b) => a.p - b.p);
  const has = id => desk.widgets.some(w => w.id === id);
  const keep = () => save(desk.widgets.map(({ id, x, y, w, h: hh, p }) => ({ id, x, y, w, h: hh, p })));
  function add(id) {
    const k = kind(id), n = { id, x: 0, y: 0, w: k.w, h: k.h }, cols = Math.max(4, Math.floor(((home.clientWidth || innerWidth) - 2 * PAD + GX) / COL));
    sorted().forEach((w, i) => { w.p = i; });
    n.p = desk.widgets.length;
    while (desk.widgets.some(w => hit(w, n))) if (++n.x + n.w > cols) { n.x = 0; n.y++; }
    desk.widgets.push(n); keep(); glide(sync);
  }
  function drop(id) { desk.widgets = desk.widgets.filter(w => w.id !== id); keep(); glide(sync); }

  function sync() {
    for (const [id, x] of els) if (!has(id)) { x.el.remove(); els.delete(id); }
    for (const w of desk.widgets) {
      const k = kind(w.id);
      if (!k) continue;
      let x = els.get(w.id);
      if (!x) {
        const more = h('button', { class: 'wid-more', type: 'button', title: '選項', 'aria-label': k.name + '的選項', onclick: e => { e.stopPropagation(); const b = more.getBoundingClientRect(); menu(w.id, b.left, b.bottom + 4); } }, icon('dots'));
        const size = h('span', { class: 'wid-size', title: '拖動調整大小', 'aria-hidden': 'true' });
        const el = h('section', { class: 'wid', tabindex: 0, 'aria-label': k.name + '，按 Enter 開啟，方向鍵移動，加 Shift 調整大小' }, h('div', { class: 'wid-in' }), more, size);
        x = { el, seen: '' }; els.set(w.id, x); home.prepend(el);
        el.addEventListener('click', e => { if (skip && e.detail) { skip = false; return; } if (!e.target.closest('button')) open(k.open); });
        el.addEventListener('keydown', e => key(e, w.id, k));
        el.addEventListener('contextmenu', e => { e.preventDefault(); if (!busy) menu(w.id, e.clientX, e.clientY); });
        track(el, size, w.id, k);
      }
    }
  }
  // The one that was just moved keeps its cell, the others give way downwards.
  function layout() {
    const cw = home.clientWidth;
    if (!cw) return;
    const small = phone(), cols = Math.max(2, Math.floor((cw - 2 * PAD + GX) / COL)), put = [];
    home.classList.toggle('placed', !small);
    const list = small ? sorted() : [...desk.widgets].sort((a, b) => (busy?.id === b.id) - (busy?.id === a.id) || (b.at || 0) - (a.at || 0));
    list.forEach((w, i) => {
      const x = els.get(w.id), k = kind(w.id);
      if (!x) return;
      const s = small ? { w: w.w > 2 ? 4 : 2, h: w.h } : { ...w, w: Math.min(w.w, cols) };
      if (small) { x.el.style.gridArea = ''; x.el.style.gridColumn = 'span ' + s.w; x.el.style.height = (w.id !== 'live' ? s.h * 116 - 12 + 'px' : s.h > 1 ? '' : '176px'); x.el.style.order = i - 50; } else {
        s.x = Math.min(s.x, cols - s.w);
        while (put.some(o => hit(o, s))) s.y++;
        put.push(s);
        x.el.style.height = ''; x.el.style.order = '';
        x.el.style.gridArea = `${s.y + 1} / ${s.x + 1} / span ${s.h} / span ${s.w}`;
        x.cell = s;
      }
      const seen = s.w + 'x' + s.h;
      if (x.seen !== seen) { x.seen = seen; x.el.firstChild.replaceChildren(paint(k, s.w, s.h)); }
    });
    let n = 0;
    for (const i of home.querySelectorAll('.launch')) {
      if (small) { i.style.gridArea = ''; continue; }
      while (put.some(o => hit(o, { x: n % cols, y: Math.floor(n / cols), w: 1, h: 1 }))) n++;
      i.style.gridArea = `${Math.floor(n / cols) + 1} / ${n % cols + 1}`;
      n++;
    }
    return cols;
  }
  function glide(change, but) {
    const all = () => [...home.querySelectorAll('.launch,.wid')], was = new Map(all().map(e => [e, [e.offsetLeft, e.offsetTop]]));
    change(); layout();
    if (calm.matches) return;
    for (const [e, [x, y]] of was) { const dx = x - e.offsetLeft, dy = y - e.offsetTop; if (e !== but && (dx || dy)) e.animate?.([{ transform: `translate(${dx}px,${dy}px)` }, { transform: 'none' }], { duration: 160, easing: 'ease-out' }); }
  }
  // The one that was moved last comes first in the list, so that it keeps its
  // cell the next time the page opens. A small window changes nothing that is kept.
  const settle = w => { const c = els.get(w.id)?.cell; w.at = Date.now(); if (c && !phone()) { w.x = c.x; w.y = c.y; } desk.widgets = [w, ...desk.widgets.filter(o => o !== w)]; keep(); };
  const resize = (w, k, ww, hh) => { w.w = fit(ww, k.min, k.max[0]); w.h = fit(hh, 1, k.max[1]); w.at = Date.now(); };

  function menu(id, x, y) {
    const w = desk.widgets.find(v => v.id === id), k = kind(id), small = phone();
    const size = (label, ww, hh) => [label + (w.w === ww && w.h === hh ? '　✓' : ''), () => { glide(() => resize(w, k, ww, hh)); settle(w); }];
    const move = d => () => { const l = sorted(), i = l.indexOf(w); if (!l[i + d]) return; [l[i], l[i + d]] = [l[i + d], l[i]]; glide(() => l.forEach((v, n) => { v.p = n; })); keep(); };
    menuAt(x, y, [['開啟', () => open(k.open)], null, size('小', k.min, 1), size('中', Math.max(k.min, 3), Math.min(2, k.max[1])), size('大', k.max[0], k.max[1]), null, small && ['往前移', move(-1)], small && ['往後移', move(1)], null, ['所有小工具', gallery], ['從首頁移除', () => drop(id), 'bad']], k.name);
  }
  function key(e, id, k) {
    if (e.target !== e.currentTarget) return;
    const w = desk.widgets.find(v => v.id === id), d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (e.key === 'Enter') return open(k.open);
    if (!d || phone()) return;
    e.preventDefault();
    glide(() => { if (e.shiftKey) resize(w, k, w.w + d[0], w.h + d[1]); else { w.x = Math.max(0, w.x + d[0]); w.y = Math.max(0, w.y + d[1]); w.at = Date.now(); } });
    settle(w);
  }
  // A mouse drags at once, a finger after holding; held in place it asks for the menu.
  function track(el, size, id, k) {
    el.addEventListener('pointerdown', e => {
      if (busy || e.button || e.target.closest('button')) return;
      skip = false;
      const w = desk.widgets.find(v => v.id === id), touch = e.pointerType !== 'mouse', big = e.target === size, c = { ...els.get(id).cell }, x0 = el.offsetLeft, y0 = el.offsetTop;
      let on = false, timer = 0, dx = 0, dy = 0;
      const start = () => { clearTimeout(timer); on = skip = true; busy = { id }; el.classList.add('busy'); if (!phone()) { ghost.hidden = false; } try { el.setPointerCapture(e.pointerId); } catch { /* gone */ } go(); };
      const go = () => {
        if (phone()) return;
        const ox = x0 + dx, oy = y0 + dy;
        const nx = big ? c.x : Math.max(0, Math.round((ox - PAD) / COL)), ny = big ? c.y : Math.max(0, Math.round((oy - PAD) / ROW));
        const nw = big ? fit(Math.round(c.w + dx / COL), k.min, k.max[0]) : w.w, nh = big ? fit(Math.round(c.h + dy / ROW), 1, k.max[1]) : w.h;
        if (nx !== w.x || ny !== w.y || nw !== w.w || nh !== w.h) glide(() => Object.assign(w, { x: nx, y: ny, w: nw, h: nh }), el);
        ghost.style.gridArea = el.style.gridArea;
        if (!big) el.style.transform = `translate(${ox - el.offsetLeft}px,${oy - el.offsetTop}px)`;
      };
      const mine = f => m => { if (m.pointerId === e.pointerId) f(m); };
      const mv = mine(m => { dx = m.clientX - e.clientX; dy = m.clientY - e.clientY; if (on) return go(); if (Math.hypot(dx, dy) < (touch ? 10 : 5)) return; if (touch && !big) end(); else if (!phone()) start(); });
      const end = m => {
        clearTimeout(timer); removeEventListener('pointermove', mv); removeEventListener('pointerup', up); removeEventListener('pointercancel', up);
        if (!on) return;
        busy = null; w.at = Date.now(); ghost.hidden = true; el.classList.remove('busy'); el.style.transform = '';
        layout(); settle(w); layout();
        if (m?.type === 'pointerup' && touch && Math.hypot(dx, dy) < 10) menu(id, m.clientX, m.clientY);
      };
      const up = mine(end);
      if (touch && !big) timer = setTimeout(start, 400);
      addEventListener('pointermove', mv); addEventListener('pointerup', up); addEventListener('pointercancel', up);
    });
    el.addEventListener('touchmove', e => { if (busy?.id === id && e.cancelable) e.preventDefault(); }, { passive: false });
  }
  new ResizeObserver(layout).observe(home);
  home.addEventListener('sorted', layout);
  sync(); layout();
  return { sync: () => glide(sync), layout, has, add, drop };
}
