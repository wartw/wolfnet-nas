"""Reverse proxy, forwards, firewall and automatic blocking. Visitors come from network namespaces inside the VM: lan 10.77.0.5, out 198.51.100.5, tw 1.160.0.5."""
import os, subprocess, sys
from nasapi import *
VMD = os.environ.get("NAS_VM", "/tmp/vm")
def vm(c, i=None): r = subprocess.run([VMD + "/s.sh", c], capture_output=True, text=True, input=i or ""); return (r.stdout + r.stderr).strip()
def login(u="amy"): x = NAS(); x("login", {"name": u, "password": u + "-pass-123"}); return x
n = login(); g = lambda: n("gateway")
def clean():
    c = g()["conf"]
    for r in c.get("rules") or []: n("gateway/rules/" + r["id"], method="DELETE")
    for r in c.get("forwards") or []: n("gateway/forwards/" + r["id"], method="DELETE")
    n("firewall", {"on": False, "deny": False, "ping": True, "rules": []}); n("firewall/autoblock", {"on": False, "tries": 10, "minutes": 10, "hours": 24, "allow": []})
    for b in n("firewall")["blocks"]: n("firewall/unblock", {"ip": b["ip"]})
clean()
subprocess.run("cd echo && CGO_ENABLED=0 go build -o /tmp/echo . && tar -C /tmp -cf /tmp/echo.tar echo", shell=True, check=True)
subprocess.run(f"{VMD}/s.sh 'docker import -c \"CMD [\\\"/echo\\\"]\" - nas-echo' < /tmp/echo.tar", shell=True, check=True, stdout=subprocess.DEVNULL)
print(vm("""docker rm -f echo >/dev/null 2>&1; docker run -d --name echo -p 9080:80 nas-echo >/dev/null
for x in "lan 10.77.0 24" "out 198.51.100 24" "tw 1.160.0 24"; do set -- $x; ip netns del $1 2>/dev/null; ip netns add $1; ip link add v$1 type veth peer name eth0 netns $1; ip addr add $2.1/$3 dev v$1; ip link set v$1 up; ip -n $1 addr add $2.5/$3 dev eth0; ip -n $1 link set eth0 up; ip -n $1 link set lo up; ip -n $1 route add default via $2.1; done
ip netns exec lan ping -c1 -W3 10.77.0.1 | grep -c '1 received'"""))
IP = {"lan": "10.77.0.1", "out": "198.51.100.1", "tw": "1.160.0.1"}
def web(who, host, path="/", port=443, a="", s="https"): return vm(f"ip netns exec {who} curl -sk -m 15 {a} --resolve {host}:{port}:{IP[who]} '{s}://{host}:{port}{path}'")
def tcp(who, port, t="hello"): return vm(f"ip netns exec {who} timeout 6 python3 -c \"import socket;s=socket.create_connection(('{IP[who]}',{port}),5);s.sendall(b'{t}');s.shutdown(1);print(b''.join(iter(lambda:s.recv(999),b'')).decode())\" 2>&1 | tail -1")
def udp(who, port, t="hello"): return vm(f"ip netns exec {who} timeout 6 python3 -c \"import socket;s=socket.socket(2,2);s.settimeout(4);s.connect(('{IP[who]}',{port}));s.send(b'{t}');print(s.recv(999).decode())\" 2>&1 | tail -1")
def settle(): time.sleep(2.5)

