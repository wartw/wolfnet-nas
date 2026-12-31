// Backup of other computers and of the virtual machines of other hosts.
import { h, api, del, btn, bytes, when, input, select, field, check, dialog, confirmBox, typeToConfirm, toast, job, secretRow, act } from './core.js';
import { live, head, table, tr, tag, empty, plan, scheduleFields } from './views.js';

const kinds = [['proxmox', 'Proxmox VE'], ['libvirt', 'KVM（libvirt）、HPE VM Essentials'], ['esxi', 'VMware ESXi'], ['xcpng', 'XCP-ng、XenServer'], ['hyperv', 'Hyper-V、Azure Local']];
const kind = k => kinds.find(x => x[0] === k)?.[1] || k;
const results = { done: ['成功', 'ok'], warning: ['完成，有警告', 'warn'], failed: ['失敗', 'bad'], stopped: ['已停止', 'warn'] };
const words = s => s.split('\n').map(x => x.trim()).filter(Boolean);
const never = t => new Date(t).getFullYear() < 2000;

export function computers(b) {
  live(b, async () => { const [p, v, r, d] = await Promise.all(['pcs', 'volumes', 'pcs/refused', 'pcdiag'].map(x => api(x))); return { p, v, r, d }; }, ({ p, v, r, d }, again) => [
    head('其他電腦', btn('新增', () => choose(v).then(again), 'main')),
    h('p', { class: 'small dim' }, '把 Linux、Windows 電腦和其他主機上的虛擬機備份到這台 NAS。被備份的電腦只能新增資料，不能改或刪除已經存好的版本。'),
    r.filter(x => !x.pc).map(stranger),
    d.some(x => x.proof === 'gone') && h('div', {}, btn('已刪除電腦的診斷資料', () => diagnoses(null, d.filter(x => x.proof === 'gone'), again), 'sm')),
    p.length ? h('div', { class: 'cards' }, p.map(c => card(c, v, again, r.filter(x => x.pc === c.id), d.filter(x => x.pc === c.id && x.proof !== 'gone')))) : empty('還沒有要備份的電腦。')]);
}

function choose(v) {
  if (!v.length) return dialog('還不能新增', h('p', {}, '請先建立儲存空間。'));
  return new Promise(done => {
    const pick = (t, d, fn) => h('button', { class: 'btn', type: 'button', style: 'text-align:left', onclick: e => { e.currentTarget.closest('dialog').close(); fn().then(done); } }, h('b', {}, t), h('div', { class: 'small' }, d));
    dialog('要備份什麼？', h('div', { class: 'stack' },
      pick('一台電腦或虛擬機', '在 Windows 或 Linux 安裝備份程式。任何平台的虛擬機都能用。', () => edit(null, v)),
      pick('虛擬化主機上的虛擬機', 'NAS 用 SSH 登入主機，不用在虛擬機裡安裝程式，也不需要付費的備份授權。', () => editSite(null, v))), { cancel: '關閉' });
  });
}

// Programs whose key does not work, see pcrefuse.go. What a computer says about itself is marked as such.
// What it says about its system comes with every call, also from old programs.
const about = s => [s.version && '備份程式 ' + s.version, s.system, ...(s.drives || []).map(x => x.name + ' 可用 ' + bytes(x.free) + ' / ' + bytes(x.size)), s.last && s.last !== 'running' && '上次備份' + results[s.last][0]].filter(Boolean).join('，');
const keys = x => x.used && x.want ? '它的金鑰指紋是 ' + x.used + '，NAS 上有效的是 ' + x.want + '。' : '';
const old = x => x.why !== 'hook' && !x.said.diag && x.said.version ? '這個版本的備份程式還不會傳診斷資料，金鑰失效時也沒辦法自己更新。安裝一次新的程式就會。' : '';
const from = x => (x.claim ? '主機名稱 ' + x.claim + '，' : '') + (x.lan && x.lan !== x.ip ? '內網 IP ' + x.lan + '，' : '') + '來自 ' + x.ip + '，最後嘗試 ' + when(x.last) + (x.claim || x.lan ? '（電腦自己回報的，沒有驗證過）' : '');
const stranger = x => h('div', { class: 'note warn break' }, h('div', {}, x.why === 'gone' ? '「' + x.name + '」已經從 NAS 刪除，但電腦上的備份程式還在連線。' : '有一台 NAS 不認得的電腦，用失效的金鑰連接備份。多半是以前刪除的電腦。'),
  h('div', { class: 'small' }, '不備份了：到那台電腦移除「NAS 備份」，Linux 執行 sudo nas-agent uninstall。要繼續備份：按「新增」，再安裝一次。'), h('div', { class: 'small dim' }, from(x)), h('div', { class: 'small dim' }, about(x.said)), old(x) && h('div', { class: 'small' }, old(x)));
