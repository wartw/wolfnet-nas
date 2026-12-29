"""Functions: the address and its key, and the walls around the program. Runs as root in a disposable VM."""
from fnapi import *
fresh()

# ---- who may do it, and the address ----
hello = "export default { async fetch(r) { return new Response('hi ' + new URL(r.url).pathname + ' ' + (r.headers.get('cookie') ?? 'none')) } }"
check("only administrators", bob("fns", ok=False)[0] == 403 and bob("fns", {**base, "name": "x", "port": 5650, "code": hello}, ok=False)[0] == 403)
t = time.time(); i = make("一號", hello); print("created in %.1f s" % (time.time() - t))
f = get(i); check("running", f["state"] == "up", f); p = f["port"]
check("no key, no entry", web(p, "/a")[0] == 401, web(p, "/a"))
check("wrong key", web(p, "/a?key=" + "x" * 20)[0] == 401)
check("key in the address", web(p, "/a?key=" + f["key"]) == (200, "hi /a none") or web(p, "/a", {"X-Function-Key": f["key"]})[1].startswith("hi /a"), web(p, "/a?key=" + f["key"]))
c, b = web(p, "/b", {"X-Function-Key": f["key"], "Cookie": "nas_sid=secret; mine=1"}); check("the session of the NAS stays out", c == 200 and "nas_sid" not in b and "mine=1" in b, b)
n(f"fns/{i}/key", {}); check("new key", web(p, "/a", {"X-Function-Key": f["key"]})[0] == 401 and web(p, "/a", {"X-Function-Key": get(i)["key"]})[0] == 200)
edit(i, open=True); check("open to all", web(p, "/")[0] == 200)
c, j = edit(i, code="export default { fetch() { oops", ok=False); check("bad syntax is refused", c == 400, j); print("     ", j)
c, j = edit(i, code="throw new Error('not today'); export default {}", ok=False); check("a program that cannot start is refused", c == 400 and "not today" in str(j), j)
check("the old one goes on", web(p, "/x")[1].startswith("hi /x"), web(p, "/x"))
n(f"fns/{i}/power", {"on": False}); check("stopped", get(i)["state"] == "off" and web(p, "/")[0] == 0, web(p, "/")); n(f"fns/{i}/power", {"on": True}); check("started", web(p, "/")[0] == 200)
c, j = n("fns", {**base, "name": "二", "port": p, "code": hello}, ok=False); check("port taken", c == 400, j)

# ---- the walls ----
sh("ip addr replace 11.22.33.5/32 dev lo", False); me = sh("ip -4 -o addr show scope global | grep -v ' lo ' | awk '{print $4}' | cut -d/ -f1 | head -1")
gw = sh("ip route show default | awk '{print $3}' | head -1"); nas = BASE.split(":")[-1]
probe = """import fs from 'node:fs'; import cp from 'node:child_process'; import net from 'node:net';
export default { async fetch(r) {
  const u = new URL(r.url).searchParams;
  if (u.has('u')) { try { const a = await fetch(u.get('u'), { signal: AbortSignal.timeout(8000) }); return new Response('GOT ' + a.status + ' ' + (await a.text()).slice(0, 80)); } catch (e) { return new Response('no: ' + e); } }
  if (u.has('t')) { try { const s = net.connect(+u.get('p'), u.get('t')); return new Response(await new Promise(f => { s.on('connect', () => f('GOT')); s.on('error', e => f('no: ' + e)); setTimeout(() => f('no: time'), 8000); })); } catch (e) { return new Response('no: ' + e); } }
  if (u.has('f')) { try { return new Response('GOT ' + fs.readFileSync(u.get('f'), 'utf8').slice(0, 80)); } catch (e) { return new Response('no: ' + e); } }
  if (u.has('x')) { try { return new Response('GOT ' + cp.execSync('id')); } catch (e) { return new Response('no: ' + e); } }
  if (u.has('mem')) { const l = []; for (;;) l.push(new Array(1e5).fill(Math.random())); }
  if (u.has('buf')) { const l = []; for (;;) l.push(new Uint8Array(8 << 20).fill(1)); }
  if (u.has('loop')) for (;;);
  return new Response('fine');
} }"""
w = make("牆", probe, secs=8); q = lambda s: out(w, "/?" + s)
for u in (f"http://127.0.0.1:{nas}/", f"https://127.0.0.1:{nas}/", f"https://localhost:{nas}/", f"https://{me}:{nas}/", f"https://11.22.33.5:{nas}/", "http://127.0.0.1:22/", f"http://{gw}:2222/", "http://169.254.169.254/", "http://[::1]:22/", "http://127.0.0.53:53/"):
    r = q("u=" + urllib.parse.quote(u)); check("cannot reach " + u, r.startswith("no: "), r)
