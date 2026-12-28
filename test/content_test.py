"""Encryption that keeps file names, and earlier versions. Needs a disposable VM with a ZFS or Btrfs volume.
content_test.py VOLUME   (NAS_PORT, NAS_SMB = port of SMB, NAS_VM = ssh wrapper)"""
import os, sys, time, subprocess, tempfile, urllib.parse
from nasapi import *
vol = sys.argv[1]; SMB = os.environ.get("NAS_SMB", "4452"); VM = os.environ.get("NAS_VM", "/tmp/vm5/s.sh"); S = "ver" + vol[-1]
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def vm(c, t=120): return subprocess.run([VM, c], capture_output=True, text=True, timeout=t, stdin=subprocess.DEVNULL).stdout.strip()
def smb(u, p, c, share=S): r = subprocess.run(["smbclient", f"//127.0.0.1/{share}", "-p", SMB, "-U", f"{u}%{p}", "-c", c], capture_output=True, text=True); return r.stdout + r.stderr
def wait(f, t):
    e = time.time() + t
    while time.time() < e:
        x = f()
        if x: return x
        time.sleep(2)
def get(o, **q): return o.raw("GET", "/api/files/get?" + urllib.parse.urlencode(q))
bob = {"name": "tom", "password": "tom-pass-123"}
if not any(u["name"] == "tom" for u in n("users")): n("users", {**bob, "create": True, "groups": []}, ok=False)
if not any(h["name"] == S for h in n("shares")): n("shares", {"create": True, "name": S, "volume": vol, "perms": {"g:nasusers": "rw"}, "recycle": False, "nfs": [], "lock": {"readers": []}, "versions": 1})
t = NAS(); t("login", bob); d = tempfile.mkdtemp()
def put(name, b, u="tom", p="tom-pass-123"):
    open(d + "/f", "wb").write(b); return smb(u, p, f'put {d}/f {name}')
text = ("2026 年度報表，合計 1234 元\r\n" * 4000).encode()
snaps = lambda: [s for s in n(f"shares/{S}/snapshots") if s["ver"]]
print("== versions"); time.sleep(3); c0 = len(snaps())
check("write over SMB", "putting" in put("a.txt", text), "")
check("snapshot after a change", wait(lambda: len(snaps()) > c0, 100), snaps())
vm(f"stat /{vol}/{S}/a.txt"); time.sleep(2)
c1 = len(snaps()); put("a.txt", b"second " + text)
v = t("files/versions?" + urllib.parse.urlencode({"path": f"/{S}/a.txt"}))
check("the former content is there at once", v and v[0]["size"] == len(text), v)
check("user downloads it", get(t, path=f"/{S}/a.txt", snap=v[0]["snap"])[1] == text)
c, r = t("files/op", {"op": "restore-copy", "paths": [f"/{S}/a.txt"], "snap": v[0]["snap"]}, ok=False); check("saved next to it", c == 200, r)
check("copy is there", any("a (" in e["name"] for e in t("files/list?path=/" + S)["entries"]))
c, r = t("files/op", {"op": "restore", "paths": [f"/{S}/a.txt"], "snap": v[0]["snap"]}, ok=False); check("user restores", c == 200, r)
check("content is back", get(t, path=f"/{S}/a.txt")[1] == text)
v = t("files/versions?" + urllib.parse.urlencode({"path": f"/{S}/a.txt"})); check("the replaced content was kept too", any(x["size"] == len(text) + 7 for x in v), v)
t("files/op", {"op": "delete", "paths": [f"/{S}/a.txt"]})
v = t("files/versions?" + urllib.parse.urlencode({"path": f"/{S}", "deleted": 1})); x = [i for i in v if i["name"] == "a.txt"]; check("deleted file listed", x, v)
if x: t("files/op", {"op": "restore", "paths": [f"/{S}/a.txt"], "snap": x[0]["snap"]}); b = get(t, path=f"/{S}/a.txt")[1]; check("deleted file is back", b == text, (len(b), v))
check("snapshots cannot be opened by path", get(t, path=f"/{S}/.zfs/snapshot/{v[0]['snap'] if v else ''}/a.txt")[0] == 404)
check("Windows sees the versions", "@GMT" in smb("tom", "tom-pass-123", "allinfo a.txt"), smb("tom", "tom-pass-123", "allinfo a.txt")[-300:])
if "short" in sys.argv: raise SystemExit(f"failures: {check.bad}")
print("== encrypted in place, same names")
for i in range(12): put(f"doc{i}.txt", text + str(i).encode())
c2 = len(snaps()); check("another version", wait(lambda: len(snaps()) > c2, 100)); time.sleep(3)
for i in range(12): put(f"doc{i}.txt", text + b"edited " + str(i).encode())
time.sleep(8); check("editing 12 files is no alarm", not n("guard")["blocked"], n("guard"))
for i in range(12): put(f"doc{i}.txt", os.urandom(len(text)))
g = wait(lambda: (lambda g: g if g["blocked"] else None)(n("guard")), 60) or n("guard")
check("alarm for tom", "tom" in g["blocked"], g); check("files listed", len(g["files"].get("tom", [])) >= 10, g["files"])
check("SMB cut", wait(lambda: "NT_STATUS" in smb("tom", "tom-pass-123", "ls"), 25), smb("tom", "tom-pass-123", "ls")); print([e["msg"] if "msg" in e else e for e in n("events")][:2])
v = n("files/versions?" + urllib.parse.urlencode({"path": f"/{S}/doc3.txt"})); check("good version of an encrypted file", any(x["size"] == len(text) + 1 for x in v), v)
n("guard/release/tom", {}); check("released", not n("guard")["blocked"]); check("tom works again", "doc3" in smb("tom", "tom-pass-123", "ls"))
print("== encrypted into a new file that takes the old name")
def get2(i): put(f"r{i}.txt", text + str(i).encode())
for i in range(12): get2(i)
c2 = len(snaps()); time.sleep(5); check("another version", wait(lambda: len(snaps()) > c2, 100))
for i in range(12):
    open(d + "/f", "wb").write(os.urandom(len(text))); smb("tom", "tom-pass-123", f"put {d}/f t.tmp; del r{i}.txt; rename t.tmp r{i}.txt")
g = wait(lambda: (lambda g: g if g["blocked"] else None)(n("guard")), 60) or n("guard"); check("alarm for tom again", "tom" in g["blocked"], g)
if g["blocked"]: n("guard/release/" + list(g["blocked"])[0], {})
if "docker" in sys.argv:
    print("== container")
    vm(f"cd /{vol}/{S}; for i in $(seq 12); do yes 'report line' | head -c 90000 > c$i.txt; done; chmod 666 c*.txt"); time.sleep(15)
    vm(f"docker run -d --name evil --network none -v /{vol}/{S}:/data busybox sh -c 'for i in $(seq 12); do head -c 90000 /dev/urandom > /data/c$i.txt; done; sleep 600'")
    g = wait(lambda: (lambda g: g if g["blocked"] else None)(n("guard")), 60) or n("guard"); check("alarm for the share", "@" + S in g["blocked"], g)
    check("container paused", "Paused" in vm("docker ps -a --filter name=evil --format '{{.Status}}'"), vm("docker ps -a")); vm("docker rm -f evil"); n("guard/release/@" + S, {})
print("failures:", check.bad)
