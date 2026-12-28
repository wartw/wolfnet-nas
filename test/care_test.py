"""Checks and optimisation of volumes, and the settings of the machine. Wipes disks: VM only."""
from nasapi import *
import json, os, subprocess, time
VM = os.environ.get("NAS_VM", "/tmp/vm") + "/s.sh"
def vm(c): r = subprocess.run([VM, c], capture_output=True, text=True, stdin=subprocess.DEVNULL); return r.stdout + r.stderr
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
free = [d for d in n("disks") if d["use"] in ("free", "foreign") and d["size"] < 4e9]; print("free", len(free))
def result(v): return n("care")["results"].get(v, {})
def make(**k):
    old = {v["name"] for v in n("volumes")}; ds = [free.pop()["id"] for _ in range(k.pop("n"))]
    n.job(n("volumes", {"disks": ds, **k}), 900); return next(v["name"] for v in n("volumes") if v["name"] not in old)
def settle(v):
    for _ in range(300):
        x = next(x for x in n("volumes") if x["name"] == v)
        if x["health"] == "healthy" and x["progress"] < 0: return
        time.sleep(3)
def drop(v): n.job(n(f"volumes/{v}?confirm={v}", method="DELETE"), 300)
import sys
if len(sys.argv) < 2 or sys.argv[1] == "care":
    # Btrfs on RAID 5: parity that does not fit, then a file damaged on every copy
    v = make(kind="md", level="raid5", fs="btrfs", n=3); settle(v)
    vm(f"dd if=/dev/urandom of=/{v}/f bs=1M count=200 status=none; sync")
    j = n.job(n(f"volumes/{v}/scrub", {}), 1200); r = result(v); check("clean RAID 5", r["state"] == "ok", r)
    md = vm(f"ls -l /dev/md/ | grep {v}_ | sed 's/.*\\///' | head -1").strip(); part = vm(f"ls -d /sys/block/{md}/md/dev-* | sed 's/.*dev-//' | tail -1").strip(); print(md, part)
    vm(f"dd if=/dev/urandom of=/dev/{part} bs=1M seek=600 count=3 conv=notrunc oflag=direct status=none; echo 3 > /proc/sys/vm/drop_caches")
    j = n.job(n(f"volumes/{v}/scrub", {}), 1200, ok=False); r = result(v); print(r); check("damage is noticed", r["state"] in ("fixed", "bad"), r)
    if r["state"] == "fixed": n.job(n(f"volumes/{v}/scrub", {}), 1200); r = result(v); check("clean after the repair", r["state"] == "ok", r)
    j = n.job(n("care/tidy", {}), 1200, ok=False); r = result(v); check("tidied", j["state"] == "done" and r["tidyMsg"], (j, r)); check("stripe cache", int(vm(f"cat /sys/block/{md}/md/stripe_cache_size")) >= 1024)
    drop(v); free += [d for d in n("disks") if d["use"] == "free" and d["size"] < 4e9 and d["id"] not in [f["id"] for f in free]]
    # ZFS mirror repairs itself; a stripe can only name the file
    v = make(kind="zfs", level="mirror", fs="zfs", n=2); vm(f"dd if=/dev/urandom of=/{v}/f bs=1M count=200 status=none; sync; zpool sync {v}")
    dev = vm(f"zpool status -PL {v} | grep -o '/dev/[a-z0-9]*' | tail -1").strip(); vm(f"dd if=/dev/zero of={dev} bs=1M seek=100 count=1500 conv=notrunc oflag=direct status=none")
    n.job(n(f"volumes/{v}/scrub", {}), 1200); r = result(v); check("mirror is repaired", r["state"] == "fixed", r)
    vm(f"zpool clear {v}"); n.job(n(f"volumes/{v}/scrub", {}), 1200); r = result(v); check("clean afterwards", r["state"] == "ok", r)
    drop(v); free += [d for d in n("disks") if d["use"] == "free" and d["size"] < 4e9 and d["id"] not in [f["id"] for f in free]]