const stale = x => h('div', { class: 'note warn small break' }, x.why === 'hook' ? '有程式用失效的網址要求備份。請按「更多」的「用網址啟動備份」，產生新的網址再換上。'
  : (x.why === 'old' ? '有備份程式還在用這台電腦的舊金鑰，連不上 NAS。' : '有備份程式用這台電腦的代號連線，但金鑰不對。') + '請在那台電腦安裝新下載的程式；沒有的話，按「更多」的「重新安裝備份程式」。', h('div', { class: 'dim' }, from(x)), x.why !== 'hook' && h('div', { class: 'dim' }, about(x.said) + (about(x.said) ? '。' : '') + keys(x)), old(x) && h('div', {}, old(x)));

// Reports of computers in trouble, see pcdiag.go. All of it is text from the other side.
const proofs = { ok: ['已確認是這台電腦', 'ok'], old: ['以前的金鑰', 'warn'], gone: ['已刪除的電腦', 'warn'], wrong: ['沒有證實', 'bad'] };
function diagnoses(c, l, again) {
  const close = e => e.currentTarget.closest('dialog').close();
  const one = x => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('b', {}, when(x.at)), tag(...proofs[x.proof])),
    h('div', { class: 'small break' }, (c ? '' : x.name + '，') + x.why + '，來自 ' + x.from + (x.said.name ? '，主機名稱 ' + x.said.name : '') + (x.said.ip ? '，內網 IP ' + x.said.ip : '')),
    h('div', { class: 'small break' }, about(x.said)),
    Math.abs(x.skew) > 120 && h('div', { class: 'small' }, '電腦的時間' + (x.skew > 0 ? '快' : '慢') + '了 ' + Math.round(Math.abs(x.skew) / 60) + ' 分鐘。'),
    x.proof !== 'gone' && h('div', { class: 'small' }, x.same ? '用的是有效的金鑰。' : '用的不是有效的金鑰，要重新安裝備份程式。'),
    x.proof === 'wrong' && h('div', { class: 'note warn small' }, 'NAS 沒有見過這把金鑰，沒辦法確定是哪台電腦傳來的。檔案的內容可能是假的，請不要照裡面的指示操作。'),
    (x.checks || []).filter(k => k.state !== '正常').map(k => h('div', { class: 'small break' }, h('b', {}, k.name + '：'), k.text)),
    x.errors?.length > 0 && h('div', { class: 'small dim break' }, '錯誤：' + x.errors[x.errors.length - 1]),
    h('div', { class: 'row' }, h('a', { class: 'btn sm main', style: 'text-decoration:none', href: '/api/pcdiag/' + x.id, download: '' }, '下載完整資料'), btn('刪除', async e => { const d = e.currentTarget.closest('dialog'); await del('pcdiag/' + x.id); d.close(); again(); }, 'sm')));
  return dialog((c ? '「' + c.name + '」' : '已刪除電腦') + '的診斷資料', h('div', { class: 'stack' },
    h('p', { class: 'small' }, '備份失敗、金鑰失效或斷線後，電腦會自動傳來，保留 30 天。內容有系統、磁碟、網路和備份程式的記錄，不含金鑰、密碼和你的檔案名稱。'),
    l.length ? l.map(one) : empty('還沒有診斷資料。'),
    c && h('div', {}, c.live.report?.diag ? btn('現在取得一份', async e => { const d = e.currentTarget.closest('dialog'); await api('pcs/' + c.id + '/diag', {}); d.close(); toast('已要求，電腦連上後約一分鐘會收到'); again(); }, 'sm')
      : h('p', { class: 'small dim' }, '這台電腦的備份程式還不會傳診斷資料。連得上 NAS 的話會自己更新；金鑰失效的話，請重新安裝一次。也可以在電腦上打開新的安裝程式，按「測試」，再把結果存成檔案。'))), { cancel: '關閉', wide: true });
}

