// The store: parts of the NAS that are only there when wanted, and programs
// that run in Docker, side by side.
import { h, api, act, btn, icon, input, field, select, check, dialog, confirmBox, toast, job } from './core.js';
import { live, tag, empty } from './views.js';
import { editCompose } from './docker.js';
import { cats, look } from './catalog.js';

const folders = { media: '媒體資料夾', downloads: '下載資料夾', sync: '同步資料夾', recordings: '錄影資料夾', photos: '相片資料夾' };
const tile = x => h('span', { class: 'tile', style: 'background:' + look(x.id).color }, icon(look(x.id).icon));
export const appURL = x => (x.scheme || 'http') + '://' + location.hostname + ':' + (x.urlPort || x.port);

async function install(x) {
  let vols = [], shares = [];
  if (!x.module) {
    [vols, shares] = await Promise.all([api('volumes'), api('shares')]);
    if (!vols.length) return dialog('還不能安裝', h('p', {}, x.name + ' 要有地方存放設定。請先到「儲存空間」建立一個。'), { cancel: '知道了' });
  }
  const need = x.need || [], open = shares.filter(y => !y.locked);
  const from = x.local ? '已經在 NAS 裡，不用下載，沒有網路也能安裝。' : (x.mb ? '要從網路下載約 ' + x.mb + ' MB。' : '要從網路下載。') + '關掉視窗或瀏覽器都會繼續安裝。';
  return dialog('安裝 ' + x.name, [h('p', {}, (x.desc || look(x.id).desc) + '。'), h('p', { class: 'note small' }, from),
    x.kept && h('p', { class: 'note' }, '上次解除安裝時保留了資料，安裝後會直接接回。' + (!x.module ? '請選原本的儲存空間「' + x.kept + '」。' : '')),
    !x.module && h('div', { class: 'grid2' }, field('設定存放在', select('v', vols.map(y => [y.name, y.name]), vols.some(y => y.name === x.kept) ? x.kept : vols[0].name)), field('連接埠', input('port', x.port, { type: 'number', required: true, min: 1, max: 65535 }))),
    need.map(k => field(folders[k] || k, select('s_' + k, open.map(y => [y.name, y.name])))), need.length > 0 && !open.length && h('p', { class: 'note warn' }, '請先新增共享資料夾。'),
    check('pin', '加到首頁', true)],
  { ok: '安裝', onok: f => job(api('store/' + x.id + '/install', x.module ? { pin: f.pin.checked } : { pin: f.pin.checked, volume: f.v.value, port: +f.port.value, shares: Object.fromEntries(need.map(k => [k, f['s_' + k].value])) })) });
}

export async function remove(x) {
  const r = await api('store/' + x.id + '/removal');
  if (r.block) return dialog('還不能解除安裝 ' + x.name, h('p', {}, r.block), { cancel: '知道了' });
  const word = field('請輸入「' + x.name + '」確認', input('w', '', { autocapitalize: 'off' }), '刪除後無法復原');
  word.hidden = true;
  return dialog('解除安裝 ' + x.name + '？', [r.warn && h('p', { class: 'note warn' }, r.warn), h('p', {}, '會停止執行，圖示也會消失。' + r.data + '會保留在 NAS 裡，以後重新安裝就能接著用。'), r.keeps && h('p', { class: 'small dim' }, r.keeps),
    check('wipe', '同時刪除' + r.data, false, { onchange: e => { word.hidden = !e.target.checked; } }), word],
  { ok: '解除安裝', danger: true, onok: f => {
    if (f.wipe.checked && f.w.value.trim() !== x.name) throw new Error('輸入的名稱不符');
    return job(api('store/' + x.id + '/remove', { wipe: f.wipe.checked, confirm: f.w.value.trim() }));
  } });
}

