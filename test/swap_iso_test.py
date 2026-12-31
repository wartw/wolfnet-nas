"""SWAP on a NAS that was just installed from the ISO, through the page only (root is locked there).
usage: swap_test.py KIND(file) [MIN_GB]  Runs the steps in order:
  new     an administrator; SWAP is on by itself, at least 10 GB, and in a file
  apt     installs the virtual machines from the store: apt runs needrestart, and the NAS stays up
  grow    a container takes more memory than there is: SWAP grows, and a person is told
  boot    a restart: SWAP is still as large, nothing is in rescue mode
Needs the internet in the VM (Docker and an image from Docker Hub)."""
import sys, time
from nasapi import *
def login(limit=900):
    t = time.time()
    while True:
        try:
            x = NAS()
            if x("hello")["setup"]: x("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False)
            x("login", {"name": "amy", "password": "amy-pass-123"}); return x
        except (OSError, SystemExit, ValueError):
            if time.time() - t > limit: raise
            time.sleep(10)
def swap(): return n("system")["swap"]
def wait(f, limit, every=10):
    t = time.time()
    while time.time() - t < limit:
        x = f()
        if x: return x
        time.sleep(every)
    return f()
G = 1 << 30
n = login(); events = lambda: [e["msg"] for e in n("events")]
s = wait(lambda: (lambda v: v if v["size"] >= 10 * G else None)(swap()), 600)
print("swap", s, flush=True)
check("SWAP is on by itself", s and not s["off"] and s["kind"] == "file", s)
check("at least 10 GB", s and s["size"] >= 10 * G - (1 << 20), s)
check("told when it was made", any("SWAP 已自動啟用" in e for e in events()), events()[:6])
mem = n("system")["memMB"]; print("memory", mem, "MB", flush=True)

store = {x["id"]: x for x in n("store")}; print(sorted(store), flush=True)
for d in ("vms", "docker"):  # vms comes with apt, and so with needrestart
    if not store[d]["installed"]:
        t = time.time(); j = n.job(n(f"store/{d}/install", {}), 3600, ok=False); print(f"{d}: {j['state']} in {time.time() - t:.0f} s", flush=True)
        check(f"{d} installed", j["state"] == "done", j["log"][-1500:])
n = login(300); check("the NAS answers after apt", n("hello")["user"]["name"] == "amy")
check("no rescue mode", "救援模式" not in str(n("hello")))

vols = n("volumes")
if not vols:
    free = [x for x in n("disks") if x["use"] == "free"]
    if free: n.job(n("volumes", {"kind": "md", "level": "basic", "fs": "btrfs", "disks": [free[0]["id"]], "wipe": True}), 900)
    vols = n("volumes")
before = swap()["size"]; want = (mem << 20) + before * 8 // 10 + 1 * G  # more than memory and 70 % of SWAP
hog = f"import mmap, time\nl = []\nfor i in range({want >> 28}):\n    m = mmap.mmap(-1, 1 << 28)\n    for o in range(0, 1 << 28, 4096): m[o] = i % 250 + 1\n    l.append(m)\nprint('held', flush=True)\ntime.sleep(10 ** 6)\n"
compose = "services:\n  a:\n    image: python:3-alpine\n    restart: 'no'\n    command: " + json.dumps(["python3", "-c", hog]) + "\n"
c, j = n("apps", {"id": "hog", "volume": vols[0]["name"] if vols else "", "port": 0, "compose": compose}, ok=False)
if c == 200: n.job(j, 1800, ok=False)
print("app", c, j if c != 200 else "", flush=True)
g = wait(lambda: (lambda v: v if v["size"] > before else None)(swap()), 1500, 15)
print("after", g, flush=True)
check("SWAP grew", g and g["size"] >= before + 5 * G - (1 << 20), (before, g))
check("told that it grew", any("SWAP 用量持續偏高" in e for e in events()), events()[:6])
n("apps/hog/remove", {"data": True}, ok=False); time.sleep(20)
grown = swap()["size"]

n("power", {"action": "reboot"}, ok=False); time.sleep(90)
n = login(1800); s = wait(lambda: (lambda v: v if v["size"] >= grown else None)(swap()), 600)
print("after the restart", s, flush=True)
check("SWAP is as large after a restart", s and s["size"] >= grown, (grown, s))
check("no rescue mode after the restart", "救援模式" not in str(n("hello")))
print("failures:", check.bad)
