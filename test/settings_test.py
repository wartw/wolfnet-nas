"""Accounts, groups, network, time, certificates. VM of setup_v2.py people + one volume. usage: settings_test.py users|net|time|cert|ddns"""
import os, subprocess, sys, threading, http.server, urllib.parse
from nasapi import *
VM = os.environ.get("NAS_VM", "/tmp/vm") + "/s.sh"
def vm(c, i=None): r = subprocess.run([VM, c], capture_output=True, text=True, input=i or ""); return (r.stdout + r.stderr).strip()
def as_(u, p=None):
    x = NAS(); c, j = x("login", {"name": u, "password": p or u + "-pass-123"}, ok=False); return x if c == 200 else None
n = as_("amy"); w = sys.argv[1]
def smb(u, p, share, cmd="ls"): return vm(f"smbclient //127.0.0.1/{share} -U '{u}%{p}' -c '{cmd}' 2>&1")
if not n("volumes"): n.job(n("volumes", {"kind": "zfs", "level": "mirror", "disks": ["NASDISK1", "NASDISK2"], "wipe": True}))
V = n("volumes")[0]["name"]
def user(name, **k): return {"create": False, "name": name, "password": "", "desc": "", "email": "", "admin": False, "disabled": False, "groups": [], **k}
if w == "users":
    n("groups", {"create": True, "name": "team", "desc": "x", "members": ["bob", "eve"], "access": {"webdav": "deny"}, "manage": []})
    check("members written from the group", sorted(u["name"] for u in n("users") if "team" in u["groups"]) == ["bob", "eve"])
    n("shares", {"create": True, "name": "docs", "volume": V, "perms": {"g:team": "rw", "u:dan": "ro"}, "nfs": [], "lock": {}})
    n("services", {**n("services"), "webdav": True, "sftp": True, "ftp": True})
    b = as_("bob"); check("member writes", b.raw("PUT", "/api/files/put?path=/docs/a", b"hello")[0] == 200); check("SMB member", "a" in smb("bob", "bob-pass-123", "docs"), smb("bob", "bob-pass-123", "docs"))
    A = {"Authorization": "Basic " + __import__("base64").b64encode(b"bob:bob-pass-123").decode()}; D = {"Authorization": "Basic " + __import__("base64").b64encode(b"dan:dan-pass-123").decode()}
    check("WebDAV refused by the group", NAS().raw("PROPFIND", "/dav/", headers={**A, "Depth": "1"})[0] == 403); check("WebDAV open for others", NAS().raw("PROPFIND", "/dav/", headers={**D, "Depth": "1"})[0] == 207)
    n("users", user("bob", groups=["team"], access={"webdav": "allow", "smb": "deny"})); check("own rule wins", NAS().raw("PROPFIND", "/dav/", headers={**A, "Depth": "1"})[0] == 207)
    r = smb("bob", "bob-pass-123", "docs"); check("SMB refused", "DENIED" in r, r); n("users", user("bob", groups=["team"]))
    n("everyone", {"access": {"files": "deny"}}); check("file manager refused for all", as_("dan").raw("GET", "/api/files/list?path=/")[0] == 403); check("not for admins", n.raw("GET", "/api/files/list?path=/")[0] == 200); n("everyone", {"access": {}})
    # rename
    u0 = vm("id -u bob"); c, j = b("me/name", {"name": "robert", "password": "wrong-pass"}, ok=False); check("rename needs the password", c != 200)
    c, j = b("me/name", {"name": "eve", "password": "bob-pass-123"}, ok=False); check("name in use", c != 200, j); c, j = b("me/name", {"name": "robert", "password": "bob-pass-123"}, ok=False); check("renames themself", c == 200, j)
    check("old session ends", b("links", ok=False)[0] == 401); check("old name gone", as_("bob") is None); b = as_("robert", "bob-pass-123"); check("new name, old password", b)
    check("same number", vm("id -u robert") == u0); check("still in the group", "team" in vm("id -nG robert")); r = smb("robert", "bob-pass-123", "docs", "get a -"); check("SMB with the new name", "hello" in r, r); check("SMB old name refused", "LOGON_FAILURE" in smb("bob", "bob-pass-123", "docs"))
    check("file still theirs", b.raw("GET", "/api/files/get?path=/docs/a")[1] == b"hello"); check("SFTP password works", "docs" in vm("which sshpass >/dev/null || apt-get install -y -q sshpass >/dev/null; echo ls | sshpass -p bob-pass-123 sftp -oStrictHostKeyChecking=no robert@127.0.0.1"))
    n("users/robert/rename", {"name": "bob"}); check("admin renames back", as_("bob")); n("groups/team/rename", {"name": "crew"}); check("group renamed", next(x for x in n("shares") if x["name"] == "docs")["perms"].get("g:crew") == "rw" and as_("bob").raw("GET", "/api/files/get?path=/docs/a")[0] == 200, next(x for x in n("shares") if x["name"] == "docs")["perms"])
    # delegated administration
    n("groups", {"create": True, "name": "helpdesk", "members": ["dan"], "manage": ["users", "monitor"], "access": {}}); d = as_("dan")
    check("told to the page", d("hello")["manage"] == ["users", "monitor"], d("hello")); check("creates a user", d("users", user("newbie", create=True, password="newbie-pass-1"), ok=False)[0] == 200)
    for t, a in {"make an admin": ("users", user("newbie", admin=True)), "change an admin": ("users", user("amy", password="hacked-pass-1", admin=True)), "raise themself": ("users", user("dan", groups=["helpdesk", "crew"])), "give away the group": ("users", user("newbie", groups=["helpdesk"])), "groups": ("groups", {"name": "crew", "manage": ["users"]}), "shares": ("shares", {"create": True, "name": "x", "volume": V, "perms": {}, "nfs": [], "lock": {}}), "tasks": ("tasks", {}), "docker": ("containers", {}), "power": ("power", {"action": "reboot"})}.items():
        c, j = d(*a, ok=False); check("helpdesk cannot " + t, c != 200, j)
    c, j = d("users/amy/rename", {"name": "x"}, ok=False); check("helpdesk cannot rename an admin", c != 200, j); check("helpdesk cannot delete an admin", d("users/amy", method="DELETE", ok=False)[0] != 200); check("sees the monitor", "cpu" in d("overview")); check("others do not", "cpu" not in as_("eve")("overview"))
    check("admin password unchanged", as_("amy")); n("users/newbie", method="DELETE")
