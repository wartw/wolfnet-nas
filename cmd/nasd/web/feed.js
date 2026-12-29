// The live numbers of the NAS, four times a second. Everything on the page
// that shows them listens to the same stream; it ends when nobody does.
import { h } from './core.js';

const SPAN = 60000, LAG = 350; // what a curve shows, and how far it runs behind
const heard = new Set(), curves = new Set();
let data = [], skew = null, ctl = null, wait = 1000, timer = 0, frames = false;

const wanted = () => [...heard].some(x => x.el.isConnected);
async function listen() {
  if (ctl || document.hidden || !wait || !wanted()) return;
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
      l.forEach(x => x && add(JSON.parse(x)));
      wait = 1000;
    }
  } catch { /* below */ }
  if (ctl === c) ctl = null;
  if (document.hidden || !wait || !wanted()) return;
  tell(null);
  clearTimeout(timer);
  timer = setTimeout(listen, wait);
  wait = Math.min(wait * 2, 15000);
}
function add(s) {
  const off = performance.now() - s.t;
  // The clocks differ; the quickest line tells by how much.
  if (skew === null || off < skew || off - skew > 3000) { if (skew !== null && off - skew > 3000) data = []; skew = off; }
  s.x = s.t + skew;
  s.by = new Map((s.units ||= []).map(u => [u.id, u]));
  data.push(s);
  while (data.length > 2 && data[1].x < s.x - SPAN - 2000) data.shift();
  tell(s);
}
function tell(s) {
  for (const x of heard) if (x.el.isConnected) { x.seen = true; x.fn(s); } else if (x.seen) heard.delete(x);
  if (!wanted()) { ctl?.abort(); ctl = null; data = []; skew = null; }
}
document.addEventListener('visibilitychange', () => { if (document.hidden) { ctl?.abort(); ctl = null; } else { data = []; skew = null; listen(); } });

// The volumes in one sample: name, bytes read and written each second.
export const volsOf = s => (s.units || []).filter(u => u.k === 'volume').map(u => ({ name: u.n, r: u.r, w: u.w }));
export const latest = () => data.at(-1);

// Calls fn with every sample for as long as el is on the page. While the line
// is down, it gets null.
export function hear(el, fn) {
  heard.add({ el, fn, seen: false });
  if (!wait) wait = 1000; // the rights may have changed since
  if (data.length) fn(data.at(-1));
  requestAnimationFrame(() => { listen(); if (!frames) { frames = true; frame(); } });
  return el;
}

// The last minute as a line for each getter. top: the value at the upper
// edge; without one the scale follows the numbers, and is at least "least".
export function curve(get, { top = 0, least = 1e5 } = {}) {
  const cv = h('canvas', { 'aria-hidden': 'true' });
  curves.add({ cv, get, top, least, at: 0, seen: false });
  return cv;
}
function frame() {
  for (const c of curves) if (c.cv.isConnected) { c.seen = true; draw(c); } else if (c.seen) curves.delete(c);
  if (!curves.size) { frames = false; return; }
  requestAnimationFrame(frame);
}
function draw(c) {
  const { cv, get } = c, w = cv.clientWidth, hh = cv.clientHeight, q = devicePixelRatio || 1, now = performance.now() - LAG;
  if (!w || !hh || !data.length) return;
  if (cv.width !== Math.round(w * q) || cv.height !== Math.round(hh * q)) { cv.width = Math.round(w * q); cv.height = Math.round(hh * q); }
  const want = c.top || Math.max(c.least, ...data.map(s => Math.max(...get.map(f => f(s) || 0)))) * 1.15;
  c.at = c.at ? c.at + (want - c.at) * .12 : want; // the scale glides too
  const g = cv.getContext('2d'), acc = getComputedStyle(cv).getPropertyValue('--acc').trim();
  g.setTransform(q, 0, 0, q, 0, 0);
  g.clearRect(0, 0, w, hh);
  get.forEach((f, n) => {
    if (f(data.at(-1)) == null) return; // there is no such thing here
    const pt = [];
    for (let i = 0; i < data.length; i++) {
      const a = data[i], b = data[i - 1];
      let x = a.x, v = f(a) || 0;
      if (x > now) { if (!b || b.x > now) break; const u = f(b) || 0; v = u + (v - u) * (now - b.x) / (x - b.x); x = now; }
      pt.push([w - (now - x) / SPAN * w, hh - 2 - Math.min(1, v / c.at) * (hh - 4)]);
      if (x === now) break;
    }
    if (pt.length < 2) return;
    g.beginPath();
    pt.forEach(([x, y], i) => i ? g.lineTo(x, y) : g.moveTo(x, y));
    g.strokeStyle = n ? '#c77700' : acc; g.lineWidth = 1.8; g.lineJoin = 'round'; g.stroke();
    g.lineTo(pt.at(-1)[0], hh); g.lineTo(pt[0][0], hh); g.closePath();
    g.globalAlpha = .13; g.fillStyle = g.strokeStyle; g.fill(); g.globalAlpha = 1;
  });
}
