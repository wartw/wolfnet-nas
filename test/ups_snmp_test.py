"""UPS with a network card: snmpd in the VM plays the standard UPS MIB (RFC 1628). Installs snmpd; VM only."""
import subprocess
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
M = ".1.3.6.1.2.1.33.1"
def ups(source, batt, charge):
    v = {"1.1.0": "octet_str TestCo", "1.2.0": "octet_str NetUPS", "2.1.0": f"integer {batt}", "2.3.0": "integer 20", "2.4.0": f"integer {charge}", "3.2.0": "integer 1", "4.1.0": f"integer {source}", "4.3.0": "integer 1", "4.4.1.5.1": "integer 33"}
    conf = "agentaddress udp:127.0.0.1:161\nrocommunity nas-comm 127.0.0.1\nrouser upsuser priv\n" + "".join(f"override {M}.{k} {x}\n" for k, x in v.items())
    vm(f"cat > /etc/snmp/snmpd.conf <<'X'\n{conf}X\nsystemctl restart snmpd")
def wait(st, t=60):
    for _ in range(t // 2):
        s = n("ups")["state"]
        if s["status"] == st: return s
        time.sleep(2)
    return s
vm("systemctl stop snmpd; grep -q upsuser /var/lib/snmp/snmpd.conf || net-snmp-create-v3-user -ro -A auth-pass-1 -X priv-pass-1 -a SHA -x AES upsuser")
ups(3, 2, 88); n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
base = {"mode": "snmp", "minutes": 0, "share": True}
c, j = n("ups", {**base, "snmp": {"host": "127.0.0.1", "version": "v2c", "community": "wrong"}}, ok=False); check("wrong community is refused", c != 200, j)
n("ups", {**base, "snmp": {"host": "127.0.0.1", "version": "v2c", "community": "nas-comm"}})
s = wait("online"); check("v2c: online with charge, runtime and load", s["status"] == "online" and s["charge"] == 88 and s["runtime"] == 1200 and s["load"] == 33, s)
n("ups", {**base, "snmp": {"host": "127.0.0.1", "version": "v3", "user": "upsuser", "authProto": "SHA", "authPass": "auth-pass-1", "privProto": "AES", "privPass": "priv-pass-1"}})
s = wait("online"); check("v3 encrypted", s["status"] == "online" and "NetUPS" in s["model"], s)
check("no secrets in the answer", "pass-1" not in str(n("ups")))
n("ups", {**base, "snmp": {"host": "127.0.0.1", "version": "v3", "user": "upsuser", "authProto": "SHA", "privProto": "AES"}}); check("empty password keeps the old one", wait("online")["status"] == "online")
check("shared with others like a Synology", "OL" in vm("upsc ups@10.0.2.15 ups.status 2>/dev/null"))
ups(5, 2, 60); s = wait("battery"); check("power failure noticed", s["status"] == "battery", s)
ups(3, 2, 60); s = wait("online"); check("power is back", s["status"] == "online", s)
n("ups", {"mode": "off"}); check("off", n("ups")["conf"]["mode"] == "off"); vm("systemctl disable --now snmpd")
print("failures:", check.bad)
