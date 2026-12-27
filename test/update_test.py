"""Automatic updates: Ubuntu security fixes and Docker apps with rollback. Needs internet; VM only."""
import subprocess
from nasapi import *
import sys
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
def jobs(): return n.job(n("updates/check", {}), ok=False)
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
conf = lambda **k: n("updates", {"noSystem": False, "noTools": False, "noApps": False, "noReboot": True, "hour": 4, **k})
ver = lambda p: vm(f"dpkg-query -W -f='${{Version}}' {p}")
if "sys" in sys.argv:
    vm("DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --allow-downgrades libexpat1=2.6.1-2build1 >/dev/null 2>&1"); old = ver("libexpat1"); check("old libexpat1 installed", old == "2.6.1-2build1", old)
    conf(noSystem=True); j = jobs(); h = n("updates")["status"]["history"] or []
    check("security fix installed although other updates are off", ver("libexpat1") != old, (ver("libexpat1"), j["log"][-900:]))
    e = [x for x in h if "libexpat1" in x["name"]]; print(e[:1]); check("in the history with CVE numbers", e and e[0].get("cves"), h[:3])
if "app" in sys.argv:
    conf(); R = "127.0.0.1:5055/t"
    vm("docker rm -f reg 2>/dev/null; docker run -d --name reg -p 127.0.0.1:5055:5000 registry:2")
    def push(v, cmd): return vm(f"mkdir -p /tmp/im; printf 'FROM busybox\\nLABEL v={v}\\nCMD {cmd}\\n' > /tmp/im/Dockerfile; docker build -q -t {R} /tmp/im 2>&1 && docker push -q {R}:latest 2>&1; docker rmi {R} >/dev/null 2>&1; sleep 1")
    run = lambda: vm("docker inspect -f '{{.Config.Labels.v}} {{.State.Status}}' $(docker ps -aq --filter label=com.docker.compose.project=nas-upd)")
    print(push("one", "sleep 100000")); n.job(n("apps", {"id": "upd", "volume": "volume1", "port": 0, "compose": f"services: {{a: {{image: '{R}:latest', restart: unless-stopped, stop_grace_period: 1s}}}}"})); check("app runs", run() == "one running", run())
    push("two", "sleep 100000"); j = jobs(); check("new image runs", run() == "two running", (run(), j["log"][-600:]))
    push("bad", "false"); j = jobs(); check("broken image is rolled back", run() == "two running", (run(), j["log"][-900:]))
    j = jobs(); check("broken image is not tried again", run() == "two running" and "bad" not in j["log"]); print([x for x in n("updates")["status"]["history"] if "upd" in x["name"]])
    n("apps/upd?data=1", method="DELETE", ok=False); vm("docker rm -f reg")
print("failures:", check.bad)
