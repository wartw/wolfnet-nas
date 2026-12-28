"""Backs up a real Linux computer (NAS_PC, a folder with s.sh) to the test NAS and gets it back.
The computer reaches the NAS at PC_NAS (default 10.0.2.2). Everything on it may be lost: VM only."""
import sys, os, time, subprocess, re
from nasapi import *

PC = os.environ["NAS_PC"]; HOST = os.environ.get("PC_NAS", "10.0.2.2"); vol = sys.argv[1]; W = {"name": "amy", "password": "amy-pass-123"}
def pc(c, ok=True):
    r = subprocess.run([PC + "/s.sh", c], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
    if ok and r.returncode: raise SystemExit("client: " + c + "\n" + r.stdout + r.stderr)
    return r.stdout.strip()
def code(s): return s.replace("127.0.0.1:5510", HOST + ":5510")
def one(): return next(x for x in n("pcs") if x["id"] == id)
def backup():
    t = time.time(); n("pcs/%s/run" % id, {}); last = None
    while time.time() - t < 1500:
        l = one()["live"]; r = l["report"].get("run") or {}
        if r.get("part", 0) != last: last = r.get("part", 0); print("  ", r.get("state"), r.get("message"), last, flush=True)
        if not l["want"] and l.get("last") and l["last"]["state"] != "running" and time.time() - t > 8 and r.get("state") != "running": return l["last"], int(time.time() - t)
        time.sleep(4)
    raise SystemExit("backup takes too long: %s" % one())
n = NAS(); n("login", W)
for x in n("pcs"):
    if x["name"] == "t-pc": n.job(n("pcs/%s?confirm=t-pc" % x["id"], method="DELETE"))
def post(path, body):  # the NAS puts the address that was used into its codes
    c, b, _ = n.raw("POST", "/api/" + path, json.dumps(body).encode(), {"Host": HOST + ":5001"})
    if c != 200: raise SystemExit("FAIL %s: %s %s" % (path, c, b))
    return json.loads(b)
r = post("pcs", {"name": "t-pc", "volume": vol, "enabled": False, "schedule": {"every": "daily", "hour": 1}, "keep": {"last": 3, "days": 14, "weeks": 8, "months": 12}, "plan": {"what": "all", "exclude": ["*.skip"]}})
id = r["id"]
check("command names the address", "https://%s:5510" % HOST in r["command"], r["command"])
pc("systemctl is-active nas-agent && /usr/local/sbin/nas-agent uninstall; mkdir -p /srv/data && cd /srv/data && echo one > a.txt && echo 中文 > '名 稱.txt' && echo x > no.skip && head -c 30M /dev/urandom > big && ln -sf a.txt link && chown 1234:55 a.txt && setfattr -n user.k -v v a.txt 2>/dev/null; sync")
sums = "cd /srv/data && sha256sum a.txt big '名 稱.txt' link && stat -c '%u:%g:%a:%Y' a.txt && readlink link"
before = pc(sums)
print(pc(r["command"].replace("| sudo sh", "| sh")))
for _ in range(30):
    l = one()["live"]
    if not l["seen"].startswith("0001"): break
    time.sleep(2)
check("computer is connected", not l["seen"].startswith("0001"), l); print("  ", l["report"]["system"], l["report"]["version"])
last, t = backup(); print("  first backup", t, "s", last)
check("first backup", last["state"] in ("done", "warn"), last)
v = n("pcs/%s/versions" % id); check("one version", len(v) == 1, v)
files = [f["name"] for f in n("pcs/%s/versions/%s/files?path=/srv/data" % (id, v[0]["id"]))]
check("files can be seen, without the excluded one", "a.txt" in files and "名 稱.txt" in files and "no.skip" not in files, files)
c, b, _ = n.raw("GET", "/api/pcs/%s/versions/%s/get?path=/srv/data/a.txt" % (id, v[0]["id"])); check("one file comes back", b == b"one\n", b[:80])
pc("echo two > /srv/data/a.txt; rm /srv/data/big")
last, t = backup(); print("  second backup", t, "s", last); check("second backup is quick", t < 240, t)
v = n("pcs/%s/versions" % id); check("two versions", len(v) == 2, v)
old = min(v, key=lambda x: x["time"]); check("the old version keeps the old content", n.raw("GET", "/api/pcs/%s/versions/%s/get?path=/srv/data/a.txt" % (id, old["id"]))[1] == b"one\n")
# A computer that was taken over must not reach older backups.
out = pc("ls /var/lib/nas-agent /etc/nas-agent* 2>/dev/null; true"); print("  ", out.split())
code = post("pcs/%s/back" % id, {})["code"]
open("/tmp/back.code", "w").write(code); open("/tmp/back.sums", "w").write(before)
print("ID", id); print("failures:", check.bad)