function card(c, v, again, bad, diag) {
  const l = c.live, r = l.report?.run, on = !c.site && Date.now() - new Date(l.seen) < 180000, busy = l.want || r?.state === 'running', res = l.last && results[l.last.state];
  return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, c.name), c.site ? tag(kind(c.site.kind)) : never(l.seen) ? tag('等待安裝', 'warn') : tag(on ? '已連線' : '離線', on ? 'ok' : '')),
    h('div', { class: 'small break' }, c.site ? c.site.user + '@' + c.site.addr + '，' + (c.site.all ? '全部虛擬機' : (c.site.vms?.length || 0) + ' 台虛擬機') : [l.report?.system, c.plan.what !== 'all' ? '指定的資料夾' : chosen(c) ? '' : '整台電腦'].filter(Boolean).join('，')),
    chosen(c) && h('div', { class: 'small' }, chosen(c)),
    h('div', { class: 'small' }, c.enabled ? plan(c.schedule) : '排程已停用', l.size > 0 && '，占用 ' + bytes(l.size)),
    bad.map(x => stale(x)),
    diag.length > 0 && (bad.length > 0 || l.last?.state === 'failed') && h('div', {}, btn('查看診斷資料', () => diagnoses(c, diag, again), 'sm')),
    busy ? h('div', { class: 'small break' }, tag('備份中', 'warn'), ' ' + (r ? (r.message ? r.message + ' ' : '') + (r.part > 0 ? Math.round(r.part * 100) + '% ' : '') + (r.bytes ? bytes(r.bytes) : '') : '等待電腦回應'))
      : res ? h('div', { class: 'small break' }, tag(...res), ' ' + when(l.lastAt), l.last.message && h('div', {}, says(l.last.message).slice(0, 400))) : h('div', { class: 'small dim' }, '還沒備份過'),
    !never(l.goodAt) && l.last?.state !== 'done' && h('div', { class: 'small dim' }, '上次成功：' + when(l.goodAt)),
    l.report?.notes?.length > 0 && h('div', { class: 'small dim break' }, '還原整台電腦時不會重建：' + l.report.notes.map(x => ({ encryption: '加密', raid: 'RAID', zfs: 'ZFS', multipath: '多路徑' }[x] || x)).join('、') + '。裡面的檔案仍有備份。'),
    h('div', { class: 'row' }, busy ? btn('停止', async () => { await api('pcs/' + c.id + '/stop', {}); again(); }, 'sm') : btn('立即備份', async () => { await api('pcs/' + c.id + '/run', {}); again(); }, 'sm main'),
      btn('還原', () => versions(c), 'sm'), btn('編輯', () => (c.site ? editSite(c, v) : edit(c, v)).then(again), 'sm'), btn('更多', () => more(c, again, diag), 'sm')));
}

function more(c, again, diag) {
  const close = e => e.currentTarget.closest('dialog').close();
  return dialog(c.name, h('div', { class: 'row' },
    c.site ? btn('連接主機', e => { close(e); return connect(c.id).then(again); }) : btn('重新安裝備份程式', e => { close(e); return confirmBox('重新產生？', '舊的安裝程式會失效。已經安裝的電腦要用新的安裝程式再裝一次。', '產生', async () => { const r = await api('pcs/' + c.id + '/code', {}); install(r); }); }),
    !c.site && btn('診斷資料', e => { close(e); return diagnoses(c, diag, again); }),
    !c.site && btn('還原整台電腦', e => { close(e); return whole(c); }),
    btn('用網址啟動備份', e => { close(e); return hook(c, again); }),
    btn('刪除', e => { close(e); return typeToConfirm('刪除 ' + c.name + '？', '這台電腦的全部備份都會刪除，無法復原。' + (c.site ? '' : '電腦上的備份程式要另外移除，否則會一直嘗試連線。'), c.name, '刪除', () => job(del('pcs/' + c.id + '?confirm=' + encodeURIComponent(c.name)))).then(again); }, 'bad')), { cancel: '關閉' });
}

