"""Small client for the integration tests. Needs a disposable VM."""
import json, ssl, time, http.cookiejar, urllib.request, urllib.parse, urllib.error
import os
BASE = "https://127.0.0.1:" + os.environ.get("NAS_PORT", "5001")
ctx = ssl.create_default_context(); ctx.check_hostname = False; ctx.verify_mode = ssl.CERT_NONE  # self-signed test VM

class NAS:
    def __init__(s):
        s.jar = http.cookiejar.CookieJar()
        s.o = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx), urllib.request.HTTPCookieProcessor(s.jar))
    def cookie_header(s): return "; ".join(f"{c.name}={c.value}" for c in s.jar)
    def raw(s, method, path, data=None, headers=None):
        r = urllib.request.Request(BASE + path, data=data, method=method, headers={"X-NAS": "1", **(headers or {})})
        try:
            with s.o.open(r, timeout=400) as f: return f.status, f.read(), f.headers
        except urllib.error.HTTPError as e: return e.code, e.read(), e.headers
    def __call__(s, path, body=None, method=None, ok=True):
        c, b, _ = s.raw(method or ("GET" if body is None else "POST"), "/api/" + urllib.parse.quote(path, safe="/?&=%"), None if body is None else json.dumps(body).encode())
        j = json.loads(b or b"{}")
        if ok and c != 200: raise SystemExit(f"FAIL {path}: {c} {j}")
        return j if ok else (c, j)
    def job(s, j, limit=150, ok=True):
        t = time.time()
        while time.time() - t < limit:
            x = next(k for k in s("jobs") if k["id"] == j["id"])
            if x["state"] != "running":
                if ok and x["state"] != "done": raise SystemExit("FAIL job " + json.dumps(x, ensure_ascii=False, indent=1))
                return x
            time.sleep(1)
        raise SystemExit("FAIL timeout " + json.dumps(x, ensure_ascii=False, indent=1))
    def change(s, v, id, disks, limit=500):
        """The whole confirmation of a mode change in one call."""
        r = {"id": id, "disks": disks}; p = s(f"volumes/{v}/change/check", r)
        if p["blocked"]: raise SystemExit("FAIL blocked " + json.dumps(p, ensure_ascii=False))
        return s.job(s(f"volumes/{v}/change", {**r, "token": p["token"], "accept": [k["id"] for k in p["risks"]], "confirm": v}), limit)
def check(name, cond, info=""):
    print(("ok   " if cond else "FAIL ") + name, "" if cond else info, flush=True)
    check.bad += not cond
check.bad = 0