if w == "time":
    n("time", {"zone": "Asia/Taipei", "ntp": True, "servers": ["time.google.com"]}); t = n("time"); check("zone", t["zone"] == "Asia/Taipei" and vm("date +%z") == "+0800", t); check("schedules follow", abs((time.time() + 8 * 3600) - __import__("calendar").timegm(time.strptime(t["now"], "%Y-%m-%dT%H:%M:%S"))) < 90, t); check("server written", "time.google.com" in vm("cat /etc/systemd/timesyncd.conf.d/nas.conf"))
    check("bad zone refused", n("time", {"zone": "../x", "ntp": True, "servers": []}, ok=False)[0] != 200); c, j = n("time", {"zone": "Asia/Taipei", "ntp": False, "servers": [], "set": "2027-02-03T04:05"}, ok=False); check("set by hand", c == 200 and "2027-02-03 04:0" in vm("date '+%F %T'"), (j, vm("date"))); n("time", {"zone": "Asia/Taipei", "ntp": True, "servers": []}); vm(f"date -s @{int(time.time())}")
if w == "net":
    a = n("network"); print(json.dumps(a, ensure_ascii=False)); p = a["ports"][0]; c0 = a["conf"]; before = vm("ls /etc/netplan; ip -4 -o addr show " + p)
    bad = {"ifs": [{"name": p, "kind": "port", "mode": "static", "addr": "10.0.2.15/24", "gateway": "10.0.9.1", "mode6": "auto"}], "dns": []}; check("wrong gateway refused", n("network", bad, ok=False)[0] != 200)
    st = {"ifs": [{"name": p, "kind": "port", "mode": "static", "addr": "10.0.2.15/24", "gateway": "10.0.2.2", "mode6": "auto", "mtu": 1400}] + [i for i in c0["ifs"] if i["name"] != p], "dns": ["10.0.2.3"]}
    n("network", st); time.sleep(25); r = vm("ip -o addr show " + p); check("fixed address", "10.0.2.15/24" in r and "dynamic" not in r.split("inet6")[0] and "mtu 1400" in vm("ip link show " + p), r); check("internet works", "200" in vm("getent hosts archive.ubuntu.com >/dev/null && echo 200")); n("network/keep", {}); time.sleep(130); check("kept after the trial", n("network")["conf"]["on"] and "1400" in vm("ip link show " + p))
    lost = {"ifs": [{"name": p, "kind": "port", "mode": "static", "addr": "192.0.2.5/24", "mode6": "off"}], "dns": []}; n("network", lost); time.sleep(30)
    try: gone = n("network", ok=False)[0] != 200
    except Exception: gone = True
    check("a wrong address cuts the connection", gone); time.sleep(125)
    for _ in range(20):
        try: x = as_("amy"); break
        except Exception: time.sleep(4)
    check("came back by itself", x and x("network")["conf"]["ifs"][0]["addr"] == "10.0.2.15/24" and x("network")["trial"] == 0, x and x("network"))
    x("network", c0 | {"ifs": [{**i, "mode": "dhcp", "addr": "", "gateway": ""} for i in c0["ifs"]]}); time.sleep(20); x("network/keep", {}); time.sleep(5); check("back to DHCP", "dynamic" in vm("ip -4 -o addr show " + p), vm("ip -4 -o addr show " + p))
