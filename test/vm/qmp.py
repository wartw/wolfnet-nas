"""Talks to the QEMU of $VM: qmp.py keys KEY... (one press each, half a second apart), qmp.py menu N (picks entry N of the start menu)."""
import json, os, socket, sys, time
s = socket.socket(socket.AF_UNIX); s.connect(os.path.join(os.environ.get("VM", "/tmp/vm"), "qmp.sock")); f = s.makefile("rw")
def cmd(c, **a):
    f.write(json.dumps({"execute": c, "arguments": a} if a else {"execute": c}) + "\n"); f.flush()
    while True:
        r = json.loads(f.readline())
        if "return" in r or "error" in r: return r
f.readline(); cmd("qmp_capabilities")
def key(k): cmd("send-key", keys=[{"type": "qcode", "data": k}])
if sys.argv[1] == "keys":
    for k in sys.argv[2:]: key(k); time.sleep(.5)
elif sys.argv[1] == "menu":  # the menu waits 8 s; keys before it are lost, so keep pressing
    for _ in range(40): key("down" if int(sys.argv[2]) > 1 else "up"); time.sleep(.5)
    for _ in range(5): key("up"); time.sleep(.3)  # back to the top, then down to N
    for _ in range(int(sys.argv[2]) - 1): key("down"); time.sleep(.3)
    key("ret")
