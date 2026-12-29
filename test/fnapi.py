"""What the tests of functions share. The volume is the first argument."""
import sys, os, subprocess, glob
from nasapi import *
VOL = sys.argv[1] if len(sys.argv) > 1 else "volume1"
def sh(c, ok=True): return subprocess.run(c, shell=True, capture_output=True, text=True, check=ok).stdout.strip()
def until(f, s=60):
    t = time.time()
    while time.time() - t < s:
        x = f()
        if x: return x
        time.sleep(1)
    return None
def back():
    try: return n.raw("GET", "/api/hello")[0] == 200
    except urllib.error.URLError: return False
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
if "bob" not in [u["name"] for u in n("users")]: n("users", {"create": True, "name": "bob", "password": "bob-pass-123", "groups": []})
bob = NAS(); bob("login", {"name": "bob", "password": "bob-pass-123"})
have = [s["name"] for s in n("shares")]
for s in ("fnhome", "fnin", "fns3"):
    if s not in have: n("shares", {"create": True, "name": s, "volume": VOL, "perms": {"u:bob": "rw", "u:amy": "rw"}, "nfs": []})
root = "/" + VOL
base = {"share": "fnhome", "ts": False, "open": False, "vars": [], "kv": [], "d1": [], "buckets": [], "dirs": [], "crons": [], "mem": 128, "cpu": 100, "secs": 20, "disk": 1, "noNet": False, "date": n("fns")["date"]}
def make(name, code, **o): return n("fns", {**base, "name": name, "port": n("fns")["port"], "code": code, **o})["id"]
def get(i): return n("fns/" + i)
def edit(i, code=None, ok=True, **o):
    f = get(i); return n("fns", {**{k: f[k] for k in [*base, "id", "name", "port"]}, "code": f["code"] if code is None else code, **o}, ok=ok)
def try_(i, path="/", method="GET", body="", ok=True): return n(f"fns/{i}/test", {"method": method, "path": path, "body": body}, ok=ok)
def out(i, path="/", **a): return try_(i, path, **a)["body"]
def web(port, path="/", headers=None, data=None):
    r = urllib.request.Request(f"https://127.0.0.1:{port}{path}", data=data, headers=headers or {})
    try:
        with n.o.open(r, timeout=60) as f: return f.status, f.read().decode()
    except urllib.error.HTTPError as e: return e.code, e.read().decode()
    except urllib.error.URLError as e: return 0, str(e)
def fresh():
    for f in n("fns")["list"]: n("fns/" + f["id"], method="DELETE")
# Uses everything there is.
store = """export default { async fetch(r, env) {
  const u = new URL(r.url), p = u.pathname, B = env[u.searchParams.get('b') ?? 'IN'], k = u.searchParams.get('k');
  try {
    if (p === '/kv') { await env.KV.put('n', String(+(await env.KV.get('n') ?? 0) + 1)); return new Response(await env.KV.get('n')); }
    if (p === '/db') { await env.DB.exec('CREATE TABLE IF NOT EXISTS t (v TEXT)'); if (k) await env.DB.prepare('INSERT INTO t VALUES (?)').bind(k).run(); return Response.json((await env.DB.prepare('SELECT v FROM t').all()).results.map(x => x.v)); }
    if (p === '/put') { const o = await B.put(k, r.body ? r.body : 'made here', { customMetadata: { who: '函式' }, httpMetadata: { contentType: 'text/plain' } }); return Response.json([o.key, o.size]); }
    if (p === '/get') { const o = await B.get(k); return o ? Response.json([await o.text(), o.customMetadata, o.httpMetadata]) : new Response('null'); }
    if (p === '/list') return Response.json((await B.list({ prefix: k ?? '' })).objects.map(o => o.key));
    if (p === '/del') { await B.delete(k); return new Response('gone'); }
  } catch (e) { return new Response('no: ' + e); }
}, async scheduled(e, env) { await env.KV.put('cron', e.cron); console.log('cron', e.cron); },
async queue(b, env) { for (const m of b.messages) { console.log('new file', m.body.object.key, m.attempts); if (m.body.object.key.includes('fail') && m.attempts < 2) throw new Error('once more'); await env.KV.put('seen:' + m.body.object.key, String(m.body.object.size)); await env.IN.put('out/' + m.body.object.key + '.done', 'ok'); } } }"""
