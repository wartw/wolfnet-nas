"""Joining a domain. usage: domain_test.py ad|ldap . AD: a Samba controller for corp.example.com, LDAP: slapd on port 3389, both on the VM's host (10.0.2.2)."""
import os, subprocess, sys, base64
from nasapi import *
VM = os.environ.get("NAS_VM", "/tmp/vm") + "/s.sh"
def vm(c): r = subprocess.run([VM, c], capture_output=True, text=True); return (r.stdout + r.stderr).strip()
def as_(u, p):
    x = NAS(); c, j = x("login", {"name": u, "password": p}, ok=False); return x if c == 200 else None
def smb(u, p, share, cmd="ls"): return vm(f"smbclient //127.0.0.1/{share} -U '{u}%{p}' -c '{cmd}' 2>&1")
def user(name, **k): return {"create": False, "name": name, "password": "", "desc": "", "email": "", "admin": False, "disabled": False, "groups": [], **k}
n = as_("amy", "amy-pass-123"); w = sys.argv[1]; V = n("volumes")[0]["name"]
if w == "ad":
    J = {"kind": "ad", "realm": "corp.example.com", "dns": "10.0.2.2", "user": "Administrator", "pass": "Adm1n-pass-99"}; jane, jp, sales = "jane.doe", "Jane-pass-123", "sales team"
    j = n.job(n("domain/join", {**J, "pass": "wrong"}), 900, ok=False); check("wrong password is refused", j["state"] == "failed" and "密碼" in j["error"], j); check("nothing is left", n("domain")["kind"] == "" and "winbind" not in vm("cat /etc/nsswitch.conf") and as_("bob", "bob-pass-123") and smb("bob", "bob-pass-123", "docs").count("blocks"))
else:
    J = {"kind": "ldap", "uri": "ldap://10.0.2.2:3389", "base": "dc=corp,dc=example,dc=com", "bindDN": "cn=admin,dc=corp,dc=example,dc=com", "bindPW": "ldap-admin-1", "ca": open("/tmp/ad/ldap/ca.pem").read()}; jane, jp, sales = "jane.doe", "Jane-pass-123", "sales"
    j = n.job(n("domain/join", {**J, "ca": ""}), 900, ok=False); check("unknown certificate is refused", j["state"] == "failed", j)
j = n.job(n("domain/join", J), 900, ok=False); check("joined", j["state"] == "done", (j.get("error"), j["log"][-1500:]))
if j["state"] != "done": sys.exit(1)
d = n("domain"); print(d); us = {u["name"]: u for u in n("users")}; check("people are listed", jane in us and us[jane].get("from") == "domain", list(us)); check("groups of a person", sales in us[jane]["groups"], us[jane]); check("own account wins over the directory", "dan" in d["skipped"] and not us["dan"].get("from"), d)
if w == "ad": check("groups inside groups", "outer" in us[jane]["groups"], us[jane])
check("password is not shown", not d.get("bindPW"))
n("shares", {"create": True, "name": "sales" + w, "volume": V, "perms": {"g:" + sales: "rw"}, "nfs": [], "lock": {}}); S = "sales" + w
a = as_(jane, jp); check("signs in to the page", a); check("wrong password", as_(jane, "nope-nope") is None); check("empty password", as_(jane, "") is None)
check("writes through the group", a.raw("PUT", f"/api/files/put?path=/{S}/f", b"from jane")[0] == 200); r = smb(jane, jp, S, "get f -"); check("SMB", "from jane" in r, r); check("SMB wrong password", "LOGON_FAILURE" in smb(jane, "bad", S)); r = smb("mike", "Mike-pass-123", S); check("others stay out", "DENIED" in r or "LOGON" in r, r)
n("services", {**n("services"), "sftp": True, "ftp": True}); r = vm(f"echo ls | sshpass -p {jp} sftp -oStrictHostKeyChecking=no {jane}@127.0.0.1 2>&1"); check("SFTP", S in r, r)
r = vm(f"curl -sk --ssl-reqd ftp://127.0.0.1/ -u {jane}:{jp} 2>&1"); check("FTP", S in r, r)
check("local people still work", as_("bob", "bob-pass-123") and "blocks" in vm("smbclient -W DESKTOP -U 'bob%bob-pass-123' //127.0.0.1/docs -c ls 2>&1"))  # as a computer outside the domain sends it
check("cannot be renamed here", n(f"users/{jane}/rename", {"name": "x"}, ok=False)[0] != 200); check("no password change here", a("me/password", {"old": jp, "new": "Another-pass-1"}, ok=False)[0] != 200)
n("users", user(jane, admin=True)); check("can be made an admin", as_(jane, jp)("hello")["user"]["admin"] and "nasadmin" in vm(f"id -nG {jane}"), vm(f"id {jane}")); n("users", user(jane, disabled=True)); check("can be disabled", as_(jane, jp) is None); r = smb(jane, jp, S); check("also for SMB", "blocks" not in r, r); n("users", user(jane))
n("domain/sync", {}); check("sync keeps rights", as_(jane, jp))
vm("systemctl restart nasd"); time.sleep(12); check("after a restart", as_(jane, jp)); n = as_("amy", "amy-pass-123")
c, j = n("domain/leave", {"user": "Administrator", "pass": "Adm1n-pass-99"}, ok=False); check("left", c == 200, j); us = [u["name"] for u in n("users")]; check("directory accounts are gone", jane not in us and "dan" in us, us); check("system knows them no more", vm(f"getent passwd {jane}") == ""); check("rights are gone", not next(s for s in n("shares") if s["name"] == S)["perms"]); check("local people work again", as_("bob", "bob-pass-123") and "blocks" in smb("bob", "bob-pass-123", "docs"), smb("bob", "bob-pass-123", "docs")); check("system healthy", "domain" not in vm("testparm -s 2>/dev/null | grep -i security"))
n(f"shares/{S}?confirm={S}", method="DELETE")
print("failures:", check.bad)
