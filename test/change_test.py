"""Every change of a volume: disks in and out, levels up and down. Wipes NASDISK1-8. usage: change_test.py md|raid0|hybrid|zfs|move"""
import hashlib, os, subprocess, sys, threading
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def vol(v): return next(x for x in n("volumes") if x["name"] == v)
def names(ids): return [d["name"] for i in ids for d in n("disks") if d["id"] == i]
def ask(v, id, new=(), drop=(), level=""): return n(f"volumes/{v}/change/check", {"id": id, "disks": list(new), "drop": names(drop), "level": level}, ok=False)
def go(v, id, new=(), drop=(), level="", wait=True):
    c, p = ask(v, id, new, drop, level)
    if c != 200 or p["blocked"]: check(f"{id} can start", False, p); sys.exit(1)
    r = {"id": id, "token": p["token"], "accept": [k["id"] for k in p["risks"]], "confirm": v}
    c, j = n(f"volumes/{v}/change", {**r, "accept": r["accept"][1:]}, ok=False); check(f"{id}: every risk must be accepted", c != 200, j)
    c, j = n(f"volumes/{v}/change", {**r, "confirm": ""}, ok=False); check(f"{id}: name must be typed", c != 200, j)
    j = n(f"volumes/{v}/change", r)
    return (n.job(j, ok=False, limit=900), p) if wait else (j, p)
class Data:
    """A big file, and a writer that never stops."""
    def __init__(s, v, share):
        s.v, s.s = v, share
        n("shares", {"create": True, "name": share, "volume": v, "perms": {"g:nasusers": "rw"}, "nfs": [], "lock": {}})
        s.d = os.urandom(48 << 20); assert n.raw("PUT", f"/api/files/put?path=/{share}/big", s.d)[0] == 200
        vm(f"sync; systemd-run --quiet --unit=w-{share} sh -c 'i=0; while :; do i=$((i+1)); echo $i >> /{v}/{share}/log; sync -f /{v}/{share}; sleep 0.2; done'")
    def same(s): vm("echo 3 > /proc/sys/vm/drop_caches"); return n.raw("GET", f"/api/files/get?path=/{s.s}/big")[1] == s.d
    def log(s): l = vm(f"cat /{s.v}/{s.s}/log").split(); return l == [str(i + 1) for i in range(len(l))] and len(l)
    def stop(s): vm(f"systemctl stop w-{s.s}")
def step(d, what, id, level, count, bigger=None, **k):
    a = vol(d.v); t = time.time(); (j, p) = go(d.v, id, **k); b = vol(d.v)
    check(f"{what} ({time.time() - t:.0f} s)", j["state"] == "done" and b["level"] == level and b["health"] == "healthy", (j["error"], j["log"][-1200:], b["level"], b["health"]))
    m = n(f"volumes/{d.v}/change")["members"]; check("  disks", len(m) == count and not set(names(k.get("drop", ()))) & set(m), m)
    if bigger is not None: check("  size", {1: b["size"] > a["size"] * 1.2, 0: abs(b["size"] - a["size"]) < a["size"] * .03, -1: b["size"] < a["size"] * .9}[bigger], (a["size"], b["size"])); check("  size as announced", abs(p["after"]["size"] - b["size"]) < b["size"] * .08, (p["after"]["size"], b["size"]))
    check("  data intact, writing went on", d.same() and d.log(), vm(f"tail -3 /{d.v}/{d.s}/log"))
D = lambda *a: [f"NASDISK{i}" for i in a]
def make(**k): return n.job(n("volumes", {"wipe": True, **k}))
def newest(): return n("volumes")[-1]["name"]
def drop(d):
    d.stop(); n(f"shares/{d.s}?confirm={d.s}", method="DELETE"); n.job(n(f"volumes/{d.v}?confirm={d.v}", method="DELETE"))
w = sys.argv[1]
if w == "md":
    make(kind="md", level="basic", fs="btrfs", disks=D(1)); d = Data(newest(), "c1")
    step(d, "Basic to RAID 1", "to:raid1", "raid1", 2, 0, new=D(2)); step(d, "RAID 1 to RAID 5", "to:raid5", "raid5", 3, 1, new=D(3))
    c, p = ask(d.v, "remove", drop=D(1)); check("RAID 5 with three disks cannot lose one", c != 200, p)
    step(d, "RAID 5 to RAID 6", "to:raid6", "raid6", 4, 0, new=D(4)); step(d, "RAID 6 to RAID 5, first disk out", "to:raid5", "raid5", 3, 0, drop=D(1))
    step(d, "RAID 5, one more disk", "add", "raid5", 4, 1, new=D(1)); step(d, "RAID 5, second disk out", "remove", "raid5", 3, -1, drop=D(2))
    step(d, "RAID 5 to RAID 1", "to:raid1", "raid1", 2, -1, drop=D(3)); step(d, "RAID 1 to Basic", "to:basic", "basic", 1, 0, drop=D(4)); drop(d)
if w == "raid0":
    make(kind="md", level="raid0", fs="xfs", disks=D(5, 6)); d = Data(newest(), "c2"); step(d, "RAID 0 to RAID 5", "to:raid5", "raid5", 3, 0, new=D(7)); c, p = ask(d.v, "to:raid1", drop=D(5)); check("XFS cannot shrink", c != 200 and "XFS" in p["error"], p); drop(d)
if w == "zfs":
    make(kind="zfs", level="stripe", disks=D(5)); d = Data(newest(), "c3")
    step(d, "single disk to mirror", "to:mirror", "mirror", 2, 0, new=D(6)); step(d, "mirror to striped mirrors", "to:raid10", "raid10", 4, 1, new=D(7, 8))
    c, p = ask(d.v, "remove", drop=D(5, 7)); check("half mirrors cannot be taken out", p.get("blocked"), p)
    step(d, "one mirror out", "remove", "mirror", 2, -1, drop=D(5, 6)); step(d, "third copy", "add", "mirror", 3, 0, new=D(5)); step(d, "a copy out", "remove", "mirror", 2, 0, drop=D(7))
    step(d, "mirror to single disk", "to:stripe", "stripe", 1, 0, drop=D(8)); drop(d)
print("failures:", check.bad)
