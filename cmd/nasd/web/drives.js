// Drives in the cloud and external S3, next to the storage of the NAS itself.
// Each becomes a folder inside a shared folder.
import { h, api, del, btn, icon, dialog, confirmBox, field, input, select, check, toast } from './core.js';
import { live, head, tag, empty } from './views.js';
import { editS3, s3Name } from './s3remote.js';

export const drives = { drive: 'Google 雲端硬碟', onedrive: 'OneDrive', dropbox: 'Dropbox' };
const steps = l => h('ol', { class: 'small', style: 'margin:0;padding-left:1.4em;display:grid;gap:4px' }, l.map(x => h('li', {}, x)));
const out = (href, t) => h('a', { href, target: '_blank', rel: 'noopener' }, t);
const kindName = (r, d) => drives[r.type] || (r.type === 's3' ? s3Name(r, d) : d.types.find(t => t.id === r.type)?.name || '');

// Signing in happens on the page of the service. The NAS has no address that
// it could send people back to, so they bring the result back themselves.
// Returns the ID of the connection, or null. r: sign in again to this one.
export async function signIn(kind, r) {
  const name = drives[kind], google = kind === 'drive';
  let own = {};
  if (google && !r?.params.client_id) {
    const x = await dialog('準備 Google 雲端硬碟', [
      h('p', {}, 'Google 要求用自己的「用戶端 ID」。免費，只要做一次，大約 5 分鐘。'),
      steps([['到 ', out('https://console.cloud.google.com/', 'Google Cloud Console'), ' 建立專案，搜尋並啟用「Google Drive API」。'], '在「Google 驗證平台」設定同意畫面，目標對象選「外部」，再到「目標對象」按「發布應用程式」。沒有發布的話，每 7 天要重新登入一次。', '在「用戶端」建立用戶端，應用程式類型選「電腦版應用程式」。', '把用戶端 ID 和用戶端密鑰貼到下面。']),
      field('用戶端 ID', input('cid', '', { required: true, autocapitalize: 'off', spellcheck: 'false', placeholder: '….apps.googleusercontent.com' })), field('用戶端密鑰', input('cs', '', { required: true, type: 'password', autocomplete: 'new-password' })),
      h('p', { class: 'small dim' }, '只存在這台 NAS 上。登入時 Google 會提醒「這個應用程式未經驗證」，因為它是你自己建立的，按「進階」再繼續。')], { wide: true, ok: '下一步', onok: f => ({ client: f.cid.value.trim(), secret: f.cs.value.trim() }) });
    if (!x) return null;
    own = x;
  }
  let go;
  try { go = await api('remotes/login', { type: kind, remote: r?.id || '', ...own }); } catch (e) { toast(e.message, true); return null; }
  return dialog((r ? '重新登入 ' : '登入 ') + name, [
    steps(['按「登入 ' + name + '」，在新分頁登入並同意。', '完成後，瀏覽器會顯示「無法連上這個網站」，這是正常的。', '複製那一頁網址列的整段網址，回到這裡貼上。']),
    h('div', {}, h('a', { class: 'btn main', style: 'text-decoration:none;display:inline-grid;place-items:center', href: go.url, target: '_blank', rel: 'noopener noreferrer' }, '登入 ' + name)),
    field('網址', input('back', '', { required: true, autocapitalize: 'off', spellcheck: 'false', placeholder: 'http://127.0.0.1:53682/?…' }), '開頭是 http://127.0.0.1:53682 或 http://localhost:53682'),
    h('p', { class: 'small dim' }, '這段網址等於登入資料，請不要傳給別人。授權只存在這台 NAS 上，不會出現在記錄裡。')],
  { wide: true, ok: '完成登入', onok: async f => { const x = await api('remotes/login/finish', { id: go.id, answer: f.back.value.trim(), name: r?.name || '' }); toast(r ? '已重新登入' : '已登入 ' + name); return x.id; } });
}

