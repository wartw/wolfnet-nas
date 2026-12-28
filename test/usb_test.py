"""Update from a USB stick without a network. The stick holds a signed nas-amd64.nas and an unsigned bad.nas."""
import os, time, subprocess
from nasapi import *
VM = os.environ.get("NAS_VM", "/tmp/vm5/s.sh"); W = {"name": "amy", "password": "amy-pass-123"}
def vm(c): return subprocess.run([VM, c], capture_output=True, text=True, stdin=subprocess.DEVNULL).stdout.strip()
n = NAS(); n("login", W)
l = n("updates/usb"); print(l); good = [u for u in l if u["name"] == "nas-amd64.nas"]; bad = [u for u in l if u["name"] == "bad.nas"]
check("signed file offered", good and not good[0].get("error") and good[0]["version"], l); check("unsigned file refused", bad and bad[0].get("error"), l)
c, j = n("updates/usb", {"dev": bad[0]["dev"], "name": "bad.nas"}, ok=False); check("unsigned file cannot be installed", c != 200, j)
c, j = n("updates/usb", {"dev": good[0]["dev"], "name": "../../etc/shadow"}, ok=False); check("no other paths", c != 200, j)
vm("iptables -I OUTPUT ! -o lo -p tcp -m multiport --dports 80,443,3128,8080 -j REJECT; iptables -I OUTPUT ! -o lo -p udp --dport 53 -j REJECT")
check("no network", "000" in vm("curl -s -m 5 -o /dev/null -w %{http_code} http://archive.ubuntu.com"))
own = lambda n: [x for x in (n("updates")["status"].get("history") or []) if x["name"] == "NAS 主程式"]; h0 = {x["time"] for x in own(n)}
c, j = n("updates/usb", {"dev": good[0]["dev"], "name": "nas-amd64.nas"}, ok=False); check("starts", c == 200, j)
ok = False
for _ in range(130):
    time.sleep(5)
    try:
        n = NAS(); n("login", W); h = [x for x in own(n) if x["time"] not in h0]
        if h: ok = True; break
    except (OSError, SystemExit): pass
check("installed offline", ok and not h[0].get("error"), h[:2] if ok else vm("journalctl -n 30 -o cat --no-pager")); print(h[:1])
check("settings kept", any(s["name"] == "ver1" for s in n("shares"))); check("stick free again", vm("grep -c UPDATE /proc/mounts; mount | grep -c /run/nas-usb") in ("0\n0", "0"))
vm("iptables -D OUTPUT 1; iptables -D OUTPUT 1"); print("failures:", check.bad)