T = g()["targets"]; check("containers are offered", any(t["to"] == "container:echo" and t["port"] == 80 for t in T), T)
rule = lambda **k: n("gateway/rules", {"host": "app.example.com", "scheme": "http", "to": "container:echo", "port": 80, "allow": [], "headers": [], **k})
n("gateway/test", {"to": "container:echo", "port": 80}); check("test of a dead target", n("gateway/test", {"to": "container:echo", "port": 81}, ok=False)[0] != 200)
rule(headers=[{"name": "X-Extra", "value": "yes"}]); settle(); r = json.loads(web("out", "app.example.com")); h = r["headers"]
check("container behind HTTPS", r["host"] == "app.example.com" and h["X-Forwarded-For"] == ["198.51.100.5"] and h["X-Forwarded-Proto"] == ["https"] and h["X-Extra"] == ["yes"], r)
check("a forged address does not get through", json.loads(web("out", "app.example.com", a="-H 'X-Forwarded-For: 1.2.3.4' -H 'X-Real-Ip: 1.2.3.4'"))["headers"]["X-Real-Ip"] == ["198.51.100.5"])
check("HTTP leads to HTTPS", "308" in web("out", "app.example.com", port=80, s="http", a="-o /dev/null -w '%{http_code} %{redirect_url}'")); check("unknown name", "404" in web("out", "other.example.com", a="-o /dev/null -w '%{http_code}'"))
check("HTTP/2", web("out", "app.example.com", a="-o /dev/null -w '%{http_version}'") == "2"); check("large upload", json.loads(vm(f"head -c 200000000 /dev/zero | ip netns exec out curl -sk -m 100 -T - --resolve app.example.com:443:{IP['out']} https://app.example.com/up"))["body"] == 200000000)
r = vm(f"(printf 'GET / HTTP/1.1\\r\\nHost: app.example.com\\r\\nConnection: Upgrade\\r\\nUpgrade: echo\\r\\n\\r\\n'; sleep 2; echo ping-ws; sleep 2) | timeout 12 ip netns exec out openssl s_client -quiet -connect {IP['out']}:443 -servername app.example.com 2>/dev/null"); check("WebSocket style connection", "101" in r and "ping-ws" in r, r)
t = vm("ip netns exec out curl -skN --resolve app.example.com:443:198.51.100.1 https://app.example.com/slow | while read l; do date +%s; done").split(); check("answers are not held back", len(t) == 3 and int(t[2]) - int(t[0]) >= 1, t)
rule(host="*.lan.example.com", allow=["10.77.0.0/24"]); rule(host="nas.example.com", self=True); settle()
check("allowed source", '"host"' in web("lan", "x.lan.example.com")); check("other source refused", "403" in web("out", "x.lan.example.com", a="-o /dev/null -w '%{http_code}'"))
check("page of the NAS", '"host"' in web("out", "nas.example.com", "/api/hello"))
for _ in range(5): web("out", "nas.example.com", "/api/login", a="-H 'X-NAS: 1' -H 'Content-Type: application/json' -d '{\"name\":\"amy\",\"password\":\"x\"}'")
bad = web("out", "nas.example.com", "/api/login", a="-H 'X-NAS: 1' -H 'Content-Type: application/json' -d '{\"name\":\"amy\",\"password\":\"amy-pass-123\"}'"); good = web("lan", "nas.example.com", "/api/login", a="-H 'X-NAS: 1' -H 'Content-Type: application/json' -d '{\"name\":\"amy\",\"password\":\"amy-pass-123\"}'")
check("lockout hits the visitor, not everyone behind the proxy", "error" in bad and "error" not in good, (bad, good))
ip = vm("docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' echo"); vm("docker rm -f echo; docker run -d --name other nas-echo; docker run -d --name echo -p 9080:80 nas-echo"); time.sleep(22)
check("follows a container to its new address", vm("docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' echo") != ip and '"host"' in web("out", "app.example.com")); vm("docker stop -t1 echo"); time.sleep(20); r = web("out", "app.example.com", a="-w '%{http_code}'"); check("stopped container", "502" in r, r); vm("docker start echo"); time.sleep(18)

fwd = lambda **k: n("gateway/forwards", {"name": "echo", "proto": "both", "from": 27000, "to": 27002, "host": "container:echo", "port": 7000, "allow": [], **k}, ok=False)
check("forwards", fwd()[0] == 200); settle(); check("TCP range", tcp("out", 27002) == "7002 hello", tcp("out", 27002)); check("UDP range", udp("out", 27001) == "7001 hello", udp("out", 27001)); check("taken port is refused", fwd(name="x", **{"from": 22, "to": 22})[0] != 200 and fwd(name="x", **{"from": 27001, "to": 27001})[0] != 200)
big = vm(f"ip netns exec out python3 -c \"import socket,threading,hashlib,os;d=os.urandom(1<<20)*60;s=socket.create_connection(('{IP['out']}',27000));threading.Thread(target=lambda:(s.sendall(d),s.shutdown(1))).start();r=b''.join(iter(lambda:s.recv(1<<16),b''));print(r[5:]==d)\""); check("60 MB there and back", big == "True", big)
f = g()["conf"]["forwards"][0]; fwd(id=f["id"], allow=["10.77.0.0/24"]); settle(); check("source limit", tcp("lan", 27000) == "7000 hello" and "hello" not in tcp("out", 27000) and "hello" not in udp("out", 27000)); fwd(id=f["id"])
r = vm("ps -o user= -C nasd; systemctl show nas-proxy -p User; cat /proc/$(systemctl show -p MainPID --value nas-proxy)/status | grep CapEff; runuser -u nas-proxy -- cat /var/lib/nasd/state.json 2>&1; ls -l /run/nas-proxy.json"); check("proxy has no rights", "nas-proxy" in r and "0000000000000400" in r and "Permission denied" in r and "-rw-r-----" in r, r)

