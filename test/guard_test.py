"""Ransomware guard, protected snapshots, script sandbox, wipe protection. Needs vault1 from lock_test.py."""
import subprocess, sys
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
def smb(u, c, s="team"): return vm(f"smbclient -U {u}%{u}-pass-123 //127.0.0.1/{s} -c '{c}' 2>&1")
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
names = [s["name"] for s in n("shares")]
if "guard" in sys.argv:
    if "team" not in names: n("shares", {"create": True, "name": "team", "volume": "volume1", "perms": {"g:nasusers": "rw"}, "nfs": [], "lock": {}})
    vm("cd /tmp; mkdir -p up; for i in $(seq 40); do echo doc$i > up/d$i.docx; done")
    smb("bob", "prompt off; lcd /tmp/up; mput *.docx")
    smb("dan", "mkdir dan; cd dan; prompt off; lcd /tmp/up; mput *.docx; " + "; ".join(f"rename dan/d{i}.docx dan/e{i}.docx" for i in range(1, 36))); smb("dan", "cd dan; prompt off; del *")
    time.sleep(3); check("bulk rename and delete by a person is fine", not n("guard").get("blocked"), n("guard"))
    out = smb("bob", "; ".join(f"rename d{i}.docx d{i}.docx.x9k2" for i in range(1, 41)))
    time.sleep(12); g = n("guard"); check("encrypting many files blocks the account", "bob" in (g.get("blocked") or {}), g)
    left = vm("ls /volume1/team/*.docx | wc -l"); print("files untouched:", left)
    check("bob is out, dan still works", "DENIED" in smb("bob", "ls") or "LOGON_FAILURE" in smb("bob", "ls") or "DISABLED" in smb("bob", "ls"), smb("bob", "ls")); check("dan works", "blocks" in smb("dan", "ls"))
    sn = n("shares/team/snapshots"); check("protected snapshot taken", any(s["left"] > 13 * 86400 for s in sn), sn)
    c, j = n("shares/team/snapshots/" + sn[0]["name"], method="DELETE", ok=False); check("protected snapshot cannot be deleted", c != 200, j)
    check("not by zfs destroy either", "busy" in vm(f"zfs destroy volume1/team@{sn[0]['name']} 2>&1; zfs destroy -r volume1/team 2>&1"), "")
    check("told about it", "勒索" in str(n("events")[:9])); n("guard/release/bob", {}); time.sleep(2); check("released", "blocks" in smb("bob", "ls"), smb("bob", "ls"))
if "box" in sys.argv:
    def script(t):
        n("tasks", {"name": "s", "type": "script", "script": t, "schedule": {"every": "manual"}, "shares": []}); i = n("tasks")[-1]["id"]
        j = n.job(n(f"tasks/{i}/run", {}), ok=False); n(f"tasks/{i}", method="DELETE"); return j["log"] + j.get("error", "")
    o = script("chattr -i /volume1/vault1/doc.txt; rm -f /volume1/vault1/doc.txt; systemctl stop smbd; systemd-run --wait chattr -i /volume1/vault1/doc.txt; docker ps; snap list; zpool destroy -f volume1; ls /dev/sda; cat /var/lib/nasd/state.json; echo ok-$((1+1)) > /volume1/team/s.txt; echo end")
    check("a root script cannot lift locks", "end" in o and vm("cat /volume1/vault1/doc.txt") == "original 2" and "i" in vm("lsattr /volume1/vault1/doc.txt").split(" ")[0] and vm("systemctl is-active smbd") == "active" and "passw" not in o and '"users"' not in o, o)
    check("ordinary script work goes on", vm("cat /volume1/team/s.txt") == "ok-2" and "end" in o, o)
    c = {"id": "evil", "volume": "volume1", "port": 0}
    for t, y in (("privileged", "services: {a: {image: busybox, privileged: true}}"), ("host root", "services: {a: {image: busybox, volumes: ['/:/h']}}"), ("locked folder", "services: {a: {image: busybox, volumes: ['/volume1/vault1:/h']}}")):
        j = n.job(n("apps", {**c, "compose": y}), ok=False); check("container refused: " + t, j["state"] == "failed" and "鎖" in j["error"], j)
if "wipe" in sys.argv:   # looks like a reinstall: the volume is still on the disks but nasd does not know it
    vm("""systemctl stop nasd smbd nfs-server nas-s3 docker docker.socket 2>/dev/null; for m in /srv/nas/*; do umount $m; done; zpool export -f volume1 && python3 - <<'X'
import json
p='/var/lib/nasd/state.json'; s=json.load(open(p)); s['volumes']=[v for v in s['volumes'] if v['name']!='volume1']; s['shares']=[h for h in s['shares'] if h['volume']!='volume1']; json.dump(s,open(p,'w'))
X
systemctl start nasd docker smbd""")
    for _ in range(30):
        try: n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"}); break
        except Exception: time.sleep(2)
    f = n("foreign"); print(f); check("old volume found with its locks", len(f) == 1 and f[0]["known"] and "vault1" in f[0]["locked"], f)
    c, j = n("volumes", {"kind": "zfs", "level": "stripe", "disks": ["NASDISK1"], "wipe": True}, ok=False); check("its disk cannot be wiped", c != 200 and "鎖" in j["error"], j)
    n.job(n(f"foreign/{f[0]['id']}/adopt", {})); check("volume is back", n.raw("GET", "/api/files/get?path=/vault1/doc.txt")[1] == b"original 2"); check("shares are back", {"vault1", "team"} <= {s["name"] for s in n("shares")})
    check("lock still runs", n("files/lockinfo?path=/vault1/doc.txt")["left"] > 90 * 86400)
print("failures:", check.bad)
