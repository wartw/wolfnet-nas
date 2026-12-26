import subprocess, sys
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
def ups_state(st, charge): vm(f"printf 'ups.status: {st}\\nbattery.charge: {charge}\\nbattery.runtime: 1200\\nups.load: 20\\nups.mfr: Test\\nups.model: UPS 1000\\n' > /etc/nut/nas-test.dev; chmod 644 /etc/nut/nas-test.dev")
if "ups" in sys.argv:
    ups_state("OL", 100)
    vm("mkdir -p /run/systemd/system; printf '#!/bin/sh\\necho \"$@\" >> /root/shutdown.log\\n' > /usr/local/sbin/shutdown; chmod 755 /usr/local/sbin/shutdown; rm -f /root/shutdown.log")
    n("ups", {"mode": "usb", "driver": "dummy-ups", "share": True, "minutes": 0})
    time.sleep(6); u = n("ups")["state"]; check("UPS online", u["status"] == "online" and u["charge"] == 100 and u["model"] == "Test UPS 1000", u)
    check("shared like a Synology UPS server", "OL" in vm("upsc ups@10.0.2.15 ups.status 2>/dev/null"))
    vm("sed -i 's|^SHUTDOWNCMD.*|SHUTDOWNCMD \"/usr/local/sbin/shutdown -h +0\"|; s/^FINALDELAY.*/FINALDELAY 0/; s/^HOSTSYNC.*/HOSTSYNC 1/' /etc/nut/upsmon.conf; systemctl restart nut-monitor")
    ups_state("OB", 60); time.sleep(14); u = n("ups")["state"]; check("power failure seen", u["status"] == "battery" and u["since"] > 0, u)
    check("power failure event", "停電了" in str(n("events")[:8])); check("no shutdown yet", vm("cat /root/shutdown.log") == "")
if "low" in sys.argv:
    ups_state("OB LB", 5); time.sleep(22); check("shutdown when the battery is low", "-h" in vm("cat /root/shutdown.log"), vm("journalctl -u nut-monitor -n 8 -o cat --no-pager"))
    ups_state("OL", 100); vm("rm -f /etc/killpower /usr/local/sbin/shutdown"); n("ups", {"mode": "off"}); check("switched off", vm("systemctl is-active nut-monitor nut-server") .count("inactive") == 2)
if "docker" in sys.argv:
    n.job(n("images", {"image": "busybox:latest"}))
    check("image listed", "busybox" in str(n("images")))
    names = [s["name"] for s in n("shares")]
    r = {"name": "hello", "volume": "volume1", "image": "busybox:latest", "restart": "unless-stopped", "command": "httpd -f -p 80 -h /www", "memMB": 64, "cpus": "0.5",
         "ports": [{"host": 8090, "container": 80, "proto": "tcp"}], "mounts": [{"share": "work", "path": "/www", "ro": True}], "env": [{"key": "A", "val": "x$y: 1\nservices: {}"}]}
    n.job(n("containers", r)); time.sleep(3)
    vm("echo hi-from-share > /volume1/work/index.html; chmod o+r /volume1/work/index.html")
    c = next(c for c in n("containers") if c["name"].startswith("nas-hello")); check("container runs", c["state"] == "running", c)
    check("web page from the shared folder", vm("curl -s -m 5 http://127.0.0.1:8090/") == "hi-from-share", vm("docker logs nas-hello-app-1 2>&1 | tail -3"))
    check("env value kept literally", vm("docker exec nas-hello-app-1 sh -c 'echo \"$A\"'") == "x$y: 1\nservices: {}")
    check("limits applied", vm("docker inspect -f '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}' nas-hello-app-1") == "67108864 500000000")
    check("stats", any(c["id"] == x["ID"] for x in n("containers/stats")))
    t = n("apps/hello/compose")["text"]
    n.job(n("apps/hello/compose", {"text": t.replace("8090", "8091")}, "PUT")); time.sleep(2)
    check("edited and redeployed", vm("curl -s -m 5 http://127.0.0.1:8091/") == "hi-from-share")
    x = n.job(n("apps/hello/compose", {"text": t.replace("busybox:latest", "busybox:no-such-tag")}, "PUT"), ok=False); time.sleep(2)
    check("bad deployment rolls back", x["state"] == "failed" and "8091" in n("apps/hello/compose")["text"] and vm("curl -s -m 5 http://127.0.0.1:8091/") == "hi-from-share", x)
    check("logs", n(f"containers/{next(c for c in n('containers') if c['name'].startswith('nas-hello'))['id']}/logs", {}) is not None)
    n.job(n("apps/hello/remove", {})); check("removed", "hello" not in str(n("containers")))
print("failures:", check.bad)
