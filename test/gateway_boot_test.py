"""Firewall and proxy after a restart of the machine. usage: gateway_boot_test.py before|after"""
import os, subprocess, sys
from nasapi import *
VMD = os.environ.get("NAS_VM", "/tmp/vm")
def vm(c): r = subprocess.run([VMD + "/s.sh", c], capture_output=True, text=True, input=""); return (r.stdout + r.stderr).strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
if sys.argv[1] == "before":
    n("gateway/rules", {"host": "nas.example.com", "self": True, "scheme": "http", "allow": [], "headers": []})
    n("firewall", {"on": True, "deny": True, "ping": False, "rules": [{"name": n, "allow": True, "services": s, "src": a, "countries": [], "proto": "tcp", "ports": ""} for n, s, a in (("lan", [], ["10.0.0.0/8"]), ("proxy", ["proxy"], []))]})
    vm("sync; systemctl reboot"); sys.exit()
vm("ip netns add out; ip link add vout type veth peer name eth0 netns out; ip addr add 198.51.100.1/24 dev vout; ip link set vout up; ip -n out addr add 198.51.100.5/24 dev eth0; ip -n out link set eth0 up; ip -n out route add default via 198.51.100.1"); time.sleep(3)
c = lambda u: vm(f"ip netns exec out curl -sk -m 5 -o /dev/null -w '%{{http_code}}' --resolve nas.example.com:443:198.51.100.1 {u}")
check("outside stays out", c("https://198.51.100.1:5001/api/hello") == "000"); check("the proxy answers", c("https://nas.example.com/api/hello") == "200")
check("up without failed units", "0 loaded" in vm("systemctl --failed | tail -1"), vm("systemctl --failed"))
for r in n("gateway")["conf"]["rules"]: n("gateway/rules/" + r["id"], method="DELETE")
n("firewall", {"on": False, "deny": False, "ping": True, "rules": []}); vm("ip netns del out"); print("failures:", check.bad)
