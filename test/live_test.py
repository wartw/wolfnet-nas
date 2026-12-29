"""The monitor per volume, with real md RAID and ZFS. Wipes the disks named NASDISK1 to NASDISK8 of a disposable VM.
make | rate [volume] | trouble | load, with NAS_PORT and VM (a command that runs its argument in the VM)."""
import sys, os, shlex, subprocess, threading
from nasapi import *
def vm(c): return subprocess.run([*shlex.split(os.environ["VM"]), c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
MB = 1 << 20

class Live:
    """Listens to /api/live and adds up what it says."""
    def __init__(s):
        s.lines = []; s.stop = False
        r = urllib.request.Request(BASE + "/api/live", headers={"X-NAS": "1"})
        s.f = n.o.open(r, timeout=60); s.t = threading.Thread(target=s.run, daemon=True); s.t.start()
    def run(s):
        for l in s.f:
            s.lines.append((time.time(), json.loads(l), len(l)))
            if s.stop: break
    def close(s): s.stop = True; s.t.join(10); s.f.close()
    def unit(s, id): return next((u for u in s.lines[-1][1]["units"] if u["id"] == id), None)
    def total(s, id, k):
        """Bytes: each line holds the speed over the last second, and there are four a second."""
        t = 0
        for (_, a, _), (_, b, _) in zip(s.lines, s.lines[1:]):
            t += next((u[k] for u in b["units"] if u["id"] == id), 0) * (b["t"] - a["t"]) / 1000
        return t

step = sys.argv[1]
if step == "make":
    n.job(n("volumes", {"kind": "md", "level": "raid5", "fs": "btrfs", "disks": ["NASDISK1", "NASDISK2", "NASDISK3"], "wipe": True}), 600)
    n.job(n("volumes", {"kind": "zfs", "level": "raidz1", "fs": "", "disks": ["NASDISK4", "NASDISK5", "NASDISK6"], "wipe": True}), 600)
    print([(v["name"], v["level"], v["health"], v["size"]) for v in n("volumes")])
if step == "rate":
    all_, vols = n("volumes"), [v for v in n("volumes") if v["mounted"] and v["name"] in (sys.argv[2:] or [v["name"]])]
    l = Live(); time.sleep(4)
    print([(u["id"], u["n"], u["u"], u["s"], u.get("h")) for u in l.lines[-1][1]["units"]])
    size = 200
    for v in vols:
        name = v["name"]; l.lines.clear()
        vm(f"dd if=/dev/urandom of=/{name}/t.bin bs=1M count={size} conv=fsync 2>/dev/null; sync"); time.sleep(4)
        w = l.total(name, "w") / MB; other = [l.total(x["name"], "w") / MB for x in all_ if x["name"] != name]
        phys = sum(b["w"] * (b["t"] - a["t"]) / 1000 for (_, a, _), (_, b, _) in zip(l.lines, l.lines[1:])) / MB
        check(f"{name}: wrote {size} MB, the monitor counts {w:.0f} MB (its disks {phys:.0f} MB)", .97 * size < w < 1.12 * size, w)
        check(f"{name}: the others stay quiet", all(x < 10 for x in other), other)
        # from the cache, then from the disks
        l.lines.clear(); vm(f"cat /{name}/t.bin > /dev/null"); time.sleep(2)
        r = l.total(name, "r") / MB; check(f"{name}: a read that memory answers counts {r:.0f} MB", r < 20, r)
        if v["kind"] == "zfs": vm(f"zfs unmount -a; zpool export {name} && zpool import -d /dev/disk/by-id {name}")
        else: vm("echo 3 > /proc/sys/vm/drop_caches")
        time.sleep(3); l.lines.clear(); vm(f"cat /{name}/t.bin > /dev/null"); time.sleep(3)
        r = l.total(name, "r") / MB; check(f"{name}: read {size} MB from the disks, the monitor counts {r:.0f} MB", .95 * size < r < 1.15 * size, r)
        vm(f"rm /{name}/t.bin")
    check("no swap", l.lines[-1][1]["swapOf"] == 0, l.lines[-1][1])
    vm("fallocate -l 300M /live.swap && chmod 600 /live.swap && mkswap /live.swap && swapon /live.swap"); time.sleep(3)
    s = l.lines[-1][1]; check("swap as in the VM", s["swapOf"] > 0 and s["swapOf"] == int(vm("awk '/SwapTotal/{print $2}' /proc/meminfo")) * 1024, s["swapOf"])
    l.close(); time.sleep(6); o = n("overview")
    check("history has every unit", all(len(u["read"]) == len(o["history"]) for u in o["units"]) and max(o["units"][0]["write"]) > MB, [u["id"] for u in o["units"]])
    check("swap in the details", o["swapTotal"] == s["swapOf"], o["swapTotal"]); vm("swapoff /live.swap; rm /live.swap")
    print([(d["name"], d["of"]) for d in o["disks"]])
if step == "trouble":
    l = Live(); time.sleep(3); vols = [v["name"] for v in n("volumes")]
    a, z = vols[0], vols[1]
    vm("d=$(ls /sys/block | grep ^md | head -1); mdadm /dev/$d --fail /dev/$(ls /sys/block/$d/slaves | head -1)")
    disk = vm(f"zpool status -P {z} | awk '/dev/{{print $1}}' | head -1"); vm(f"zpool offline {z} {disk}"); time.sleep(4)
    check("md degraded at once", l.unit(a)["h"] in ("degraded", "rebuilding"), l.unit(a))
    check("ZFS degraded at once", l.unit(z)["h"] == "degraded", l.unit(z))
    vm(f"zpool export {z}"); time.sleep(4)
    check("ZFS away", l.unit(z)["h"] == "failed" and l.unit(z)["w"] == 0, l.unit(z))
    vm(f"zpool import -d /dev/disk/by-id {z}; zpool online {z} {disk}"); time.sleep(22)
    check("ZFS back", l.unit(z)["h"] in ("healthy", "rebuilding"), l.unit(z))
    l.close()
if step == "load":
    # ticks of 10 ms in 10 seconds: a tenth of a percent of one core each
    def used(): return int(vm("p=/proc/$(systemctl show -p MainPID --value nasd)/stat; t() { awk '{print $14+$15}' $p; }; a=$(t); sleep 10; b=$(t); echo $((b-a))")) / 10
    time.sleep(3); idle = used(); l = Live(); one = used(); m = [Live() for _ in range(4)]; five = used()
    print(f"nasd uses {idle:.1f}% of a core alone, {one:.1f}% with one page open, {five:.1f}% with five; {sum(x[2] for x in l.lines) / len(l.lines):.0f} bytes a line, {len(l.lines) / (l.lines[-1][0] - l.lines[0][0]):.1f} lines a second")
print("failures:", check.bad)
sys.exit(check.bad > 0)
