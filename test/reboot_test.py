"""After a restart everything must come back without anyone touching it."""
import subprocess
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
n = NAS()
for _ in range(60):
    try: n("login", {"name": "amy", "password": "amy-pass-123"}); break
    except OSError: time.sleep(1)
time.sleep(12)
print(vm("systemctl --failed --no-legend; journalctl -u nasd -b -o cat --no-pager | tail -8"))
check("volume healthy", n("volumes")[0]["health"] == "healthy", n("volumes"))
sh = n("shares"); check("shares unlocked", sh and not any(s["locked"] for s in sh), sh)
check("every share mounted for SFTP/FTP", all(vm(f"mountpoint -q '/srv/nas/{s['name']}' && echo y") == "y" for s in sh))
b = NAS(); b("login", {"name": "bob", "password": "bob-pass-123"})
check("file still there", b.raw("GET", "/api/files/get?path=" + urllib.parse.quote("/照片1/a.txt"))[1] == b"version one")
r = subprocess.run(["smbclient", "//127.0.0.1/照片1", "-p", "4450", "-U", "bob%bob-pass-123", "-c", "ls"], capture_output=True, text=True); check("SMB", "a.txt" in r.stdout, r.stdout + r.stderr)
s = n("s3"); check("S3 running with its buckets", s["running"] and len(s["buckets"]) > 0, s)
s = n("san"); check("iSCSI target back on both paths", s["conf"]["enabled"] and not s.get("problem"), s.get("problem"))
check("NFS export", "照片1" in vm("exportfs -s") or "\\3" in vm("exportfs -s"), vm("exportfs -s"))
check("services", vm("systemctl is-active smbd nfs-server vsftpd ssh docker nas-s3 nas-target").split() == ["active"] * 7)
c = vm("curl -sk --ssl-reqd -u bob:bob-pass-123 ftp://127.0.0.1/ | head -20"); check("FTPS login lists shares", "work" in c, c)
check("FTP without encryption refused", "work" not in vm("curl -s -u bob:bob-pass-123 ftp://127.0.0.1/"))
c = vm("apt-get install -y -q sshpass >/dev/null 2>&1; echo ls | sshpass -p bob-pass-123 sftp -q -o StrictHostKeyChecking=no bob@127.0.0.1"); check("SFTP login lists shares", "work" in c, c)
check("no shell through SSH", "uid=" not in vm("sshpass -p bob-pass-123 ssh -o StrictHostKeyChecking=no bob@127.0.0.1 id 2>&1"))
print("failures:", check.bad)
