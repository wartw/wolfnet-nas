// The side of a function that only nasd can reach, over a socket of its own.
const rows = 1000;
const text = v => v instanceof ArrayBuffer || ArrayBuffer.isView(v) || Array.isArray(v) ? { blob: v.byteLength ?? v.length } : typeof v === 'string' && v.length > 5000 ? v.slice(0, 5000) + '…' : v;

async function d1(env, q) {
  const db = env['d1:' + q.db];
  if (!db) throw new Error('找不到這個資料庫');
  const all = q.sql && await db.prepare(q.sql).bind(...(q.params ?? [])).raw({ columnNames: true });
  if (q.export) return { text: (await db.prepare('PRAGMA miniflare_d1_export(?,?,?);').bind(0, 0).raw())[0].join('\n') };
  const [columns = [], ...r] = all;
  return { columns, rows: r.slice(0, rows).map(x => x.map(text)), more: Math.max(0, r.length - rows) };
}

async function kv(env, q) {
  const ns = env['kv:' + q.ns];
  if (!ns) throw new Error('找不到這個 KV');
  switch (q.op) {
    case 'list': { const l = await ns.list({ prefix: q.prefix || undefined, cursor: q.cursor || undefined, limit: 200 }); return { keys: l.keys, cursor: l.list_complete ? '' : l.cursor }; }
    case 'get': {
      const b = await ns.get(q.key, 'arrayBuffer');
      if (b === null) return { missing: true };
      if (b.byteLength > 1 << 20) return { size: b.byteLength, big: true };
      try { return { size: b.byteLength, value: new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(b) }; } catch { return { size: b.byteLength, binary: true }; }
    }
    case 'put': await ns.put(q.key, q.value ?? '', q.ttl > 0 ? { expirationTtl: q.ttl } : {}); return {};
    case 'delete': await ns.delete(q.key); return {};
  }
  throw new Error('不支援的操作');
}

export default {
  async fetch(r, env) {
    const q = r.method === 'POST' ? await r.json() : {};
    try {
      switch (new URL(r.url).pathname) {
        case '/ping': return Response.json({ ok: true });
        case '/next': return await env.CRON.fetch('http://cron/clock?advance=0', { method: 'POST' });
        case '/cron': return Response.json(await env.MAIN.scheduled({ cron: q.cron, scheduledTime: new Date() }));
        case '/queue': return Response.json(await env.MAIN.queue(q.queue, q.messages.map(m => ({ ...m, timestamp: new Date(m.timestamp) }))));
        case '/d1': return Response.json(await d1(env, q));
        case '/kv': return Response.json(await kv(env, q));
      }
      return Response.json({ error: 'unknown' }, { status: 404 });
    } catch (e) { return Response.json({ error: String(e?.message ?? e) }, { status: 400 }); }
  },
};
