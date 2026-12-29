"""Functions: KV, D1, files, triggers, snapshots, backups. Runs as root in a disposable VM."""
from fnapi import *
fresh(); p = 0

# ---- KV, D1, folders and buckets ----
n("s3", {"enabled": True, "share": "fns3", "port": 7070, "region": "us-east-1", "domain": "", "tls": False})
if "fnbk" not in [b["name"] for b in n("fns")["buckets"]]: n("s3/buckets", {"name": "fnbk", "owner": n("s3/keys", {"user": "amy", "role": "userplus"})["access"]})
os.makedirs(f"{root}/fnin/sub", exist_ok=True); sh(f"chown bob: {root}/fnin/sub", False)
s = make("倉庫", store, kv=["KV"], d1=["DB"], dirs=[{"bind": "IN", "share": "fnin", "path": "", "rw": True, "watch": True}, {"bind": "RO", "share": "fnin", "path": "sub", "rw": False, "watch": False}], crons=["* * * * *"], buckets=[{"bind": "BK", "bucket": "fnbk", "rw": True}])
check("KV", out(s, "/kv") == "1" and out(s, "/kv") == "2"); check("D1", json.loads(out(s, "/db?k=一")) == ["一"], out(s, "/db"))
check("write a file", json.loads(out(s, "/put?k=sub/%E4%B8%AD.txt")) == ["sub/中.txt", 9], out(s, "/put?k=sub/x.txt"))
check("bob sees and changes it", bob.raw("GET", "/api/files/get?path=" + urllib.parse.quote("/fnin/sub/中.txt"))[1] == b"made here" and bob.raw("PUT", "/api/files/put?overwrite=1&path=" + urllib.parse.quote("/fnin/sub/中.txt"), b"by bob")[0] == 200)
check("read a file", json.loads(out(s, "/get?b=RO&k=%E4%B8%AD.txt"))[0] == "by bob", out(s, "/get?b=RO&k=%E4%B8%AD.txt")); check("read only", out(s, "/put?b=RO&k=no.txt").startswith("no: ") and not os.path.exists(f"{root}/fnin/sub/no.txt"), out(s, "/put?b=RO&k=no.txt"))
os.path.lexists(f"{root}/fnin/link") or os.symlink("/etc", f"{root}/fnin/link")
for k in ("../fnhome/x", "link/passwd", "/etc/passwd", "sub/../../fnhome/x"): r = out(s, "/get?k=" + urllib.parse.quote(k)); check("no way out over " + k, r == "null" or r.startswith("no: "), r)
check("bucket", json.loads(out(s, "/put?b=BK&k=a/b.txt")) == ["a/b.txt", 9], out(s, "/put?b=BK&k=a/b.txt")); r = out(s, "/get?b=BK&k=a/b.txt"); check("read it back", json.loads(r) == ["made here", {"who": "函式"}, {"contentType": "text/plain"}], r)
check("a real file in the bucket", os.path.exists(f"{root}/fns3/fnbk/a/b.txt")); check("list", json.loads(out(s, "/list?b=BK&k=a/")) == ["a/b.txt"]); out(s, "/del?b=BK&k=a/b.txt"); check("delete", out(s, "/get?b=BK&k=a/b.txt") == "null")
kv = lambda k: n(f"fns/{s}/kv", {"ns": "KV", "op": "get", "key": k}).get("value")
check("schedule", until(lambda: kv("cron") == "* * * * *", 80), n(f"fns/{s}/log")["text"][-500:])
u = "%d" % time.time(); bob.raw("PUT", f"/api/files/put?path=/fnin/new{u}.txt", b"12345"); bob.raw("PUT", f"/api/files/put?path=/fnin/fail{u}.txt", b"1")
check("a new file starts it", until(lambda: kv(f"seen:new{u}.txt") == "5", 60), n(f"fns/{s}/log")["text"][-500:]); check("a failure is tried again", until(lambda: kv(f"seen:fail{u}.txt") == "1", 60), n(f"fns/{s}/log")["text"][-800:])
time.sleep(25); keys = [k["name"] for k in n(f"fns/{s}/kv", {"ns": "KV", "op": "list"})["keys"]]; check("its own files do not", f"seen:out/new{u}.txt.done" not in keys and "seen:sub/中.txt" in keys, keys)
r = n(f"fns/{s}/d1", {"db": "DB", "sql": "SELECT v, 1 AS n FROM t"}); check("SQL page", r["columns"] == ["v", "n"] and r["rows"] == [["一", 1]], r)
check("the data is out of sight", ".functions" not in str(bob("files/list?path=/fnhome")["entries"]) and bob("files/list?path=/fnhome/.functions", ok=False)[0] != 200, bob("files/list?path=/fnhome"))
su = lambda c: subprocess.run(["setpriv", "--reuid", "bob", "--regid", "bob", "--init-groups", "sh", "-c", c], capture_output=True, text=True)
check("nor by hand", su(f"ls {root}/fnhome/.functions").returncode != 0 and su(f"mv {root}/fnhome/.functions {root}/fnhome/z").returncode != 0 and su(f"cat {root}/fnhome/.functions/{s}/code/index").returncode != 0)
h = next(x for x in n("shares") if x["name"] == "fnhome"); n("shares", {**h, "perms": {"u:amy": "rw", "u:bob": "ro"}}); check("new permissions leave it alone", out(s, "/kv") == "3" and su(f"ls {root}/fnhome/.functions").returncode != 0)
c, j = n("shares/fnhome?confirm=fnhome", method="DELETE", ok=False); check("the folder cannot go", c != 200, j)

# ---- back in time ----
r = n("shares/fnhome/snapshots", {}, ok=False); print("      snapshot", r)
if r[0] == 200:
    out(s, "/kv"); out(s, "/db?k=二"); edit(s, code=store.replace("'gone'", "'changed'"))
    l = n(f"fns/{s}/copies"); check("the snapshot is offered", len(l) >= 1 and l[0]["snap"], l)
    n.job(n(f"fns/{s}/restore", {"from": l[0]["from"], "snap": True})); check("KV, D1 and program are back", out(s, "/kv") == "4" and json.loads(out(s, "/db")) == ["一"] and "'gone'" in get(s)["code"], (out(s, "/db"), get(s)["state"]))
    v = out(s, "/kv"); bob.raw("PUT", "/api/files/put?path=/fnhome/late.txt", b"1"); n.job(n("shares/fnhome/snapshots/" + l[0]["from"] + "/restore", {})); check("restoring the folder leaves functions alone", out(s, "/kv") == str(int(v) + 1))
print("failures:", check.bad); sys.exit(check.bad > 0)
