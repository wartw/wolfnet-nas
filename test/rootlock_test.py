"""Signed updates and the root lock. usage: rootlock_test.py update|lock . "lock" cannot be undone: run it on a copy of the VM.
Needs KEY (signing key) and DIST (folder with nas-X.Y.Z-amd64.tar.gz of this source)."""
import glob, os, re, shutil, subprocess, sys, tempfile
from nasapi import *
VMD = os.environ.get("NAS_VM", "/tmp/vm"); w = sys.argv[1]
def vm(c, i=None): r = subprocess.run([VMD + "/s.sh", c], capture_output=True, text=True, input=i or "", timeout=600); return (r.stdout + r.stderr).strip()
def login(u="amy", s=300):
    end = time.time() + s
    while True:
        try: x = NAS(); x("login", {"name": u, "password": u + "-pass-123"}); return x
        except (OSError, SystemExit):
            if time.time() > end: raise
            time.sleep(5)
n = login()
if w == "update":
    KEY, SRC = os.environ["KEY"], os.path.dirname(os.path.dirname(os.path.abspath(__file__))); T = tempfile.mkdtemp()
    ver = lambda: n("updates")["versions"]["nasd"]; have = ver(); a, b, c = map(int, have.split(".")); up = f"{a}.{b}.{c + 1}"; bad_ = f"{a}.{b}.{c + 2}"
    sign = lambda key, tgz, out: subprocess.run(["go", "run", "./cmd/nas-sign", key, tgz, out], cwd=SRC, check=True)
    def pack(v, fix=lambda d: None):
        """The real package with another version number."""
        s = glob.glob(os.environ["DIST"] + "/nas-*-amd64.tar.gz")[0]; subprocess.run(["tar", "-C", T, "-xzf", s], check=True); d0 = T + "/" + os.path.basename(s)[:-7]; d = f"{T}/nas-{v}-amd64"; os.rename(d0, d)
        m = SRC + "/cmd/nasd/main.go"; t = open(m).read(); ov = T + "/main.go"; open(ov, "w").write(re.sub(r'^var version = ".*"', f'var version = "{v}"', t, flags=re.M)); open(T + "/o.json", "w").write(json.dumps({"Replace": {m: ov}}))
        subprocess.run(["go", "build", "-overlay", T + "/o.json", "-trimpath", "-ldflags=-s -w", "-o", d + "/bin/nasd", "./cmd/nasd"], cwd=SRC, check=True, env={**os.environ, "CGO_ENABLED": "0"}); fix(d)
        o = f"{T}/nas-{v}-amd64.tar.gz"; subprocess.run(["tar", "-C", T, "-czf", o, f"nas-{v}-amd64"], check=True); shutil.rmtree(d); return o
    send = lambda f, x=None: (x or n).raw("POST", "/api/updates/upload", open(f, "rb").read())
    good = pack(up); sign(KEY, good, T + "/good.nas"); subprocess.run(["go", "run", "./cmd/nas-sign", "new-key", T + "/other"], cwd=SRC, check=True, stdout=subprocess.DEVNULL); sign(T + "/other", good, T + "/foreign.nas")
    check("tar.gz without a signature refused", send(good)[0] != 200); r = send(T + "/foreign.nas"); check("signed by someone else refused", r[0] != 200 and "簽章" in r[1].decode(), r[1].decode())
    d = bytearray(open(T + "/good.nas", "rb").read()); d[-1000] ^= 1; open(T + "/broken.nas", "wb").write(d); check("changed file refused", send(T + "/broken.nas")[0] != 200); check("users cannot update", login("bob").raw("POST", "/api/updates/upload", b"x")[0] == 403); check("nothing changed", ver() == have)
    r = send(T + "/good.nas"); check("accepted", r[0] == 200, r[1].decode())
    end = time.time() + 900
    while time.time() < end:
        try:
            if n("updates", ok=False)[1].get("versions", {}).get("nasd") == up: break
            if n("updates", ok=False)[0] == 401: n = login()
        except OSError: pass
        time.sleep(5)
    n = login(); check("new version runs", ver() == up, ver()); time.sleep(25); h = n("updates")["status"]["history"]; check("recorded", any(x["to"] == up and not x.get("error") for x in h), h[-2:]); print(vm("ls /opt/nas; systemctl is-active nasd smbd docker"))
    old = pack(have); sign(KEY, old, T + "/old.nas"); r = send(T + "/old.nas"); check("older version refused", r[0] != 200 and "舊版" in r[1].decode(), r[1].decode())
    # a version that installs and then does not start
    def broken(d): p = d + "/nasd.service"; t = open(p).read(); open(p, "w").write(t.replace("ExecStart=/opt/nas/bin/nasd", "ExecStart=/opt/nas/bin/nasd worker"))
    b = pack(bad_, broken); sign(KEY, b, T + "/bad.nas"); before = vm("sha256sum /etc/systemd/system/nasd.service"); r = send(T + "/bad.nas"); check("bad version taken", r[0] == 200, r[1].decode()); time.sleep(60)
    end = time.time() + 900
    while time.time() < end and not any(x["to"] == bad_ for x in (lambda: (n("updates", ok=False)[1].get("status") or {}).get("history") or [])() if True) :
        time.sleep(5)
        try: n = login(s=600)
        except SystemExit: pass
    h = [x for x in n("updates")["status"]["history"] if x["to"] == bad_]; check("went back by itself", ver() == up and h[-1]["to"] == bad_ and h[-1].get("error"), h[-1]); check("  service file too", vm("sha256sum /etc/systemd/system/nasd.service") == before); print("   ", h[-1].get("error"))
