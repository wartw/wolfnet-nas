"""Functions: a new start of nasd, backups, locked folders. Runs as root in a disposable VM, after fn_data_test.py."""
from fnapi import *
n("shares/函式密/lock", {"lock": False, "passphrase": "long passphrase 1"}, ok=False); fresh(); s = make("備份", store, kv=["KV"], d1=["DB"])

# ---- a new start of the NAS ----
out(s, "/kv"); pid = sh(f"systemctl show -P MainPID nas-fn-{s}"); sh("systemctl restart nasd"); until(back, 90); n("login", {"name": "amy", "password": "amy-pass-123"})
check("a new nasd leaves it running", pid == sh(f"systemctl show -P MainPID nas-fn-{s}") and out(s, "/kv") == "2", (out(s, "/kv"), get(s)["why"]))
print("      memory", [(f["name"], f["memNow"] >> 20) for f in n("fns")["list"]])
edit(s, open=True); p = get(s)["port"]; t = time.time(); N = 100
for _ in range(N): web(p, "/none")
print("      %.0f ms a call over a new connection" % ((time.time() - t) / N * 1000))

# ---- a backup, and a folder that is locked ----

key = n("s3/keys", {"user": "amy", "role": "userplus"}); bb = "bk%d" % (time.time() % 1e6); n("s3/buckets", {"name": bb, "owner": key["access"]})
for t in n("tasks"): n("tasks/" + t["id"], method="DELETE")
n("remotes", {"type": "s3", "name": "fnself", "params": {"provider": "Other", "endpoint": "http://127.0.0.1:7070", "region": "us-east-1", "access_key_id": key["access"], "secret_access_key": key["secret"]}}); rem = n("remotes")["remotes"][-1]["id"]
n("tasks", {"type": "backup", "name": "fnver", "enabled": True, "schedule": {"every": "manual", "hour": 0, "min": 0}, "shares": ["fnhome"], "remote": rem, "path": bb + "/restic", "keep": 2}); t = n("tasks")[-1]["id"]
a = int(out(s, "/kv")); n.job(n(f"tasks/{t}/run", {}), 300); out(s, "/kv"); out(s, "/db?k=三")
n.job(n(f"tasks/{t}/restore", {"version": n(f"tasks/{t}/versions")[-1]["id"], "share": "fnhome"}), 300)
l = [c for c in n(f"fns/{s}/copies") if not c["snap"]]; check("the restored backup is offered", len(l) == 1, n(f"fns/{s}/copies"))
n.job(n(f"fns/{s}/restore", l[0])); check("KV and D1 from the backup", out(s, "/kv") == str(a + 1) and "三" not in out(s, "/db"), (a, out(s, "/kv"), out(s, "/db")))
if VOL not in [v["name"] for v in n("volumes") if v["fs"] == "zfs"]: print("failures:", check.bad); sys.exit(check.bad > 0) # only ZFS can encrypt
if "函式密" not in [x["name"] for x in n("shares")]: n("shares", {"create": True, "name": "函式密", "volume": VOL, "encrypted": True, "passphrase": "long passphrase 1", "perms": {"u:amy": "rw"}, "nfs": []})
e = make("密", store, share="函式密", kv=["KV"], d1=["DB"]); out(e, "/kv"); n("shares/函式密/lock", {"lock": True}); it = lambda: next(f for f in n("fns")["list"] if f["id"] == e); check("locked: it stops", until(lambda: it()["state"] != "up", 30) and n("fns/" + e, ok=False)[0] == 400, it()); print("     ", it()["why"])
n("shares/函式密/lock", {"lock": False, "passphrase": "long passphrase 1"}); check("unlocked: it goes on", until(lambda: try_(e, "/kv", ok=False)[1].get("body") == "2", 90), it()["why"])
print("failures:", check.bad); sys.exit(check.bad > 0)