// Where the files of a connection appear on the NAS.
async function asFolder(id, d, s) {
  const r = d.remotes.find(x => x.id === id), s3 = r.type === 's3', open = s.filter(y => !y.locked);
  if (!open.length) return dialog('還差一步', h('p', {}, '連線已經存好了。請先新增一個共享資料夾，再回來把「' + r.name + '」放進去。'), { cancel: '知道了' });
  const list = h('datalist', { id: 'cloud-places' }), path = input('path', '', { list: 'cloud-places', required: s3, placeholder: s3 ? '儲存桶或儲存桶/資料夾' : '留空就是全部', autocapitalize: 'off' });
  api('remotes/' + id + '/ls?path=').then(l => list.replaceChildren(...l.filter(b => b.IsDir !== false).map(b => h('option', { value: b.Name })))).catch(() => { /* a key may not be allowed to list them */ });
  return dialog('把「' + r.name + '」放進 NAS', [field(s3 ? '儲存桶' : '雲端的資料夾', path, s3 ? '' : '只要其中一個資料夾時才填'), list,
    h('div', { class: 'grid2' }, field('放在哪個共享資料夾', select('share', open.map(y => [y.name, y.name])), '能用它的人，就能用裡面的雲端檔案'), field('顯示的資料夾名稱', input('nm', r.name.replace(/[\\/:*?"<>|]/g, ' ').trim(), { required: true }), '請用新的名稱，或一個空的資料夾')),
    field('本機快取上限（GB）', input('cache', 10, { type: 'number', min: 1, max: 10000, required: true }), '用過的檔案先留在 NAS，再次開啟比較快'), check('ro', '唯讀，不能從 NAS 修改或刪除', false),
    r.type === 'drive' && h('p', { class: 'small dim' }, 'Google 文件、試算表和簡報沒有實際的檔案，不會出現在資料夾裡。用「雲端同步」存回 NAS 時，會轉成 Word、Excel 和 PowerPoint 檔。')],
  { wide: true, ok: '連接', onok: f => api('clouds', { remote: id, path: path.value.trim(), share: f.share.value, name: f.nm.value.trim(), cache: +f.cache.value, ro: f.ro.checked }) });
}

export function clouds(body, ctx) {
  const load = async () => { const [c, d, s] = await Promise.all([api('clouds'), api('remotes'), api('shares')]); return { c, d, s }; };
  // New: sign in or fill in the keys, then choose the folder.
  const connect = async (kind, preset) => {
    const old = (await load()).d;
    let id = kind;
    if (drives[kind]) id = await signIn(kind);
    else if (kind === 's3') { const ok = await editS3({ type: 's3', name: '', params: {}, preset }, old); id = ok && (await api('remotes')).remotes.find(r => !old.remotes.some(o => o.id === r.id))?.id; }
    if (id) { const x = await load(); await asFolder(id, x.d, x.s); }
    again();
  };
  const pick = d => {
    const b = (i, t, fn) => h('button', { class: 'btn pickc', type: 'button', onclick: e => { e.currentTarget.closest('dialog').close(); fn(); } }, icon(i), h('span', { class: 'break', style: 'text-align:left' }, t)), part = (t, l) => l.length > 0 && h('div', { class: 'stack', style: 'gap:8px' }, h('span', { class: 'lab' }, t), h('div', { class: 'grid2' }, l));
    return dialog('連接雲端硬碟或 S3', [part('雲端硬碟', Object.entries(drives).map(([k, t]) => b('cloud', t, () => connect(k)))), part('外部 S3', [...d.presets.map(p => b('bucket', p.name, () => connect('s3', p.id))), b('bucket', '其他（手動填寫）', () => connect('s3', 'other'))]), part('已經有的連線', d.remotes.map(r => b(r.type === 's3' ? 'bucket' : 'cloud', r.name, () => connect(r.id))))], { wide: true });
  };
  const edit = x => dialog('編輯「' + x.name + '」', [field('本機快取上限（GB）', input('cache', x.cache, { type: 'number', min: 1, max: 10000, required: true }), '用過的檔案先留在 NAS，再次開啟比較快'), check('ro', '唯讀，不能從 NAS 修改或刪除', x.ro)], { ok: '儲存', onok: f => api('clouds', { id: x.id, cache: +f.cache.value, ro: f.ro.checked }) }).then(again);
  const again = live(body, load, ({ c, d, s }) => {
    const idle = d.remotes.filter(r => (drives[r.type] || r.type === 's3') && !c.some(x => x.remote === r.id));
    return [head('雲端硬碟和外部 S3', btn('連接', () => pick(d), 'main')),
      c.length > 0 && h('div', { class: 'cards' }, c.map(x => { const r = d.remotes.find(y => y.id === x.remote) || { type: '', name: '' }; return h('div', { class: 'card' },
        h('div', { class: 'row between' }, h('div', { class: 'row', style: 'flex-wrap:nowrap;min-width:0' }, h('span', { class: 'cico' }, icon(r.type === 's3' ? 'bucket' : 'cloud')), h('h3', { class: 'break' }, x.name)), x.login ? tag('要重新登入', 'bad') : tag(x.up ? '已連線' : '沒有連上', x.up ? 'ok' : 'bad')),
        h('div', { class: 'small break' }, [r.name, kindName(r, d) !== r.name && kindName(r, d), x.path || (r.type === 's3' ? '' : '全部檔案')].filter(Boolean).join('，')), h('div', { class: 'small dim break' }, '在共享資料夾「' + x.share + '」裡' + (x.ro ? '，唯讀' : '')), r.account && h('div', { class: 'small dim break' }, r.account),
        x.waiting > 0 && h('div', { class: 'small' }, x.waiting + ' 個檔案等待上傳'), x.login ? h('p', { class: 'small' }, '登入已經失效。檔案還在雲端，重新登入後就能繼續使用。') : !x.up && x.error && h('div', { class: 'small break' }, x.error.slice(-300)),
        h('div', { class: 'row' }, x.login && btn('重新登入', () => signIn(r.type, r).then(again), 'sm main'), btn('編輯', () => edit(x), 'sm'), btn('移除', () => confirmBox('移除「' + x.name + '」？', '只會移除 NAS 上的資料夾，雲端的檔案不受影響。連線會留在「備份與排程」的「遠端連線」。', '移除', () => del('clouds/' + x.id)).then(again), 'sm bad'))); })),
      !c.length && empty('連上 Google 雲端硬碟、OneDrive、Dropbox 或 S3 後，會變成 NAS 上的一個資料夾，也能用來存放備份。'),
      idle.length > 0 && h('div', { class: 'small dim row' }, '還沒有放進資料夾的連線：', idle.map(r => btn(r.name, () => connect(r.id), 'sm'))),
      d.remotes.length > 0 && h('p', { class: 'small dim' }, '要把 NAS 的資料備份過去，請到「備份與排程」新增「版本備份」，並選這裡的連線。')];
  });
  ctx.every(10000, again);
}
