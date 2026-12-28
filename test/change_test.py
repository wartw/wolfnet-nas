"""Every change of a volume: disks in and out, levels up and down. Wipes NASDISK1-8. usage: change_test.py md|raid0|zfs|move|crash|hybrid (hybrid needs NASDISK7-8 larger than the rest)"""
import hashlib, os, subprocess, sys, threading
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def vol(v): return next(x for x in n("volumes") if x["name"] == v)
def names(ids): return [d["name"] for i in ids for d in n("disks") if d["id"] == i]
def ask(v, id, new=(), drop=(), level=""): return n(f"volumes/{v}/change/check", {"id": id, "disks": list(new), "drop": names(drop), "level": level}, ok=False)
def go(v, id, new=(), drop=(), level="", wait=True):
    c, p = ask(v, id, new, drop, level)
    while c == 200 and p["blocked"] and any("初始同步" in x["text"] for x in p["checks"]): time.sleep(5); c, p = ask(v, id, new, drop, level)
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
    def log(s, gap=False):
        l = [int(x) for x in vm(f"cat /{s.v}/{s.s}/log").split()]; j = [(a, b) for a, b in zip(l, l[1:]) if b != a + 1]
        if j: print("   writer paused at", j)
        return len(l) > 5 and l[0] == 1 and (not j or gap and len(j) == 1 and j[0][1] > j[0][0])
    def stop(s): vm(f"systemctl stop w-{s.s}")
def step(d, what, id, want, count, bigger=None, gap=False, **k):
    a = vol(d.v); t = time.time(); (j, p) = go(d.v, id, **k); b = vol(d.v)
    check(f"{what} ({time.time() - t:.0f} s)", j["state"] == "done" and b["level"] == want and b["health"] == "healthy", (j.get("error"), j["log"][-1200:], b["level"], b["health"]))
    m = n(f"volumes/{d.v}/change")["members"]; check("  disks", len(m) == count and not set(names(k.get("drop", ()))) & set(m), m)
    if bigger is not None: check("  size", {1: b["size"] > a["size"] * 1.2, 0: abs(b["size"] - a["size"]) < a["size"] * .03, -1: b["size"] < a["size"] * .9}[bigger], (a["size"], b["size"])); check("  size as announced", abs(p["after"]["size"] - b["size"]) < b["size"] * .08, (p["after"]["size"], b["size"]))
    check("  data intact", d.same()); check("  writing went on" if not gap else "  one pause, nothing lost before or after it", d.log(gap), vm(f"tail -3 /{d.v}/{d.s}/log"))
D = lambda *a: [f"NASDISK{i}" for i in a]
def make(**k): return n.job(n("volumes", {"wipe": True, **k}))
def newest(): return n("volumes")[-1]["name"]
def drop(d):
    d.stop(); n(f"shares/{d.s}?confirm={d.s}", method="DELETE"); n.job(n(f"volumes/{d.v}?confirm={d.v}", method="DELETE"))
w = sys.argv[1]
vm("systemctl stop 'w-*'")
for x in n("shares"): n(f"shares/{x['name']}?confirm={x['name']}", method="DELETE")
for x in n("volumes"): n.job(n(f"volumes/{x['name']}?confirm={x['name']}", method="DELETE"))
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
if w == "move":
    make(kind="zfs", level="raidz1", disks=D(1, 2, 3)); d = Data(newest(), "c4"); v = d.v
    check("snapshot", n("shares/c4/snapshots", {}, ok=False)[0] == 200); n("shares", {"create": True, "name": "vaultm", "volume": v, "perms": {"g:nasusers": "rw"}, "nfs": [], "lock": {"mode": "manual"}}, ok=False)
    snaps = vm(f"zfs list -Ho name -t snapshot -r {v}"); run = vm("systemctl is-active smbd nfs-server vsftpd docker nas-s3")
    c, p = ask(v, "move", new=D(4, 5, 6, 7), level="raidz2"); check("move is offered", c == 200 and not p["blocked"], p)
    c, p2 = ask(v, "add", new=D(4, 5, 6)); check("a second group is offered", c == 200, p2)
    step(d, "RAID-Z1 to RAID-Z2 on new disks", "move", "raidz2", 4, None, gap=True, new=D(4, 5, 6, 7), level="raidz2")
    check("snapshots came along", snaps and set(snaps.split()) <= set(vm(f"zfs list -Ho name -t snapshot -r {v}").split()), snaps)
    check("old copy still there", "old-" + v in vm("zpool import -d /dev/disk/by-id"), vm("zpool import -d /dev/disk/by-id")[-600:])
    check("shares serve again", vm("systemctl is-active smbd nfs-server vsftpd docker nas-s3") == run and "active" in run.split(), run)
    c, p = ask(v, "add", new=D(1, 2)); check("group with another size of parity is refused", c != 200 or p["blocked"], p)
    n("shares/vaultm?confirm=vaultm", method="DELETE"); drop(d)