const whole = c => dialog('還原整台「' + c.name + '」', [h('p', {}, '用 NAS 的安裝隨身碟，把備份還原到原本或新的主機。'), h('ol', { class: 'small' }, ['從下載頁取得 ISO，寫進 USB 隨身碟。', '用隨身碟啟動要還原的主機，在瀏覽器打開螢幕上的網址。', '按「還原備份的電腦」，貼上代碼。'].map(x => h('li', {}, x))), h('p', { class: 'small dim' }, '代碼一天內有效，只能讀取這台電腦的備份。產生新的，舊的就會失效。')],
  { ok: '產生代碼', onok: async () => { const r = await api('pcs/' + c.id + '/back', {}); dialog('代碼只會顯示這一次', secretRow('還原代碼', r.code), { cancel: '關閉', wide: true }); } });

function hook(c, again) {
  return dialog('用網址啟動備份', [h('p', {}, '其他程式或自動化工具可以用這個網址，要求 NAS 立即備份「' + c.name + '」。網址不能讀取或刪除備份。'), h('p', { class: 'small' }, c.hook ? '目前有一個可用的網址。產生新的，舊的就會失效。' : '目前沒有網址。'),
    c.hook && h('div', {}, btn('停用網址', async e => { const d = e.currentTarget.closest('dialog'); await api('pcs/' + c.id + '/hook', { off: true }); d.close(); again(); }, 'sm bad'))],
  { ok: '產生網址', onok: async () => { const r = await api('pcs/' + c.id + '/hook', {}); again(); dialog('網址只會顯示這一次', [secretRow('網址（用 POST）', r.url), secretRow('範例指令', "curl -fsSk --pinnedpubkey 'sha256//" + r.pin + "' -X POST '" + r.url + "'")], { cancel: '關閉', wide: true }); } });
}

const common = (c, v) => h('div', { class: 'grid2' }, field('名稱', input('nm', c.name, { required: true, maxlength: 60 })), field('備份存放在', select('vol', v.map(x => [x.name, x.name]), c.volume, { disabled: !!c.id }), c.id ? '不能更改' : ''));
const keepFields = k => [h('span', { class: 'lab' }, '保留版本'), h('div', { class: 'grid2' }, [['last', '最新的幾份'], ['days', '每天一份，幾天'], ['weeks', '每週一份，幾週'], ['months', '每月一份，幾個月']].map(([n, l]) => field(l, input('k_' + n, k[n], { type: 'number', min: n === 'last' ? 1 : 0, max: 1000, required: true }))))];
const keepOf = f => Object.fromEntries(['last', 'days', 'weeks', 'months'].map(n => [n, +f['k_' + n].value]));
const fresh = v => ({ name: '', volume: v[0].name, enabled: true, schedule: { every: 'daily', hour: 1, min: 0, dow: 0, dom: 1 }, keep: { last: 3, days: 14, weeks: 8, months: 12 }, plan: { what: 'all', paths: [], exclude: [], limit: 0 } });

