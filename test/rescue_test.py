"""Rescue mode in the browser: the machine was started from the rescue stick, which also holds nas-amd64.nas. usage: rescue_test.py [back]"""
import http.cookiejar, os, re, sys, time, urllib.error, urllib.parse, urllib.request
from nasapi import BASE, ctx, check
def client(): return urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
o = client()
def req(p, d=None, o=o, hd={}):
    r = urllib.request.Request(BASE + p, data=None if d is None else urllib.parse.urlencode(d).encode(), headers={"Origin": BASE, **hd})
    try:
        with o.open(r, timeout=60) as f: return f.status, f.read().decode()
    except urllib.error.HTTPError as e: return e.code, e.read().decode()
for _ in range(120):
    try:
        if "救援模式" in req("/")[1]: break
    except OSError: pass
    time.sleep(5)
c, p = req("/"); check("rescue page is up", "救援模式" in p, p[-300:]); check("asks for a login", 'name="p"' in p and 'name="t"' not in p, p[-600:])
for t in ("net", "back", "logs", "password"): c, p = req("/do", {"t": t}, client()); check(f"{t} needs a login", 'name="p"' in p or c in (401, 403), (c, p[-200:]))
check("no NAS functions here", req("/api/shares")[0] in (401, 403, 404) or "救援模式" in req("/api/shares")[1])
c, p = req("/login", {"u": "amy", "p": "wrong"}); check("wrong password refused", 'name="t"' not in req("/")[1])
c, p = req("/login", {"u": "tom", "p": "tom-pass-123"}); check("ordinary user refused", 'name="t"' not in req("/")[1])
c, p = req("/login", {"u": "amy", "p": "amy-pass-123"}); p = req("/")[1]; ts = re.findall(r'name="t" value="(\w+)"', p); print(ts)
check("administrator is in", "back" in ts and "update" in ts, p[-500:]); check("password reset is not offered on the web", "password" not in ts)
req("/do", {"t": "password", "a": "amy"}); time.sleep(2); check("nor by a made up request", "New password" not in req("/")[1])
def do(t, wait=1500, **k):
    s = time.time(); req("/do", {"t": t, **k}); time.sleep(3)
    while "正在執行" in (p := req("/")[1]) and time.time() - s < wait: time.sleep(5)
    last = re.search(r'<div class="c w">([^<]*)</div>', p); log = re.search(r"<pre>(.*?)</pre>", p, re.S)
    ok = bool(last) and "完成" in last[1]; check(f"{t} ({time.time() - s:.0f} s)", ok, (log[1] if log else p)[-900:]); return ok
if "nofsck" not in sys.argv: do("fsck")
do("logs"); do("net")
a = re.search(r'<option value="([^"]*nas-amd64\.nas)"', req("/")[1]); check("update file on the stick is offered", a)
if a: do("update", a=a[1])
do("repair")
if "back" in sys.argv: do("back")
print("failures:", check.bad); req("/do", {"t": "reboot"})
