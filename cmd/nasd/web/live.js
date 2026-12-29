// The live monitor on the home page. The NAS sends new numbers four times a
// second; the curves move with every frame of the screen in between.
import { h, bytes } from './core.js';

const SPAN = 60000, LAG = 350; // what a curve shows, and how far it runs behind

export function liveCard(onopen) {
  const say = (name, cls) => ({ name, val: h('b', { class: 'num' }), sub: h('span', { class: 'small dim num' }), cv: h('canvas', { 'aria-hidden': 'true' }), cls });
  const cpu = say('處理器'), ram = say('記憶體'), net = say('網路'), disk = say('硬碟');
  const state = h('span', { class: 'small dim' }, '連線中…');
  const el = h(onopen ? 'button' : 'div', onopen ? { class: 'live', 'aria-label': '系統監控，按下開啟詳細資料', onclick: onopen } : { class: 'live in-win' },
    h('span', { class: 'live-top' }, h('b', {}, '系統監控'), state),
    [cpu, ram, net, disk].map(p => h('span', { class: 'live-p' }, h('span', { class: 'live-n' }, h('span', { class: 'small dim' }, p.name), p.val), p.cv, p.sub)));
  let data = [], skew = null, ctl = null, wait = 1000, timer = 0;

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
        l.forEach(x => x && add(JSON.parse(x)));
        wait = 1000;
      }
    } catch { /* below */ }
    if (ctl === c) ctl = null;
    if (!el.isConnected || document.hidden || !wait) return;
    state.textContent = '重新連線中…';
    clearTimeout(timer);
    timer = setTimeout(listen, wait);
    wait = Math.min(wait * 2, 15000);
  }
  function add(s) {
    const off = performance.now() - s.t;
    // The clocks differ; the quickest line tells by how much.
    if (skew === null || off < skew || off - skew > 3000) { if (skew !== null && off - skew > 3000) data = []; skew = off; }
    s.x = s.t + skew;
    data.push(s);
    while (data.length > 2 && data[1].x < s.x - SPAN - 2000) data.shift();
    state.textContent = '即時';
    cpu.val.textContent = s.cpu.toFixed(1) + '%';
    cpu.sub.textContent = s.temp ? '溫度 ' + s.temp + '°C' : '\u00a0';
    ram.val.textContent = (s.mem / s.of * 100).toFixed(1) + '%';
    ram.sub.textContent = bytes(s.mem) + '／' + bytes(s.of);
    net.val.textContent = bytes(s.rx + s.tx) + '/s';
    net.sub.textContent = '下載 ' + bytes(s.rx) + '/s　上傳 ' + bytes(s.tx) + '/s';
    disk.val.textContent = bytes(s.r + s.w) + '/s';
    disk.sub.textContent = '讀取 ' + bytes(s.r) + '/s　寫入 ' + bytes(s.w) + '/s';
  }
  function curve(p, css, now, top, ...get) {
    const cv = p.cv, w = cv.clientWidth, hh = cv.clientHeight, q = devicePixelRatio || 1;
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
  let tops = { net: 1e5, disk: 1e6 };
  function frame() {
    if (!el.isConnected) { ctl?.abort(); document.removeEventListener('visibilitychange', seen); return; }
    requestAnimationFrame(frame);
    if (!data.length) return;
    const now = performance.now() - LAG, st = getComputedStyle(el), css = [st.getPropertyValue('--acc').trim(), '#c77700'];
    for (const [k, f, least] of [['net', s => Math.max(s.rx, s.tx), 1e5], ['disk', s => Math.max(s.r, s.w), 1e6]]) {
      const want = Math.max(least, ...data.map(f)) * 1.15;
      tops[k] += (want - tops[k]) * .12; // the scale glides too
    }
    curve(cpu, css, now, 100, s => s.cpu);
    curve(ram, css, now, 100, s => s.mem / s.of * 100);
    curve(net, css, now, tops.net, s => s.rx, s => s.tx);
    curve(disk, css, now, tops.disk, s => s.r, s => s.w);
  }
  function seen() { if (document.hidden) { ctl?.abort(); ctl = null; } else { data = []; skew = null; listen(); } }
  document.addEventListener('visibilitychange', seen);
  requestAnimationFrame(() => { listen(); frame(); });
  return el;
}
