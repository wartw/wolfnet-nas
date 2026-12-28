"""A new system disk after one was lost: run against a NAS from the ISO that started without one of its two system disks and has a blank one instead. usage: sysdisk_test.py KIND(raid1|zfs)"""
import sys, time
from nasapi import *
n = NAS(); W = {"name": "amy", "password": "amy-pass-123"}
if n("hello")["setup"]: n("setup", W, ok=False)
n("login", W)
m = n("sysdisk"); print(m); check("a missing system disk is seen", m["kind"] == sys.argv[1] and m["health"] == "degraded" and sum(d["ok"] for d in m["disks"]) == 1, m)
for _ in range(20):
    if any("系統硬碟少了一顆" in str(e) for e in n("events")): break
    time.sleep(6)
check("told about it", any("系統硬碟少了一顆" in str(e) for e in n("events")), n("events")[:5])
ds = n("disks"); new = next(d for d in ds if d["use"] == "free" and d["size"] > 10 << 30); small = next(d for d in ds if d["use"] == "free" and d["size"] < 4 << 30)
def rep(d, confirm=None, old=""): return n("sysdisk/replace", {"disk": d["id"], "old": old, "confirm": d["name"] if confirm is None else confirm}, ok=False)
c, j = rep(small); check("a small disk is refused", c != 200 and "太小" in str(j), j)
c, j = rep(new, "x"); check("needs the name", c != 200, j)
c, j = rep(new, None, m["disks"][0]["name"] if m["disks"][0]["ok"] else m["disks"][1]["name"]); check("the last good disk stays", c != 200, j)
c, j = rep(new); check("starts", c == 200, j)
if c == 200: j = n.job(j, 3000, ok=False); check("done", j["state"] == "done", (j.get("error"), j["log"][-1500:]))
m = n("sysdisk"); print(m); check("whole again", m["health"] in ("healthy", "rebuilding") and all(d["ok"] for d in m["disks"]) and len(m["disks"]) == 2, m)
print("failures:", check.bad)
