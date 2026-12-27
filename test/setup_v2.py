"""Fresh VM: admin, people, one ZFS and one Btrfs volume. "people" leaves the volumes out."""
import sys
from nasapi import *
n = NAS(); c, j = n("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False); print("setup", c)
n("login", {"name": "amy", "password": "amy-pass-123"})
if "bob" not in [u["name"] for u in n("users")]:
    n("groups", {"create": True, "name": "family"})
    for u, g in (("bob", ["family"]), ("eve", []), ("dan", [])): n("users", {"create": True, "name": u, "password": u + "-pass-123", "groups": g})
if not n("volumes") and sys.argv[1:] != ["people"]:
    n.job(n("volumes", {"kind": "zfs", "level": "raidz1", "disks": ["NASDISK1", "NASDISK2", "NASDISK3"], "wipe": True}))
    n.job(n("volumes", {"kind": "md", "level": "raid1", "fs": "btrfs", "disks": ["NASDISK4", "NASDISK5"], "wipe": True}))
print([(v["name"], v["fs"], v["health"]) for v in n("volumes")])