function edit(c, v) {
  c ||= fresh(v);
  const sch = scheduleFields(c.schedule), paths = field('資料夾，一行一個', h('textarea', { name: 'paths', rows: 4, placeholder: '/home\nC:\\Users' }, (c.plan.paths || []).join('\n')));
  const what = select('what', [['all', '系統和選擇的磁碟（建議）'], ['paths', '只備份指定的資料夾']], c.plan.what, { onchange: () => { paths.hidden = what.value !== 'paths'; dr.hidden = what.value !== 'all'; } });
  const ds = c.live?.report?.drives || [], win = c.live?.report?.os === 'windows';
  const dr = h('div', { class: 'stack' }, ds.length ? [h('span', { class: 'lab' }, '要備份的磁碟'), ...ds.map(x => check('dr', x.name + (x.label ? ' ' + x.label : '') + '，' + bytes(x.size - x.free) + ' / ' + bytes(x.size) + (x.system ? '（系統，一定會備份）' : /^(NTFS|ReFS)$/.test(x.fs) ? '' : '（' + (x.fs || '無法讀取') + '，沒有快照，會讀取整個磁碟）'), x.system || c.plan.drives?.includes(x.name), { value: x.name, disabled: x.system })), h('p', { class: 'small dim' }, '開機和修復分割區會跟著系統磁碟備份。同一顆硬碟上沒勾選的磁碟，還原後是空的。USB 硬碟不會列出。')]
    : h('p', { class: 'small dim' }, win ? '目前只備份系統磁碟。電腦更新備份程式並連上後，這裡會列出其他磁碟。' : 'Windows 預設只備份 C 槽，連上後可以在「編輯」加選其他磁碟。Linux 會備份整台電腦。'));
  paths.hidden = c.plan.what !== 'paths'; dr.hidden = c.plan.what !== 'all';
  return dialog(c.id ? '編輯 ' + c.name : '新增電腦', h('div', { class: 'stack' }, common(c, v), field('備份內容', what), dr, paths, sch.el, check('en', '啟用排程', c.enabled), keepFields(c.keep),
    h('details', {}, h('summary', {}, '其他設定'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('不備份的項目，一行一個', h('textarea', { name: 'ex', rows: 3, placeholder: '*.iso' }, (c.plan.exclude || []).join('\n'))), field('上傳速度上限（KB/s）', input('lim', c.plan.limit || 0, { type: 'number', min: 0 }), '0 是不限制')))),
  { ok: '儲存', wide: true, onok: async f => { const r = await api('pcs', { id: c.id || '', name: f.nm.value.trim(), volume: f.vol.value, enabled: f.en.checked, schedule: sch.get(f), keep: keepOf(f), plan: { what: what.value, paths: words(f.paths.value), exclude: words(f.ex.value), limit: +f.lim.value, drives: ds.length ? [...dr.querySelectorAll('input:checked:not(:disabled)')].map(x => x.value) : c.plan.drives || [] } }); if (r.command) install(r); } });
}

// The code goes behind the program, so opening it is all that a person does.
async function setupExe(r) {
  const x = await fetch('/api/pcs/setup.exe', { headers: { 'X-NAS': '1' } });
  if (!x.ok) throw new Error('下載不到安裝程式');
  const u = URL.createObjectURL(new Blob([await x.arrayBuffer(), '\nNASCODE1:' + r.code + '\n'], { type: 'application/octet-stream' }));
  h('a', { href: u, download: 'NAS-Backup-Setup.exe' }).click();
  setTimeout(() => URL.revokeObjectURL(u), 60000);
}
const install = r => dialog('在電腦上安裝備份程式', [h('p', {}, '裝好後，電腦會自動出現為「已連線」，以後會自己更新。安裝程式只能用在這一台電腦。'),
  h('h3', {}, 'Windows'), h('div', {}, btn('下載安裝程式', () => setupExe(r), 'main')), h('ol', { class: 'small' }, ['在要備份的電腦上打開 NAS-Backup-Setup.exe。', '出現藍色的「Windows 已保護您的電腦」時，按「其他資訊」，再按「仍要執行」。這是因為程式沒有購買微軟認可的簽章。', '詢問是否允許變更時，按「是」。'].map(x => h('li', {}, x))),
  h('h3', {}, 'Linux'), secretRow('在終端機執行', r.command),
  h('details', {}, h('summary', {}, '用指令安裝 Windows'), h('div', { style: 'margin-top:10px' }, secretRow('用系統管理員身分開啟 PowerShell 執行', r.windows))),
  h('details', {}, h('summary', {}, '以後要測試、修復或解除安裝'), h('ul', { class: 'small' }, h('li', {}, 'Windows：再打開一次安裝程式，或在設定的「已安裝的應用程式」找到「NAS 備份」，按「修改」。'), h('li', {}, 'Linux：執行 sudo nas-agent 加上 test、repair 或 uninstall。'))),
  h('p', { class: 'small dim' }, '關閉後就不能再下載同一個安裝程式，需要時可以重新產生。電腦要連得到 NAS 的 5510 連接埠。')], { cancel: '關閉', wide: true });

