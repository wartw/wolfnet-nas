"""The modules of the store, with real updates. VM only.
Steps, each on its own so that a machine can be copied in between:
  setup          an administrator and a volume, nothing else
  use            uses the S3 server, a LUN, Docker, and (from 0.7.7 on) a function, on the old version
  update V [FILE]  installs a signed update, from a USB stick or from FILE, and waits for version V
  kept           after an update: everything above still runs and counts as installed
  clean          after an update of a NAS that used nothing: nothing runs, and the addresses say so
  store          installs and removes each module that needs no download, with and without its data
  back V         goes back to the version before, which must find everything it needs
NAS_VM is a command that runs a shell line in the VM, NAS_PORT the port of the page, S3_PORT that of S3."""
import os, subprocess, sys
from nasapi import *
VM, S3 = os.environ["NAS_VM"].split(), "http://127.0.0.1:" + os.environ.get("S3_PORT", "7070")
def vm(c, i=None): r = subprocess.run([*VM, c], capture_output=True, text=True, input=i or ""); return (r.stdout + r.stderr).strip()
def sign():
    for i in range(60):  # an update restarts the NAS more than once
        try: x = NAS(); x("login", {"name": "amy", "password": "amy-pass-123"}); return x
        except OSError: time.sleep(3)
    raise SystemExit("FAIL no answer")
def wait(f, what, limit=900, every=3):
    t = time.time()
    while time.time() - t < limit:
        try:
            x = f()
            if x: print(f"     {what}: {time.time() - t:.0f} s", flush=True); return x
        except (OSError, ValueError, SystemExit): pass
        time.sleep(every)
    raise SystemExit("FAIL timeout: " + what)
KEY = os.environ.get("KEYFILE", "/tmp/modkey")
def s3(method, path, body=""):
    k = json.load(open(KEY)); r = subprocess.run(["curl", "-s", "--noproxy", "127.0.0.1", "-m", "20", "-w", "\n%{http_code}", "--aws-sigv4", "aws:amz:us-east-1:s3", "-u", k["access"] + ":" + k["secret"], "-X", method, *(["-d", body, "-H", "Content-Type: text/plain"] if body else []), S3 + path], capture_output=True, text=True).stdout
    b, _, c = r.rpartition("\n"); return int(c or 0), b
active = lambda u: vm("systemctl is-active " + u)
COMPOSE = "services: {a: {image: 'nas-test:1', command: sleep 1000000, restart: unless-stopped, stop_grace_period: 1s}}"
box = lambda: vm("docker inspect -f '{{.State.Status}}' $(docker ps -aq --filter label=com.docker.compose.project=nas-mine) 2>&1")
lun = lambda: vm("ls /sys/kernel/config/target/iscsi 2>/dev/null | grep iqn; ls /sys/kernel/config/target/core/*/ 2>/dev/null | grep disk1")
mods = lambda n: sorted(n("hello")["mods"])
step, args = sys.argv[1], sys.argv[2:]

