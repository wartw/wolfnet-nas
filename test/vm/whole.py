"""Waits until the system disks and the volume on them are whole again, after a restart in the middle of copying. usage: whole.py [SECONDS]"""
import os, sys, time
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from nasapi import *  # noqa: E402,F403
t, limit = time.time(), int(sys.argv[1]) if sys.argv[1:] else 7200
while True:
    try:
        n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"}); break
    except (OSError, SystemExit, ValueError):
        if time.time() - t > 1800: raise SystemExit("FAIL the NAS did not come back")
        time.sleep(10)
print("back after", int(time.time() - t), "s", flush=True)
last = None
while time.time() - t < limit:
    m = n("sysdisk"); v = next((x for x in n("volumes") if x.get("onSystem") == "yes"), None)
    now = (m["health"], v and v["health"], v and v["progress"])
    if now != last: print(int(time.time() - t), "s", now, [(d["name"], d["ok"]) for d in m["disks"]], flush=True); last = now
    if m["health"] == "healthy" and len(m["disks"]) == 2 and (not v or v["health"] == "healthy" and v["progress"] < 0):
        check("whole again by itself", True); break
    time.sleep(10)
else: check("whole again by itself", False, (n("sysdisk"), v))
print("failures:", check.bad); sys.exit(check.bad > 0)
