"""Waits until the NAS offers a volume from an earlier installation. A RAID 1 that had both disks, now with one blank,
waits for the other disk at boot and is started by the system only after about 30 s. usage: foreign.py [LIMIT]"""
import os, shlex, subprocess, sys, time
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from nasapi import *  # noqa: E402,F403
def sh(c): return subprocess.run(shlex.split(os.environ["NAS_SH"]) + [c], stdout=subprocess.PIPE, text=True).stdout.strip()
limit = int(sys.argv[1]) if sys.argv[1:] else 300
t = time.time()
while True:
    try:
        n = NAS(); W = {"name": "amy", "password": "amy-pass-123"}
        if n("hello")["setup"]: n("setup", W, ok=False)  # just installed: no account yet
        n("login", W); break
    except (OSError, SystemExit, ValueError):
        if time.time() - t > 600: raise SystemExit("FAIL the NAS did not come back")
        time.sleep(5)
print(sh("uptime; cat /proc/mdstat"), flush=True)
while time.time() - t < limit:
    f = n("foreign")
    if f: print("offered after", int(time.time() - t), "s:", [(x["name"], x["disks"]) for x in f]); print(sh("cat /proc/mdstat")); sys.exit(0)
    time.sleep(5)
print(sh("cat /proc/mdstat; systemctl list-timers --all 'mdadm*' --no-pager")); raise SystemExit("FAIL nothing offered")
