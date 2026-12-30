"""Swap: made at the start, grows with use, stops before the disk is full. For a disposable VM with 2 to 4 GB of memory.
now KIND | grow | full | off | on, with NAS_PORT and VM (a command that runs its argument in the VM).
Restart the VM between the steps and run "now" again: the size has to be the same."""
import sys, os, shlex, subprocess
from nasapi import *
def vm(c): return subprocess.run([*shlex.split(os.environ["VM"]), c], capture_output=True, text=True).stdout.strip()
n = NAS(); W = {"name": "amy", "password": "amy-pass-123"}
if n("hello")["setup"]: n("setup", W, ok=False)
n("login", W)
G = 1 << 30
def swap(): return n("system")["swap"]
def used(): return sum(int(l.split()[3]) for l in vm("tail -n +2 /proc/swaps").splitlines()) * 1024
def free(p): return int(vm(f"df -B1 --output=avail {p} | tail -1"))
def told(t): return [e for e in n("events") if t in e["msg"]]
def wait(f, s, every=3):
    end = time.time() + s
    while time.time() < end:
        if f(): return True
        time.sleep(every)
    return bool(f())
def eat(gb):
    """A program that takes memory bit by bit and keeps it. The pages differ, so they really go to the disk."""
    vm("systemctl reset-failed eat 2>/dev/null; cat > /root/eat.py <<'X'\nimport sys, time\nl = []\nfor i in range(int(float(sys.argv[1]) * 16)):\n    l.append(bytearray((b'%063d\\n' % i) * (1 << 20))); time.sleep(.05)\nprint('full', flush=True); time.sleep(1e6)\nX")
    vm(f"systemd-run -q --unit=eat python3 /root/eat.py {gb}")
def stop(): vm("systemctl kill -s KILL eat; systemctl stop eat; systemctl reset-failed eat")

step = sys.argv[1]
if step == "now":
    s, o = swap(), n("overview"); print(s, vm("cat /proc/swaps; grep -n swap /etc/fstab"))
    check("kind", s["kind"] == sys.argv[2], s)
    check("size", s["size"] >= 10 * G if sys.argv[2] == "file" else s["size"] > 0, s)
    check("the monitor shows the same", o["swapTotal"] == s["size"] == int(vm("awk '/SwapTotal/{print $2}' /proc/meminfo")) * 1024, o["swapTotal"])
    if s["kind"] == "file": check("only root reads it, 10 GB stay free", vm("stat -c '%a %U' $(awk '/x-nas.swap/{print $1}' /etc/fstab) | sort -u") == "600 root" and min(free(os.path.dirname(p)) for p in vm("awk '/x-nas.swap/{print $1}' /etc/fstab").split()) >= 10e9)
    check("nasd itself is never written there", vm("systemctl show -P MemorySwapMax nasd") == "0" and vm("cat /sys/fs/cgroup/system.slice/nasd.service/memory.swap.current") == "0")
if step == "grow":
    a = swap()["size"]; gb = a / G * .8 + int(vm("awk '/MemTotal/{print $2}' /proc/meminfo")) / (1 << 20) * .7
    eat(gb); check("filled above seven tenths", wait(lambda: used() > a * .7, 900), (used() / G, vm("journalctl -u eat -n 5"))); t = time.time()
    check("grew by 5 GB", wait(lambda: swap()["size"] > a + 4.9 * G, 180), swap()); print(f"{time.time() - t:.0f} s after it was seen, now", swap())
    check("told", told("從 "), n("events")[:3])
    check("the program lives", vm("systemctl is-active eat") == "active" and vm("dmesg | grep -ci 'out of memory'") == "0", vm("dmesg | tail -3"))
    time.sleep(45); check("only once", a + 5.1 * G > swap()["size"], swap())
    stop(); time.sleep(15); check("does not get smaller by itself", swap()["size"] > a + 4.9 * G, swap())
if step == "full":
    # as if somebody had filled the system disk: another 5 GB would go below the 10 GB
    a = swap()["size"]; room = free("/"); vm(f"fallocate -l {int(room - 13e9)} /root/filler; systemctl restart nasd"); time.sleep(20); n("login", W)
    m = int(vm("awk '/MemTotal/{print $2}' /proc/meminfo")) / (1 << 20)
    eat(a / G * .8 + m * .7); check("filled above seven tenths", wait(lambda: used() > a * .7, 1200), used() / G)
    check("told that it cannot grow", wait(lambda: told("SWAP 快用完了"), 120), n("events")[:3]); print(told("SWAP 快用完了")[0]["msg"])
    check("same size, disk not filled", swap()["size"] == a and free("/") > 10e9, (swap(), free("/")))
    stop(); vm("rm /root/filler")
if step == "off":
    b = free("/"); n.job(n("system/swap", {"on": False}), 900); s = swap()
    check("off", s["off"] and "x-nas.swap" not in vm("cat /etc/fstab"), s); check("room is back", free("/") > b + 9e9 or "zram" in sys.argv, free("/") - b)
    vm("systemctl restart nasd"); time.sleep(20); n("login", W); check("stays off", swap()["off"] and swap()["size"] == s["size"], swap())
if step == "on":
    n.job(n("system/swap", {"on": True}), 300); s = swap(); check("on again with the least size", not s["off"] and 10 * G <= s["size"] < 10.1 * G or s["kind"] == "zram", s)
print("failures:", check.bad)
sys.exit(check.bad > 0)