if w == "ddns":
    log = []
    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(s): log.append((s.path, s.headers.get("Authorization"))); b = H.answer.encode(); s.send_response(200); s.send_header("Content-Length", str(len(b))); s.end_headers(); s.wfile.write(b)
        def log_message(s, *a): pass
    H.answer = "good 1.2.3.4"; srv = http.server.ThreadingHTTPServer(("127.0.0.1", 8099), H); threading.Thread(target=srv.serve_forever, daemon=True).start()
    n("ddns", {"provider": "dyndns2", "host": "nas.example.com", "user": "u", "secret": "p", "url": "http://10.0.2.2:8099/nic/update", "v4": True, "v6": False}); time.sleep(20); l = n("ddns")["list"][0]; print(l, log); check("secret is not shown", not l.get("secret"))
    if l["last4"]: check("update sent", "hostname=nas.example.com" in log[0][0] and "myip=" + l["last4"] in log[0][0] and log[0][1].startswith("Basic "), log)
    H.answer = "badauth"; n("ddns", {**l, "secret": ""}); time.sleep(15); l = n("ddns")["list"][0]; check("refusal is shown", "密碼" in l["error"] or "IP" in l["error"], l); n("ddns/" + l["id"], method="DELETE")
if w == "cert":  # needs pebble on 10.0.2.2:14000 with its certificate in /tmp/pebble/cert.pem and pebble-challtestsrv
    vm("cat > /etc/nas-test-ca.pem; printf '[Service]\\nEnvironment=LEGO_CA_CERTIFICATES=/etc/nas-test-ca.pem\\nEnvironment=LEGO_DNS_RESOLVERS=10.0.2.2:8053\\nEnvironment=LEGO_DNS_PROPAGATION_WAIT=1s\\nEnvironment=NO_PROXY=10.0.2.2\\n' > /etc/systemd/system/nasd.service.d/acme.conf; systemctl daemon-reload; systemctl restart nasd; sleep 10", open("/tmp/pebble/cert.pem").read()); n = as_("amy")
    txt = []
    class H(http.server.BaseHTTPRequestHandler):  # what the DNS service of the person would do
        def do_POST(s):
            q = json.loads(s.rfile.read(int(s.headers["Content-Length"]))); txt.append((s.path, q)); b = json.dumps({"host": q["fqdn"], "value": q["value"]} if s.path == "/present" else {"host": q["fqdn"]}).encode()
            __import__("urllib.request").request.build_opener(__import__("urllib.request").request.ProxyHandler({})).open("http://127.0.0.1:8055/" + ("set-txt" if s.path == "/present" else "clear-txt"), b); s.send_response(200); s.end_headers()
        def log_message(s, *a): pass
    threading.Thread(target=http.server.ThreadingHTTPServer(("0.0.0.0", 8098), H).serve_forever, daemon=True).start()
    seen = lambda name: subprocess.run(f"echo | openssl s_client -connect 127.0.0.1:{os.environ.get('NAS_PORT', '5001')} -servername {name} 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName -serial", shell=True, capture_output=True, text=True).stdout
    check("list of DNS services", len(n("certs/dns")) > 100 and "exec" not in n("certs/dns")); check("their fields", any(k["key"] == "CF_DNS_API_TOKEN" for k in n("certs/dns?code=cloudflare"))); before = seen("x")
    C = {"domains": ["nas.home.example.org", "*.nas.home.example.org"], "email": "a@example.org", "server": "https://10.0.2.2:14000/dir", "method": "dns", "provider": "httpreq", "env": {"HTTPREQ_ENDPOINT": "http://10.0.2.2:8098"}}
    j = n.job(n("certs", C), 200, ok=False); l = n("certs"); check("certificate over DNS", j["state"] == "done", (j.get("error"), j["log"][-1500:])); c = next((x for x in l if x["kind"] == "acme"), {}); check("valid", c.get("ready") and "*.nas.home.example.org" in c["names"], l); check("no secrets", not c.get("env"))
    check("used for its name", "Pebble" in seen("files.nas.home.example.org"), seen("files.nas.home.example.org")); check("other names keep the old one", seen("x") == before); n("certs/default", {"id": c["id"]}); check("now for all", "Pebble" in seen("x"))
    s1 = seen("nas.home.example.org"); n.job(n(f"certs/{c['id']}/renew", {}), 200); check("renewed by hand", seen("nas.home.example.org") != s1 and "Pebble" in seen("x"), s1); check("default cannot be deleted", n("certs/" + c["id"], method="DELETE", ok=False)[0] != 200)
    t = subprocess.Popen(["ssh", "-q", "-N", "-i", VM[:-4] + "k", "-p", os.environ.get("NAS_SSH", "2222"), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-L", "5002:127.0.0.1:80", "root@127.0.0.1"])
    time.sleep(3); j = n.job(n("certs", {"domains": ["www.home.example.org"], "email": "a@example.org", "server": "https://10.0.2.2:14000/dir", "method": "http"}), 200, ok=False); t.kill(); check("certificate over HTTP", j["state"] == "done", (j.get("error"), j["log"][-1500:]))
    j = n.job(n("certs", {"domains": ["www2.home.example.org"], "email": "a@example.org", "server": "https://10.0.2.2:14000/dir", "method": "http"}), 200, ok=False); x = next(x for x in n("certs") if x["domains"] == ["www2.home.example.org"]); check("closed port is explained", j["state"] == "failed" and x["error"], j); print("   ", x["error"])
    subprocess.run("cd /tmp && openssl req -x509 -newkey rsa:2048 -nodes -keyout u.key -out u.crt -days 30 -subj /CN=up -addext subjectAltName=DNS:up.example.org 2>/dev/null; openssl genrsa -out u2.key 2048 2>/dev/null", shell=True); r = lambda f: open("/tmp/" + f).read()
    check("wrong key refused", n("certs/upload", {"cert": r("u.crt"), "key": r("u2.key")}, ok=False)[0] != 200); n("certs/upload", {"cert": r("u.crt"), "key": r("u.key")}); check("upload works", "up.example.org" in seen("up.example.org")); n("certs/default", {"id": ""}); check("back to self-signed", "Pebble" not in seen("x"), seen("x"))
    for x in n("certs"):
        if x["id"]: n("certs/" + x["id"], method="DELETE")
    check("all deleted", vm("ls /var/lib/nasd/certs") == "")
print("failures:", check.bad)
