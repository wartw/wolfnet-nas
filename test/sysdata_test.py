"""Data on the system disk, against a disposable NAS made with the ISO.
usage: NAS_SH="command that runs its argument as root in the NAS" sysdata_test.py STEP...
  make FS      a volume next to the system, after every risk is accepted; it is filled up and the system keeps its room
  mark         puts a file with a known sum in the share
  same         the file is still right
  adopt        after a new installation: the volume is still there and comes back
  replace NEW  the first system disk goes, the one with serial NEW takes over, with the data
  heal NEW     like replace, for a disk that is gone already
  drop         deletes the volume; the system stays as it was
  grow         gives the room to the system
  none         a NAS from before 0.7.12: no offer, and nothing can be forced"""
import os, shlex, subprocess, sys, time
from nasapi import *
W = {"name": "amy", "password": "amy-pass-123"}
n = NAS()
for _ in range(100): # it may just have started
    try: n("hello"); break
    except OSError: time.sleep(3)
if n("hello")["setup"]: n("setup", W, ok=False)
n("login", W)
def sh(c): return subprocess.run(shlex.split(os.environ["NAS_SH"]) + [c], stdout=subprocess.PIPE, text=True).stdout.strip()
def room(): return n("sysdisk")["data"]
def free(p): return int(sh(f"stat -f -c '%a %S' {p}").split()[0]) * int(sh(f"stat -f -c '%a %S' {p}").split()[1])
def vol(): return next((v for v in n("volumes") if v["onSystem"] == "yes"), None)
def table(d): return sh(f"sfdisk --dump /dev/{d} | grep -v last-lba")
def whole(limit=3000):
    t = time.time()
    while time.time() - t < limit:
        m, v = n("sysdisk"), vol()
        if m["health"] == "healthy" and (not v or v["health"] == "healthy" and v["progress"] < 0): return True
        time.sleep(3)
    return False
