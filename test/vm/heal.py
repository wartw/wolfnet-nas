"""Starts putting the disk with serial NEW in place of a system disk that is gone, and returns once the copying has run
for SECONDS, so that the power can be cut in the middle. A check that NAS runs on its own after a start makes it wait.
usage: heal.py NEW SECONDS"""
import os, sys, time
sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from nasapi import *  # noqa: E402,F403
new, secs = sys.argv[1], int(sys.argv[2])
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
t = time.time()
while True:
    d = next(x for x in n("disks") if x["serial"] == new)
    c, j = n("sysdisk/replace", {"disk": d["id"], "old": "", "confirm": d["name"]}, ok=False)
    if c != 200: raise SystemExit(f"FAIL refused: {j}")
    time.sleep(5); x = next(k for k in n("jobs") if k["id"] == j["id"])
    if x["state"] == "running": break
    if "正在檢查" in (x.get("error") or "") and time.time() - t < 3600:
        print(int(time.time() - t), "s: the NAS is checking a volume, waiting", flush=True); time.sleep(30); continue
    raise SystemExit("FAIL " + str(x.get("error")) + (x.get("log") or "")[-800:])
print("copying after", int(time.time() - t), "s", flush=True); time.sleep(secs)
x = next(k for k in n("jobs") if k["id"] == j["id"]); print("job", x["state"], (x.get("log") or "")[-300:], flush=True)
