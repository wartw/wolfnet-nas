"""Failing disks must not get into a change. smartctl is wrapped so that healthy test disks report damage. Needs a RAID 1 or 5 and two free disks; leaves it with one level or disk more. usage: smart_test.py VOLUME"""
import json, os, subprocess, sys, time
from nasapi import *
VM = os.environ.get("NAS_VM", "/tmp/vm") + "/s.sh"
def vm(c, i=None): r = subprocess.run([VM, c], capture_output=True, text=True, input=i or ""); return (r.stdout + r.stderr).strip()
WRAP = r'''#!/usr/bin/python3
import json, os, subprocess, sys
r = subprocess.run(["/usr/sbin/smartctl", *sys.argv[1:]], capture_output=True, text=True); out = r.stdout
f = "/run/fakesmart/" + os.path.basename(sys.argv[-1])
if "-j" in sys.argv and os.path.exists(f):
    j, x = json.loads(out), json.load(open(f)); t = j.setdefault("ata_smart_attributes", {}).setdefault("table", [])
    for k, v in x.get("raw", {}).items():
        t[:] = [a for a in t if a["id"] != int(k)] + [{"id": int(k), "name": "FAKE", "value": 100, "when_failed": "", "raw": {"value": v}}]
    if "test" in x: j.setdefault("ata_smart_data", {}).setdefault("self_test", {})["status"] = {"value": x["test"], "string": "fake"}
    out = json.dumps(j)
sys.stdout.write(out); sys.exit(r.returncode)
'''
def fake(**k):
    vm("rm -rf /run/fakesmart; mkdir /run/fakesmart")
    for d, x in k.items(): vm(f"cat > /run/fakesmart/{d}", json.dumps(x))
def forget(): vm("rm -f /var/lib/nasd/smart.json")  # so that the faked numbers are not seen as growth
def raw(**k): return {"raw": {a[1:]: v for a, v in k.items()}}
n = NAS()
def login():
    for _ in range(40):
        try: return n("login", {"name": "amy", "password": "amy-pass-123"})
        except OSError: time.sleep(3)
login(); V = sys.argv[1]
me = lambda: next(v for v in n("volumes") if v["name"] == V)
ds = n("disks"); mine = [d["name"] for d in ds if d.get("volume") == V]; free = [d for d in ds if d["use"] == "free"]; F = free[0]
vm("cat > /usr/local/sbin/smartctl; chmod 755 /usr/local/sbin/smartctl; systemctl restart nasd; sleep 8", WRAP); login()
def plan(id, new=(F["id"],), drop=()): return n(f"volumes/{V}/change/check", {"id": id, "disks": list(new), "drop": list(drop)})
def text(p, s): return " ".join(c["text"] for c in p["checks"] if c["state"] == s)
try:
    fake(); ids = [o["id"] for o in n(f"volumes/{V}/change")["options"]]; print(ids); up = next(i for i in ids if "raid5" in i or "raid6" in i); L0, L1 = me()["level"], up.split(":")[1]
    p = plan(up); check("healthy disks pass", not p["blocked"] and "門檻" in text(p, "ok"), p)
    fake(**{mine[0]: raw(a197=1)}); p = plan(up); check("unreadable sector on a member blocks", p["blocked"] and mine[0] in text(p, "block"), p)
    fake(**{mine[0]: raw(a5=3)}); forget(); p = plan(up); check("few replaced sectors only warn", not p["blocked"] and mine[0] in text(p, "warn"), p)
    fake(**{mine[0]: raw(a5=10)}); forget(); check("at the limit it blocks", plan(up)["blocked"])
    n("health", {"realloc": 50, "temp": 55, "wear": 90}); check("the limit can be changed", not plan(up)["blocked"]); n("health", {"realloc": 10, "temp": 55, "wear": 90})
    c, j = n("health", {"realloc": 0, "temp": 55, "wear": 90}, ok=False); check("no limit is refused", c != 200, j)
    fake(**{F["name"]: raw(a5=1)}); p = plan(up); check("a new disk may have none", p["blocked"], p)
    c, j = n("volumes", {"disks": [F["id"]], "kind": "md", "level": "basic", "fs": "btrfs"}, ok=False); check("no new volume on it", c != 200 and "風險" in str(j), j)
    if sys.argv[2:] == ["quick"]: raise SystemExit(f"failures: {check.bad}")
    d = next(d for d in n("disks") if d["name"] == mine[0]); vm(f"systemctl stop nasd; python3 - <<'P'\nimport json\np='/var/lib/nasd/smart.json'; m=json.load(open(p)); m['{d['id']}']=[dict(day='2026-12-20',r=1,b=0,c=0)]; json.dump(m,open(p,'w'))\nP\nsystemctl start nasd; sleep 8"); login()
    fake(**{mine[0]: raw(a5=3)}); p = plan(up); check("growing damage blocks", p["blocked"] and "增加 2" in text(p, "block"), p)
    vm("rm /var/lib/nasd/smart.json"); fake(**{mine[0]: raw(a197=1)}); time.sleep(75)
    check("told about it", any("風險" in e.get("text", e.get("msg", "")) for e in n("events")[:15]), n("events")[:4])
    fake(); p = plan(up); fake(**{mine[0]: {"test": 121}})
    j = n.job(n(f"volumes/{V}/change", {"id": up, "disks": [F["id"]], "token": p["token"], "accept": [k["id"] for k in p["risks"]], "confirm": V}), 600, ok=False)
    check("failed self-test stops before any change", j["state"] == "failed" and "沒有" in j["error"] and me()["level"] == L0, (j, me()))
    fake(); p = plan(up); j = n.job(n(f"volumes/{V}/change", {"id": up, "disks": [F["id"]], "token": p["token"], "accept": [k["id"] for k in p["risks"]], "confirm": V}), 1500, ok=False)
    check("healthy disks are tested, then changed", j["state"] == "done" and "檢測通過" in j["log"] and me()["level"] == L1, (j, me()))
finally:
    vm("rm -rf /usr/local/sbin/smartctl /run/fakesmart; systemctl restart nasd; sleep 5")
print("failures:", check.bad)
