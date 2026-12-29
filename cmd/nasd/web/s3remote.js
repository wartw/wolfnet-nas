// S3 connections. For the services that the NAS has a template for, only what
// the person must fill in is shown; the NAS works out the rest.
import { h, api, btn, field, input, select, dialog, toast } from './core.js';

const presetOf = (r, d) => d.s3[r.id]?.preset || 'other';
export const s3Name = (r, d) => d.presets.find(p => p.id === presetOf(r, d))?.name || (r.params.provider && r.params.provider !== 'Other' ? r.params.provider : '其他');

// A button that tries the connection, and what came of it. body() gives what to try.
function tester(body, before) {
  const line = h('p', { class: 'note break', role: 'status', hidden: true }), bucket = input('bucket_', '', { autocapitalize: 'off', placeholder: '儲存桶名稱' }), more = field('用哪個儲存桶測試', bucket);
  const show = (text, cls = '') => { line.textContent = text; line.className = 'note break ' + cls; line.hidden = !text; };
  more.hidden = true;
  let turn = 0;
  const run = async () => {
    if (before && !before()) return;
    const mine = ++turn;
    show('測試中…');
    try {
      const r = await api('remotes/test', { ...body(), bucket: more.hidden ? '' : bucket.value.trim() });
      if (mine === turn) done(r);
    } catch (e) { if (mine === turn) show(e.message, 'bad'); }
  };
  const done = r => { show(r.text, r.limited ? 'warn' : ''); if (r.limited) more.hidden = false; };
  return { el: h('div', { class: 'stack' }, more, h('div', { class: 'row' }, btn('測試連線', run)), line), done, clear: () => { turn++; show(''); } };
}

export async function testS3(r) {
  const body = () => ({ id: r.id, type: 's3', name: r.name, params: r.params }), x = await api('remotes/test', body());
  if (!x.limited) return toast(x.text);
  const t = tester(body);
  t.done(x);
  dialog('測試「' + r.name + '」', t.el);
}

export function editS3(r, d) {
  const was = d.s3[r.id] || { preset: r.id ? 'other' : r.preset || d.presets[0].id }, P = r.params, stored = r.id ? '不改請留空' : '';
  const name = input('name_', r.name, { required: true }), box = h('div', { class: 'stack' }), sets = {};
  const access = input('k_access_key_id', P.access_key_id || '', { required: true, autocapitalize: 'off', spellcheck: 'false' });
  const secret = input('k_secret_access_key', '', { type: 'password', autocomplete: 'new-password', required: !r.id });
  const keys = hint => [field('Access Key', access, hint), field('Secret Key', secret, stored)];
  const text = (n, v, a) => input(n, v || '', { autocapitalize: 'off', spellcheck: 'false', ...a });

  // The fields of one service: what to show and what they hold.
  const template = p => {
    const old = was.preset === p.id ? was[p.key] || '' : '';
    if (!p.places) {
      const id = text('k_' + p.key, old, { required: true }), area = select('k_jurisdiction', p.areas.map(a => [a.id, a.name]), was.jurisdiction || '');
      // The whole address may be pasted: it holds the account and the area.
      id.addEventListener('input', () => {
        const m = /(?:^|[^0-9a-z])([0-9a-f]{32})(?:\.([a-z]+))?\.r2\.cloudflarestorage\.com/i.exec(id.value) || /(?:^|[^0-9a-z])([0-9a-f]{32})(?:$|[^0-9a-z])/i.exec(id.value);
        if (!m) return;
        if (id.value !== m[1].toLowerCase()) id.value = m[1].toLowerCase();
        if (m[2] && p.areas.some(a => a.id === m[2].toLowerCase())) { area.value = m[2].toLowerCase(); adv.open = true; }
      });
      const adv = h('details', { open: !!was.jurisdiction }, h('summary', {}, '進階選項'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('轄區', area, '只有建立儲存桶時指定過轄區才要選')));
      return { els: () => [field(p.label, id, p.hint), keys(p.keyHint), adv], get: () => ({ [p.key]: id.value, jurisdiction: area.value }) };
    }
    const known = p.places.some(x => x.id === old), typed = text('k_' + p.key, known ? '' : old), own = field('代碼', typed, p.more);
    const pick = select('k_place', [['', '請選擇'], ...p.places.map(x => [x.id, x.name + '（' + x.id + '）']), ['*', '不在清單裡，自己輸入']], old && !known ? '*' : old, { required: true, onchange: () => upd() });
    const upd = () => { own.hidden = pick.value !== '*'; typed.required = !own.hidden; };
    upd();
    return { els: () => [field(p.label, pick, p.hint), own, keys(p.keyHint)], get: () => ({ [p.key]: pick.value === '*' ? typed.value : pick.value }) };
  };
  const byHand = () => {
    const prov = select('provider', d.providers.map(p => [p.id, p.name]), P.provider || 'Other'), end = text('k_endpoint', P.endpoint, { placeholder: 'https://s3.example.com' }), region = text('k_region', P.region);
    return { els: () => [field('服務類型', prov, '清單裡沒有就選 Other'), field('端點網址', end, 'AWS 可留空'), field('區域', region, '不知道就留空'), keys()], get: () => ({ provider: prov.value, endpoint: end.value, region: region.value }) };
  };

  const who = select('preset', [...d.presets.map(p => [p.id, p.name]), ['other', '其他（手動填寫）']], was.preset, { onchange: () => draw() });
  const body = () => ({ id: r.id || '', type: 's3', name: name.value, params: { preset: who.value, ...sets[who.value].get(), access_key_id: access.value, secret_access_key: secret.value } });
  const test = tester(body, () => { const bad = [...box.querySelectorAll('input,select')].find(e => !e.checkValidity()); bad?.reportValidity(); return !bad; });
  let auto = '';
  const draw = () => {
    const p = d.presets.find(x => x.id === who.value);
    sets[who.value] ||= p ? template(p) : byHand();
    if (!r.id && name.value === auto) name.value = auto = p ? p.name : '';
    box.replaceChildren(...sets[who.value].els().flat(2));
    test.clear();
  };
  draw();
  const all = h('div', { class: 'stack', oninput: e => { if (e.target.name !== 'bucket_') test.clear(); } }, field('服務商', who), box, field('連線名稱', name, '自己看得懂就好'));
  return dialog(r.id ? '編輯「' + r.name + '」' : '新增 S3 連線', [all, test.el], { ok: '儲存', onok: () => api('remotes', body()) });
}
