"""Virtual machines: create, start, screen, snapshots, clone, export, import, rights. Needs /dev/kvm in the test machine."""
import base64, os, ssl, socket, subprocess, sys
from nasapi import *
VMD, PORT = os.environ.get("NAS_VM", "/tmp/vm"), int(os.environ.get("NAS_PORT", "5001"))
def vm(c, i=None): r = subprocess.run([VMD + "/s.sh", c], capture_output=True, text=True, input=i or ""); return (r.stdout + r.stderr).strip()
def login(u="amy"): x = NAS(); x("login", {"name": u, "password": u + "-pass-123"}); return x
n = login(); V = sys.argv[1] if len(sys.argv) > 1 else "volume1"
L = lambda x=None: (x or n)("vms")
one = lambda name, x=None: next((v for v in L(x)["list"] if v["name"] == name), None)
def until(f, s=240):
    end = time.time() + s
    while time.time() < end:
        r = f()
        if r: return r
        time.sleep(3)
def finish(r, s=1500): j = until(lambda: next((j for j in n("jobs") if j["id"] == r["id"] and j["state"] != "running"), None), s); return j or {"state": "timeout"}
power = lambda name, a, ok=True: n("vms/" + one(name)["id"] + "/power", {"action": a}, ok=ok)
state = lambda name, s, t=240: until(lambda: one(name)["state"] == s, t)
def ask(name, q=""):
    def f():
        for ip in one(name)["ips"]:
            r = vm(f"curl -s -m 8 'http://{ip}/cgi-bin/d{q}'")
            if r.startswith("disk="): return dict(p.split("=", 1) for p in r.split())
    return until(f)
def screen(x, id, origin=None):
    s = ssl._create_unverified_context().wrap_socket(socket.create_connection(("127.0.0.1", PORT), 20)); s.settimeout(20)
    s.sendall((f"GET /api/vms/{id}/screen HTTP/1.1\r\nHost: 127.0.0.1:{PORT}\r\nOrigin: {origin or f'https://127.0.0.1:{PORT}'}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: binary\r\nSec-WebSocket-Key: {base64.b64encode(os.urandom(16)).decode()}\r\nCookie: {x.cookie_header()}\r\n\r\n").encode())
    b = b""
    try:
        while b"RFB" not in b and len(b) < 4000:
            d = s.recv(999)
            if not d: break
            b += d
            if b.startswith(b"HTTP/1.1 4") and b"}" in b: break
    except socket.timeout: pass
    return b

if not L()["ready"]: j = finish(n("vms/install", {})); check("install", j["state"] == "done", j)
check("host can run machines", L()["kvm"])
for v in L()["list"]:
    if v["name"].startswith("t-"):
        if v["state"] != "off": n("vms/" + v["id"] + "/power", {"action": "off"}, ok=False)
        n("vms/" + v["id"] + "?confirm=" + v["name"], method="DELETE")
if not any(s["name"] == "vmfiles" for s in n("shares")): n("shares", {"create": True, "name": "vmfiles", "volume": V, "perms": {"u:amy": "rw"}, "nfs": [], "lock": {}})
if not any(i["name"] == "guest.iso" for i in n("isos")):
    subprocess.run(f"{VMD}/s.sh 'cat > /tmp/mkguest.sh; bash /tmp/mkguest.sh /{V}/vmfiles/guest.iso; ls -l /{V}/vmfiles' < mkguest.sh", shell=True, check=True)
    j = finish(n("isos", {"volume": V, "from": "/vmfiles/guest.iso"})); check("image added", j["state"] == "done", j)
