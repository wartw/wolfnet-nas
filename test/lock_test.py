"""File locks. usage: lock_test.py VOLUME. The volume keeps locked files afterwards."""
import subprocess, sys
from nasapi import *
V = sys.argv[1]; S = "vault" + V[-1]; D = f"/{V}/{S}"
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
def smb(u, c): return vm(f"smbclient -U {u}%{u}-pass-123 //127.0.0.1/{S} -c '{c}' 2>&1")
P = urllib.parse.quote
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
bob, eve = NAS(), NAS()
bob("login", {"name": "bob", "password": "bob-pass-123"}); eve("login", {"name": "eve", "password": "eve-pass-123"})
put = lambda u, p, d, x="": u.raw("PUT", "/api/files/put?path=" + P(p) + x, d)[0]
get = lambda u, p: u.raw("GET", "/api/files/get?path=" + P(p))
lock = {"on": True, "auto": True, "grace": 1, "days": 91, "snap": 0, "readers": ["u:bob"]}
base = {"create": True, "name": S, "volume": V, "perms": {"g:nasusers": "rw"}, "nfs": [], "lock": lock}
c, j = n("shares", base, ok=False); check("over 90 days needs a second confirmation", c != 200 and "90" in j["error"], j)
c, j = n("shares", {**base, "confirm": True, "nfs": [{"host": "1.2.3.4", "rw": True, "mapUser": ""}]}, ok=False); check("no NFS with file locks", c != 200)
n("shares", {**base, "confirm": True})
check("upload", put(bob, f"/{S}/doc.txt", b"original") == 200 and put(bob, f"/{S}/dir/in.txt", b"inside", "&mkdir=1") == 200)
check("still editable before the lock", put(bob, f"/{S}/doc.txt", b"original 2", "&overwrite=1") == 200)
# a program that keeps the file open for writing
vm(f"touch {D}/open.txt; chown eve {D}/open.txt; nohup sh -c 'exec 3>>{D}/open.txt; sleep 200; echo late >&3' >/dev/null 2>&1 & sleep 1")
t = time.time()
while time.time() - t < 200 and "i" not in vm(f"lsattr {D}/doc.txt").split(" ")[0]: time.sleep(5)
check("locked by itself", "i" in vm(f"lsattr {D}/doc.txt").split(" ")[0], time.time() - t)
check("a file that is being written is not locked yet", "i" not in vm(f"lsattr {D}/open.txt").split(" ")[0])
check("web: no overwrite", put(n, f"/{S}/doc.txt", b"x", "&overwrite=1") in (403, 500) and get(n, f"/{S}/doc.txt")[1] == b"original 2")
for op, q in (("delete", {}), ("rename", {"name": "z.txt"})):
    c, j = n("files/op", {"op": op, "paths": [f"/{S}/doc.txt"], **q}, ok=False); check(f"admin cannot {op}", c != 200, j)
check("SMB: no delete, no rename", "DENIED" in smb("bob", "del doc.txt") and "DENIED" in smb("bob", "rename doc.txt e.locked"), smb("bob", "del doc.txt"))
check("root cannot write", "not permitted" in vm(f"echo x > {D}/doc.txt; echo x 2>&1 >> {D}/doc.txt; rm -f {D}/doc.txt 2>&1; true") and vm(f"cat {D}/doc.txt") == "original 2")
check("reader copies", get(bob, f"/{S}/doc.txt")[1] == b"original 2" and "getting" in smb("bob", "get doc.txt /tmp/x1"))
check("others cannot copy", get(eve, f"/{S}/doc.txt")[0] == 403 and "DENIED" in smb("eve", "get doc.txt /tmp/x2"), get(eve, f"/{S}/doc.txt"))
check("not in the FTP/SFTP tree", S not in vm("ls /srv/nas"))
left = n("files/lockinfo?path=" + P(f"/{S}/doc.txt"))["left"]; check("time left", 90.9 * 86400 < left <= 91 * 86400, left)
vm("timedatectl set-ntp false; date -s '+400 days'; systemctl restart nasd; sleep 75")
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
l2 = n("files/lockinfo?path=" + P(f"/{S}/doc.txt"))["left"]; check("system time +400 days changes nothing", left - 1200 < l2 <= left and "i" in vm(f"lsattr {D}/doc.txt").split(" ")[0], (left, l2))
vm("date -s '-400 days'; timedatectl set-ntp true")
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
c, j = n(f"shares/{S}?confirm={S}", method="DELETE", ok=False); check("folder cannot be deleted", c != 200 and "上鎖" in j["error"], j)
c, j = n(f"volumes/{V}?confirm={V}", method="DELETE", ok=False); check("volume cannot be deleted", c != 200, j)
c, j = n("shares", {**base, "create": False, "lock": {"on": False}}, ok=False); check("feature cannot be switched off", c != 200, j)
n("shares", {**base, "create": False, "lock": {**lock, "days": 1}}); check("shorter setting leaves old locks", n("files/lockinfo?path=" + P(f"/{S}/doc.txt"))["left"] > 90 * 86400)
bob = NAS(); bob("login", {"name": "bob", "password": "bob-pass-123"})
put(bob, f"/{S}/m/one.txt", b"1", "&mkdir=1"); r = bob("files/lock", {"paths": [f"/{S}/m"], "days": 2}); check("folder locked by hand", r["count"] == 2, r)
check("nothing new in a locked folder", put(bob, f"/{S}/m/two.txt", b"2") in (403, 500))
bob("files/lock", {"paths": [f"/{S}/m/one.txt"], "days": 1}); check("a lock never gets shorter", bob("files/lockinfo?path=" + P(f"/{S}/m/one.txt"))["left"] > 1.9 * 86400)
bob("files/lock", {"paths": [f"/{S}/m/one.txt"], "days": 5}); check("a lock can be extended", bob("files/lockinfo?path=" + P(f"/{S}/m/one.txt"))["left"] > 4.9 * 86400)
log = n(f"shares/{S}/log"); has = lambda **k: any(all(e.get(a) == b for a, b in k.items()) for e in log)
check("log: copy over web and SMB", has(user="bob", op="read", via="網頁", path="doc.txt", ok=True) and has(user="bob", op="read", via="SMB", path="doc.txt", ok=True), log[:12])
check("log: refused copy and delete", has(user="eve", op="read", ok=False) and has(user="bob", op="delete", via="SMB", ok=False) and has(user="amy", op="delete", ok=False), log[:12])
f = vm(f"ls /{V}/.nas/log/* | head -1"); check("log is append-only", "a" in vm(f"lsattr {f}").split(" ")[0] and "not permitted" in vm(f"rm -f {f} 2>&1"))
print("failures:", check.bad)
