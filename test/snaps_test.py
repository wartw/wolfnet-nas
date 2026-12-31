"""What snapshots changed and how much they hold. Needs a disposable VM with the admin amy.
snaps_test.py VOLUME [encrypted]   (NAS_PORT, NAS_VM = ssh wrapper)"""
import os, subprocess, sys, time, urllib.parse
from nasapi import *
vol, enc = sys.argv[1], "encrypted" in sys.argv; VM = os.environ.get("NAS_VM", "/tmp/vm/s.sh").split(); S = "快照" + ("密" if enc else "") + vol[-1]
def vm(c, t=300): r = subprocess.run([*VM, c], capture_output=True, text=True, timeout=t, stdin=subprocess.DEVNULL); return (r.stdout + r.stderr).strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
if "eve" not in [u["name"] for u in n("users")]: n("users", {"create": True, "name": "eve", "password": "eve-pass-123", "groups": []})
FS = next(v["fs"] for v in n("volumes") if v["name"] == vol); print("==", FS, "encrypted" if enc else "")
if S in [h["name"] for h in n("shares")]: n(f"shares/{S}?confirm={S}", method="DELETE")
n("shares", {"create": True, "name": S, "volume": vol, "perms": {"g:nasusers": "rw"}, "recycle": True, "nfs": [], "lock": {}, "versions": -1, "encrypted": enc, "passphrase": "geheim-123" if enc else ""})
P, D = f"shares/{S}/snapshots", f"/{vol}/{S}"
def snap():
    n(P, {}); time.sleep(1.1); return n(P)[0]["name"]
def put(p, b): c = n.raw("PUT", "/api/files/put?overwrite=1&mkdir=1&path=" + urllib.parse.quote(f"/{S}/{p}"), b); assert c[0] == 200, c
def op(o, *p, **k): n("files/op", {"op": o, "paths": [f"/{S}/{x}" for x in p], **k})
def diff(s, now=False, limit=200, **q):
    r = n(f"{P}/{s}/changes", {"now": now}); e = time.time() + limit
    while r["state"] == "running" and time.time() < e: time.sleep(.5); r = n(f"{P}/{s}/changes?" + urllib.parse.urlencode({"id": r["id"]}))
    if q: r = n(f"{P}/{s}/changes?" + urllib.parse.urlencode({"id": r["id"], **q}))
    return r
def says(r): return sorted((c["kind"] + " " + (c["old"] + " -> " if c["kind"] == "move" else "") + c["path"] + ("/" if c["dir"] else "") + (" => " + c["to"] if c.get("to") else "") + (" +mod" if c["mod"] else "")) for c in r["list"])
odd = "怪 名\t'\"\\ %20.txt"; R = lambda k: os.urandom(k)
for p, k in (("a.txt", 5000), ("報表/一月.xlsx", 20000), ("報表/二月.xlsx", 20000), ("keep.bin", 3 << 20), ("gone.bin", 6 << 20), ("d/deep/f.txt", 100), ("trash.txt", 70), ("save.docx", 9000), ("perm.txt", 10), ("bytes.bin", 5000), (odd, 30)): put(p, R(k))
time.sleep(8)  # the fingerprints come after the files
A = snap()
r = diff(A); check("the oldest has none before it", r["state"] == "first", r)
r = diff(A, True); check("no change until now", r["state"] == "done" and not r["list"] and not r["attr"], r)
op("delete", "trash.txt")
for s in n(P):
    if s["ver"]: n(f"{P}/{s['name']}", method="DELETE")  # taken before the deletion; it would be the one before B
