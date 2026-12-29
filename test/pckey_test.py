"""Two real Linux computers behind one address back up to the test NAS, and the key of one of them stops working.
usage: pckey_test.py VOLUME [OLD_AGENT]  NAS_PC and NAS_PC2 are folders with s.sh; they reach the NAS at PC_NAS.
OLD_AGENT is a program from before 0.7.8, on this machine. Takes 15 minutes, because the NAS waits before it tells; QUICK=1 leaves that out."""
import sys, os, time, subprocess, base64
from nasapi import *

P = {"one": os.environ["NAS_PC"], "two": os.environ["NAS_PC2"]}; HOST = os.environ.get("PC_NAS", "10.0.2.2"); vol = sys.argv[1]; B = "/usr/local/sbin/nas-agent"
quick = bool(os.environ.get("QUICK"))
def pc(who, c, ok=True, f=None):
    r = subprocess.run([P[who] + "/s.sh", c], stdin=open(f, "rb") if f else subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
    if ok and r.returncode: raise SystemExit(who + ": " + c + "\n" + r.stdout + r.stderr)
    return (r.stdout + r.stderr).strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def post(path, body):  # the NAS puts the address that was used into its codes
    c, b, _ = n.raw("POST", "/api/" + path, json.dumps(body).encode(), {"Host": HOST + ":5001"})
    if c != 200: raise SystemExit("FAIL %s: %s %s" % (path, c, b))
    return json.loads(b)
def drop(name):
    for x in n("pcs"):
        if x["name"] == name:
            while next(y for y in n("pcs") if y["id"] == x["id"])["busy"]: time.sleep(1)  # old versions are removed after a backup
            n.job(n("pcs/%s?confirm=%s" % (x["id"], name), method="DELETE"))
def live(id): return next(x for x in n("pcs") if x["id"] == id)["live"]
def wait(what, fn, limit=90):
    t = time.time()
    while time.time() - t < limit:
        if fn(): break
        time.sleep(1)
    check(what, fn(), "after %d s" % (time.time() - t)); print("  ", int(time.time() - t), "s", flush=True)
def bad(why): return [x for x in n("pcs/refused") if x["why"] == why]
def told(word): return [e["msg"] for e in n("events") if word in e["msg"] and e["t"] > start]
start = max((e["t"] for e in n("events")), default="")
host = {k: pc(k, "hostname") for k in P}; print("  ", host)
ids = {}
for k in P:
    drop("k-" + k); pc(k, "mkdir -p /srv/k && date > /srv/k/f; [ ! -x %s ] || %s uninstall" % (B, B))
    r = post("pcs", {"name": "k-" + k, "volume": vol, "enabled": False, "schedule": {"every": "daily", "hour": 1}, "keep": {"last": 3}, "plan": {"what": "paths", "paths": ["/srv/k"]}})
    ids[k] = r["id"]; pc(k, "for i in 1 2 3 4 5 6 7 8 9; do curl -fsSk -o /dev/null https://%s:5510/install.sh && exit; sleep 1; done; exit 1" % HOST)  # the port opens with the first computer
    pc(k, r["command"].replace("| sudo sh", "| sh")); wait(k + " is connected", lambda: live(r["id"])["report"].get("name") == host[k])
one, two = ids["one"], ids["two"]
check("the NAS sees one address for both", live(one)["from"] == live(two)["from"], live(one)["from"])
check("nothing is refused", not n("pcs/refused"), n("pcs/refused"))

print("- the key of one is replaced")
if len(sys.argv) > 2:  # with an old program that tries every minute
    pc("one", "systemctl disable --now nas-agent; cat > %s.x; chmod 755 %s.x; mv %s.x %s; %s version" % (B, B, B, B, B), f=sys.argv[2])
new = post("pcs/%s/code" % one, {}); t0 = time.time()
if len(sys.argv) > 2: pc("one", "systemctl restart nas-agent"); print("   program", pc("one", B + " version"))
wait("the page names the computer", lambda: [x for x in bad("old") if x["pc"] == one and x["claim"] == host["one"]], 120); print("  ", n("pcs/refused"))
out = pc("one", B + " status; true"); print("  ", out.replace("\n", " | "))
while time.time() - t0 < (720 if not quick else 1):
    s = live(two)["seen"]; n("pcs/%s/run" % two, {}); wait("the other one makes a backup", lambda: live(two)["last"] and not live(two)["want"] and live(two)["last"]["state"] == "done" and live(two)["seen"] != s)
    if told("k-one") and time.time() - t0 > 660: break
    time.sleep(1 if quick else 60)
m = told("k-one"); m = [x for x in m if "金鑰" in x]; quick or check("told once", len(m) == 1 and host["one"] in m[0], m); print("  ", m)
check("nothing says blocked", not told("封鎖"), told("封鎖"))

print("- the new program")
pc("one", new["command"].replace("| sudo sh", "| sh")); wait("connected at once", lambda: time.time() - t0 > 0 and not bad("old") and live(one)["report"]["version"] != "" and "connected" in pc("one", B + " status"), 40)
n("pcs/%s/run" % one, {}); wait("it makes a backup", lambda: (live(one)["last"] or {}).get("state") == "done")

print("- one is deleted")
drop("k-one"); wait("the page says so", lambda: [x for x in bad("gone") if x["name"] == "k-one" and x["claim"] == host["one"] and x["lan"]]); print("  ", n("pcs/refused"))
out = pc("one", B + " status"); check("the computer says why", "已經從 NAS 刪除" in out, out)
out = pc("one", B + " backup; echo code $?"); check("a backup by hand is refused with the reason", "已經從 NAS 刪除" in out and "code 1" in out, out)
r = pc("one", new["command"].replace("| sudo sh", "| sh"), ok=False); check("installing with a dead code says why", "已經從 NAS 刪除" in r, r)

print("- somebody tries keys")
def hello(id, key):
    a = base64.b64encode((id + ":" + key).encode()).decode()
    return pc("two", "curl -sk -o /dev/null -w '%%{http_code}' -H 'Authorization: Basic %s' https://%s:5510/hello" % (a, HOST))
codes = [hello("h%d" % i, "x") for i in range(32)]; check("many different keys have to wait", codes[0] == "401" and codes[-1] == "429", codes)
time.sleep(1); s = live(two)["seen"]; wait("the good computer goes on", lambda: live(two)["seen"] != s); check("its status too", "connected" in pc("two", B + " status"))
pc("one", B + " uninstall"); pc("two", B + " uninstall"); drop("k-two")
print("failures:", check.bad)