// What the program on the computer reports, in words for the person.
const says = m => m.replace(/drive (\S+) has no room for a shadow copy/g, '磁碟 $1 的可用空間不足，Windows 無法建立快照。請先清出一些空間').replace(/no shadow copy of drive (\S+), code (\d+)/g, 'Windows 無法替磁碟 $1 建立快照（代碼 $2）')
  .replace(/drive (\S+) \((\S*)\) was read without a shadow copy/g, '磁碟 $1 是 $2 格式，沒有快照，備份時正在寫入的檔案可能不完整').replace(/drive (\S+) was not found/g, '找不到磁碟 $1').replace(/drive (\S+) lies on more than one disk/g, '磁碟 $1 跨好幾顆硬碟，請改成備份資料夾')
  .replace(/^\+ FullyQualifiedErrorId : shadow copy failed, code 6$/, 'Windows 的某個分割區空間不足，無法建立快照。更新後的備份程式會處理，請再備份一次');
// chosen says which drives of a Windows computer are in the backup.
function chosen(c) {
  const d = c.live.report?.drives || [], inn = x => x.system || c.plan.drives?.includes(x.name);
  if (c.plan.what !== 'all' || !d.length) return '';
  const out = d.filter(x => !inn(x)).map(x => x.name);
  return '備份 ' + d.filter(inn).map(x => x.name).join('、') + (out.length ? '，不含 ' + out.join('、') : '');
}

function editSite(c, v) {
  c ||= { ...fresh(v), site: { kind: 'proxmox', addr: '', user: 'root', all: true, vms: [] } };
  const sch = scheduleFields(c.schedule), s = c.site;
  return dialog(c.id ? '編輯 ' + c.name : '新增虛擬化主機', h('div', { class: 'stack' }, common(c, v), field('平台', select('kind', kinds, s.kind, { disabled: !!c.id })),
    h('div', { class: 'grid2' }, field('主機位址', input('addr', s.addr, { required: true, placeholder: '192.168.1.20', autocapitalize: 'off' }), '連接埠不是 22 時，寫成 位址:連接埠'), field('SSH 帳號', input('user', s.user, { required: true, autocapitalize: 'off' }), '要有管理虛擬機的權限')),
    h('p', { class: 'small dim' }, '叢集的每一台主機都要各自新增。VergeOS、Nutanix 和 vSAN 請改用虛擬機裡的代理程式。'), sch.el, check('en', '啟用排程', c.enabled), keepFields(c.keep)),
  { ok: c.id ? '儲存' : '下一步', wide: true, onok: async f => { const r = await api('pcs', { id: c.id || '', name: f.nm.value.trim(), volume: f.vol.value, enabled: f.en.checked, schedule: sch.get(f), keep: keepOf(f), plan: c.plan, site: { kind: f.kind.value, addr: f.addr.value.trim(), user: f.user.value.trim(), all: s.all, vms: s.vms || [] } }); if (!c.id || f.addr.value.trim() !== s.addr) connect(r.id); } });
}

// connect lets the person allow the key of the NAS, accept the host and pick the machines.
async function connect(id) {
  const c = (await api('pcs')).find(x => x.id === id), key = c.site.pub, box = h('div', { class: 'stack' });
  const allow = { esxi: "echo '" + key + "' >> /etc/ssh/keys-" + c.site.user + "/authorized_keys", hyperv: "Add-Content -Encoding ascii $env:ProgramData\\ssh\\administrators_authorized_keys '" + key + "'" }[c.site.kind] || "mkdir -p ~/.ssh && echo '" + key + "' >> ~/.ssh/authorized_keys";
  const look = async accept => {
    const r = await api('pcs/' + id + '/look', { accept });
    if (r.new) return void box.replaceChildren(h('p', {}, '第一次連接這台主機。請確認識別碼和主機上的一樣：'), h('code', { class: 'break' }, r.new), h('p', { class: 'small dim' }, '在主機執行 ssh-keygen -lf 加上 /etc/ssh 裡的 .pub 檔，可以看到識別碼。'), h('div', {}, btn('一樣，繼續', () => look(r.new), 'main')));
    const all = check('all', '全部，包括以後新增的', c.site.all, { onchange: e => { list.hidden = e.target.checked; } });
    const list = h('div', { class: 'stack' }, r.vms.length ? r.vms.map(m => check('vm', m.name + (m.state === 'running' ? '（執行中）' : ''), c.site.vms?.includes(m.id), { value: m.id })) : empty('主機上沒有虛擬機。')); list.hidden = c.site.all;
    box.replaceChildren(h('p', {}, '已連上，找到 ' + r.vms.length + ' 台虛擬機。要備份哪些？'), all, list, h('div', {}, btn('儲存', async e => { const d = e.currentTarget.closest('dialog'); await api('pcs', { ...c, live: undefined, busy: undefined, hook: undefined, site: { ...c.site, all: all.querySelector('input').checked, vms: [...list.querySelectorAll('input:checked')].map(x => x.value) } }); d.close(); toast('已儲存'); }, 'main')));
  };
  box.append(...[c.site.kind === 'esxi' ? h('p', { class: 'small' }, '請先在 ESXi 的「服務」啟動 SSH。') : c.site.kind === 'hyperv' ? h('p', { class: 'small' }, '請先在 Windows 安裝並啟動「OpenSSH 伺服器」。') : null, secretRow('在主機上執行一次，允許 NAS 登入', allow), h('div', {}, btn('已執行，連接主機', () => look(''), 'main'))].filter(Boolean));
  return dialog('連接「' + c.name + '」', box, { cancel: '關閉', wide: true });
}

