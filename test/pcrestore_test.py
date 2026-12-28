"""Brings the computer of pc_test.py back on an empty disk, with the installation stick (started before).
usage: pcrestore_test.py https://127.0.0.1:PORT DISK"""
import sys, re, ssl, time, urllib.request, urllib.parse
U, disk = sys.argv[1:3]; ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE
op = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx))
def page(p, form=None): return op.open(urllib.request.Request(U + p, None if form is None else urllib.parse.urlencode(form).encode()), timeout=240).read().decode()
def alert(h): m = re.search(r'role="alert">([^<]*)', h); return m and m.group(1)
t = time.time()
while True:
    try:
        if "還原備份的電腦" in page("/"): break
    except OSError: pass
    if time.time() - t > 900: raise SystemExit("FAIL the stick does not start")
    time.sleep(5)
print("stick after", int(time.time() - t), "s", flush=True)
h = page("/pc/code", {"code": "nonsense"}); print("ok  " if alert(h) else "FAIL", "a wrong code:", alert(h), flush=True)
h = page("/pc/code", {"code": open("/tmp/back.code").read()}); v = re.findall(r'name="v" value="([^"]+)"', h); print("versions", v, alert(h), flush=True)
if len(v) != 2: raise SystemExit("FAIL " + h)
h = page("/pc/version", {"v": v[0]}); print(re.findall(r"原本的 [^<]*", h), re.findall(r'class="c w">([^<]*)', h), re.findall(r'option value="(/dev[^"]*)"', h), alert(h), flush=True)
h = page("/pc/go", {"d0": disk}); print("ok  " if "請先勾選" in (alert(h) or "") else "FAIL", "needs the confirmation", alert(h), flush=True)
t = time.time(); page("/pc/go", {"d0": disk, "ok": "1"}); last = ""
while time.time() - t < 2400:
    time.sleep(5)
    try: h = page("/")
    except OSError as e: print(e); continue
    log = "".join(re.findall(r"<pre>(.*?)</pre>", h, re.S)).strip()
    if log != last: print(log[len(last):] if log.startswith(last) else log, flush=True); last = log
    if "還原中" not in h: break
print("ok  " if "還原完成" in h else "FAIL", "restored in", int(time.time() - t), "s", alert(h))
page("/reboot", {"x": "1"})