check("image outside the shares refused", n("isos", {"volume": V, "from": "/../etc/x.iso"}, ok=False)[0] != 200)
base = {"id": "", "desc": "", "os": "linux", "volume": V, "cpus": 1, "memMB": 384, "uefi": False, "disks": [{"file": "", "bus": "virtio", "gb": 1}], "nics": [{"net": "nat", "model": "virtio"}], "isos": ["guest.iso"], "cdBoot": True, "video": "vga", "weight": 100, "keep": 2}
n("vms", {**base, "name": "t-a"}); a = one("t-a"); check("created", a and a["state"] == "off"); check("same name refused", n("vms", {**base, "name": "T-A"}, ok=False)[0] != 200)
t = time.time(); power("t-a", "start"); check("starts", state("t-a", "running")); r = ask("t-a"); check("guest on the network", r and r["efi"] == "0" and r["size"] == "2097152", r); print("boot", round(time.time() - t), "s")
check("not outside", vm(f"ls -l /{V}/.vms/{a['id']}; stat -c %a /{V}/.vms/{a['id']}/started.xml").endswith("600"))
b = screen(n, a["id"]); check("screen answers", b"101" in b[:20] and b"RFB 003" in b, b[:200]); check("screen refuses other sites", b" 403 " in screen(n, a["id"], "https://evil.example")[:20])
bob = login("bob"); check("others see nothing", L(bob)["list"] == [] and not bob("hello").get("vms")); check("others get no screen", b" 404 " in screen(bob, a["id"])[:20]); check("others cannot switch it off", bob("vms/" + a["id"] + "/power", {"action": "off"}, ok=False)[0] != 200)
a = one("t-a"); n("vms", {**a, "users": ["bob"]}); x = one("t-a", bob); check("given to someone", x and not x["disks"] and bob("hello")["vms"]); check("  who sees the screen", b"RFB" in screen(bob, a["id"])); check("  but cannot edit or delete", bob("vms", {**a, "cpus": 2}, ok=False)[0] == 403 and bob("vms/" + a["id"] + "?confirm=t-a", method="DELETE", ok=False)[0] == 403)
check("no other changes wait", not one("t-a")["dirty"])

# snapshots
check("writes", ask("t-a", "?w=one")["disk"] == "one"); n("vms/" + a["id"] + "/snapshots", {"desc": "running"}); check("still runs", ask("t-a", "?w=two")["disk"] == "two")
check("no revert while running", n("vms/" + a["id"] + "/snapshots/" + one("t-a")["snaps"][0]["name"] + "/revert", {}, ok=False)[0] != 200)
power("t-a", "shutdown"); check("shuts down on request", state("t-a", "off", 90)); n("vms/" + a["id"] + "/snapshots", {"desc": "off"}); sn = one("t-a")["snaps"]; check("two snapshots", len(sn) == 2)
f = {**one("t-a")}; f["disks"][0]["gb"] = 2; check("no resize with snapshots", n("vms", f, ok=False)[0] != 200)
n("vms/" + a["id"] + "/snapshots/" + sn[0]["name"] + "/revert", {}); power("t-a", "start"); r = ask("t-a"); check("back to the first", r and r["disk"] == "one", r)
n("vms/" + a["id"] + "/snapshots/" + sn[0]["name"], method="DELETE"); check("deleted while running", len(one("t-a")["snaps"]) == 1 and ask("t-a")["disk"] == "one"); power("t-a", "off"); state("t-a", "off")
n("vms/" + a["id"] + "/snapshots/" + sn[1]["name"], method="DELETE"); check("images are sound", "No errors" in vm(f"qemu-img check /{V}/.vms/{a['id']}/disk*.qcow2; qemu-img snapshot -l /{V}/.vms/{a['id']}/disk*.qcow2"))
# schedule
n("vms", {**one("t-a"), "every": 1, "keep": 2}); check("planned snapshot", until(lambda: any(s["auto"] for s in one("t-a")["snaps"] or []), 150)); n("vms", {**one("t-a"), "every": 0})
for s in one("t-a")["snaps"]: n("vms/" + a["id"] + "/snapshots/" + s["name"], method="DELETE")