if w == "crash":
    # the power goes out in the middle of a reshape, and again while it shrinks
    def outage(d, id, level, new=(), dr=()):
        vm("echo 4000 > /proc/sys/dev/raid/speed_limit_max; echo 100 > /proc/sys/dev/raid/speed_limit_min")
        while ask(d.v, id, new, dr)[1].get("blocked", True) and vm("grep -c resync /proc/mdstat") != "0": time.sleep(5)
        j, p = go(d.v, id, new=new, drop=dr, wait=False)
        for i in range(200):
            m = vm("cat /proc/mdstat")
            if "reshape =" in m and not any(f"reshape =  {x}." in m for x in "0123"): break
            time.sleep(1)
        else: check("reshape started", False, m); sys.exit(1)
        print([l for l in m.splitlines() if "reshape" in l]); pid = int(open("/tmp/vm/pid").read()); os.kill(pid, 9); subprocess.run(["/tmp/vm/start.sh", "keep"], stderr=subprocess.DEVNULL)
        t = time.time()
        while time.time() - t < 420:
            try:
                n("login", {"name": "amy", "password": "amy-pass-123"}); break
            except (SystemExit, OSError): time.sleep(4)
            # The emulated machine sometimes panics in the first seconds, before any disk is used.
            if "Kernel panic" in open("/tmp/vm/console.log", errors="replace").read(): print("(emulator panic, started again)"); subprocess.run(["/tmp/vm/start.sh", "keep"], stderr=subprocess.DEVNULL)
        t = time.time()
        # An array that must be started with its backup file takes a little longer.
        while time.time() - t < 240 and vol(d.v)["health"] == "failed": time.sleep(3)
        check(f"{id}: volume back after the power cut", vol(d.v)["health"] != "failed", vol(d.v)); check("  data readable during the change", d.same())
        t = time.time()
        while time.time() - t < 600 and not (vol(d.v)["level"] == level and vol(d.v)["health"] == "healthy" and not vol(d.v).get("goal")): time.sleep(5)
        x = vol(d.v); m = n(f"volumes/{d.v}/change")["members"]
        check(f"  finished on its own as {level}", x["level"] == level and x["health"] == "healthy" and not x.get("goal"), (x, vm("cat /proc/mdstat; journalctl -u nasd -n 15 --no-pager -o cat")))
        check("  data intact", d.same() and d.log()); check("  right disks", not set(names(dr)) & set(m), m)
        check("  file system clean", "no error" in vm(f"btrfs scrub start -B /{d.v}").lower() , vm(f"btrfs scrub status /{d.v}"))
    make(kind="md", level="raid5", fs="btrfs", disks=D(1, 2, 3)); d = Data(newest(), "c5")
    if os.environ.get("ONLY") == "remove": go(d.v, "add", new=D(4)); outage(d, "remove", "raid5", dr=D(2)); d.stop(); drop(d); print("failures:", check.bad); sys.exit()
    outage(d, "add", "raid5", new=D(4)); outage(d, "to:raid6", "raid6", new=D(5)); outage(d, "to:raid5", "raid5", dr=D(1)); outage(d, "remove", "raid5", dr=D(2)); d.stop(); drop(d)
if w == "hybrid":
    make(kind="md", level="hybrid1", fs="btrfs", disks=D(1, 2)); d = Data(newest(), "c6")
    step(d, "third equal disk", "add", "hybrid1", 3, 1, new=D(3))
    c, p = ask(d.v, "add", new=D(7)); check("one larger disk is offered", c == 200, p); step(d, "larger disk", "add", "hybrid1", 4, 1, new=D(7)); step(d, "second larger disk adds a layer", "add", "hybrid1", 5, 1, new=D(8)); drop(d)
print("failures:", check.bad)
