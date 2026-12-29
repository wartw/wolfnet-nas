// What each version changed: a window when a new version can be installed, one
// after an update, one when an update went back, and the whole list at any time.
// The NAS sends plain text and numbers. Everything here goes in as text, and
// the only address is the one below with a number behind it.
import { h, api, btn, dialog, toast } from './core.js';
import { reload } from './uploads.js';

const PR = 'https://github.com/wartw/wolfnet-nas/pull/';
const mark = (text, cls) => h('span', { class: 'tag ' + cls }, text);
// Gets the focus, so that Enter does not start an update or open a link.
const lead = { class: 'lead', tabindex: -1, autofocus: true };
const seen = q => api('me/news', q).catch(() => {}); // it only shows once more

function words(l) {
  const no = (l.pr || []).filter(n => Number.isInteger(n) && n > 0);
  return [l.name && h('b', {}, l.name + (l.text ? '：' : '')), l.text, no.map(n => [' ', h('a', { class: 'small pr', href: PR + n, target: '_blank', rel: 'noopener noreferrer' }, 'PR #' + n)])];
}
// The remarks and changes of one version.
function lines(v) {
  const out = [];
  for (const l of v.lines || []) {
    if (!l.item) { out.push(h('p', { class: 'small' }, words(l))); continue; }
    if (out.at(-1)?.tagName !== 'UL') out.push(h('ul', {}));
    out.at(-1).append(h('li', {}, words(l)));
  }
  return out.length ? out : [h('p', { class: 'small dim' }, '這一版沒有附上說明。')];
}
const part = (v, tag) => h('section', { class: 'ver' }, h('h3', {}, 'NAS ' + v.version, tag && [' ', tag]), lines(v));
const parts = (l, v) => l?.length ? h('div', { class: 'vers' }, l.map(x => part(x))) : h('p', { class: 'note' }, '沒有拿到 ' + v + ' 的更新說明，不影響更新。');
const wanted = n => n.bad ? h('p', { class: 'note warn' }, n.version + ' 之前沒有裝成功，或曾經改回上一版。') : null;

// ---- windows ----

// Offers the version that the source has. True when the update was started.
export async function offer(n) {
  const x = n.next;
  const j = await dialog('有新版 NAS ' + x.version, [
    h('p', lead, '目前是 ' + n.version + '。更新時網頁和檔案服務會中斷幾分鐘，資料、設定和登入狀態會保留。裝不起來時會自動改回 ' + n.version + '。'), wanted(x), parts(x.notes, x.version),
  ], { ok: '現在更新', cancel: '稍後', wide: true, onok: () => api('updates/self', {}) });
  await seen({ offer: x.version });
  if (!j) return false;
  if (j.latest) { toast('已經是最新版 ' + j.latest); return false; }
  await working(j, n.version, x.version);
  return true;
}

async function updated(n, stale) {
  await dialog('NAS 已更新到 ' + n.version, [h('p', lead, '從 ' + n.done.from + ' 更新完成。這次改了這些：'), parts(n.done.notes, n.version), h('p', { class: 'small dim' }, '之後可以按左上角的 NAS 名稱，選「版本更新說明」再看一次。')],
    stale ? { wide: true, ok: '重新載入網頁', cancel: '關閉', onok: async () => { await seen({ read: n.version }); reload(); } } : { wide: true });
  await seen({ read: n.version });
}

async function failed(n, settings) {
  const f = n.fail;
  const go = await dialog('更新到 NAS ' + f.to + ' 沒有成功', [h('p', lead, '已自動改回 ' + n.version + '，目前照常使用這一版。'), h('p', { class: 'note bad break' }, '原因：' + f.error.replace(/^錯誤：/, '')),
    h('p', { class: 'small' }, f.to + ' 不會再自動安裝，有更新的版本時照常更新。處理好原因後，可以到「更新」頁再試一次。')], { ok: '開啟「更新」頁', cancel: '關閉', onok: () => true });
  await seen({ fail: f.time });
  if (go) settings();
}