export function store(body, ctx) {
  let tab = ctx.arg === 'mine' ? 'mine' : 'all', cat = '', q = '', items = [], again = () => {};
  const find = input('q', '', { type: 'search', placeholder: '搜尋應用和模組', 'aria-label': '搜尋應用和模組', oninput: () => { q = find.value.trim().toLowerCase(); draw(); } });
  const tabs = h('div', { class: 'menu' }), chips = h('div', { class: 'chips' }), top = h('div', { class: 'stack' }, find, chips), list = h('div', { class: 'stack', style: 'gap:14px' });
  body.append(tabs, top);

  const state = x => {
    if (x.job) return h('div', { class: 'job' }, h('div', { class: 'meter' + (x.job.pct ? '' : ' busy') }, h('i', { style: x.job.pct ? 'width:' + x.job.pct + '%' : '' })), h('span', { class: 'small dim' }, x.job.title.split(' ')[0] + '中' + (x.job.pct ? ' ' + x.job.pct + '%' : '')));
    return x.installed ? btn('開啟', () => ctx.open(x.id), 'sm') : btn('安裝', () => install(x).then(again), 'sm main');
  };
  const tools = x => h('div', { class: 'row' }, state(x), !x.job && [
    !x.module && btn(x.running ? '停止' : '啟動', () => job(api('apps/' + x.id + '/' + (x.running ? 'stop' : 'start'), {})).then(again), 'sm'),
    !x.module && btn('更新', () => job(api('apps/' + x.id + '/update', {})).then(again), 'sm'), !x.module && btn('編輯部署', () => editCompose(x.id), 'sm'),
    !x.module && btn(x.gpu ? '停用顯示卡' : '使用顯示卡', () => confirmBox(x.gpu ? '停用顯示卡？' : '讓 ' + x.name + ' 使用顯示卡？', '應用程式會重新啟動。' + (x.gpu ? '' : '轉檔或 AI 辨識也要在應用程式自己的設定裡開啟硬體加速。'), x.gpu ? '停用' : '使用', () => job(api('apps/' + x.id + '/gpu', { on: !x.gpu }))).then(again), 'sm'),
    btn('解除安裝', () => remove(x).then(again), 'sm bad')]);
  const row = x => h('div', { class: 'app', 'data-id': x.id }, tile(x), h('div', { class: 'app-t' }, h('div', { class: 'row', style: 'gap:6px' }, h('h3', { class: 'break' }, x.name), x.module && tag('NAS 模組'), x.installed ? !x.module && !x.running ? tag('已停止', 'warn') : tag('已安裝', 'ok') : x.kept && tag('有保留的資料', 'warn')), h('p', { class: 'small dim' }, x.desc || look(x.id).desc, x.like && '。對應 ' + x.like),
    x.id === 'wireguard' && h('div', {}, btn('沒有對外 IP？', () => ctx.open('settings', '從外面連線'), 'sm')), tab === 'mine' && tools(x)), tab === 'all' && h('div', { class: 'app-b' }, state(x)));
  function draw() {
    const mine = items.filter(x => x.installed), words = x => (x.name + ' ' + (x.desc || '') + ' ' + (x.like || '') + ' ' + look(x.id).desc + ' ' + look(x.id).words).toLowerCase();
    tabs.replaceChildren(...[['all', '商店'], ['mine', '已安裝（' + mine.length + '）']].map(([k, t]) => h('button', { class: tab === k ? 'on' : '', onclick: () => { tab = k; draw(); } }, t)));
    top.hidden = tab === 'mine';
    chips.replaceChildren(...cats.map(([k, t]) => h('button', { type: 'button', class: 'chip' + (cat === k ? ' on' : ''), 'aria-pressed': String(cat === k), onclick: () => { cat = k; draw(); } }, t)));
    const l = tab === 'mine' ? mine : items.filter(x => q ? words(x).includes(q) : !cat || look(x.id).cat === cat);
    const parts = tab === 'all' && !cat && !q ? [['NAS 模組', l.filter(x => x.module)], ['應用', l.filter(x => !x.module)]] : [['', l]];
    list.replaceChildren(...parts.flatMap(([t, x]) => [t && h('h2', {}, t), h('div', { class: 'app-list' }, x.map(row))]).filter(Boolean));
    if (!l.length && items.length) list.replaceChildren(empty(tab === 'mine' ? '還沒有安裝。到「商店」挑需要的功能。' : '找不到「' + q + '」。'));
  }
  again = live(body, () => api('store'), x => { items = x; draw(); return list; });
  ctx.every(3000, again);
}