put("報表/一月.xlsx", R(25000)); put("neu/x.txt", b"x"); op("rename", "d", name="e"); vm(f"rm '{D}/gone.bin'; chmod 600 {D}/perm.txt; cp {D}/save.docx {D}/.t; echo more >> {D}/.t; mv {D}/.t {D}/save.docx; touch -r {D}/bytes.bin /tmp/t; mkdir -p {D}/.functions/f; echo s > {D}/.functions/f/secret; sync")
op("rename", "a.txt", name="b.txt"); op("rename", odd, name="neu " + odd); time.sleep(8)
want = sorted(["mod 報表/一月.xlsx", "new neu/", "new neu/x.txt", "move d -> e/", "del trash.txt => #recycle/trash.txt", "del gone.bin", "mod save.docx", "move a.txt -> b.txt", f"move {odd} -> neu {odd}"])
r = diff(A, True); check("changes until now", says(r) == want, (says(r), r.get("error"))); check("  only permissions", r["attr"] == 1, r["attr"])
c = {x["path"]: x for x in r["list"]}; check("  sizes", (c["報表/一月.xlsx"]["was"], c["報表/一月.xlsx"]["size"], c["gone.bin"]["was"]) == (20000, 25000, 6 << 20), c)
check("  nothing left behind", ".now-" not in vm(f"ls -A /{vol}/.snapshots/*") and "zfs-diff" not in vm("zfs list -t snapshot"), "")
B = snap(); r = diff(B); check("the same against the one before", says(r) == want and r["from"] == A and r["to"] == B, (says(r), r))
check("  counts", r["counts"] == {"mod": 2, "new": 2, "move": 3, "del": 2} and r["total"] == 9, r); x = diff(B, kind="del", q="TRASH"); check("  one kind, search", says(x) == ["del trash.txt => #recycle/trash.txt"], x)
put("keep.bin", R(3 << 20)); vm(f"rm -r {D}/報表; sync"); C = snap(); check("folder deleted", {"del 報表/", "del 報表/一月.xlsx", "del 報表/二月.xlsx", "mod keep.bin"} == set(says(diff(C))), says(diff(C)))
def sizes(limit=60):
    e = time.time() + limit
    while time.time() < e:
        l = n(P)
        if all(s["size"] >= 0 and not s["wait"] for s in l): return {s["name"]: s["size"] for s in l}
        time.sleep(1)
    return {s["name"]: s["size"] for s in l}
z = sizes(); mb = 1 << 20; check("space of the snapshots", 6 * mb <= z[A] < 7 * mb and 0 <= z[B] < mb and 0 <= z[C] < mb, z)
n(f"{P}/{B}", method="DELETE"); z = sizes(); check("what two shared belongs to the one that is left", 9 * mb <= z[A] < 10 * mb, z)
eve = NAS(); eve("login", {"name": "eve", "password": "eve-pass-123"}); check("only administrators", eve(f"{P}/{C}/changes", {"now": True}, ok=False)[0] == 403 and eve(f"{P}/{C}/changes?id=" + r["id"], ok=False)[0] == 403)
check("unknown snapshot", n(f"{P}/GMT-2020.01.01-00.00.00/changes", {}, ok=False)[0] == 400 and n(f"{P}/..%2f..%2fx/changes", {}, ok=False)[0] != 200)
if enc:
    r = n(f"{P}/{C}/changes", {"now": True}); c, j = n(f"shares/{S}/lock", {"lock": True}, ok=False); check("the folder can be locked meanwhile", c == 200, j)
    c, j = n(f"{P}/{C}/changes?id=" + r["id"], ok=False); check("no names from a locked folder", c == 400 and "list" not in j, j); n(f"shares/{S}/lock", {"lock": False, "passphrase": "geheim-123"})
    c, j = n(f"{P}/{C}/changes?id=" + r["id"], ok=False); check("nor from before, after it is open again", c == 400, j)
print("== many files"); vm(f"mkdir {D}/many; cd {D}/many; seq 1 30000 | xargs touch; sync"); M = snap(); t = time.time(); r = diff(M); check(f"30000 new files ({time.time() - t:.0f} s)", r["state"] == "done" and r["total"] == 30001 and len(r["list"]) == 200, (r["state"], r["total"], r.get("error")))
x = diff(M, skip=30000); check("the last page", len(x["list"]) == 1, len(x["list"]))
print("== in the way"); n(f"{P}/{M}/changes", {"now": True}); vm(f"rm -r {D}/many"); r = n(f"{P}/{M}/changes", {"now": True}); c, j = n(f"{P}/{M}", method="DELETE", ok=False); check("a snapshot can be deleted while it is compared", c == 200, j)
time.sleep(1); check("nothing is left behind", ".now-" not in vm(f"ls -A /{vol}/.snapshots/*"), vm(f"ls -A /{vol}/.snapshots/*"))
if FS == "btrfs":
    vm(f"btrfs subvolume snapshot -r {D} /{vol}/.snapshots/{S}/.now-abc; systemctl restart nasd"); time.sleep(20); check("cleaned after a power failure", ".now-" not in vm(f"ls -A /{vol}/.snapshots/{S}"))
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"}); n(P, {}); c, j = n(f"shares/{S}?confirm={S}", method="DELETE", ok=False); check("the folder can be deleted", c == 200, j)
print("failures:", check.bad); sys.exit(check.bad > 0)