// Stays in front while the update runs. The NAS goes on when it is closed.
function working(j, from, to) {
  return new Promise(done => {
    const line = h('p', { class: 'break', role: 'status' }, '正在下載 ' + to + '…'), meter = h('div', { class: 'meter busy' }, h('i')), shut = h('button', { class: 'btn', type: 'button', onclick: () => d.close() }, '在背景繼續');
    const about = h('p', { class: 'small dim' }, '通常要幾分鐘。請不要關掉 NAS 的電源。網頁可以關閉，更新會繼續，完成後這裡會自動重新載入。');
    const d = h('dialog', {}, h('form', { method: 'dialog', onsubmit: e => e.preventDefault() }, h('header', {}, h('h2', {}, '正在更新 NAS')), h('div', { class: 'in' }, line, meter, about), h('footer', {}, shut)));
    d.addEventListener('close', () => { d.remove(); done(); });
    document.body.append(d);
    d.showModal();
    const stop = why => { meter.classList.remove('busy'); line.className = 'break note bad'; line.textContent = why; about.remove(); shut.textContent = '關閉'; };
    (async () => {
      for (let idle = 0; d.isConnected; await new Promise(r => setTimeout(r, 2500))) {
        try {
          const n = await api('me/news');
          if (n.version !== from) { d.close(); reload(); return; }
          if (n.fail && n.fail.to === to) { d.close(); return; } // its own window tells why
          const x = (await api('jobs')).find(x => x.id === j.id);
          if (x?.state === 'running') continue;
          if (x && x.state !== 'done') { stop('沒有更新：' + x.error); return; }
          if (n.busy) { idle = 0; line.textContent = '正在安裝 ' + to + '。有其他工作在執行時，會先等它完成。'; }
          else if (++idle > 4) { stop('更新沒有開始，原因請看「記錄」。'); return; }
        } catch (e) {
          if (e.status === 401) { d.close(); return; }
          line.textContent = 'NAS 主程式正在重新啟動，好了會自動接回來…';
        }
      }
    })();
  });
}

let page = ''; // the version whose files this page runs

// Looks once now and then every minute, as long as the desktop is there. Only
// one window at a time, and never on top of another.
export function newsWatch(el, settings) {
  let busy = false;
  const look = async () => {
    if (busy || document.hidden || document.querySelector('dialog[open]')) return;
    busy = true;
    try {
      const n = await api('me/news');
      page ||= n.version;
      if (!el.isConnected || document.querySelector('dialog[open]')) return;
      if (n.fail) await failed(n, settings);
      else if (n.done) await updated(n, page !== n.version);
      else if (n.next?.show) await offer(n);
    } catch { /* next time */ } finally { busy = false; }
  };
  const t = setInterval(() => { if (el.isConnected) look(); else clearInterval(t); }, 60000);
  look();
}

// ---- the list ----

export async function allNews() {
  const n = await api('me/news'), x = n.next, old = n.notes.filter(v => v.version !== n.version), now = n.notes.find(v => v.version === n.version) || { version: n.version };
  let start = false;
  await dialog('版本更新說明', h('div', { class: 'vers' },
    x && (x.notes.length ? x.notes : [{ version: x.version }]).map(v => part(v, mark(v.version === x.version && x.bad ? '沒有安裝' : '還沒安裝', 'warn'))),
    x?.auto && h('p', { class: 'small dim' }, '自動更新開著，NAS 每小時檢查時會自己安裝。'),
    x && h('div', {}, btn('更新到 ' + x.version, async e => { start = true; e.target.closest('dialog').close(); }, 'main')),
    part(now, mark('目前版本', 'ok')),
    old.length > 0 && h('h3', { class: 'dim' }, '以前的版本'),
    old.map(v => h('details', { class: 'ver' }, h('summary', {}, 'NAS ' + v.version), lines(v)))), { wide: true });
  if (start) await offer(n);
}

// The card on the page 更新.
export const newsCard = (now, next) => h('div', { class: 'card' }, h('h3', {}, '版本更新說明'),
  h('p', { class: 'small' }, next ? ['有新版 ', h('b', {}, next.version), '，目前是 ' + now + '。'] : '每一版改了什麼、來自哪個 PR。目前是 ' + now + '。'),
  h('div', { class: 'row' }, btn('看更新說明', allNews, next ? 'main' : '')));

// 從更新來源安裝: asks the source now, then offers what it has.
export async function fromSource() {
  const s = await api('updates/self');
  const n = await api('me/news');
  if (!s.newer || !n.next) return toast('已經是最新版 ' + n.version);
  await offer(n);
}