if len(sys.argv) < 2 or sys.argv[1] in ("care", "lost"):
    v = make(kind="zfs", level="stripe", fs="zfs", n=1); vm(f"dd if=/dev/urandom of=/{v}/lost.bin bs=1M count=400 status=none; sync; zpool sync {v}; zpool export {v}")
    # find one block of the file on the raw disk and spoil only that
    vm(f"zpool import {v}; cp /{v}/lost.bin /dev/shm/l; zpool export {v}")
    print(vm("python3 - <<'P'\nimport glob,mmap,os\nw=open('/dev/shm/l','rb'); w.seek(100<<20); k=w.read(4096)\nfor d in glob.glob('/dev/sd?1'):\n f=os.open(d,os.O_RDWR); n=os.lseek(f,0,2)\n for o in range(0,n,64<<20):\n  b=os.pread(f,(64<<20)+4096,o); x=b.find(k)\n  if x>=0: os.pwrite(f,bytes(4096),o+x); os.fsync(f); print('spoiled',d,o+x); break\nP\nrm /dev/shm/l; zpool import " + v))
    j = n.job(n(f"volumes/{v}/scrub", {}), 1200, ok=False); r = result(v); print(r); check("lost file is named", r["state"] == "bad" and any("lost.bin" in f for f in r["files"]), r); drop(v)
    e = [x["msg"] for x in n("events")][:30]; check("told about it", any("無法修復" in x for x in e), e[:5])
    check("package timers are off", "enabled" not in vm("systemctl is-enabled mdcheck_start.timer 2>&1"))
if len(sys.argv) < 2 or sys.argv[1] == "system":
    old = {"proxy": "", "noProxy": "", "mirror": "", "sleep": 0, "syslog": "", "journal": 0, "arc": 0}
    def put(ok=True, **k): return n.job(n("system", {**old, "docker": [], "power": [], "hosts": [], **k}), 900, ok=ok)
    vm("(setsid timeout 300 python3 -c \"import socket;s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM);s.bind(('127.0.0.1',5514));print(s.recv(4000).decode())\" > /tmp/sl 2>/dev/null </dev/null &) ; sleep 2")
    now = int(vm("date +%s")); soon = time.gmtime(now + 86400 * 2 + 8 * 3600)
    put(hosts=[{"ip": "10.9.8.7", "names": "db.lan db"}], docker=["https://mirror.gcr.io"], syslog="udp://127.0.0.1:5514", journal=200, sleep=20, power=[{"act": "on", "days": [0, 1, 2, 3, 4, 5, 6], "hour": 3, "min": 5}], proxy="http://10.0.2.2:9", noProxy="example.com")
    check("hosts", "10.9.8.7" in vm("getent hosts db.lan")); check("docker mirror", "mirror.gcr.io" in vm("docker info 2>/dev/null")); check("journal size", "200M" in vm("cat /etc/systemd/journald.conf.d/nas.conf"))
    a = vm("cat /sys/class/rtc/rtc0/wakealarm").strip(); check("alarm of the main board", a.isdigit() and now < int(a) < now + 86400 + 60, a)
    vm("logger -t probe hello-syslog; sleep 2"); check("syslog", "<" in vm("cat /tmp/sl")[:1], vm("cat /tmp/sl"))
    check("proxy for apt", "10.0.2.2:9" in vm("apt-config dump Acquire::http::Proxy")); check("proxy for docker", "10.0.2.2:9" in vm("systemctl show docker -p Environment")); r = vm("journalctl -u nasd -n 5 -o cat --no-pager")
    put(); check("all taken back", "10.9.8.7" not in vm("cat /etc/hosts") and "10.0.2.2:9" not in vm("systemctl show docker -p Environment; apt-config dump") and "gcr" not in vm("cat /etc/docker/daemon.json"))
    j = put(ok=False, mirror="http://127.0.0.1:1/ubuntu"); check("bad mirror is refused", j["state"] == "failed" and n("system")["conf"]["mirror"] == "", j); check("sources work", "127.0.0.1:1" not in vm("cat /etc/apt/sources.list.d/* /etc/apt/sources.list"))
    s, b, _ = n.raw("GET", "/api/system/report"); open("/tmp/report.tgz", "wb").write(b); import tarfile; t = tarfile.open("/tmp/report.tgz").getnames(); check("report", s == 200 and "nas-report/raid.txt" in t, t)
    vm("docker rm -f sh1 2>/dev/null; docker images -q | head -1"); im = vm("docker images --format '{{.Repository}}:{{.Tag}}' | head -1").strip()
    if not im: vm("mkdir -p /tmp/im; cp /bin/busybox /tmp/im/ && cd /tmp/im && for c in sh sleep id echo; do ln -sf busybox $c; done; tar c . | docker import -c 'ENV PATH=/' - tiny:1"); im = "tiny:1"
    if im:
        id = vm(f"docker run -d --name sh1 --entrypoint sleep {im} 600").strip().splitlines()[-1]; r = n(f"containers/{id}/exec", {"cmd": "echo a; echo $((40+2)); id -u"}); check("command in a container", "42" in r["text"], r); vm("docker rm -f sh1")
print("failures:", check.bad)
