"""Shares, permissions, SMB, WebDAV, snapshots and S3. Expects a ZFS volume1 and the admin amy."""
import subprocess, sys, base64, os, tempfile
from nasapi import *
VOL = sys.argv[1] if len(sys.argv) > 1 else "volume1"
X = VOL[-1]
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
if "bob" not in [u["name"] for u in n("users")]:
    n("groups", {"create": True, "name": "family"})
    n("users", {"create": True, "name": "bob", "password": "bob-pass-123", "groups": ["family"]})
    n("users", {"create": True, "name": "eve", "password": "eve-pass-123", "groups": []})
n("services", {"smb": True, "nfs": True, "ftp": True, "sftp": True, "webdav": True, "workgroup": "WORKGROUP", "smbEncrypt": False})
S = "照片" + X
n("shares", {"create": True, "name": S, "volume": VOL, "perms": {"g:family": "rw", "u:eve": "none"}, "recycle": True, "quotaGB": 1,
             "nfs": [{"host": "127.0.0.1", "rw": True, "mapUser": "bob"}]})
n("shares", {"create": True, "name": "pub" + X, "volume": VOL, "perms": {"g:nasusers": "ro"}, "recycle": False, "nfs": []})
print("shares created", flush=True)

bob, eve = NAS(), NAS()
bob("login", {"name": "bob", "password": "bob-pass-123"}); eve("login", {"name": "eve", "password": "eve-pass-123"})
P = urllib.parse.quote
def put(u, p, data, extra=""): return u.raw("PUT", "/api/files/put?path=" + P(p) + extra, data)[0]
def get(u, p): return u.raw("GET", "/api/files/get?path=" + P(p))
check("bob uploads", put(bob, f"/{S}/a.txt", b"version one") == 200)
check("bob reads back", get(bob, f"/{S}/a.txt")[1] == b"version one")
check("eve cannot read", get(eve, f"/{S}/a.txt")[0] == 404)
check("eve does not see the share", S not in str(eve("files/list?path=/")), )
check("bob cannot write read-only share", put(bob, f"/pub{X}/x", b"x") == 403)
check("bob is refused admin API", bob("users", ok=False)[0] == 403)
check("path traversal", get(bob, f"/{S}/../../etc/passwd")[0] == 404 and get(bob, "/../etc/passwd")[0] == 404)

def smb(user, share, cmd):
    r = subprocess.run(["smbclient", f"//127.0.0.1/{share}", "-p", "4450", "-U", f"{user}%{user}-pass-123", "-m", "SMB3", "-c", cmd], capture_output=True, text=True, timeout=60)
    return r.returncode, r.stdout + r.stderr
t = tempfile.mkdtemp(); open(t + "/b.txt", "w").write("from smb")
c, o = smb("bob", S, f"put {t}/b.txt b.txt; ls"); check("SMB bob writes", c == 0 and "a.txt" in o and "b.txt" in o, o)
c, o = smb("eve", S, "ls"); check("SMB eve refused", c != 0 and "DENIED" in o, o)
c, o = smb("bob", "pub" + X, f"put {t}/b.txt b.txt"); check("SMB read-only share", "DENIED" in o, o)
c, o = smb("amy", S, f"get b.txt {t}/c.txt"); check("SMB admin reads", c == 0 and open(t + "/c.txt").read() == "from smb", o)
check("web reads the SMB file", get(bob, f"/{S}/b.txt")[1] == b"from smb")
smb("bob", S, "del b.txt"); check("SMB recycle bin", "b.txt" in str(bob(f"files/list?path=/{S}/%23recycle")))

def dav(user, method, path, data=None):
    a = base64.b64encode(f"{user}:{user}-pass-123".encode()).decode()
    return NAS().raw(method, "/dav" + P(path), data, {"Authorization": "Basic " + a})
check("WebDAV put", dav("bob", "PUT", f"/{S}/dav.txt", b"dav")[0] == 201)
check("WebDAV list", b"dav.txt" in dav("bob", "PROPFIND", f"/{S}/")[1])
check("WebDAV eve refused", dav("eve", "GET", f"/{S}/dav.txt")[0] == 404)

SP = f"shares/{S}/snapshots"
n(SP, {}); time.sleep(1.1)
put(bob, f"/{S}/a.txt", b"version two", "&overwrite=1"); put(bob, f"/{S}/new.txt", b"new")
snaps = n(SP); check("snapshot listed", len(snaps) == 1, snaps)
c, o = smb("bob", S, "allinfo a.txt"); check("Windows previous versions", snaps[0]["name"] in o or "@GMT" in o, o)
n.job(n(f"{SP}/{snaps[0]['name']}/restore", {}))
check("snapshot restored", get(bob, f"/{S}/a.txt")[1] == b"version one" and get(bob, f"/{S}/new.txt")[0] == 404)
check("safety snapshot kept", len(n(SP)) == 2)
check("bob still writes after restore", put(bob, f"/{S}/after.txt", b"x") == 200)

l = bob("links", {"path": f"/{S}/a.txt", "days": 7, "password": "pw12"})["token"]
anon = NAS()
check("link asks for password", anon.raw("GET", "/s/" + l)[0] == 200 and anon.raw("POST", "/s/" + l, b"password=no")[0] == 403)
r = anon.raw("POST", "/s/" + l, b"password=pw12", {"Content-Type": "application/x-www-form-urlencoded"}); check("link downloads", r[1] == b"version one", r)
c, o = smb("bob", S, "ls"); check("quota limits the visible size", "1048576 blocks of size 1024" in o or VOL != "volume1", o)

# permission change removes access at once
sh = next(x for x in n("shares") if x["name"] == S); sh["perms"] = {"u:bob": "ro"}
n("shares", sh); time.sleep(4)
check("bob demoted to read-only", put(bob, f"/{S}/z", b"z") == 403 and get(bob, f"/{S}/a.txt")[0] == 200)
print("failures:", check.bad); sys.exit(check.bad > 0)
