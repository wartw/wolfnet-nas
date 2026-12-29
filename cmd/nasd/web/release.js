// How far an upgrade of Ubuntu is, and how the last one ended.
import { h, api, btn, bytes, when, copy } from './core.js';

const stages = [['prepare', '準備'], ['download', '下載'], ['install', '安裝'], ['cleanup', '清理'], ['reboot', '重新開機']];
const lasted = ms => { const m = Math.max(0, Math.floor(ms / 60000)); return m < 1 ? '不到 1 分鐘' : m < 60 ? m + ' 分鐘' : Math.floor(m / 60) + ' 小時 ' + m % 60 + ' 分鐘'; };

// What is happening now, in one sentence, from what the NAS counted.
export function tellStage(p) {
  const at = p.doing ? '，正在處理 ' + p.doing : '';
  switch (p.stage) {
    case 'download': return p.total ? '已下載 ' + bytes(p.done) + '／' + bytes(p.total) : '正在下載新版的套件';
    case 'install': return p.total && p.unpacked ? '共 ' + p.total + ' 個套件，已解開 ' + p.unpacked + ' 個、裝好 ' + p.done + ' 個' + at : '下載完成，正在準備安裝';
    case 'cleanup': return p.total ? '新版已裝好，正在移除不再需要的舊套件：' + p.done + '／' + p.total : '新版已裝好，正在做最後的整理';
    case 'reboot': return '升級程式已經結束，正在確認結果。成功的話會自動重新開機';
  }
  return '正在檢查系統、讀取新版的套件清單，並計算要升級哪些套件';
}
// Silence is normal for a while; only the words change with the time.
export function tellQuiet(p) {
  const m = Math.floor((Date.parse(p.now) - Date.parse(p.active)) / 60000);
  if (!(m >= 5) || p.stage === 'reboot') return '';
  if (p.busy) return '已經 ' + lasted(m * 60000) + '沒有新的訊息，但升級程式還在運算，沒有當機。請不要關機。';
  if (m < 45) return '已經 ' + m + ' 分鐘沒有新的訊息。更新套件清單、安裝核心或更新開機選單時會安靜一段時間，不代表當機。請先不要關機。';
  return '已經 ' + lasted(m * 60000) + '沒有新的訊息，比平常久，可能卡住了。請先不要關機，按「複製記錄」把內容留下來，再找人協助。';
}

