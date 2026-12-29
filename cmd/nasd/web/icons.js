// The icons on the desktop in the order each person wants: drag one with the
// mouse, hold and drag it on a touch screen, or press Shift and an arrow key.
// The others make way at once. The NAS remembers the order with the account.
import { h } from './core.js';

const HOLD = 400, EDGE = 44;

// Icons that were never sorted, such as those of a new version, come last.
export function arrange(list, saved) {
  const at = a => { const i = saved.indexOf(a.id); return i < 0 ? saved.length : i; };
  return [...list].sort((a, b) => at(a) - at(b));
}
// Icons that this person cannot see at the moment keep their place.
export function merge(saved, shown) {
  const next = [...shown];
  return saved.map(id => shown.includes(id) ? next.shift() : id).concat(next);
}

export function sortable(home, changed) {
  const all = () => [...home.querySelectorAll('.launch')], ids = () => all().map(e => e.dataset.id);
  const calm = matchMedia('(prefers-reduced-motion:reduce)');
  const said = h('span', { class: 'said', 'aria-live': 'polite' });
  let press = null, skip = false;
  home.append(said);

  // Changes the order; every icon slides from its old place to the new one.
  function shift(change, but) {
    const was = new Map(all().map(e => [e, [e.offsetLeft, e.offsetTop]]));
    change();
    home.dispatchEvent(new Event('sorted')); // the widget gives out the places again
    if (calm.matches) return;
    for (const [e, [x, y]] of was) {
      const dx = x - e.offsetLeft, dy = y - e.offsetTop;
      if (e !== but && (dx || dy)) e.animate?.([{ transform: `translate(${dx}px,${dy}px)` }, { transform: 'none' }], { duration: 160, easing: 'ease-out' });
    }
  }
  const put = (e, to) => { const a = all(); a.indexOf(e) < a.indexOf(to) ? to.after(e) : to.before(e); };
  const order = list => { for (const e of list) said.before(e); };

  // ---- dragging ----
  function lift() {
    const p = press;
    clearTimeout(p.timer);
    p.on = skip = true;
    p.before = all();
    p.el.classList.add('held'); home.classList.add('sorting');
    try { home.setPointerCapture(p.id); } catch { /* the finger is already gone */ }
    follow();
    const roll = () => {
      if (press !== p) return;
      if (!home.isConnected) return end(false);
      const r = home.getBoundingClientRect(), was = home.scrollTop;
      if (p.y < r.top + EDGE) home.scrollTop -= 8; else if (p.y > r.bottom - EDGE) home.scrollTop += 8;
      if (home.scrollTop !== was) follow();
      requestAnimationFrame(roll);
    };
    requestAnimationFrame(roll);
  }
  // Keeps the icon under the pointer and gives it the place there.
  function follow() {
    const { el, x, y, dx, dy } = press, r = home.getBoundingClientRect();
    const left = x - r.left + home.scrollLeft - dx, top = y - r.top + home.scrollTop - dy;
    // The row counts first, so the empty space after the last icon is the end.
    let near = el, best = [Math.abs(el.offsetTop - top), Math.abs(el.offsetLeft - left)];
    for (const e of all()) {
      const d = [Math.abs(e.offsetTop - top), Math.abs(e.offsetLeft - left)];
      if (d[0] < best[0] || d[0] === best[0] && d[1] < best[1]) { best = d; near = e; }
    }
    if (near !== el) shift(() => put(el, near), el);
    el.style.transform = `translate(${left - el.offsetLeft}px,${top - el.offsetTop}px)`;
  }
  function end(keep) {
    const p = press;
    if (!p) return;
    press = null;
    clearTimeout(p.timer);
    for (const [t, f] of on) removeEventListener(t, f, true);
    if (!p.on) return;
    const from = p.el.style.transform;
    home.classList.remove('sorting'); p.el.classList.remove('held');
    p.el.style.transform = '';
    if (!keep) shift(() => order(p.before));
    else if (!calm.matches) p.el.animate?.([{ transform: from }, { transform: 'none' }], { duration: 120, easing: 'ease-out' });
    if (keep && p.before.some((e, i) => e !== all()[i])) changed(ids());
  }
  const mine = f => e => { if (press && e.pointerId === press.id) f(e); };
  const on = Object.entries({
    pointermove: mine(e => {
      if (!press.touch && !e.buttons) return end(press.on); // the button went up outside the page
      press.x = e.clientX; press.y = e.clientY;
      if (press.on) return follow();
      if (Math.hypot(press.x - press.x0, press.y - press.y0) < (press.touch ? 10 : 5)) return;
      if (press.touch) end(false); else lift(); // a finger that moves at once scrolls
    }),
    pointerup: mine(() => end(true)),
    pointercancel: mine(() => end(false)),
    keydown: e => { if (e.key === 'Escape' && press.on) { e.preventDefault(); e.stopPropagation(); end(false); } },
  });
  home.addEventListener('pointerdown', e => {
    if (press) return;
    skip = false;
    const el = e.target.closest('.launch');
    if (!el || e.button) return;
    const r = home.getBoundingClientRect(), touch = e.pointerType !== 'mouse';
    press = { el, touch, id: e.pointerId, x: e.clientX, y: e.clientY, x0: e.clientX, y0: e.clientY, dx: e.clientX - r.left + home.scrollLeft - el.offsetLeft, dy: e.clientY - r.top + home.scrollTop - el.offsetTop };
    if (touch) press.timer = setTimeout(lift, HOLD);
    for (const [t, f] of on) addEventListener(t, f, true);
  });
  // Once an icon is lifted the finger moves it and no longer the page.
  home.addEventListener('touchmove', e => { if (press?.on && e.cancelable) e.preventDefault(); }, { passive: false });
  home.addEventListener('contextmenu', e => { if (press?.touch) e.preventDefault(); });
  // The click that ends a drag must not open the app. A key press has detail 0.
  home.addEventListener('click', e => { if (skip && e.detail) { e.stopPropagation(); e.preventDefault(); } skip = false; }, true);

  // ---- keyboard ----
  home.addEventListener('keydown', e => {
    const el = e.target.closest('.launch'), way = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (!el || !way || !e.shiftKey || e.ctrlKey || e.altKey || e.metaKey || press) return;
    e.preventDefault();
    const a = all(), i = a.indexOf(el);
    const to = way[0] ? a[i + way[0]] : a.map(b => [b, (b.offsetTop - el.offsetTop) * way[1], Math.abs(b.offsetLeft - el.offsetLeft)]).filter(b => b[1] > 0).sort((b, c) => b[1] - c[1] || b[2] - c[2])[0]?.[0];
    if (!to) return;
    shift(() => put(el, to));
    el.focus();
    said.textContent = `${el.textContent}，第 ${all().indexOf(el) + 1} 個，共 ${a.length} 個`;
    changed(ids());
  });

  return list => shift(() => order(list.map(id => all().find(e => e.dataset.id === id)).filter(Boolean)));
}

// Sends one order after the other, and of several waiting ones only the last.
export function sender(send, failed) {
  let next = null, busy = false;
  return async v => {
    next = v;
    if (busy) return;
    busy = true;
    while (next) { const x = next; next = null; try { await send(x); } catch (e) { if (!next) failed(e); } }
    busy = false;
  };
}
