"""Room for kernels: updates while /boot or the system disk is nearly full. VM only, with an older kernel running
and a newer one in Ubuntu. NAS_SSH is a program that runs its argument in the VM as root. Steps, in any order:
  hold  too little room even without old kernels: only the kernel waits, and a person is told
  drop  one old kernel has to go first
  stuck a kernel was cut off by a full /boot: the next check repairs it
  disk  /boot is on the system disk, and that is nearly full
  round one more check with everything as it is
  node  /boot has room, but takes no more files
  done  after a restart: the new kernel runs, old ones are gone
"""
import subprocess, sys
from nasapi import *
def vm(c): return subprocess.run([os.environ.get("NAS_SSH", "/tmp/vm/s.sh"), c], capture_output=True, text=True).stdout.strip()
n = NAS(); n("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False); n("login", {"name": "amy", "password": "amy-pass-123"})
n("updates", {"noSystem": False, "noTools": True, "noApps": True, "noReboot": True, "noRelease": True, "noSelf": True, "hour": 4})
def round():
    while n("updates")["status"]["running"]: time.sleep(3)
    j = n.job(n("updates/check", {}), 3000, ok=False); return j["log"], n("updates")["status"]
kernels = lambda: vm("ls /boot | sed -n 's/^vmlinuz-//p' | sort -V").split()
# The compressed part of an initrd is tested to its end: one that was cut off when /boot ran full still has its size.
INTACT = r"""import subprocess, sys
d = open(sys.argv[1], 'rb').read(); i = 0
while d[i:i + 5] == b'07070':
    while True:
        n, f = int(d[i + 94:i + 102], 16), int(d[i + 54:i + 62], 16); name = d[i + 110:i + 109 + n]; i = (i + 110 + n + 3) & ~3; i = (i + f + 3) & ~3
        if name == b'TRAILER!!!': break
    while d[i:i + 1] == b'\0': i += 1
print('ok' if i >= len(d) or subprocess.run(['zstd', '-t', '-q'], input=d[i:]).returncode == 0 else 'cut')"""
vm(f"cat > /root/intact.py <<'X'\n{INTACT}\nX")
intact = lambda k: vm(f"python3 /root/intact.py /boot/initrd.img-{k} 2>/dev/null") == "ok"
whole = lambda: [k for k in kernels() if vm(f"s=$(stat -c %s /boot/initrd.img-{k}); [ $s -gt 10000000 ] && dpkg-query -W -f '${{db:Status-Abbrev}}' linux-image-{k}").strip() == "ii" and k in vm("grep -o 'vmlinuz-[^ ]*' /boot/grub/grub.cfg") and intact(k)]
sane = lambda: vm("dpkg --audit; apt-get check >/dev/null 2>&1 || echo broken; ls /boot/*.new 2>/dev/null") == ""
free = lambda: int(vm("stat -f -c '%f %S' /boot").split()[0]) * int(vm("stat -f -c %S /boot"))
def leave(mb): vm(f"rm -f /boot/ballast; f=$(($(stat -f -c '%f*%S' /boot) >> 20)); fallocate -l $((f - {mb}))M /boot/ballast")
events = lambda: [e["msg"] for e in n("events")]
run = vm("uname -r")
def step(name):
    if name in sys.argv: print(f"== {name}: running {run}, installed {kernels()}, {free() >> 20} MB free in /boot", flush=True)
    return name in sys.argv
if step("hold"):
    leave(int(os.environ.get("ROOM", 120))); was = kernels(); log, s = round(); r = s["room"]
    check("only the kernel waits", r["held"] and all(p.startswith("linux-") for p in r["held"]), r); check("a reason is given", "開機分割區剩下" in r["error"], r); print("    ", r["error"])
    check("a message was sent", any("核心更新暫停" in e and "其他更新照常安裝" in e for e in events()), events()[:5]); check("no kernel came", len(kernels()) <= len(was), kernels()); check("apt is sane", sane())
    check("the others are installed", not [l for l in vm("apt-get -s --with-new-pkgs upgrade | grep ^Inst").splitlines() if not l.startswith("Inst linux-")], log[-1500:])
if step("drop"):
    leave(int(os.environ.get("ROOM", 120))); was = kernels(); check("there is an old kernel", was[0] != run, was); log, s = round(); now = kernels()
    check("the oldest is gone", was[0] not in now, now); check("the running one stays", run in now, now); check("the new one is complete", now[-1] != run and now[-1] in whole(), (now, whole(), log[-1500:]))
    check("nothing waits", not s["room"]["held"], s["room"]); check("apt is sane", sane()); check("told", any("已移除舊核心 " + was[0] in e for e in events()), events()[:5]); print("    ", events()[:4])
if step("stuck"):
    leave(int(os.environ.get("ROOM", 40))); was = kernels()
    vm("cd /; DEBIAN_FRONTEND=noninteractive apt-get install -y -q linux-image-virtual >/root/stuck.log 2>&1"); check("apt is stuck", not sane()); print("    ", vm("grep -m3 -i 'no space\\|error' /root/stuck.log")); print("    ", kernels(), whole())
    log, s = round(); now = kernels(); check("repaired", sane(), log[-3000:]); check("the running one stays", run in now); print("    ", events()[:4])
    if now[-1] != run: check("the new one is complete", now[-1] in whole(), (now, whole(), log[-1500:]))
    else: check("without room the cut one went, and the kernel waits", s["room"]["held"] and any("裝到一半，已先移除" in e for e in events()), (s["room"], log[-1500:]))
if step("disk"):
    vm(f"f=$(($(stat -f -c '%a*%S' /) >> 20)); fallocate -l $((f - {os.environ.get('ROOM', 900)}))M /root/ballast"); was = kernels(); log, s = round(); r = s["room"]
    check("the kernel waits for the system disk", r["held"] and "系統碟剩下" in r["error"] and "開機分割區" not in r["error"] and not r["boot"], r); print("    ", r["error"]); check("the running one stays", run in kernels()); check("apt is sane", sane()); vm("rm /root/ballast")
if step("round"):
    was = kernels(); log, s = round(); check("apt is sane", sane(), log[-3000:]); print("    ", was, "->", kernels(), whole(), s["room"], events()[:3])
if step("node"):
    vm("rm -f /boot/ballast; mkdir -p /boot/many; cd /boot/many; seq $(($(stat -f -c %d /boot) - 5)) | xargs touch"); log, s = round()
    check("the kernel waits for files", "檔案數量" in s["room"]["error"], s["room"]); check("apt is sane", sane()); print("    ", s["room"]["error"]); vm("rm -rf /boot/many")
if step("done"):
    log, s = round(); now = kernels(); check("the newest runs", run == now[-1], (run, now)); check("no more than two are left", len(now) <= 2, now); check("all are complete", whole() == now, (whole(), now)); check("apt is sane", sane()); print("    ", s["room"])
print("failures:", check.bad)
