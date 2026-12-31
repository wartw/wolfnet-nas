"""Rescue mode of the ISO with data on the system disk: checking the disks and the repair end well. Saving the logs needs a USB stick, so it is left out. usage: rescue.py"""
import http.cookiejar, os, re, sys, time, urllib.error, urllib.parse, urllib.request
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from nasapi import BASE, ctx, check  # noqa: E402
o = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def req(p, d=None):
    r = urllib.request.Request(BASE + p, data=None if d is None else urllib.parse.urlencode(d).encode(), headers={"Origin": BASE})
    try:
        with o.open(r, timeout=60) as f: return f.read().decode()
    except urllib.error.HTTPError as e: return e.read().decode()
t = time.time()
while True:
    try:
        if "救援模式" in req("/"): break
    except OSError: pass
    if time.time() - t > 1200: raise SystemExit("FAIL no rescue page")
    time.sleep(5)
req("/login", {"u": "amy", "p": "amy-pass-123"}); p = req("/"); ts = re.findall(r'name="t" value="(\w+)"', p); print(ts, flush=True)
check("logged in", "repair" in ts, re.sub(r"<[^>]+>", " ", p)[-800:])
def do(t, wait=2400):
    s = time.time(); req("/do", {"t": t}); time.sleep(3)
    while "正在執行" in (p := req("/")) and time.time() - s < wait: time.sleep(5)
    last = re.search(r'<div class="c w">([^<]*)</div>', p); log = re.search(r"<pre>(.*?)</pre>", p, re.S)
    check(f"{t} ({time.time() - s:.0f} s)", bool(last) and "完成" in last[1], (log[1] if log else p)[-1500:])
for x in ("fsck", "repair"): do(x)  # "logs" writes to a USB stick, which the VM has not
print("failures:", check.bad); req("/do", {"t": "reboot"}); sys.exit(check.bad > 0)