for h, pt in (("127.0.0.1", 22), (me, 22), ("11.22.33.5", 22), (gw, 22)): r = q(f"t={h}&p={pt}"); check(f"no TCP to {h}", r.startswith("no: "), r)
for x in ("/etc/passwd", "/etc/shadow", "/var/lib/nasd/state.json", f"{root}/fnhome", "/proc/1/cmdline", "/run/nas-fn"): r = q("f=" + x); check("cannot read " + x, r.startswith("no: "), r)
r = q("x=1"); check("starts no program", r.startswith("no: "), r)
r = q("u=" + urllib.parse.quote("http://archive.ubuntu.com/ubuntu/dists/resolute/Release")); check("the internet works", r.startswith("GOT 200"), r)
# A server with HTTPS out there, in a network of its own, with a certificate that this machine trusts.
sh("""ip netns del world 2>/dev/null; set -e; ip netns add world; ip link add w0 type veth peer name w1 netns world; ip addr add 11.22.33.1/24 dev w0; ip link set w0 up
ip netns exec world sh -c 'ip addr add 11.22.33.44/24 dev w1; ip link set w1 up; ip link set lo up'; grep -q world.example /etc/hosts || echo 11.22.33.44 world.example >> /etc/hosts
mkdir -p /tmp/world; cd /tmp/world; echo from outside > index.html; openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.pem -days 9 -subj /CN=world 2>/dev/null
printf 'subjectAltName=DNS:world.example\nbasicConstraints=CA:FALSE\n' > ext; openssl req -newkey rsa:2048 -nodes -keyout k.pem -out r.pem -subj /CN=world.example 2>/dev/null; openssl x509 -req -in r.pem -CA ca.pem -CAkey ca.key -days 9 -extfile ext -out c.pem 2>/dev/null
cp ca.pem /usr/local/share/ca-certificates/world.crt; update-ca-certificates >/dev/null 2>&1""")
srv = subprocess.Popen(["ip", "netns", "exec", "world", "python3", "-c", "import http.server,ssl,os\nos.chdir('/tmp/world'); h=http.server.HTTPServer(('',443),http.server.SimpleHTTPRequestHandler); c=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain('c.pem','k.pem'); h.socket=c.wrap_socket(h.socket,server_side=True); h.serve_forever()"], stderr=subprocess.DEVNULL)
time.sleep(2); edit(w, mem=129); r = q("u=https://world.example/"); check("HTTPS with a good certificate", r.startswith("GOT 200 from outside"), r); r = q("u=https://11.22.33.44/"); check("HTTPS with a wrong name is refused", r.startswith("no: "), r); srv.kill(); sh("ip netns del world", False)
# The same from outside JavaScript: what the process itself may do, if somebody breaks out of the runtime.
unit = f"nas-fn-{w}"; pid = sh(f"systemctl show -P MainPID {unit}"); acc = f"nasfn-{w}"
inside = lambda c: subprocess.run(["nsenter", "-t", pid, "-m", "-n", "setpriv", "--reuid", acc, "--regid", acc, "--clear-groups", "/bin/sh", "-c", c], capture_output=True, text=True)
check("no shell in its world", inside("id").returncode != 0, inside("id"))
check("own account", sh(f"ps -o user:40= -p {pid}") == acc, sh(f"ps -o user:40= -p {pid}"))
check("no rights, no new ones", "CapEff:\t0000000000000000" in sh(f"cat /proc/{pid}/status") and "NoNewPrivs:\t1" in sh(f"cat /proc/{pid}/status") and "Seccomp:\t2" in sh(f"cat /proc/{pid}/status"))
see = lambda d: set(os.listdir(f"/proc/{pid}/root/{d}"))
check("an empty world", see("") <= {"data", "dev", "etc", "fn", "lib", "lib64", "opt", "proc", "run", "sys", "tmp", "usr", "var"} and see("etc") <= {"hosts", "localtime", "nsswitch.conf", "resolv.conf", "ssl"} and see("usr") <= {"lib", "share", "local"}, (see(""), see("etc"), see("usr"))); print("      /run:", see("run"), "/dev:", see("dev"))
m = {x.split()[4]: x.split()[5] for x in open(f"/proc/{pid}/mountinfo")}; check("nothing to write but its data", "noexec" in m["/tmp"] and "noexec" in m["/data"] and m["/"].startswith("ro") and [x for x in m if m[x].startswith("rw") and not x.startswith(("/dev", "/proc", "/run", "/sys"))] in (["/data", "/tmp"], ["/tmp", "/data"]), m)
code = "import socket,sys\ns=socket.socket(socket.AF_INET); s.settimeout(4)\ntry: s.connect((sys.argv[1],int(sys.argv[2]))); print('GOT')\nexcept OSError as e: print('no',e)"
for h, pt in (("127.0.0.1", nas), (me, nas), ("11.22.33.5", nas), (gw, 22), ("127.0.0.1", 22)):
    r = subprocess.run(["setpriv", "--reuid", acc, "--regid", acc, "--clear-groups", "python3", "-c", code, h, str(pt)], capture_output=True, text=True).stdout; check(f"the account cannot connect to {h}:{pt}", r.startswith("no"), r)
print("      ", sh(f"systemd-analyze security {unit} --no-pager | tail -1", False))
t = time.time(); r = try_(w, "/?mem=1"); check("a memory hog ends", r["status"] >= 500, r); print("      after %.1f s" % (time.time() - t)); check("and the next call works", until(lambda: try_(w, ok=False)[1].get("body") == "fine", 30))
c, r = try_(w, "/?buf=1", ok=False); check("so does one with buffers", c != 200 or r["status"] >= 500, r); check("and the next call works", until(lambda: try_(w, ok=False)[1].get("body") == "fine", 40)); check("others go on", web(p, "/")[0] == 200)
t = time.time(); c, r = try_(w, "/?loop=1", ok=False); d = time.time() - t; check("an endless loop is stopped", (c != 200 or r["status"] >= 500) and d < 60, (d, r)); print("      after %.1f s" % d)
check("and it is back", until(lambda: try_(w, ok=False)[1].get("body") == "fine", 60), get(w)["why"])
edit(w, noNet=True); r = q("u=" + urllib.parse.quote("http://archive.ubuntu.com/ubuntu/dists/resolute/Release")); check("no internet when switched off", r.startswith("no: "), r)
n("fns/" + w, method="DELETE"); check("nothing is left", not sh(f"getent passwd {acc}", False) and not os.path.exists(f"{root}/fnhome/.functions/{w}") and not glob.glob(f"/run/systemd/system/*{w}*") and not os.path.exists("/run/nas-fn/" + w))
fresh(); print("failures:", check.bad); sys.exit(check.bad > 0)