# firewall
LAN = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", "fe80::/10"]
fw = lambda rules, **k: n("firewall", {"on": True, "deny": True, "ping": False, "rules": rules, **k}, ok=False)
R = lambda name, allow=True, **k: {"name": name, "allow": allow, "services": [], "src": [], "countries": [], "proto": "tcp", "ports": "", **k}
nas = lambda who: vm(f"ip netns exec {who} curl -sk -m 4 -o /dev/null -w '%{{http_code}}' https://{IP[who]}:5001/api/hello"); dock = lambda who: vm(f"ip netns exec {who} curl -s -m 4 -o /dev/null -w '%{{http_code}}' http://{IP[who]}:9080/")
check("rules that lock me out are refused", fw([R("x", src=["10.77.0.0/24"])])[0] != 200 and nas("out") == "200")
c, j = fw([R("lan", src=LAN), R("proxy", services=["proxy"])]); check("LAN only", c == 200, j); check("  LAN reaches the NAS and Docker", nas("lan") == "200" and dock("lan") == "200"); check("  outside does not", nas("out") == "000" and dock("out") == "000", (nas("out"), dock("out"))); check("  but the named service", '"host"' in web("out", "app.example.com")); check("  no ping", "0 received" in vm("ip netns exec out ping -c1 -W2 198.51.100.1")); check("  containers still reach out", "refused" in vm("docker exec echo /echo 2>&1; true") or vm("curl -s -m5 -o /dev/null -w '%{http_code}' http://127.0.0.1:9080/") == "200")
f27 = "fw-" + g()["conf"]["forwards"][0]["id"]; fw([R("lan", src=LAN), R("tw", countries=["TW"], services=[f27]), R("one", src=["198.51.100.5"], ports="9080")]); check("country rule", tcp("tw", 27000) == "7000 hello" and udp("tw", 27000) == "7000 hello" and "hello" not in tcp("out", 27000), (tcp("tw", 27000), udp("tw", 27000), tcp("out", 27000))); check("container port for one address", dock("out") == "200" and dock("tw") == "000")
fw([R("lan", src=LAN), R("no", False, src=["198.51.100.0/24"])], deny=False); check("block list", nas("out") == "000" and nas("tw") == "200"); print(vm("nft list table inet nas | wc -l"))
vm("systemctl restart nasd"); time.sleep(12); n = login(); check("holds after a restart", nas("out") == "000" and nas("tw") == "200"); check("proxy survived it", '"host"' in web("tw", "app.example.com"))
fw([], on=False); check("off", nas("out") == "200" and dock("out") == "200")

# blocked addresses
n("services", {**n("services"), "sftp": True, "ftp": True}); n("firewall/autoblock", {"on": True, "tries": 4, "minutes": 5, "hours": 1, "allow": ["10.77.0.0/24"]}); time.sleep(3); B = lambda: [b["ip"] for b in n("firewall")["blocks"]]
tries = {"SSH": "sshpass -p bad ssh -oStrictHostKeyChecking=no -oPreferredAuthentications=password -oPubkeyAuthentication=no bob@{ip} true", "SMB": "smbclient //{ip}/docs -U bob%bad -c ls", "FTP": "curl -sk --ssl-reqd ftp://{ip}/ -u bob:bad"}
for k, c in tries.items():
    out = vm(f"for i in 1 2 3 4 5; do timeout 20 ip netns exec out {c.format(ip=IP['out'])}; done 2>&1 | tail -3"); time.sleep(3); check(k + " attack is blocked", "198.51.100.5" in B() and nas("out") == "000", (B(), out)); n("firewall/unblock", {"ip": "198.51.100.5"}); check("  and released", nas("out") == "200")
vm(f"for i in 1 2 3 4 5 6; do timeout 20 ip netns exec lan {tries['SMB'].format(ip=IP['lan'])}; done"); time.sleep(2); check("allowed address is never blocked", nas("lan") == "200" and "10.77.0.5" not in B())
n("firewall/block", {"ip": "1.160.0.5", "hours": 0}); check("blocked by hand", nas("tw") == "000" and dock("tw") == "000"); r = vm("/opt/nas/bin/nasd firewall-off"); time.sleep(10); n = login(); check("rescue command", nas("tw") == "200" and not B() and not n("firewall")["autoBlock"]["on"], r)
clean(); settle(); check("nothing left", vm("systemctl is-active nas-proxy; ls /run/nas-proxy.json 2>&1; nft list tables | grep -c 'inet nas'").startswith("inactive"))
vm("docker rm -f echo other; docker rmi nas-echo; for x in lan out tw; do ip netns del $x; done")
print("failures:", check.bad)