a = sys.argv[1:]
while a:
    step = a.pop(0); print("==", step, flush=True)
    if step == "make":
        fs, r = a.pop(0), room(); print({k: r[k] for k in ("state", "size", "system", "disks", "mirror")})
        check("there is room", r["state"] == "free" and r["size"] > 10 << 30, r)
        all_ = [x["id"] for x in r["risks"]]; q = {"fs": fs, "accept": all_, "confirm": r["disks"][0]}
        for name, bad in (("no risk", {"accept": []}), ("one risk short", {"accept": all_[:-1]}), ("no name", {"confirm": ""}), ("no such file system", {"fs": "ntfs"})):
            c, j = n("sysdisk/volume", {**q, **bad}, ok=False); check("refused: " + name, c != 200, j)
        d = next(x for x in n("disks") if x["name"] == r["disks"][0]); check("the disk belongs to the system", d["use"] == "system", d)
        c, j = n("volumes", {"kind": "md", "level": "basic", "fs": "ext4", "disks": [d["id"]], "wipe": True}, ok=False); check("not to be taken as a whole", c != 200, j)
        before = table(r["disks"][0])
        n.job(n("sysdisk/volume", q), 600); v = vol(); print({k: v[k] for k in ("name", "level", "fs", "size", "health", "actions", "members")})
        check("volume", v["mounted"] and v["fs"] == fs and v["level"] == {True: {"zfs": "mirror"}.get(fs, "raid1"), False: {"zfs": "stripe"}.get(fs, "basic")}[r["mirror"]] and v["actions"] == ["scrub"], v)
        check("the table is as before", table(r["disks"][0]) == before)
        d = next(x for x in n("disks") if x["name"] == r["disks"][0]); check("shown as both", d["use"] == "system" and d["volume"] == v["name"], d)
        check("not offered again", room()["state"] == "used" and room()["volume"] == v["name"], room())
        c, j = n(f"volumes/{v['name']}/change", ok=False); check("no change of mode", c != 200 and "系統碟" in str(j), j)
        c, j = n("sysdisk/grow", {"confirm": r["disks"][0]}, ok=False); check("not given to the system meanwhile", c != 200, j)
        if "data" not in [s["name"] for s in n("shares")]: n("shares", {"create": True, "name": "data", "volume": v["name"], "perms": {"g:nasusers": "rw"}, "nfs": [], "lock": {}})
        was, d = free("/"), f"/{v['name']}/data"
        if fs == "zfs": sh(f"zfs set compression=off {v['name']}; dd if=/dev/zero of={d}/big bs=1M count=2000; sync")
        else: sh(f"fallocate -l $(($(stat -f -c '%a*%S' {d})-268435456)) {d}/big; dd if=/dev/zero of={d}/big2 bs=1M count=2000 oflag=direct; sync")
        print("left on the volume", free("/" + v["name"]) >> 20, "MB, change of /", (was - free("/")) >> 20, "MB"); check("a full volume takes nothing from the system", was - free("/") < 300 << 20 and (fs == "zfs" or free("/" + v["name"]) < 400 << 20))
        sh(f"rm -f {d}/big*; sync")
    elif step == "mark":
        p = f"/{vol()['name']}/data/keep"; sh(f"head -c 300M /dev/urandom > {p}; sync; md5sum < {p} > {p}.md5; sync"); check("written", len(sh(f"cat {p}.md5")) > 30)
    elif step == "same":
        p = f"/{vol()['name']}/data/keep"; check("the data is right", sh(f"echo 3 > /proc/sys/vm/drop_caches; md5sum < {p}") == sh(f"cat {p}.md5") != "", sh(f"ls -la {p}*"))
    elif step == "adopt":
        r = room(); check("something from before", r["state"] == "old", r); q = {"fs": "btrfs", "accept": [x["id"] for x in r["risks"]], "confirm": r["disks"][0]}
        c, j = n("sysdisk/volume", q, ok=False); check("not overwritten without a word", c != 200 and "之前的資料" in str(j), j)
        f = n("foreign"); print([(x["name"], x["disks"], x["shares"], x["known"]) for x in f]); check("offered", len(f) == 1 and f[0]["known"], f)
        n.job(n(f"foreign/{f[0]['id']}/adopt", {"key": ""}), 300); check("back", vol()["mounted"] and "data" in [s["name"] for s in n("shares")], vol())
    elif step in ("replace", "heal"):
        new, m, v = a.pop(0), n("sysdisk"), vol(); d = next(x for x in n("disks") if x["serial"] == new); old = m["disks"][0]["name"] if step == "replace" else ""
        if step == "replace" and m["health"] != "healthy": check("whole before", whole())
        print("from", old or "-", "to", d["name"], "need", m["need"], "has", d["size"]); check("a disk of the same size fits", m["need"] <= d["size"], m)
        t = time.time(); j = n.job(n("sysdisk/replace", {"disk": d["id"], "old": old, "confirm": d["name"]}), 6000, ok=False); print(f"{time.time() - t:.0f} s"); check("done", j["state"] == "done", (j.get("error"), j["log"][-1500:]))
        check("whole", whole(60), n("sysdisk")); v = vol()
        if not v: check("the new disk has the same parts", [l.split("start")[-1].split("uuid")[0] for l in table(d["name"]).splitlines()[5:-1]] == [l.split("start")[-1].split("uuid")[0] for l in table(m["disks"][-1]["name"]).splitlines()[5:-1]], table(d["name"])); continue
        print(v["members"]); check("the data moved along", d["name"] in [x["disk"] for x in v["members"]] and old not in [x["disk"] for x in v["members"]] and len(v["members"]) == 2, v["members"])
    elif step == "drop":
        v, d = vol(), room()["disks"]; was = [table(x) for x in d]
        for s in n("shares"): n(f"shares/{s['name']}?confirm={s['name']}", method="DELETE")
        for _ in range(60): # the weekly tidying may be at it
            j = n.job(n(f"volumes/{v['name']}?confirm={v['name']}", method="DELETE"), 300, ok=False)
            if j["state"] == "done" or "正在檢查" not in j["error"]: break
            time.sleep(10)
        check("deleted", j["state"] == "done", j); check("gone, and the room is free again", room()["state"] == "free", room()); check("the tables are as before", [table(x) for x in d] == was)
        check("the system is fine", n("sysdisk")["health"] == "healthy" and sh("mount | grep -c ' /boot '") == "1")
    elif step == "grow":
        r, was = room(), free("/"); c, j = n("sysdisk/grow", {"confirm": "x"}, ok=False); check("needs the name", c != 200)
        n.job(n("sysdisk/grow", {"confirm": r["disks"][0]}), 600); print("room of / before and after", was >> 30, free("/") >> 30, "GiB"); check("the system has the room", free("/") - was > r["size"] * 0.9)
        check("nothing left to offer", room()["state"] == "none", room()); print(sh(f"sgdisk -v /dev/{r['disks'][0]} | tail -2; sfdisk --dump /dev/{r['disks'][0]} | tail -2"))
    elif step == "none":
        r = room(); check("no offer", r["state"] == "none", r)
        for p, q in (("sysdisk/volume", {"fs": "btrfs", "accept": ["lost", "wear", "slow", "backup"], "confirm": r["disks"][0]}), ("sysdisk/grow", {"confirm": r["disks"][0]})):
            c, j = n(p, q, ok=False); check("refused: " + p, c != 200, j)
    else: raise SystemExit(__doc__)
print("failures:", check.bad); sys.exit(check.bad > 0)
