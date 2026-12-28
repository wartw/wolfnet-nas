"""New hardware for old disks. Run "before" on a fresh NAS with four 3 GB disks
(ISOd1 to ISOd4), move the disks to a freshly installed one, run "after" there,
best with its clock set far ahead. Then put blank disks in place of ISOd1 and
ISOd3 (NEWd1, NEWd3) and run "disk". usage: hw_test.py before|after|disk|plain"""
import json, subprocess, sys
from nasapi import *
KEEP = "/tmp/hw_test.json"; PORT = os.environ.get("NAS_SMB", "4453"); P = urllib.parse.quote
def smb(u, share, cmd, pw=None):
    return subprocess.run(["smbclient", f"//127.0.0.1/{share}", "-p", PORT, "-U", f"{u}%{pw or u + '-pass-123'}", "-c", cmd], capture_output=True, text=True, timeout=120).stdout
def login(u): x = NAS(); return x if x("login", {"name": u, "password": u + "-pass-123"}, ok=False)[0] == 200 else None
put = lambda u, p, d: u.raw("PUT", "/api/files/put?path=" + P(p), d)[0]
get = lambda u, p: u.raw("GET", "/api/files/get?path=" + P(p))
share = lambda n, name, vol, perms, **k: n("shares", {"create": True, "name": name, "volume": vol, "perms": perms, "nfs": [], **k})
unlock = lambda n, s, p: n(f"shares/{s}/lock", {"lock": False, "passphrase": p}, ok=False)
n = NAS()
if sys.argv[1] == "before":
    n("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False); n = login("amy")
    n("groups", {"create": True, "name": "family"})
    for u, g in (("eve", []), ("bob", ["family"])): n("users", {"create": True, "name": u, "password": u + "-pass-123", "groups": g})
    ids = {d["serial"]: d["id"] for d in n("disks")}
    n.job(n("volumes", {"kind": "zfs", "level": "mirror", "disks": [ids["ISOd1"], ids["ISOd2"]], "wipe": True}), 600)
    n.job(n("volumes", {"kind": "md", "level": "raid1", "fs": "btrfs", "disks": [ids["ISOd3"], ids["ISOd4"]], "wipe": True}), 600)
    print([(v["name"], v["kind"], v["health"]) for v in n("volumes")])
    share(n, "early", "volume1", {"g:family": "rw"}, encrypted=True, passphrase="early-pass-1")
    r = n("recovery"); check("no key at first", not r["on"], r)
    check("needs the login password", n("recovery", {"password": "x"}, ok=False)[0] != 200)
    key = n("recovery", {"password": "amy-pass-123"})["key"]; check("key", key.startswith("NAS-"), key)
    share(n, "secret", "volume1", {"g:family": "rw"}, encrypted=True, passphrase="first-pass-1")
    kept = {x["name"]: x["kept"] for x in n("recovery")["shares"]}; check("new folder is covered, the earlier one not yet", kept == {"early": False, "secret": True}, kept)
    check("wrong password not noted", n("shares/early/passphrase", {"old": "wrong-pass-1", "new": ""}, ok=False)[0] != 200)
    n("shares/early/passphrase", {"old": "early-pass-1", "new": ""})
    n("shares/secret/passphrase", {"old": "first-pass-1", "new": "second-pass-2"})
    check("both covered", all(x["kept"] for x in n("recovery")["shares"]))
    n("shares/secret/lock", {"lock": True}); check("the earlier password is gone", unlock(n, "secret", "first-pass-1")[0] != 200)
    c, j = unlock(n, "secret", "second-pass-2"); check("the new one works", c == 200, j)
    new = n("recovery", {"password": "amy-pass-123", "old": key})["key"]
    n("shares/secret/lock", {"lock": True}); check("the replaced key is dead", unlock(n, "secret", key)[0] != 200)
    c, j = unlock(n, "secret", new.lower()); check("the new key opens the folder", c == 200, j)
    share(n, "pub", "volume2", {"g:nasusers": "ro", "u:bob": "rw"})
    share(n, "vault", "volume2", {"g:nasusers": "rw"}, confirm=True, lock={"on": True, "auto": True, "grace": 1, "days": 91, "snap": 0, "readers": ["u:bob"]})
    bob = login("bob")
    for s in ("early", "secret", "pub", "vault"): check("write " + s, put(bob, f"/{s}/doc.txt", ("text of " + s).encode()) == 200)
    t = time.time()
    while time.time() - t < 400:
        left = n("files/lockinfo?path=/vault/doc.txt").get("left") or 0
        if left > 0: break
        time.sleep(5)
    check("locked", left > 90 * 86400, left)
    time.sleep(100); r = n("recovery"); check("settings saved on both volumes", all(v["at"] > "2020" for v in r["volumes"]), r)
    json.dump({"key": new, "left": n("files/lockinfo?path=/vault/doc.txt")["left"], "t": time.time()}, open(KEEP, "w"))
elif sys.argv[1] == "disk":
    k = json.load(open(KEEP)); n = login("amy"); vs = n("volumes"); print([(v["name"], v["health"]) for v in vs])
    check("both miss a disk", all(v["health"] == "degraded" for v in vs), vs); check("still locked after the start", {s["name"]: s["locked"] for s in n("shares")}["secret"])
    for v, new in (("volume1", "NEWd1"), ("volume2", "NEWd3")):
        d = next(x for x in n("disks") if x["serial"] == new); c, j = n(f"volumes/{v}/disk", {"action": "replace", "disks": [d["id"]], "old": "", "wipe": True}, ok=False); check("start " + v, c == 200, j)
        if c == 200: j = n.job(j, 900, ok=False); check("repair without the password", j["state"] == "done", j)
    for _ in range(60):
        h = {v["name"]: v["health"] for v in n("volumes")}
        if set(h.values()) == {"healthy"}: break
        time.sleep(5)
    check("healthy", set(h.values()) == {"healthy"}, h); c, j = unlock(n, "secret", "second-pass-2"); check("password still opens it", c == 200, j)
    check("content", get(n, "/secret/doc.txt")[1] == b"text of secret" and get(n, "/vault/doc.txt")[1] == b"text of vault")
else:
    k = json.load(open(KEEP)); n("setup", {"name": "carol", "password": "carol-pass-123"}, ok=False); n = login("carol")
    f = n("foreign"); print([(x["name"], x["known"], x["sealed"], x["locked"], x["saved"]) for x in f])
    check("both volumes found, with settings", len(f) == 2 and all(x["known"] and x["sealed"] for x in f), f)
    v1 = next(x for x in f if x["name"] == "volume1"); v2 = next(x for x in f if x["name"] == "volume2")
    d = [x["id"] for x in n("disks") if x["serial"] in ("ISOd3", "ISOd4")]
    c, j = n("volumes", {"kind": "zfs", "level": "mirror", "disks": d, "wipe": True}, ok=False)
    if c == 200: j = n.job(j, 300, ok=False); c = 200 if j["state"] == "done" else 400
    check("disks with locked files cannot be wiped here either", c != 200 and "鎖" in str(j), j)
    check("wrong key refused", n(f"foreign/{v1['id']}/restore", {"key": k["key"][:-1] + ("A" if k["key"][-1] != "A" else "B")}, ok=False)[0] != 200)
    if sys.argv[1] == "plain":
        for x in (v1, v2): n.job(n(f"foreign/{x['id']}/adopt", {"key": ""}), 600)
        c, j = unlock(n, "secret", "second-pass-2"); check("the password alone opens the folder on new hardware", c == 200, j)
        c, j = unlock(n, "early", k["key"]); check("so does the key", c == 200, j)
        check("content", get(n, "/secret/doc.txt")[1] == b"text of secret" and get(n, "/early/doc.txt")[1] == b"text of early")
    else:
        j = n.job(n(f"foreign/{v1['id']}/restore", {"key": k["key"]}), 900, ok=False); print(j["log"][-1500:]); check("restore", j["state"] == "done", j)
        time.sleep(45); amy, bob, eve, n = (login(u) for u in ("amy", "bob", "eve", "carol"))
        check("everybody logs in with the old password, and the new admin too", amy and bob and eve and n)
        us = {u["name"]: u for u in amy("users")}; check("rights", us["amy"]["admin"] and us["carol"]["admin"] and us["bob"]["groups"] == ["family"] and not us["bob"]["admin"], us)
        check("volumes", sorted((v["name"], v["health"]) for v in amy("volumes")) == [("volume1", "healthy"), ("volume2", "healthy")], amy("volumes"))
        for s in ("early", "secret", "pub", "vault"): b = get(bob, f"/{s}/doc.txt"); check("bob reads " + s, b[1] == ("text of " + s).encode(), b[:2])
        check("eve may not", get(eve, "/secret/doc.txt")[0] in (403, 404) and get(eve, "/vault/doc.txt")[0] == 403, (get(eve, "/secret/doc.txt")[:2], get(eve, "/vault/doc.txt")[:2]))
        o = smb("bob", "secret", "ls"); check("SMB with the old password", "doc.txt" in o, o)
        o = smb("eve", "secret", "ls"); check("SMB keeps eve out", "DENIED" in o, o)
        n("shares/secret/lock", {"lock": True}); c, j = unlock(n, "secret", k["key"]); check("the key still opens it here", c == 200, j)
        check("key and copies go on", n("recovery")["on"] and all(x["kept"] for x in n("recovery")["shares"]), n("recovery"))
    i = n("files/lockinfo?path=/vault/doc.txt"); gone = k["left"] - i["left"]; check("the lock did not get shorter", 0 <= gone <= time.time() - k["t"] + 300, (gone, time.time() - k["t"], i))
    c, j = n("files/op", {"op": "delete", "paths": ["/vault/doc.txt"]}, ok=False); check("locked file stays", c != 200 and get(n, "/vault/doc.txt")[1] == b"text of vault", j)
    check("folder with locks stays", n("shares/vault?confirm=vault", method="DELETE", ok=False)[0] != 200)
print("failures:", check.bad)