async function versions(c) {
  const [l, sh] = await Promise.all([api('pcs/' + c.id + '/versions'), api('shares')]), to = sh.filter(x => !x.locked).map(x => [x.name, x.name]);
  if (!l.length) return dialog('還原', empty('還沒有備份版本。'), { cancel: '關閉' });
  const disks = x => dialog('還原磁碟檔', [h('p', {}, '會在共享資料夾裡建立新的資料夾，不會覆蓋檔案，也不會更動原本的主機。'), field('存到', select('s', to))], { ok: '還原', onok: f => job(api('pcs/' + c.id + '/versions/' + x.id + '/disks', { share: f.s.value })) });
  return dialog('「' + c.name + '」的備份版本', table(['時間', '內容', ''], l.map(x => tr(h('span', { class: 'small num' }, when(x.time)), [h('div', { class: 'break' }, x.name || (x.parts.length ? '磁碟映像' : (x.paths || []).join('、'))), h('div', { class: 'small dim num' }, bytes(x.size))],
    { act: x.parts.length ? btn('還原', () => disks(x), 'sm') : btn('瀏覽', () => browse(c, x, to), 'sm') }))), { cancel: '關閉', wide: true });
}

function browse(c, x, to) {
  const box = h('div', { class: 'stack' }), base = 'pcs/' + c.id + '/versions/' + x.id;
  const link = (p, dir) => '/api/' + base + '/get?path=' + encodeURIComponent(p) + (dir ? '&dir=1' : '');
  const back = (p, name) => dialog('還原 ' + name, [h('p', {}, '會放在共享資料夾裡新的「還原」資料夾，不會覆蓋檔案。'), field('存到', select('s', to))], { ok: '還原', onok: f => job(api(base + '/restore', { path: p, share: f.s.value })) });
  const go = async p => {
    const l = await api(base + '/files?path=' + encodeURIComponent(p)), parts = p.split('/').filter(Boolean);
    box.replaceChildren(h('div', { class: 'row' }, btn('最上層', () => go('/'), 'sm'), parts.map((n, i) => btn(n, () => go('/' + parts.slice(0, i + 1).join('/')), 'sm')), btn('還原這個資料夾', () => back(p, p), 'sm')),
      l.length ? table(['名稱', '大小', ''], l.map(f => tr(f.dir ? h('button', { class: 'btn sm break', type: 'button', onclick: act(() => go(f.path)) }, f.name + '/') : h('span', { class: 'break' }, f.name), h('span', { class: 'small num' }, f.dir ? '' : bytes(f.size)), { act: [h('a', { class: 'btn sm', style: 'text-decoration:none', href: link(f.path, f.dir), download: '' }, '下載'), ' ', btn('還原', () => back(f.path, f.name), 'sm')] }))) : empty('這個資料夾是空的。'));
  };
  go('/').catch(e => box.replaceChildren(empty(e.message)));
  return dialog(when(x.time) + ' 的備份', box, { cancel: '關閉', wide: true });
}
