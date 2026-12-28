"""The agent updates itself from the NAS, and keeps the old program if the new one does not work.
usage: agent_test.py NEWER_AGENT  (Linux program built with another version)"""
import sys, os, subprocess, time
from nasapi import *
A = "/opt/nas/agent/nas-agent-linux-amd64"
def sh(d, c, f=None): r = subprocess.run([d + "/s.sh", c], stdin=open(f, "rb") if f else subprocess.DEVNULL, capture_output=True, text=True, timeout=100); return r.stdout + r.stderr
vm = lambda c, f=None: sh(os.environ["NAS_VM"], c, f); pc = lambda c: sh(os.environ["NAS_PC"], c)
def put(c, f=None): vm(f"[ -f {A}.keep ] || cp {A} {A}.keep; {c}; chmod 755 {A}.new; mv {A}.new {A}", f)
ver = lambda: pc("/usr/local/sbin/nas-agent version").strip()
first = ver(); print("  ", first)
put(f"printf '#!/bin/sh\\nexit 3\\n' > {A}.new"); time.sleep(100)
log = pc("journalctl -u nas-agent -n 5 -o cat --no-pager"); check("a broken version is not used", ver() == first and "does not work here" in log, log)
put(f"cat > {A}.new", sys.argv[1]); t = time.time()
while ver() == first and time.time() - t < 240: time.sleep(5)
check("a newer version is used", ver() != first, pc("journalctl -u nas-agent -n 5 -o cat --no-pager")); print("  ", ver(), int(time.time() - t), "s"); time.sleep(20)
check("it runs", "active" == pc("systemctl is-active nas-agent").strip())
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"}); l = next(x for x in n("pcs") if x["name"] == "t-pc")["live"]
check("the NAS sees it", l["report"]["version"] == ver(), l["report"]); vm(f"mv {A}.keep {A}")
print("failures:", check.bad)
