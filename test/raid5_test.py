import sys, os, hashlib
from nasapi import *
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
D = {d["id"]: d for d in n("disks")}
def vol(): return next(v for v in n("volumes") if v["name"] == "volume2")
def drop(): n("shares/r5?confirm=r5", method="DELETE"); n.job(n("volumes/volume2?confirm=volume2", method="DELETE"))
def start(level, ids, fs):
    n.job(n("volumes", {"kind": "md", "level": level, "fs": fs, "disks": ids, "wipe": True}))
    n("shares", {"create": True, "name": "r5", "volume": "volume2", "perms": {}, "nfs": []})
    d = os.urandom(8 << 20); assert n.raw("PUT", "/api/files/put?path=/r5/d", d)[0] == 200
    return hashlib.sha256(d).digest()
same = lambda h: hashlib.sha256(n.raw("GET", "/api/files/get?path=/r5/d")[1]).digest() == h
if sys.argv[1] == "raid5":
    h = start("raid5", ["NASDISK4", "NASDISK5", "NASDISK6"], "ext4"); a = vol()["size"]
    check("RAID 5 holds two disks of data", 5.8e9 < a < 6.5e9, a)
    n.job(n("volumes/volume2/disk", {"action": "expand", "disks": ["NASDISK7"], "wipe": True}), limit=500)
    v = vol(); check("grew to three disks of data", v["size"] > a * 1.45 and len(v["members"]) == 4, v); check("data intact", same(h))
if sys.argv[1] == "hybrid":
    h = start("hybrid1", ["NASDISK4", "NASDISK5", "NASDISK7", "NASDISK8"], "xfs"); v = vol()
    check("mixed sizes: 3+3+5+5 GB gives about 11", 1.10e10 < v["size"] < 1.19e10, v["size"]); check("two arrays", len({m["role"] for m in v["members"]}) == 2, v)
    n.job(n("volumes/volume2/disk", {"action": "replace", "old": "sdd", "disks": ["NASDISK6"], "wipe": True}), limit=500)
    v = vol(); check("healthy disk swapped without degrading", "sdd" not in str(v["members"]) and v["health"] == "healthy", v); check("data intact", same(h))
if sys.argv[1] == "drop": drop(); check("disks free again", sum(d["use"] == "free" for d in n("disks")) == 5, [(d["name"], d["use"]) for d in n("disks")])
print("failures:", check.bad)
