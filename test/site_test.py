"""Backs up the virtual machines of a KVM host over SSH (here the test NAS itself) and gets a disk back.
VM only. usage: site_test.py VOLUME SHARE"""
import sys, os, subprocess
from nasapi import *
VM = os.environ["NAS_VM"]; vol, share = sys.argv[1:3]
def vm(c, ok=True):
    r = subprocess.run([VM + "/s.sh", c], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
    if ok and r.returncode: raise SystemExit("FAIL %s\n%s%s" % (c, r.stdout, r.stderr))
    return r.stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
for x in n("pcs"):
    if x["name"] == "t-site": n.job(n("pcs/%s?confirm=t-site" % x["id"], method="DELETE"))
def body(**k): return {"name": "t-site", "volume": vol, "enabled": False, "schedule": {"every": "daily", "hour": 1}, "keep": {"last": 1, "days": 0, "weeks": 0, "months": 0}, "plan": {"what": "all"}, "site": {"kind": "libvirt", "addr": "127.0.0.1", "user": "root", "all": True, "vms": []}, **k}
id = n("pcs", body())["id"]
one = lambda: next(x for x in n("pcs") if x["id"] == id)
key = one()["site"]["pub"]
r = n("pcs/%s/look" % id, {"accept": ""}); check("an unknown host has to be accepted", r.get("new"), r)
check("a wrong answer is refused", (n("pcs/%s/look" % id, {"accept": "SHA256:wrong"}, ok=False)[1]).get("vms") is None)
c, x = n("pcs/%s/look" % id, {"accept": r["new"]}, ok=False); check("no login without the key", c != 200, x)
vm("mkdir -p /root/.ssh; echo '%s' >> /root/.ssh/authorized_keys" % key)
r = n("pcs/%s/look" % id, {"accept": r["new"]}); names = {m["name"]: m for m in r["vms"]}; print("  ", names)
check("machines are listed", names, r)
def backup():
    t = time.time(); n("pcs/%s/run" % id, {}); time.sleep(3)
    while time.time() - t < 1500:
        l = one()["live"]
        if not one().get("busy") and l.get("last") and l["last"]["state"] != "running" and (l["report"].get("run") or {}).get("state") != "running": return l["last"], int(time.time() - t)
        time.sleep(4)
    raise SystemExit("FAIL timeout %s" % one())
last, t = backup(); print("  first", t, "s", last); check("backup", last["state"] == "done", last)
v = n("pcs/%s/versions" % id); check("one version of each machine", len(v) == len(names), v)
check("no snapshot is left behind", "nas" not in vm("for d in $(virsh list --all --name); do virsh domblklist $d; virsh snapshot-list $d --name; done | grep -i nas-backup || true"))
check("running machines still run", vm("virsh list --name").split() != [], "")
last, t2 = backup(); print("  second", t2, "s", last); v = n("pcs/%s/versions" % id)
off = next((k for k in names if names[k]["state"] != "running"), None)
x = next(k for k in v if k["name"] == off) if off else v[0]
n.job(n("pcs/%s/versions/%s/disks" % (id, x["id"]), {"share": share}), 600)
got = vm("ls -t /srv/nas/%s | head -1" % share); print("  ", vm("find '/srv/nas/%s/%s' -type f -printf '%%f %%s\\n'" % (share, got)))
if off:
    src = vm("virsh domblklist %s --details | awk '$2==\"disk\"{print $4; exit}'" % names[off].get("id", off))
    r = vm("f=$(find '/srv/nas/%s/%s' -type f \\( -name '*.raw' -o -name '*.img' -o -name '*.qcow2' \\) | head -1); qemu-img compare '%s' \"$f\"" % (share, got, src), ok=False); check("the disk that comes back is the same", "identical" in r, r)
vm("sed -i '\\|%s|d' /root/.ssh/authorized_keys" % key.split()[1])
print("failures:", check.bad)