# grow, second disk, more CPU, UEFI clone, copies
f = one("t-a"); f["disks"][0]["gb"] = 2; f["disks"].append({"file": "", "bus": "sata", "gb": 1}); f["cpus"] = 2; n("vms", f); f["disks"][0]["gb"] = 1; check("never smaller", n("vms", f, ok=False)[0] != 200)
j = finish(n("vms/" + a["id"] + "/clone", {"name": "t-b"})); b = one("t-b"); check("cloned", j["state"] == "done" and b and b["nics"][0]["mac"] != one("t-a")["nics"][0]["mac"] and b["id"] != a["id"], j)
power("t-b", "start"); r = ask("t-b"); check("the copy has the data, size and CPUs", r and r["disk"] == "one" and r["size"] == "4194304" and r["cpus"] == "2", r)
check("no export while running", n("vms/" + b["id"] + "/export", {"share": "vmfiles"}, ok=False)[0] != 200); power("t-b", "pause"); check("paused", state("t-b", "paused")); power("t-b", "start"); check("goes on", ask("t-b")); power("t-b", "shutdown"); state("t-b", "off", 90)
j = finish(n("vms/" + b["id"] + "/export", {"share": "vmfiles"})); o = vm(f"ls /{V}/vmfiles | grep ova"); check("exported", j["state"] == "done" and o, (j, o)); print(vm(f"tar tvf /{V}/vmfiles/{o}"))
j = finish(n("vms/import", {**base, "name": "t-c", "from": "/vmfiles/" + o})); c = one("t-c"); check("imported", j["state"] == "done" and c and c["cpus"] == 2 and [d["gb"] for d in c["disks"]] == [2, 1], (j, c)); power("t-c", "start"); r = ask("t-c"); check("the import has the data", r and r["disk"] == "one", r); power("t-c", "off"); state("t-c", "off")
for ext, fmt in {"vhd": "vpc", "vhdx": "vhdx", "vdi": "vdi", "qcow2": "qcow2", "img": "raw"}.items():
    vm(f"cd /{V}/vmfiles; qemu-img convert -O {fmt} /{V}/.vms/{b['id']}/{b['disks'][0]['file']} d.{ext}"); j = finish(n("vms/import", {**base, "name": "t-" + ext, "from": "/vmfiles/d." + ext, "isos": []})); check("import " + ext, j["state"] == "done", j)
    if j["state"] == "done": x = one("t-" + ext); check("  same content", "identical" in vm(f"qemu-img compare /{V}/.vms/{b['id']}/{b['disks'][0]['file']} /{V}/.vms/{x['id']}/{x['disks'][0]['file']}")); n("vms/" + x["id"] + "?confirm=" + x["name"], method="DELETE")
vm(f"cd /{V}/vmfiles; rm -f d.*; qemu-img create -q -f qcow2 -b /etc/shadow -F raw evil.qcow2 1G; echo '# Disk DescriptorFile\nversion=1\nCID=1\nparentCID=ffffffff\ncreateType=\"monolithicFlat\"\nRW 8 FLAT \"/etc/shadow\" 0' > evil.vmdk")
for e in ("evil.qcow2", "evil.vmdk"): j = finish(n("vms/import", {**base, "name": "t-evil", "from": "/vmfiles/" + e})); check("image that points at NAS files: " + e, j["state"] == "failed" and not one("t-evil"), j)

# UEFI, secure boot parts, TPM, Windows settings
n("vms", {**base, "name": "t-u", "uefi": True, "tpm": True}); power("t-u", "start"); r = ask("t-u"); check("UEFI with TPM", r and r["efi"] == "1", r); power("t-u", "off"); state("t-u", "off")
n("vms", {**base, "name": "t-w", "os": "windows", "uefi": True, "secure": True, "tpm": True, "video": "virtio", "disks": [{"file": "", "bus": "sata", "gb": 1}], "nics": [{"net": "nat", "model": "e1000e"}], "isos": []}); w = one("t-w"); c, j = power("t-w", "start", ok=False); check("Windows settings start", c == 200 and state("t-w", "running", 30), j); b_ = screen(n, w["id"]); check("  with a screen", b"RFB" in b_)
check("too much memory refused", n("vms", {**base, "name": "t-m", "memMB": 999999}, ok=False)[0] != 200)
check("cannot delete while running", n("vms/" + w["id"] + "?confirm=t-w", method="DELETE", ok=False)[0] != 200); check("volume with machines stays", n("volumes/" + V + "?confirm=" + V, method="DELETE", ok=False)[0] != 200); power("t-w", "off"); state("t-w", "off")
check("image in use stays", n("isos/" + V + "/guest.iso", method="DELETE", ok=False)[0] != 200)
# restart of nasd leaves machines alone
power("t-a", "start"); r = ask("t-a"); vm("systemctl restart nasd"); time.sleep(12); n = login(); r2 = ask("t-a"); check("nasd restarts, machines go on", r2 and int(r2["up"]) > int(r["up"]), (r, r2)); power("t-a", "off"); state("t-a", "off")
for v in L()["list"]:
    if v["name"].startswith("t-") and v["name"] != "t-a": n("vms/" + v["id"] + "?confirm=" + v["name"], method="DELETE"); check("deleted " + v["name"], vm(f"ls -d /{V}/.vms/{v['id']} 2>&1").count("No such"))
print("failures:", check.bad)