if step == "setup":
    n = NAS(); n("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False); n = sign()
    if not n("volumes"): n.job(n("volumes", {"kind": "md", "level": "raid1", "fs": "btrfs", "disks": os.environ.get("DISKS", "NASDISK1 NASDISK2").split(), "wipe": True}), limit=600)
    if not n("shares"): n("shares", {"create": True, "name": "data", "volume": "volume1", "perms": {}, "nfs": []})
    n("updates", {**{x: y for x, y in n("updates")["conf"].items() if x != "bad"}, "noSelf": True, "noSystem": True, "noTools": True, "noApps": True, "noReboot": True, "noRelease": True})
    print(n("volumes")[0]["health"])

if step == "use":
    n = sign()
    if "s3data" not in [s["name"] for s in n("shares")]: n("shares", {"create": True, "name": "s3data", "volume": "volume1", "perms": {}, "nfs": []})
    n("s3", {"enabled": True, "share": "s3data", "port": 7070, "region": "us-east-1", "domain": "", "tls": False})
    json.dump(n("s3/keys", {"user": "amy", "role": "userplus"}), open(KEY, "w"))
    wait(lambda: s3("PUT", "/bkt")[0] == 200, "bucket"); check("object", s3("PUT", "/bkt/a.txt", "hello")[0] == 200)
    ip = vm("hostname -I").split()[0]
    n("san", {"enabled": True, "portals": [ip], "fcPorts": []}); n("san/luns", {"name": "disk1", "volume": "volume1", "sizeGB": 1, "thin": True}); check("LUN", "disk1" in lun(), lun())
    print(vm("mkdir -p /tmp/im/bin; cp /usr/bin/busybox /tmp/im/bin/ 2>/dev/null || cp /usr/lib/initramfs-tools/bin/busybox /tmp/im/bin/; ln -sf busybox /tmp/im/bin/sleep; ldd /tmp/im/bin/busybox | grep -o '/[^ ]*' | xargs -I{} cp --parents {} /tmp/im/; tar -C /tmp/im -c . | docker import - nas-test:1"))
    n.job(n("apps", {"id": "mine", "volume": "volume1", "port": 0, "compose": COMPOSE})); check("container", box() == "running", box())
    if "fn" in args:
        f = n("fns"); r = n("fns", {"share": "data", "ts": False, "open": True, "vars": [], "kv": [], "d1": [], "buckets": [], "dirs": [], "crons": [], "mem": 128, "cpu": 100, "secs": 20, "disk": 1, "noNet": False, "date": f.get("date", ""), "name": "one", "port": f["port"], "code": "export default { async fetch() { return new Response('hi') } }"}, ok=False); check("function", r[0] == 200, r)

if step == "update":
    n = sign(); old = n("overview")["version"]
    if len(args) > 1: print(n.raw("POST", "/api/updates/upload", open(args[1], "rb").read(), {"Content-Type": "application/octet-stream"})[:2])
    else: u = next(x for x in n("updates/usb") if x.get("version") == args[0]); n("updates/usb", {"dev": u["dev"], "name": u["name"]})
    wait(lambda: sign()("overview")["version"] == args[0], old + " -> " + args[0], 1500, 20)

if step == "kept":
    n = sign(); want = ["docker"] + (["fns"] if "fn" in args else []) + ["s3", "san"]
    check("counted as installed", mods(n) == want, mods(n))
    wait(lambda: s3("GET", "/bkt/a.txt") == (200, "hello"), "S3 answers"); check("the LUN is there", "disk1" in lun(), lun())
    wait(lambda: box() == "running", "the container runs"); check("Docker stays on", active("docker") == "active" and vm("systemctl is-enabled docker") == "enabled")
    check("home page is clean", n("hello")["desk"]["home"] == ["files", "storage", "shares", "apps", "settings"], n("hello")["desk"])
    check("the container has an icon", [a["id"] for a in n("hello")["apps"]] == ["mine"], n("hello")["apps"])
    check("what was not used is gone", n("tailscale", ok=False)[0] != 200 and n("vms", ok=False)[0] != 200)
    if "fn" in args: wait(lambda: '"up"' in json.dumps(n("fns")), "the function runs")

if step == "clean":
    n = sign(); check("no modules", mods(n) == [], mods(n))
    for p in ("s3", "san", "vms", "fns", "tailscale", "containers", "images"):
        c, j = n(p, ok=False); check(p + " refuses", c != 200 and "應用商店" in j.get("error", ""), (c, j))
    wait(lambda: active("docker") != "active", "Docker rests", 200); check("not after a restart either", vm("systemctl is-enabled docker docker.socket").split() == ["disabled", "disabled"], vm("systemctl is-enabled docker docker.socket"))
    check("nothing of the modules runs", not vm("pgrep -a 'versitygw|workerd|nas-tailscale|dockerd|containerd|libvirtd'"), vm("pgrep -a 'versitygw|workerd|nas-tailscale|dockerd|containerd|libvirtd'"))
    check("built-in parts work", n("volumes")[0]["health"] == "healthy" and len(n("shares")) == 1 and n("clouds") == [])

if step == "store":
    n = sign()
    def add(i, **k): n.job(n(f"store/{i}/install", {"pin": True, **k}), limit=400)
    def drop(i, wipe=False): n.job(n(f"store/{i}/remove", {"wipe": wipe, "confirm": {"s3": "S3 伺服器", "san": "區塊儲存", "docker": "Docker 容器", "fns": "無伺服器", "tail": "Tailscale"}.get(i, i)}), limit=400)
    names = {i["id"]: i for i in n("store")}; check("store", all(names[i]["local"] for i in ("s3", "san", "docker", "fns", "tail")) and names["vms"]["mb"] > 0 and not any(i["installed"] for i in names.values()), names)
    add("s3"); check("S3 has an icon", "s3" in n("hello")["desk"]["home"] and mods(n) == ["s3"], n("hello"))
    if "s3data" not in [s["name"] for s in n("shares")]: n("shares", {"create": True, "name": "s3data", "volume": "volume1", "perms": {}, "nfs": []})
    n("s3", {"enabled": True, "share": "s3data", "port": 7070, "region": "us-east-1", "domain": "", "tls": False}); json.dump(n("s3/keys", {"user": "amy", "role": "userplus"}), open(KEY, "w"))
    wait(lambda: s3("PUT", "/bkt")[0] == 200, "bucket"); s3("PUT", "/bkt/a.txt", "hello")
    c, j = n("store/s3/remove", {"wipe": True, "confirm": "no"}, ok=False); check("wiping wants the name", c != 200, (c, j))
    drop("s3"); check("S3 stopped, no icon", s3("GET", "/bkt/a.txt")[0] == 0 and "s3" not in n("hello")["desk"]["home"] and n("s3", ok=False)[0] != 200, s3("GET", "/bkt/a.txt"))
    check("the store knows of the data", next(i for i in n("store") if i["id"] == "s3")["kept"] == "yes")
    add("s3"); wait(lambda: s3("GET", "/bkt/a.txt") == (200, "hello"), "S3 is back with its key")
    drop("s3", True); check("the files stay when the keys go", vm("find /volume1 /mnt /srv -name a.txt 2>/dev/null | head -1; find / -xdev -path /proc -prune -o -name a.txt -print 2>/dev/null | head -1") != "")
    add("s3"); check("no keys any more", n("s3")["conf"]["keys"] == [] and not n("s3")["conf"]["enabled"], n("s3")["conf"]); drop("s3")
    add("san"); ip = vm("hostname -I").split()[0]; n("san", {"enabled": True, "portals": [ip], "fcPorts": []}); n("san/luns", {"name": "disk1", "volume": "volume1", "sizeGB": 1, "thin": True}); check("LUN", "disk1" in lun(), lun())
    drop("san"); check("the target is gone", "iqn" not in lun(), lun()); add("san"); check("the LUN is back", "disk1" in lun() and "iqn" in lun(), lun())
    drop("san", True); add("san"); check("wiped", not n("san")["conf"]["luns"], n("san")["conf"]); drop("san")
    add("docker"); check("Docker runs", active("docker") == "active"); drop("docker"); check("Docker rests", active("docker") != "active", active("docker"))
    add("fns"); check("functions", n("fns", ok=False)[0] == 200); drop("fns")
    add("tail"); check("Tailscale page", n("tailscale", ok=False)[0] == 200); drop("tail")
    check("nothing left", mods(n) == [] and not vm("pgrep -a 'versitygw|workerd|nas-tailscale|dockerd|libvirtd'"), (mods(n), vm("pgrep -a 'versitygw|workerd|nas-tailscale|dockerd|libvirtd'")))

if step == "back":
    n = sign(); print(n("updates/back", {}, ok=False)); wait(lambda: sign()("overview")["version"] == args[0], "back to " + args[0], 600); n = sign()
    check("Docker is on for the older version", active("docker") == "active" and vm("systemctl is-enabled docker") == "enabled", active("docker"))
    for p in ("s3", "san", "apps", "containers", "vms"): check(p + " answers", n(p, ok=False)[0] == 200, n(p, ok=False))
    if "used" in args: wait(lambda: s3("GET", "/bkt/a.txt") == (200, "hello") and box() == "running" and "disk1" in lun(), "everything runs")
print("failures:", check.bad)
