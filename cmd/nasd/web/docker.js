// Docker by hand: containers, images and Compose projects.
import { h, api, del, act, btn, field, input, check, select, dialog, confirmBox, toast, job } from './core.js';
import { live, head, table, tr, tag, empty, menu } from './views.js';

export function docker(body) { menu(body, [['容器', containers], ['映像檔', images], ['自訂 Compose', projects]]); }
// Projects that somebody wrote for this NAS, and not from the store.
function projects(b) {
  live(b, async () => { const [a, v] = await Promise.all([api('apps'), api('volumes')]); return { l: a.apps.filter(x => x.installed && x.desc === '自訂的 Docker Compose 專案'), v }; }, ({ l, v }, again) => [
    head('自訂 Compose', btn('新增', () => v.length ? dialog('自訂 Docker Compose', [field('名稱', input('n', '', { required: true, autocapitalize: 'off' })), field('儲存空間', select('v', v.map(x => [x.name, x.name]))), field('網頁連接埠（可不填）', input('port', '', { type: 'number' })), field('compose.yml', h('textarea', { name: 'c', required: true }))], { wide: true, ok: '安裝', onok: f => job(api('apps', { id: f.n.value.trim(), volume: f.v.value, port: +f.port.value || 0, compose: f.c.value })) }).then(again) : toast('請先建立儲存空間', true), 'main')),
    l.length ? table(['名稱', '狀態', ''], l.map(x => tr(h('b', { class: 'break' }, x.name), tag(x.running ? '執行中' : '已停止', x.running ? 'ok' : 'warn'), { act: [btn('編輯部署', () => editCompose(x.id), 'sm'), ' ', btn(x.running ? '停止' : '啟動', () => job(api('apps/' + x.id + '/' + (x.running ? 'stop' : 'start'), {})).then(again), 'sm')] }))) : empty('貼上 compose.yml，就能部署自己的專案。從商店安裝的應用不在這裡，請到「應用商店」管理。')]);
}
async function containers(b) {
  const vols = () => api('volumes'), stats = {};
  const again = live(b, () => api('containers'), (l, again) => [head('容器', btn('新增容器', async () => newContainer(await vols(), await api('shares')).then(again), 'main')), l.length ? table(['名稱', '狀態', '處理器／記憶體', ''], l.map(c => { const p = /com\.docker\.compose\.project=nas-([a-z0-9_-]+)/.exec(c.labels || '')?.[1], run = c.state === 'running', s = h('span', { class: 'small num' }, stats[c.id] || ''); s.dataset.id = c.id;
    return tr([h('b', { class: 'break' }, c.name), h('div', { class: 'small dim break' }, c.image)], [tag(run ? '執行中' : c.state === 'exited' ? '已停止' : c.state, run ? 'ok' : c.state === 'restarting' ? 'bad' : ''), h('div', { class: 'small dim' }, c.ports)], s, { act: [p && btn('編輯部署', () => editCompose(p), 'sm'), ' ', btn('記錄', async () => { const r = await api('containers/' + c.id + '/logs', {}); dialog(c.name, h('pre', {}, r.text || '沒有記錄'), { wide: true }); }, 'sm'), ' ', run && btn('執行指令', () => execIn(c), 'sm'), ' ', btn(run ? '停止' : '啟動', async () => { await api('containers/' + c.id + '/' + (run ? 'stop' : 'start'), {}); again(); }, 'sm'), ' ', run && btn('重新啟動', async () => { await api('containers/' + c.id + '/restart', {}); again(); }, 'sm'), !run && !p && btn('刪除', () => confirmBox('刪除容器 ' + c.name + '？', '容器內沒有存到資料夾的內容會消失。', '刪除', () => api('containers/' + c.id + '/remove', {})).then(again), 'sm bad')] }); })) : empty('沒有容器。')]);
  const load = async () => { try { for (const x of await api('containers/stats')) { stats[x.ID] = x.CPUPerc + '／' + x.MemUsage.split(' / ')[0]; const e = b.querySelector('[data-id="' + x.ID + '"]'); if (e) e.textContent = stats[x.ID]; } } catch {} if (b.isConnected && b.contains(box)) setTimeout(load, 8000); }, box = b.firstChild;
  setTimeout(load, 500);
}
export async function editCompose(id) {
  const r = await api('apps/' + id + '/compose');
  return dialog('編輯部署：' + id, [h('p', { class: 'small dim' }, '儲存後會重新部署。新設定無法啟動時，會自動改回原本的設定。'), h('textarea', { name: 'c', style: 'min-height:46vh', spellcheck: 'false', 'aria-label': 'compose.yml' }, r.text)], { wide: true, ok: '儲存並部署', onok: f => job(api('apps/' + id + '/compose', { text: f.c.value }, 'PUT')) });
}
function newContainer(vols, sh) {
  if (!vols.length) return dialog('還不能部署', h('p', {}, '請先建立儲存空間。'));
  const rows = (add, cells) => { const box = h('div', { class: 'stack' }); return [box, btn(add, () => { const e = h('div', { class: 'row it' }, cells(), btn('移除', () => e.remove(), 'sm')); box.append(e); }, 'sm')]; };
  const n = (name, ph, st, a = {}) => input(name, '', { placeholder: ph, 'aria-label': ph, style: 'flex:' + (st || 1) + ';min-width:90px;width:auto', ...a });
  const ports = rows('加入連接埠', () => [n('ph', 'NAS 埠', 1, { type: 'number', required: true }), n('pc', '容器埠', 1, { type: 'number', required: true }), select('pp', [['tcp', 'TCP'], ['udp', 'UDP']], 'tcp', { style: 'width:auto', 'aria-label': '協定' })]);
  const mounts = rows('加入資料夾', () => [select('ms', [['', '新的私人資料夾'], ...sh.filter(x => !x.locked).map(x => [x.name, x.name])], '', { style: 'flex:1;width:auto', 'aria-label': 'NAS 資料夾' }), n('mp', '容器內路徑，例如 /data', 1.4, { required: true }), h('label', { class: 'c' }, h('input', { type: 'checkbox', name: 'mr' }), '唯讀')]);
  const env = rows('加入環境變數', () => [n('ek', '名稱', 1, { required: true }), n('ev', '值', 1.5)]);
  const get = (box, fn) => [...box.querySelectorAll('.it')].map(e => fn(k => e.querySelector('[name=' + k + ']')));
  return dialog('新增容器', [h('div', { class: 'grid2' }, field('名稱', input('nm', '', { required: true, autocapitalize: 'off' })), field('映像檔', input('im', '', { required: true, autocapitalize: 'off', placeholder: 'nginx:latest' }))), h('div', { class: 'grid2' }, field('設定存放在', select('v', vols.map(x => [x.name, x.name]))), field('重新啟動', select('re', [['unless-stopped', '除非手動停止'], ['always', '一律'], ['on-failure', '失敗時'], ['no', '不要']], 'unless-stopped'))),
    h('span', { class: 'lab' }, '連接埠'), ports, h('span', { class: 'lab' }, '資料夾'), mounts, h('span', { class: 'lab' }, '環境變數'), env, h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, check('hn', '直接使用 NAS 的網路（不用設定連接埠）', false), h('div', { class: 'grid2' }, field('記憶體上限（MB）', input('mm', '', { type: 'number', min: 6 })), field('處理器上限（核心）', input('cp', '', { placeholder: '1.5' }))), field('啟動指令', input('cm', ''))))],
  { wide: true, ok: '部署', onok: f => job(api('containers', { name: f.nm.value.trim(), image: f.im.value.trim(), volume: f.v.value, restart: f.re.value, hostNet: f.hn.checked, memMB: +f.mm.value || 0, cpus: f.cp.value.trim(), command: f.cm.value, ports: get(ports[0], q => ({ host: +q('ph').value, container: +q('pc').value, proto: q('pp').value })), mounts: get(mounts[0], q => ({ share: q('ms').value, path: q('mp').value.trim(), ro: q('mr').checked })), env: get(env[0], q => ({ key: q('ek').value.trim(), val: q('ev').value })) })) });
}
// Commands run inside the container only, one at a time.
function execIn(c) {
  const out = h('pre', { style: 'min-height:8em' }, ''), i = input('cmd', '', { autocapitalize: 'off', autocomplete: 'off', placeholder: 'ls /', 'aria-label': '指令' });
  const go = act(async () => { const q = i.value; if (!q.trim()) return; out.textContent += '$ ' + q + '\n'; i.value = ''; const r = await api('containers/' + c.id + '/exec', { cmd: q }); out.textContent += r.text + (r.text && !r.text.endsWith('\n') ? '\n' : ''); out.scrollTop = 1e9; });
  i.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); go(); } });
  return dialog('在 ' + c.name + ' 執行指令', [h('p', { class: 'small dim' }, '只在容器內執行，影響不到 NAS 系統。每個指令最多 2 分鐘，不能執行需要互動的程式。'), out, h('div', { class: 'row' }, i, btn('執行', go, 'main'))], { wide: true });
}
const images = b => live(b, () => api('images'), (l, again) => [head('映像檔', btn('下載', () => dialog('下載映像檔', field('名稱', input('i', '', { required: true, autocapitalize: 'off', placeholder: 'nginx:latest' })), { ok: '下載', onok: f => job(api('images', { image: f.i.value })) }), 'main'), btn('清除沒用到的', () => confirmBox('清除沒用到的映像檔？', '沒有任何容器使用的映像檔會刪除，需要時會再下載。', '清除', async () => { const r = await api('images/prune', {}); toast(r.text || '已清除'); }).then(again))),
  l.length ? table(['名稱', '大小', ''], l.map(i => tr([h('b', { class: 'break' }, i.Repository), ' ', h('span', { class: 'dim' }, i.Tag), h('div', { class: 'small dim' }, i.CreatedSince)], i.Size, { act: btn('刪除', async () => { await del('images/' + i.ID); again(); }, 'sm bad') }))) : empty('沒有映像檔。')]);
