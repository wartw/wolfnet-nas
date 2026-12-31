"""Installs from the ISO through the page of the installer. usage: install.py MODE(single|raid1|zfs) DISKS
Takes the first DISKS disks that the page offers and waits until it says the installation is done."""
import http.cookiejar, re, sys, time, urllib.error, urllib.parse, urllib.request, os
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from nasapi import BASE, ctx  # noqa: E402
o = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def req(path, form=None):
    r = urllib.request.Request(BASE + path, data=None if form is None else urllib.parse.urlencode(form).encode(), headers={"Origin": BASE})
    try:
        with o.open(r, timeout=60) as f: return f.read().decode()
    except urllib.error.HTTPError as e: return e.read().decode()
def text(p): return re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", p))
mode, n = sys.argv[1], int(sys.argv[2])
t = time.time()
while True:
    try:
        p = req("/")
        if 'name="d"' in p: break
    except OSError: pass
    if time.time() - t > 1800: raise SystemExit("FAIL the installer did not come up")
    time.sleep(5)
disks = re.findall(r'name="d" value="([^"]+)">', p)[:n]
print("installer up after", int(time.time() - t), "s; disks", disks, flush=True)
if len(disks) < n: raise SystemExit("FAIL not enough disks: " + text(p)[-1500:])
p = req("/install", [("d", d) for d in disks] + [("m", mode), ("n", "auto"), ("ok", "1")])
t = time.time()
while True:
    try: p = req("/")
    except OSError: time.sleep(5); continue
    if "安裝完成" in p: break
    if "安裝中" not in p and 'name="d"' in p:
        raise SystemExit("FAIL the installation stopped: " + text(p)[-2500:])
    if time.time() - t > 5400: raise SystemExit("FAIL install took too long: " + text(p)[-2000:])
    time.sleep(10)
print("installed in", int(time.time() - t), "s", flush=True)
