"""記錄: search and categories of the events and the journal.
usage: log_test.py [old]   VM is a script that runs a command in the test NAS as root. With "old" it only makes events, for a NAS before 0.7.10."""
import sys, os, time, subprocess
from nasapi import *

def vm(c, ok=True):
    r = subprocess.run([os.environ["VM"], c], capture_output=True, text=True, timeout=120)
    if ok and r.returncode: raise SystemExit(c + "\n" + r.stdout + r.stderr)
    return r.stdout.strip()
n = NAS(); n("setup", {"name": "amy", "password": "amy-pass-123"}, ok=False); n("login", {"name": "amy", "password": "amy-pass-123"})
def enc(k): return urllib.parse.urlencode(k, quote_via=urllib.parse.quote)
def q(**k): return n("logs?" + enc(k))
def j(**k): return n("journal?" + enc(k))
def make():
    for u in ("bob", "mon"):
        if u not in [x["name"] for x in n("users")]: n("users", {"create": True, "name": u, "password": u + "-pass-123"})
    n("groups", {"create": "watch" not in [g["name"] for g in n("groups")], "name": "watch", "members": ["mon"], "manage": ["monitor"]})
    NAS()("login", {"name": "bob", "password": "bob-pass-123"})
make()
if sys.argv[1:] == ["old"]: print(len(n("events")), "events"); sys.exit()

a = q(); check("all events", a["total"] == a["all"] == sum(a["cats"].values()) > 5, a["cats"])
raw = [json.loads(l) for l in vm("cat /var/lib/nasd/events.jsonl").splitlines()]
check("the file has old lines without a category and new ones with it", any("cat" not in e for e in raw) and raw[-1].get("cat"), raw[-3:])
check("old ones have a category on the page", all(e.get("cat") for e in a["items"]))
f = q(q="BOB 帳號", ops=1); check("search for an account", f["total"] >= 1 and all("bob" in e["msg"] for e in f["items"]) and f["items"][0]["user"] == "amy" and f["cats"] == {"security": f["total"]}, f)
f = q(ops=1, user="bob"); check("what one person did", f["total"] >= 1 and all(e["user"] == "bob" for e in f["items"]) and "amy" in f["users"], f)
ip = f["items"][0]["ip"]; check("search for an address", q(q=ip)["total"] >= f["total"])
now = int(time.time()); check("dates", q(**{"from": now - 86400})["total"] > 0 and q(to=now - 86400 * 400)["total"] == 0 and q(**{"from": now + 3600})["total"] == 0)
p, seen, last = q(limit=3), [], ""
while True:
    seen += [e["id"] for e in p["items"]]
    if not p["more"]: break
    p = q(limit=3, before=p["items"][-1]["id"])
check("pages", len(seen) == len(set(seen)) >= a["total"], len(seen))

m, b = NAS(), NAS(); m("login", {"name": "mon", "password": "mon-pass-123"}); b("login", {"name": "bob", "password": "bob-pass-123"})
check("who may only watch", m("logs")["total"] > 0 and m("journal", ok=False)[0] == 403)
check("nobody else", [b(x, ok=False)[0] for x in ("logs", "logs?ops=1", "events", "journal", "journal?unit=ssh")] == [403] * 5)

# The journal, with texts that would do harm in a shell or as an option.
W = "z%x" % int(time.time())  # a word of its own for each run
vm(("rm -f /root/oops; logger -t logtest -p user.err 'WORD one a.b (c) %s'; logger -t logtest -p user.warning 'word two aXb'; logger -t logtest 'word 斑馬 three'; journalctl --sync" % "$(touch /root/oops)").replace("WORD", W.upper()).replace("word", W))
f = j(q=W.upper()); check("journal, any case", [x["msg"].split()[1] for x in f["items"]] == ["斑馬", "two", "one"], f)
check("journal, all words in any order", [x["who"] for x in j(q="斑馬 " + W)["items"]] == ["logtest"])
check("signs are only signs", len(j(q="a.b " + W)["items"]) == 1 and len(j(q="(c)")["items"]) >= 1 and j(q=W + ".*")["items"] == [])
for bad in ("--output=cat", "$(touch /root/oops)", "'; touch /root/oops; '", "\\E(", "[", "-n1", "`touch /root/oops`"): c, r = n("journal?" + enc({"q": bad}), ok=False); check("harmless: " + bad, c == 200, r)
check("nothing ran", vm("ls /root/oops 2>&1", ok=False).startswith("ls:"))
check("journal levels", [x["level"] for x in j(q=W, level="bad")["items"]] == ["warn", "error"] and len(j(q=W, level="error")["items"]) == 1)
check("journal, one service", j(q=W, unit="nasd")["items"] == [] and "nasd" in {x["who"] for x in j(unit="nasd")["items"]} and "sshd-session" not in {x["who"] for x in j(unit="nasd")["items"]} and n("journal?unit=evil", ok=False)[0] == 400)
check("the kernel, also before this start", len(j(unit="kernel", limit=5)["items"]) == 5 and "kernel" in {x["who"] for x in j(unit="kernel")["items"]})
seen, p = [], j(unit="kernel", limit=150, to=now)  # many entries of the kernel have the same time
for _ in range(400):
    seen += [(x["t"], x["msg"]) for x in p["items"]]
    if not p.get("next"): break
    p = j(unit="kernel", limit=150, to=now, next=p["next"])
real = int(vm("journalctl _TRANSPORT=kernel --until=@%d -o json --output-fields=MESSAGE | grep -vc '\"MESSAGE\":\"\"'" % now)); check("pages of the journal leave nothing out", len(seen) == real, (len(seen), real))
check("newest first", [t for t, _ in seen] == sorted((t for t, _ in seen), reverse=True))
check("dates in the journal", j(to=now - 86400 * 400)["items"] == [] and len(j(q=W, **{"from": now - 3600})["items"]) == 3)
t = time.time(); f = j(q="thisisnowhere"); print("   nothing found:", round(time.time() - t, 1), "s", f)
print(check.bad, "bad"); sys.exit(check.bad)
