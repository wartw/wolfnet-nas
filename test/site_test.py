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
# One machine that is off with two disks, and one that runs, with known content.
W = "/var/lib/libvirt/images"
vm(f"""for d in t-off t-run; do virsh destroy $d; virsh undefine $d; done >/dev/null 2>&1; mkdir -p {W}; cd {W}
head -c 60M /dev/urandom > r1; head -c 20M /dev/urandom > r2; truncate -s 300M r1 r2
qemu-img convert -O qcow2 r1 off1.qcow2; cp --sparse=always r2 off2.img; qemu-img convert -O qcow2 r2 run1.qcow2; rm r1 r2; chmod 666 off* run*
def() {{ n=$1; shift; i=0; D=; for f in "$@"; do i=$((i+1)); t=raw; [[ $f == *.qcow2 ]] && t=qcow2; D="$D<disk type='file' device='disk'><driver name='qemu' type='$t'/><source file='{W}/$f'/><target dev='vd$(printf "\\x$((60+i))")' bus='virtio'/></disk>"; done
echo "<domain type='kvm'><name>$n</name><memory unit='MiB'>128</memory><os><type arch='x86_64' machine='q35'>hvm</type><boot dev='network'/></os><devices>$D</devices></domain>" > /tmp/$n.xml; virsh define /tmp/$n.xml; }}
def t-off off1.qcow2 off2.img; def t-run run1.qcow2; virsh start t-run""")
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
before = vm("for d in t-off t-run; do virsh domblklist $d; done; ls " + W)
def backup():
    t = time.time(); n("pcs/%s/run" % id, {}); time.sleep(3)
    while time.time() - t < 1500:
        l = one()["live"]
        if not one().get("busy") and l.get("last") and l["last"]["state"] != "running" and (l["report"].get("run") or {}).get("state") != "running": return l["last"], int(time.time() - t)
        time.sleep(4)
    raise SystemExit("FAIL timeout %s" % one())
last, t = backup(); print("  first", t, "s", last); check("backup", last["state"] == "done", last)
v = n("pcs/%s/versions" % id); check("one version of each machine", len(v) == len(names), v)
def lists(): return vm("for d in t-off t-run; do virsh domblklist $d; done; ls " + W)
check("no snapshot is left behind", lists() == before, lists())
check("running machines still run", "t-run" in vm("virsh list --name"))
last, t2 = backup(); print("  second", t2, "s", last); v = n("pcs/%s/versions" % id)
check("still no snapshot", lists() == before, lists())
def back(name, files):
    x = max((k for k in v if k["name"] == name), key=lambda k: k["time"]); print("  ", name, [(p["file"], p["size"]) for p in x["parts"]])
    n.job(n("pcs/%s/versions/%s/disks" % (id, x["id"]), {"share": share}), 600)
    d = vm("ls -td /srv/nas/%s/*/ | head -1" % share).rstrip("/")
    for f in files:
        r = vm("f=$(ls '%s'/*%s*); ls -s $f; qemu-img compare -U %s/%s $f" % (d, f.split(".")[0], W, f), ok=False); check("%s comes back the same" % f, "identical" in r, r)
    vm("rm -r '%s'" % d)
back("t-off", ["off1.qcow2", "off2.img"]); back("t-run", ["run1.qcow2"])
vm("for d in t-off t-run; do virsh destroy $d; virsh undefine $d; done; rm -f %s/off* %s/run*; true" % (W, W))
vm("sed -i '\\|%s|d' /root/.ssh/authorized_keys" % key.split()[1])
print("failures:", check.bad)
