"""The windows about updates, with real updates. VM only.
Needs a source at https://10.0.2.2:8443 that the VM trusts, whose nas-amd64.nas is the link NEWS_LINK,
and a folder NEWS_DIR with 0.7.9.nas, 0.7.10.nas, 0.7.11.nas (whose install.sh fails) and 0.7.13.nas, signed with a
test key that the nasd in the VM trusts. NEWS_VM is a command that runs a shell line in the VM.
Steps: first (0.7.4 is installed), after, offer, fail, crash."""
import os, subprocess, sys
from nasapi import *
L, D, VM = os.environ["NEWS_LINK"], os.environ["NEWS_DIR"], os.environ["NEWS_VM"]
def vm(c): return subprocess.run([VM, c], capture_output=True, text=True).stdout.strip()
def serve(v):
    if os.path.lexists(L): os.remove(L)
    os.symlink(f"{D}/{v}.nas", L)
def sign(name="amy"):
    x = NAS(); x("login", {"name": name, "password": name + "-pass-123"}); return x
def running(n):
    c, j = n("overview", ok=False); return j.get("version") if c == 200 else None
def wait(f, what, limit=1500):
    t = time.time()
    while time.time() - t < limit:
        try:
            x = f()
            if x: print(f"     {what}: {time.time() - t:.0f} s", flush=True); return x
        except (OSError, ValueError, SystemExit): pass
        time.sleep(3)
    raise SystemExit("FAIL timeout: " + what)
vs = lambda l: [x["version"] for x in l]
def install(n): return n.job(n("updates/self", {}), limit=900)
def conf(n, **k): n("updates", {**{x: y for x, y in n("updates")["conf"].items() if x != "bad"}, "source": "https://10.0.2.2:8443/nas-amd64.nas", **k})

if "first" in sys.argv:
    n = NAS()
    if n("hello")["setup"]: n("setup", {"name": "amy", "password": "amy-pass-123"})
    n = sign()
    if not any(u["name"] == "bob" for u in n("users")): n("users", {"name": "bob", "password": "bob-pass-123", "groups": [], "create": True})
    check("starts with 0.7.4", running(n) == "0.7.4", running(n))
    serve("0.7.9"); conf(n, noSelf=True, noSystem=True, noTools=True, noApps=True, noReboot=True, noRelease=True)
    install(n)
if "after" in sys.argv:
    wait(lambda: vm("/opt/nas/bin/nasd version; systemctl is-active nas-selfupdate") == "0.7.9\ninactive", "0.7.4 -> 0.7.9", 3000)
    for who in ("amy", "bob"):
        n = sign(who); w = n("me/news")
        check(who + ": window with 0.7.5 to 0.7.9", w["version"] == "0.7.9" and w["done"] and w["done"]["from"] == "0.7.4" and vs(w["done"]["notes"]) == ["0.7.9", "0.7.8", "0.7.7", "0.7.6", "0.7.5"], w["done"])
        check(who + ": every change names its PR", all(l.get("pr") for v in w["done"]["notes"] for l in v["lines"] if l.get("item")))
        check(who + ": nothing about new versions or failures", not w["next"] and not w["fail"])
        n("me/news", {"read": "0.7.9"}); check(who + ": once", not n("me/news")["done"] and not sign(who)("me/news")["done"])
    n = sign(); wait(lambda: [x for x in n("updates")["status"]["history"] or [] if x["to"] == "0.7.9" and not x.get("error")], "written in the history")
    vm("systemctl restart nasd"); wait(lambda: running(n) == "0.7.9", "restart without signing in again"); check("not again after a restart", not n("me/news")["done"])
if "offer" in sys.argv:
    n = sign(); serve("0.7.10"); conf(n, noSelf=True); n.job(n("updates/check", {}), limit=900, ok=False)
    w = n("me/news")["next"]; check("window: 0.7.10 can be installed", w and w["show"] and not w["auto"] and vs(w["notes"]) == ["0.7.10"] and w["notes"][0]["lines"][1]["pr"] == [10], w)
    check("not for somebody who cannot install", sign("bob")("me/news")["next"] is None)
    n("me/news", {"offer": "0.7.10"}); w = n("me/news")["next"]; check("later: once, but still in the list", w and not w["show"] and w["notes"], w)
    install(n); wait(lambda: running(n) == "0.7.10", "0.7.9 -> 0.7.10, still signed in")
    w = n("me/news"); check("window: updated from 0.7.9", w["done"] and w["done"]["from"] == "0.7.9" and vs(w["done"]["notes"]) == ["0.7.10"] and not w["next"], w["done"])
    wait(lambda: any(x["to"] == "0.7.10" for x in n("updates")["status"]["history"] or []), "written in the history")
    n("me/news", {"read": "0.7.10"})
if "fail" in sys.argv:
    n = sign(); serve("0.7.11"); conf(n, noSelf=False)   # automatic
    n.job(n("updates/check", {}), limit=900, ok=False)
    w = wait(lambda: n("me/news")["fail"], "automatic update to 0.7.11 fails")
    x = n("me/news"); check("window: why it went back", x["version"] == "0.7.10" and w["to"] == "0.7.11" and "測試用的安裝失敗" in w["error"], w)
    check("not offered again, but in the list", x["next"] and x["next"]["bad"] and not x["next"]["show"] and vs(x["next"]["notes"]) == ["0.7.11"] and not x["done"], x["next"])
    check("bob is not told", sign("bob")("me/news")["fail"] is None)
    n("me/news", {"fail": w["time"]}); check("once", n("me/news")["fail"] is None)
if "crash" in sys.argv:   # the new version stops working later: the fallback goes back
    n = sign(); was = running(n); serve("0.7.13"); conf(n, noSelf=True); install(n)
    wait(lambda: running(n) == "0.7.13", was + " -> 0.7.13"); wait(lambda: vm("systemctl is-active nas-selfupdate") == "inactive", "the update has ended")
    vm("printf '#!/bin/sh\\nexit 1\\n' > /opt/nas/bin/x && chmod 755 /opt/nas/bin/x && mv /opt/nas/bin/x /opt/nas/bin/nasd; systemctl restart nasd")
    wait(lambda: running(n) == was, "the fallback went back to " + was); w = wait(lambda: n("me/news")["fail"], "the reason", 60)   # nasd starts while the fallback is still at work
    check("window: 0.7.13 did not run", w and w["to"] == "0.7.13" and w["from"] == was and "一直無法執行" in w["error"], w)
    check("not installed again by itself", n("me/news")["next"]["bad"])
    check("written once", len([x for x in n("updates")["status"]["history"] if x["to"] == "0.7.13" and x.get("error")]) == 1)
print("failures:", check.bad)