if w == "lock":
    # a person of the Ubuntu installer, with sudo and a shell
    vm("useradd -m -s /bin/bash -G sudo,adm,docker ubu; echo 'ubu:ubu-pass-1' | chpasswd; mkdir -p /home/ubu/.ssh; cp /root/.ssh/authorized_keys /home/ubu/.ssh/; chown -R ubu /home/ubu/.ssh; chmod 700 /home/ubu/.ssh")
    ssh = lambda who, c="id": subprocess.run(["ssh", "-q", "-i", VMD + "/k", "-p", os.environ.get("NAS_SSH", "2222"), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "BatchMode=yes", "-o", "ConnectTimeout=20", who + "@127.0.0.1", c], capture_output=True, text=True, timeout=90).stdout
    check("before: a shell", "ubu" in ssh("ubu"), ssh("ubu")); V = n("volumes")[0]["name"]
    if not any(s["name"] == "pub" for s in n("shares")): n("shares", {"create": True, "name": "pub", "volume": V, "perms": {"u:bob": "rw", "u:amy": "rw"}, "nfs": [], "lock": {}})
    script = lambda t: {"type": "script", "name": "s", "enabled": True, "schedule": {"every": "manual"}, "shares": [], "script": t}
    n("tasks", script("id -un > /{0}/pub/who; cat /etc/shadow > /{0}/pub/shadow; cat /var/lib/nasd/state.json > /{0}/pub/state; systemctl stop smbd; ls /run/docker.sock; touch /etc/x".format(V))); t = n("tasks")[-1]
    check("needs every confirmation", n("root/lock", {"confirm": "x", "password": "amy-pass-123", "accept": True}, ok=False)[0] != 200 and n("root/lock", {"confirm": "鎖定 root", "password": "wrong", "accept": True}, ok=False)[0] != 200 and login("bob")("root/lock", {"confirm": "鎖定 root", "password": "bob-pass-123", "accept": True}, ok=False)[0] == 403)
    j = n.job(n("root/lock", {"confirm": "鎖定 root", "password": "amy-pass-123", "accept": True}), 600, ok=False); check("locked", j["state"] == "done" and n("root")["at"][:4] != "0001", j)
    check("no root over SSH", ssh("root") == ""); check("no shell for the first account", ssh("ubu") == ""); n("tasks/" + t["id"] + "/run", {}); time.sleep(12)
    get = lambda f: n.raw("GET", "/api/files/get?path=/pub/" + f); check("scripts run as the person", get("who")[1].strip() == b"amy", get("who")[:2]); check("  and read no secrets", all(not get(f)[1].count(b":") or get(f)[0] != 200 for f in ("shadow", "state")), get("shadow")[1][:80])
    c, j = n("apps", {"id": "evil", "volume": V, "port": 0, "compose": "services:\n  a:\n    image: busybox\n    privileged: true\n    volumes: ['/:/host']\n"}, ok=False); r = n.job(j, 200, ok=False) if c == 200 else {"state": "failed"}; check("container with root on the host refused", r["state"] == "failed", r)
    s = subprocess.run(["smbclient", "//127.0.0.1/pub", "-p", os.environ.get("NAS_SMB", "4450"), "-U", "bob%bob-pass-123", "-c", "ls"], capture_output=True, text=True); check("files still work", "blocks" in s.stdout, s.stdout + s.stderr)
    r = subprocess.run(f"echo ls | sshpass -p bob-pass-123 sftp -P {os.environ.get('NAS_SSH', '2222')} -oStrictHostKeyChecking=no -oUserKnownHostsFile=/dev/null bob@127.0.0.1", shell=True, capture_output=True, text=True); check("SFTP still works", "pub" in r.stdout, r.stdout + r.stderr)
    print("Look inside the disk image for the rest: lockcheck.sh")
print("failures:", check.bad)
