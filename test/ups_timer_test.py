"""UPS: shut down after N minutes on battery. A stand-in shutdown/systemctl is not needed: the test only runs in a throwaway VM,
which really powers off at the end."""
import subprocess
from nasapi import *
def vm(c): return subprocess.run(["/tmp/vm/s.sh", c], capture_output=True, text=True).stdout.strip()
def state(st): vm(f"printf 'ups.status: {st}\\nbattery.charge: 90\\nups.mfr: Test\\nups.model: UPS\\n' > /etc/nut/nas-test.dev; chmod 644 /etc/nut/nas-test.dev")
n = NAS(); n("login", {"name": "amy", "password": "amy-pass-123"})
state("OL"); n("ups", {"mode": "usb", "driver": "dummy-ups", "share": False, "minutes": 1}); time.sleep(8)
check("UPS online", n("ups")["state"]["status"] == "online")
state("OB"); t = time.time(); time.sleep(35)
check("still up at 35 s", n("ups")["state"]["status"] == "battery")
while time.time() - t < 200:
    try: n("ups")
    except (Exception, SystemExit): break
    time.sleep(2)
check("went down after about a minute", 55 < time.time() - t < 150, time.time() - t)
print("seconds:", round(time.time() - t), "failures:", check.bad)
