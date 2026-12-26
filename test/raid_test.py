"""md RAID on disks 4-6 with btrfs: RAID 5 is made from 2+1 disks step by step. Destroys those disks."""
import sys, os, subprocess, hashlib
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def vol(): return next(v for v in n("volumes") if v["name"] != "volume1")
def settle(t=150):
    e = time.time() + t
    while time.time() < e:
        v = vol()
        if v["health"] == "healthy" and v["progress"] < 0: return v
        time.sleep(2)
    raise SystemExit("FAIL not healthy: " + str(v))
step = sys.argv[1]
if step == "make":     # basic -> RAID 1
    n.job(n("volumes", {"kind": "md", "level": "basic", "fs": "btrfs", "disks": ["NASDISK4"], "wipe": True}))
    v = vol(); check("basic volume mounted", v["mounted"] and v["size"] > 2.9e9, v)
    n("shares", {"create": True, "name": "keep", "volume": v["name"], "perms": {}, "nfs": []})
    d = os.urandom(20 << 20); open("/tmp/keep.sha", "w").write(hashlib.sha256(d).hexdigest())
    check("write", n.raw("PUT", "/api/files/put?path=/keep/d.bin", d)[0] == 200)
    n.job(n(f"volumes/{v['name']}/disk", {"action": "expand", "disks": ["NASDISK5"], "wipe": True}))
    v = settle(); check("became RAID 1 with two disks", v["level"] == "raid1" and len(v["members"]) == 2, v)
if step == "fail":     # pull a disk out, then replace it
    name = vol()["name"]; vm("echo 1 > /sys/block/sde/device/delete"); time.sleep(4)
    vm("dd if=/dev/zero of=/%s/keep/x bs=1M count=3 conv=fsync; rm /%s/keep/x" % (name, name)); time.sleep(3)
    v = vol(); check("missing disk is reported", v["health"] == "degraded", v)
    check("data readable while degraded", hashlib.sha256(n.raw("GET", "/api/files/get?path=/keep/d.bin")[1]).hexdigest() == open("/tmp/keep.sha").read())
    for _ in range(35):
        if "已降級" in str(n("events")): break
        time.sleep(2)
    check("degraded event", "已降級" in str(n("events")))
    n.job(n(f"volumes/{name}/disk", {"action": "replace", "old": "", "disks": ["NASDISK6"], "wipe": True}))
    v = settle(); check("rebuilt onto the new disk", sorted(m["disk"] for m in v["members"]) == ["sdd", "sdf"], v)
    vm("echo '- - -' | tee /sys/class/scsi_host/host*/scan"); time.sleep(3)
    print([(d["name"], d["use"], d["volume"]) for d in n("disks")])
print("failures:", check.bad)
