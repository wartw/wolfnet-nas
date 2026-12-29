// The live monitor on the desktop as a widget: drag it anywhere, pull its
// corner, or fold it down to the numbers. This browser remembers it per user.
import { h } from './core.js';

const PAD = 28, COL = 118, ROW = 120, IW = 104, IH = 100; // the grid of .home.placed in app.css
const EDGE = 8, STEP = 20, MINI = 340, LEAST = 260, WIDE = 900;
const phone = () => matchMedia('(max-width:720px)').matches;
const fit = (v, lo, hi) => Math.max(lo, Math.min(v, hi));

function sign(d) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg'), p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('class', 'i'); s.setAttribute('aria-hidden', 'true');
  p.setAttribute('d', d); s.append(p);
  return s;
}
const FOLD = 'M5 12h14', UNFOLD = 'M5 5h14v14H5z';

export function dock(card, home, user) {
  const key = 'nas-live:' + user, s = load(key);
  const tool = (cls, label, d, more) => h('button', { type: 'button', class: cls, title: label, 'aria-label': label, ...more }, sign(d));
  const grip = tool('dock-move', '移動：拖動，或按方向鍵', 'M12 3v18M3 12h18M9 6l3-3 3 3M9 18l3 3 3-3M6 9l-3 3 3 3M18 9l3 3-3 3', { onkeydown: e => arrow(e, (dx, dy) => { const f = now(); moveTo(f.x + dx, f.y + dy); }) });
  const reset = tool('dock-reset', '回到預設位置和大小', 'M5 5v5h5M5.500 10a7.500 7.500 0 1 1-.6 4.500', { onclick: () => { for (const k of Object.keys(s)) delete s[k]; layout(); save(); grip.focus(); } });
  const fold = tool('dock-fold', '縮小', FOLD, { onclick: () => { s.mini = !s.mini; layout(); save(); } });
  const corner = tool('dock-size', '調整大小：拖動，或按方向鍵', 'M20 9L9 20M20 15l-5 5', { onkeydown: e => arrow(e, (dx, dy) => { const f = now(); sizeTo(f, f.w + dx, f.h + dy); }) });
  const box = h('div', { class: 'dock' }, card, h('div', { class: 'dock-tools' }, grip, reset, fold), corner);
  let moved = false, busy = false;

  const now = () => ({ x: box.offsetLeft, y: box.offsetTop, w: box.offsetWidth, h: box.offsetHeight });
  const save = () => { try { localStorage.setItem(key, JSON.stringify(s)); } catch { /* private mode: only until the page closes */ } };

  // What is remembered stays as it was when a smaller screen needs it elsewhere,
  // so the widget goes back once there is room again.
  function layout() { own = true; try { place(); } finally { own = false; } }
  function place() {
    const cw = home.clientWidth, ch = home.clientHeight;
    if (!cw) return;
    const small = phone(), free = !small && s.x !== undefined, mini = !!s.mini, sized = free && !mini && s.h !== undefined;
    const w = small ? 0 : mini ? MINI : fit(s.w ?? WIDE, LEAST, cw - 2 * (s.w === undefined ? PAD : EDGE));
    const two = !small && !mini && w < 660;
    for (const [c, on] of Object.entries({ free, mini, two, slim: two && w < 380 })) box.classList.toggle(c, on);
    home.classList.toggle('placed', free);
    reset.hidden = !free;
    fold.replaceChildren(sign(mini ? UNFOLD : FOLD));
    fold.title = mini ? '展開' : '縮小'; fold.setAttribute('aria-label', fold.title);
    box.classList.remove('sized');
    Object.assign(box.style, { width: w ? w + 'px' : '', height: '', left: '', top: '' });
    card.limit(mini ? 2 + (card.count() === 3) : 0);
    if (sized) {
      const need = n => { card.limit(n); return box.offsetHeight - (two ? 2 : 1) * 18; }; // curves may shrink from 46 to 28 pixels
      // As many rows of storage as fit into the height that was chosen, at least one.
      let few = 1, most = Math.max(1, card.count());
      const h1 = Math.min(s.h, ch - 2 * EDGE);
      while (few < most) { const n = Math.ceil((few + most) / 2); if (need(n) <= h1) few = n; else most = n - 1; }
      const least = need(few);
      box.classList.add('sized');
      box.style.height = Math.max(least, Math.min(s.h, ch - 2 * EDGE)) + 'px';
    }
    if (free) {
      box.style.left = fit(s.x, EDGE, Math.max(EDGE, cw - box.offsetWidth - EDGE)) + 'px';
      box.style.top = fit(s.y, EDGE, Math.max(EDGE, home.scrollTop + ch - box.offsetHeight - EDGE)) + 'px';
    }
    icons(free, cw);
  }
  // The icons make way: each takes the next cell that the widget leaves free.
  function icons(free, cw) {
    const f = now(), cols = Math.max(1, Math.floor((cw - 2 * PAD + COL - IW) / COL));
    let n = 0;
    for (const i of home.querySelectorAll('.launch')) {
      if (!free) { i.style.gridArea = ''; continue; }
      for (; ; n++) {
        const x = PAD + n % cols * COL, y = PAD + Math.floor(n / cols) * ROW;
        if (x + IW <= f.x || x >= f.x + f.w || y + IH <= f.y || y >= f.y + f.h) break;
      }
      i.style.gridArea = (Math.floor(n / cols) + 1) + ' / ' + (n % cols + 1);
      n++;
    }
  }
  function moveTo(x, y) {
    s.x = x; s.y = y;
    layout();
    s.x = box.offsetLeft; s.y = box.offsetTop;
  }
  function sizeTo(f, w, hh) {
    s.x = f.x; s.y = f.y;
    s.w = fit(w, LEAST, Math.max(LEAST, home.clientWidth - EDGE - f.x));
    s.h = Math.min(hh, home.scrollTop + home.clientHeight - EDGE - f.y);
    layout();
    s.h = box.offsetHeight;
  }
  function arrow(e, go) {
    const d = { ArrowLeft: [-STEP, 0], ArrowRight: [STEP, 0], ArrowUp: [0, -STEP], ArrowDown: [0, STEP] }[e.key];
    if (!d || phone()) return;
    e.preventDefault();
    go(...d);
    save();
  }
  // A press becomes a drag after five pixels; until then it is still a click.
  function track(el, skip, go) {
    el.addEventListener('pointerdown', e => {
      if (busy) return;
      moved = false;
      if (e.button || phone() || skip && e.target.closest(skip)) return;
      const f = now(), mine = fn => m => { if (m.pointerId === e.pointerId) fn(m); };
      const mv = mine(m => {
        const dx = m.clientX - e.clientX, dy = m.clientY - e.clientY;
        if (!moved) {
          if (Math.hypot(dx, dy) < 5) return;
          moved = true; box.classList.add('busy');
          el.setPointerCapture(e.pointerId); // also over windows and frames
        }
        go(f, dx, dy);
      });
      const end = mine(() => {
        busy = false; box.classList.remove('busy');
        removeEventListener('pointermove', mv); removeEventListener('pointerup', end); removeEventListener('pointercancel', end);
        if (moved) save();
      });
      busy = true;
      addEventListener('pointermove', mv); addEventListener('pointerup', end); addEventListener('pointercancel', end);
    });
  }
  track(corner, '', (f, dx, dy) => sizeTo(f, f.w + dx, f.h + dy));
  track(box, '.dock-size,.dock-reset,.dock-fold', (f, dx, dy) => moveTo(f.x + dx, f.y + dy));
  // The click that ends a drag must not open the monitor. A key press has detail 0.
  box.addEventListener('click', e => { if (moved && e.detail) { e.stopPropagation(); e.preventDefault(); } moved = false; }, true);
  new ResizeObserver(layout).observe(home);
  let own = false; // the layout itself asks for other rows
  card.addEventListener('rows', () => { if (!own) layout(); });
  home.addEventListener('sorted', layout);
  return box;
}

function load(key) {
  try {
    const o = JSON.parse(localStorage.getItem(key)) || {}, s = {};
    if (Number.isFinite(o.x) && Number.isFinite(o.y)) {
      s.x = o.x; s.y = o.y;
      if (Number.isFinite(o.w) && Number.isFinite(o.h)) { s.w = o.w; s.h = o.h; }
    }
    if (o.mini === true) s.mini = true;
    return s;
  } catch { return {}; }
}