// One element for the whole life of the page, so that an open log stays open
// and stays where it was scrolled to.
export function releaseBox() {
  const el = h('div', { class: 'card' });
  const title = h('h3'), step = h('ol', { class: 'steps' }), bar = h('i'), meter = h('div', { class: 'meter', role: 'progressbar', 'aria-label': '這個階段的進度', 'aria-valuemin': 0, 'aria-valuemax': 100 }, bar);
  const line = h('p', { class: 'break', role: 'status' }), pct = h('b', { class: 'num' }), time = h('p', { class: 'small dim num' }), quiet = h('p', { class: 'note warn' }), away = h('p', { class: 'note' });
  const log = h('pre', { tabindex: 0 }), more = h('details', {}, h('summary', {}, '最新記錄'), h('div', { class: 'stack' }, log, h('div', {}, btn('複製記錄', () => copy(log.textContent), 'sm'))));
  more.addEventListener('toggle', () => { if (more.open) log.scrollTop = log.scrollHeight; });
  let p = null, got = 0, asked = 0, busy = false, form = '';
  // The parts are only put together when the form changes: moving them would lose the place in the log.
  const lay = (f, kids) => { if (form !== f) { form = f; el.replaceChildren(...kids()); } };

  function text(t) {
    if (log.textContent === t) return;
    const end = log.scrollTop + log.clientHeight >= log.scrollHeight - 8, y = log.scrollTop;
    log.textContent = t; log.scrollTop = end ? log.scrollHeight : y;
  }
  function draw() {
    if (!p) return;
    const l = p.last;
    text(p.log || ''); more.hidden = !p.log;
    if (!p.running) {
      el.hidden = !l; if (!l) return;
      const took = lasted(Date.parse(l.time) - Date.parse(l.started)), ok = !l.error;
      title.textContent = ok ? 'Ubuntu 已升級完成' : l.to !== l.from ? 'Ubuntu 已升級，但有錯誤' : 'Ubuntu 沒有升級成功';
      line.className = 'break note' + (ok ? '' : ' bad');
      line.textContent = ok ? '已從 ' + l.from + ' 升級到 ' + l.to + '，花了 ' + took + '，並重新開機。' : l.error;
      time.textContent = '結束時間：' + when(l.time);
      lay('ended', () => [title, line, time, more]);
      return;
    }
    el.hidden = false;
    const i = Math.max(0, stages.findIndex(s => s[0] === p.stage)), known = p.pct >= 0;
    title.textContent = '正在升級到 Ubuntu ' + p.name;
    step.replaceChildren(...stages.map(([, n], k) => h('li', { class: k < i ? 'done' : k === i ? 'now' : '', 'aria-current': k === i ? 'step' : null }, n)));
    line.className = 'break'; line.textContent = tellStage(p) + '。';
    pct.textContent = known ? stages[i][1] + ' ' + p.pct + '%' : stages[i][1] + '中';
    meter.classList.toggle('busy', !known); bar.style.width = known ? p.pct + '%' : '';
    if (known) meter.setAttribute('aria-valuenow', p.pct); else meter.removeAttribute('aria-valuenow');
    clock();
    lay('running', () => [title, h('p', { class: 'small' }, '通常約需 1 小時，完成後會自動重新開機。期間請不要關機，網頁可以關閉，升級會繼續。'), step, h('div', { class: 'stack', style: 'gap:6px' }, pct, meter, line), time, quiet, away, more]);
  }
  function clock() {
    const now = Date.parse(p.now) + (performance.now() - got), idle = now - Date.parse(p.active);
    time.textContent = '已經過 ' + lasted(now - Date.parse(p.started)) + '・最後的訊息：' + (idle < 60000 ? '不到 1 分鐘前' : lasted(idle) + '前');
    const q = tellQuiet({ ...p, now: new Date(now).toISOString() });
    quiet.textContent = q; quiet.hidden = !q || !away.hidden;
  }
  async function load() {
    if (busy) return;
    busy = true;
    try {
      p = await api('updates/release/progress'); got = performance.now(); away.hidden = true;
      draw();
    } catch (e) {
      if (e.status === 401 || !p?.running) return;
      away.hidden = false; quiet.hidden = true;
      away.textContent = p.stage === 'reboot' || p.stage === 'cleanup' ? 'NAS 可能正在重新開機，通常要幾分鐘。好了會自動接回來。' : '暫時連不上 NAS，正在重試。升級途中網路和服務會重新啟動，這是正常的，升級會繼續。';
    } finally { busy = false; }
  }
  away.hidden = true;
  el.hidden = true;
  let gone = 0;
  const timer = setInterval(() => {
    if (!el.isConnected) { if (++gone > 60) clearInterval(timer); return; }
    gone = 0;
    if (document.hidden) return;
    if (p?.running) clock();
    if (performance.now() - asked >= (p?.running ? 3000 : 15000)) { asked = performance.now(); load(); }
  }, 1000);
  asked = performance.now(); load();
  return el;
}

// The same in a few words at the top of the desktop, because signing in again
// after a restart leads there. The result stays for a day or until a click.
export function releaseChip(open) {
  const el = h('button', { type: 'button', hidden: true, onclick: () => { if (end) { localStorage.setItem('nas-release-seen', end); el.hidden = true; } open(); } });
  let end = '';
  const look = async () => {
    try {
      const p = await api('updates/release/progress'), l = p.last;
      end = p.running ? '' : l && Date.parse(p.now) - Date.parse(l.time) < 864e5 && localStorage.getItem('nas-release-seen') !== l.time ? l.time : '';
      el.hidden = !p.running && !end;
      el.textContent = p.running ? 'Ubuntu 升級中：' + (stages.find(s => s[0] === p.stage) || stages[0])[1] + (p.pct >= 0 ? ' ' + p.pct + '%' : '') : end ? l.error ? 'Ubuntu 升級有問題' : 'Ubuntu 已升級到 ' + l.to : '';
    } catch { /* what it said stays */ }
  };
  const timer = setInterval(() => { if (!el.isConnected) clearInterval(timer); else if (!document.hidden) look(); }, 20000);
  look();
  return el;
}
