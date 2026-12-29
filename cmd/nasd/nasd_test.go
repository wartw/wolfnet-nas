package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRoutesBuildAndRequireLogin(t *testing.T) {
	stateDir = t.TempDir()
	loadState()
	h := routes()
	for _, p := range []string{"/api/volumes", "/api/users", "/api/files/list?path=/", "/api/s3", "/api/tasks/x/password"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 401 {
			t.Errorf("%s: %d, want 401", p, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/volumes/volume1?confirm=volume1", nil))
	if w.Code != 403 {
		t.Errorf("change without header: %d, want 403", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/dav/", nil))
	if w.Code != 404 {
		t.Errorf("WebDAV while switched off: %d, want 404", w.Code)
	}
}

func TestPlanLayers(t *testing.T) {
	const tb = int64(1e12)
	p, err := planLayers("hybrid1", []int64{4 * tb, 8 * tb, 8 * tb, 4 * tb})
	if err != nil || len(p) != 2 || p[0].Level != "raid5" || len(p[0].Disks) != 4 || p[1].Level != "raid1" || len(p[1].Disks) != 2 {
		t.Fatalf("hybrid1: %+v %v", p, err)
	}
	if p[1].Start != p[0].Start+p[0].Size {
		t.Error("layers must not overlap")
	}
	p, err = planLayers("hybrid2", []int64{4 * tb, 4 * tb, 8 * tb, 8 * tb, 8 * tb})
	if err != nil || len(p) != 2 || p[0].Level != "raid6" || p[1].Level != "raid1" || len(p[1].Disks) != 3 {
		t.Fatalf("hybrid2: %+v %v", p, err)
	}
	// The part that only the largest disk has cannot be protected.
	p, _ = planLayers("hybrid1", []int64{tb, tb, 4 * tb})
	if len(p) != 1 {
		t.Errorf("unprotected layer planned: %+v", p)
	}
	if _, err := planLayers("raid5", []int64{1 << 20, tb, tb}); err == nil {
		t.Error("tiny disk accepted")
	}
}

func TestParseZpool(t *testing.T) {
	z := parseZpool(`  pool: volume1
 state: DEGRADED
  scan: resilver in progress since Sat Dec 26 11:00:00 2026
	1.0G / 2.0G scanned, 500M / 1.0G issued at 50M/s
	100M resilvered, 48.83% done, 00:00:10 to go
config:

	NAME                       STATE     READ WRITE CKSUM
	volume1                    DEGRADED     0     0     0
	  raidz1-0                 DEGRADED     0     0     0
	    /dev/sda1              ONLINE       0     0     0
	    replacing-1            DEGRADED     0     0     0
	      /dev/sdb1            FAULTED      0     0     0
	      /dev/nvme0n1p1       ONLINE       0     0     0
	spares
	  /dev/sdd1                AVAIL

errors: No known data errors
`, "volume1")
	if z.Health != "rebuilding" || z.Progress != 48.83 || len(z.Devs) != 4 {
		t.Fatalf("%+v", z)
	}
	if z.Devs[2].Disk != "nvme0n1" || z.Devs[1].State != "FAULTED" || z.Devs[3].Role != "熱備援" {
		t.Errorf("%+v", z.Devs)
	}
}

func TestAccessMatchesACL(t *testing.T) {
	h := &Share{Perms: map[string]string{"g:nasusers": "ro", "g:staff": "rw", "u:bob": "none", "u:eve": "ro"}}
	for _, c := range []struct {
		u    User
		want string
	}{
		{User{Name: "ann"}, "ro"}, {User{Name: "cat", Groups: []string{"staff"}}, "rw"},
		{User{Name: "bob", Groups: []string{"staff"}}, ""}, {User{Name: "eve", Groups: []string{"staff"}}, "ro"},
		{User{Name: "root2", Admin: true}, "rw"},
	} {
		if got := access(&c.u, h); got != c.want {
			t.Errorf("%s: %q want %q", c.u.Name, got, c.want)
		}
	}
	a := aclSpec(*h)
	if !strings.Contains(a, "u:bob:---") || !strings.Contains(a, "d:g:staff:rwX") {
		t.Error(a)
	}
}

func TestSmbConfNeverOpensToEveryone(t *testing.T) {
	s := State{Volumes: []Volume{{Name: "volume1", FS: "zfs"}}, Shares: []Share{{Name: "secret", Volume: "volume1", Desc: "100% mine"}}, Users: []User{{Name: "ann"}}}
	c := smbConf(s, s.Shares)
	if !strings.Contains(c, "valid users = root\n") || strings.Contains(c, "write list") || !strings.Contains(c, "100%% mine") {
		t.Error(c)
	}
}

func TestSchedule(t *testing.T) {
	at := time.Date(2026, 12, 27, 3, 5, 0, 0, time.Local) // a Sunday
	for _, c := range []struct {
		s    Schedule
		want bool
	}{
		{Schedule{Every: "daily", Hour: 3, Min: 5}, true}, {Schedule{Every: "daily", Hour: 4, Min: 5}, false},
		{Schedule{Every: "weekly", Hour: 3, Min: 5, Dow: 0}, true}, {Schedule{Every: "weekly", Hour: 3, Min: 5, Dow: 1}, false},
		{Schedule{Every: "monthly", Hour: 3, Min: 5, Dom: 27}, true}, {Schedule{Every: "hourly", Min: 5}, true}, {Schedule{Every: "manual", Hour: 3, Min: 5}, false},
	} {
		if due(c.s, at) != c.want {
			t.Errorf("%+v", c.s)
		}
	}
}

func TestPasswordAndTOTP(t *testing.T) {
	h := hashPass("正確密碼1234")
	if !checkPass(h, "正確密碼1234") || checkPass(h, "x") || checkPass("", "") {
		t.Error("password check")
	}
	// RFC 6238 test vector
	if c := totpCode("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(59, 0)); c != "287082" {
		t.Error(c)
	}
	if checkTOTP("!!", "") {
		t.Error("a broken secret must not match an empty code")
	}
}

func TestLockout(t *testing.T) {
	stateDir = t.TempDir()
	for i := 0; i < 5; i++ {
		if blocked("10.0.0.9") {
			t.Fatal("blocked too early")
		}
		failed("10.0.0.9", "登入")
	}
	if !blocked("10.0.0.9") {
		t.Error("not blocked after 5 failures")
	}
}

func TestFstabAndRclone(t *testing.T) {
	c := fstabEdit("UUID=a / ext4 defaults 0 1\n# note\nUUID=b /volume1 btrfs x 0 0\nUUID=c /volume10 xfs x 0 0\n", "volume1", "")
	if strings.Contains(c, "UUID=b") || !strings.Contains(c, "/volume10") || !strings.Contains(c, "UUID=a /") {
		t.Error(c)
	}
	r := rcloneText([]Remote{{ID: "r1", Type: "drive", Params: map[string]string{"token": `{"expiry":"2026-01-01T00:00:00Z"}`}}}, map[string]string{"r1": `{"expiry":"2026-02-01T00:00:00Z"}`})
	if !strings.Contains(r, "2026-02-01") {
		t.Error("a refreshed token was thrown away")
	}
}

// ---- file worker ----

func testWorker(t *testing.T) (*worker, string) {
	d := t.TempDir()
	w := &worker{shares: map[string]*wshare{}}
	for _, n := range []string{"docs", "ro"} {
		p := filepath.Join(d, n)
		os.Mkdir(p, 0o755)
		os.WriteFile(filepath.Join(p, "a.txt"), []byte("hello"), 0o644)
		r, err := os.OpenRoot(p)
		if err != nil {
			t.Fatal(err)
		}
		w.shares[n] = &wshare{Name: n, Path: p, RW: n == "docs", Recycle: true, root: r}
		w.order = append(w.order, n)
	}
	os.WriteFile(filepath.Join(d, "outside.txt"), []byte("secret"), 0o644)
	os.Symlink(filepath.Join(d, "outside.txt"), filepath.Join(d, "docs", "link.txt"))
	os.Symlink(d, filepath.Join(d, "docs", "up"))
	return w, d
}

func TestWorkerStaysInsideShares(t *testing.T) {
	w, _ := testWorker(t)
	for _, p := range []string{"/docs/../../outside.txt", "/docs/../outside.txt", "/docs/link.txt", "/docs/up/outside.txt", "../outside.txt", "/etc/passwd", "/docs/..%2foutside.txt"} {
		r := httptest.NewRecorder()
		w.get(r, httptest.NewRequest("GET", "/get?"+url.Values{"path": {p}}.Encode(), nil))
		if r.Code == 200 {
			t.Errorf("%s was served: %q", p, r.Body)
		}
	}
	r := httptest.NewRecorder()
	w.put(r, httptest.NewRequest("PUT", "/put?"+url.Values{"path": {"/docs/up/evil.txt"}}.Encode(), strings.NewReader("x")))
	if r.Code == 200 {
		t.Error("wrote outside the share")
	}
	f, err := davFS{w}.OpenFile(context.Background(), "/docs/up/outside.txt", os.O_RDONLY, 0)
	if err == nil {
		f.Close()
		t.Error("WebDAV left the share")
	}
}

func post(w *worker, q opReq) *httptest.ResponseRecorder {
	b, _ := json.Marshal(q)
	r := httptest.NewRecorder()
	w.op(r, httptest.NewRequest("POST", "/op", bytes.NewReader(b)))
	return r
}

func TestWorkerReadOnlyShare(t *testing.T) {
	w, d := testWorker(t)
	r := httptest.NewRecorder()
	w.put(r, httptest.NewRequest("PUT", "/put?path=/ro/b.txt", strings.NewReader("x")))
	if r.Code != 403 {
		t.Errorf("upload: %d", r.Code)
	}
	for _, q := range []opReq{{Op: "delete", Paths: []string{"/ro/a.txt"}}, {Op: "rename", Paths: []string{"/ro/a.txt"}, Name: "z"}, {Op: "move", Paths: []string{"/ro/a.txt"}, Dest: "/docs"}, {Op: "copy", Paths: []string{"/docs/a.txt"}, Dest: "/ro"}, {Op: "mkdir", Dest: "/ro", Name: "x"}} {
		if c := post(w, q).Code; c == 200 {
			t.Errorf("%s allowed on a read-only share", q.Op)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "ro", "a.txt")); err != nil {
		t.Error("file is gone")
	}
	if c := post(w, opReq{Op: "copy", Paths: []string{"/ro/a.txt"}, Dest: "/docs"}).Code; c != 200 {
		t.Error("copying from a read-only share should work")
	}
}

func TestWorkerFileOperations(t *testing.T) {
	w, d := testWorker(t)
	doc := filepath.Join(d, "docs")
	put := func(p, body, extra string) int {
		r := httptest.NewRecorder()
		w.put(r, httptest.NewRequest("PUT", "/put?path="+url.QueryEscape(p)+extra, strings.NewReader(body)))
		return r.Code
	}
	if c := put("/docs/a.txt", "new", ""); c != 409 {
		t.Errorf("silent overwrite: %d", c)
	}
	if c := put("/docs/照片/1.txt", "x", "&mkdir=1"); c != 200 {
		t.Errorf("upload into a new folder: %d", c)
	}
	// A broken upload leaves neither a partial nor a changed file.
	req := httptest.NewRequest("PUT", "/put?path=/docs/a.txt&overwrite=1", strings.NewReader("par"))
	req.ContentLength = 100
	r := httptest.NewRecorder()
	w.put(r, req)
	b, _ := os.ReadFile(doc + "/a.txt")
	left, _ := filepath.Glob(doc + "/.~upload-*")
	if r.Code == 200 || string(b) != "hello" || len(left) > 0 {
		t.Errorf("broken upload: %d %q %v", r.Code, b, left)
	}
	if c := post(w, opReq{Op: "move", Paths: []string{"/docs/照片"}, Dest: "/docs/照片"}).Code; c == 200 {
		t.Error("moved a folder into itself")
	}
	for range 2 { // the second delete of the same name must keep the first
		put("/docs/d.txt", "x", "")
		post(w, opReq{Op: "delete", Paths: []string{"/docs/d.txt"}})
	}
	for _, p := range []string{"/#recycle/d.txt", "/#recycle/d (1).txt"} {
		if _, err := os.Stat(doc + p); err != nil {
			t.Error(err)
		}
	}
	post(w, opReq{Op: "delete", Paths: []string{"/docs/#recycle"}})
	if _, err := os.Stat(doc + "/#recycle"); err == nil {
		t.Error("recycle bin cannot be emptied")
	}
}

func TestUploadedPagesNeverRunHere(t *testing.T) {
	w, d := testWorker(t)
	for _, n := range []string{"x.html", "x.svg", "x.xhtml"} {
		os.WriteFile(filepath.Join(d, "docs", n), []byte("<script>1</script>"), 0o644)
		r := httptest.NewRecorder()
		w.get(r, httptest.NewRequest("GET", "/get?path=/docs/"+n, nil))
		h := r.Result().Header
		if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s: %v", n, h)
		}
	}
}

func TestAppTemplates(t *testing.T) {
	stateDir = t.TempDir()
	es, _ := appFS.ReadDir("apps")
	for _, e := range es {
		b, _ := appFS.ReadFile("apps/" + e.Name())
		a := parseApp(e.Name(), string(b))
		if a.Name == "" || a.Desc == "" || a.Port == 0 {
			t.Errorf("%s: header incomplete", e.Name())
		}
	}
	if _, err := renderApp("{{share:media}}", AppReq{}, State{}, "1", "1", ""); err == nil {
		t.Error("missing folder accepted")
	}
}

func TestSuspicious(t *testing.T) {
	yes := [][2]string{{"a.docx", "a.docx.k8f2"}, {"x/b.jpg", "x/9f.locked"}, {"c.pdf", "c.pdf.id-1.[m@x].enc1"}}
	no := [][2]string{{"a.docx", "A1B2.tmp"}, {"a.jpeg", "a.jpg"}, {"~$a.docx", "a.docx"}, {"a.docx", "b.docx"}, {"notes", "notes2"}, {"a.txt", "a.txt.bak"}}
	for _, c := range yes {
		if !suspicious(c[0], c[1]) {
			t.Error("missed", c)
		}
	}
	for _, c := range no {
		if suspicious(c[0], c[1]) {
			t.Error("false alarm", c)
		}
	}
	g, now := guardCount{}, time.Now()
	for i := 0; i < 100; i++ { // slow, normal work
		if g.hit(now.Add(time.Duration(i) * 10 * time.Second)) {
			t.Fatal("slow changes must not trigger")
		}
	}
	e, ok := parseAudit("bob|work|10.0.0.5|renameat|ok|/volume1/work/a.docx|/volume1/work/a.docx.zz1")
	if !ok || e.B != "/volume1/work/a.docx.zz1" || !e.OK || e.IP != "10.0.0.5" {
		t.Error(e)
	}
}

func TestUpdateParsing(t *testing.T) {
	l := parseApt("Inst libexpat1 [2.6.1-2ubuntu0.1] (2.6.1-2ubuntu0.10 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])\nInst htop [3.3.0-4] (3.3.0-5 Ubuntu:24.04/noble-updates [amd64])\nInst new (1 x)\nConf x\n")
	if len(l) != 2 || !l[0].Security || l[1].Security || l[0].To != "2.6.1-2ubuntu0.10" {
		t.Errorf("%+v", l)
	}
	log := "expat (3) noble-security; urgency=medium\n\n  * SECURITY UPDATE\n    - CVE-2026-1111\n\nexpat (2) noble; urgency=medium\n  * CVE-2026-0002\n\nexpat (1) noble; urgency=low\n  * CVE-2020-0001\n"
	if c := cvesSince(log, "1"); fmt.Sprint(c) != "[CVE-2026-1111 CVE-2026-0002]" {
		t.Error(c)
	}
	if !newer("1.13.0", "1.12.9") || newer("1.12.0", "1.12.0") || newer("1.9.0", "1.12.0") {
		t.Error("version order")
	}
	if !sumListed("aa  x.deb\nbb  y.deb\n", "bb", "y.deb") || sumListed("aa  x.deb\n", "aa", "y.deb") {
		t.Error("checksums")
	}
}

func TestComposePowers(t *testing.T) {
	s := State{Shares: []Share{{Name: "work", Volume: "volume1"}, {Name: "vault", Volume: "volume1", Lock: LockPolicy{On: true}}}}
	f := func(j string, live bool) error {
		return composePowers([]byte(`{"services":{"a":`+j+`}}`), s, "/volume1/.apps/a", live)
	}
	bind := func(p string) string { return `{"volumes":[{"type":"bind","source":"` + p + `"}]}` }
	for _, j := range []string{bind("/volume1/vault"), bind("/volume1/vault/x"), bind("/volume1"), bind("/"), bind("/volume1/work/../vault")} {
		if f(j, false) == nil {
			t.Error("must refuse", j)
		}
	}
	for _, j := range []string{`{"privileged":true}`, `{"cap_add":["CAP_LINUX_IMMUTABLE"]}`, `{"cap_add":["ALL"]}`, `{"pid":"host"}`, bind("/var/run/docker.sock"), bind("/etc"), `{"devices":[{"source":"/dev/sda"}]}`} {
		if f(j, true) == nil {
			t.Error("must refuse while locks run", j)
		}
	}
	for _, j := range []string{bind("/volume1/work/a"), bind("/volume1/.apps/a/data"), `{"cap_add":["NET_ADMIN"]}`} {
		if err := f(j, true); err != nil {
			t.Error(j, err)
		}
	}
}

func TestParseImport(t *testing.T) {
	l := parseImport("   pool: volume1\n     id: 123\n  state: ONLINE\n config:\n\n\tvolume1  ONLINE\n\t  raidz1-0  ONLINE\n\t    sdb1  ONLINE\n\t    /dev/sdc1  ONLINE\n\n   pool: b\n     id: 9\n config:\n\tnvme0n1p1 ONLINE\n")
	if len(l) != 2 || l[0].ID != "123" || fmt.Sprint(l[0].Disks) != "[sdb sdc]" || l[1].Disks[0] != "nvme0n1" {
		t.Errorf("%+v", l)
	}
}

func TestSNMPUPS(t *testing.T) {
	ok := SNMPConf{Host: "192.168.1.9", Version: "v3", User: "nas", AuthProto: "SHA", AuthPass: "auth-pass-1", PrivProto: "AES", PrivPass: "priv-pass-1"}
	if err := ok.check(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*SNMPConf){
		"host with a new line":    func(c *SNMPConf) { c.Host = "1.2.3.4\n\tdriver = x" },
		"password with a quote":   func(c *SNMPConf) { c.AuthPass = "aaaaaaaa\"\nx" },
		"short password":          func(c *SNMPConf) { c.PrivPass = "short" },
		"unknown protocol":        func(c *SNMPConf) { c.AuthProto = "SHA\nx" },
		"unknown version":         func(c *SNMPConf) { c.Version = "v4" },
		"v2c without a community": func(c *SNMPConf) { c.Version = "v2c" },
	} {
		c := ok
		f(&c)
		if c.check() == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	p := UPSConf{Mode: "snmp", Pass: "x", Local: "x", SNMP: SNMPConf{Community: "x", AuthPass: "x", PrivPass: "x"}}.public()
	if p.Pass+p.Local+p.SNMP.Community+p.SNMP.AuthPass+p.SNMP.PrivPass != "" {
		t.Error("secrets shown")
	}
}

func TestSMBReadsInLog(t *testing.T) {
	root := t.TempDir()
	h := Share{Name: "s", Volume: strings.TrimPrefix(root, "/")}
	os.MkdirAll(h.path(), 0o755)
	for l, want := range map[string]string{
		"0x80|file|open|%s/a":         "", // attributes only
		"0x80000080|file|open|%s/a":   "read true",
		"0x120089|file|open|%s/a":     "read true",
		"0x40000080|file|create|%s/a": "write true",
		"0x12019f|file|open|%s/a":     "write true",
	} {
		e, _ := parseAudit("bob|s|10.0.0.5|create_file|ok|" + fmt.Sprintf(l, h.path()))
		if o, ok := smbEntry(h, e); (ok || want != "") && fmt.Sprint(o.Op, " ", o.OK) != want {
			t.Errorf("%s: %+v", l, o)
		}
	}
	e, _ := parseAudit("eve|s|10.0.0.5|create_file|fail (No such file or directory)|0x120089|file|open|" + h.path() + "/a")
	if _, ok := smbEntry(h, e); ok {
		t.Error("a missing file is not a refused read")
	}
	os.WriteFile(h.path()+"/a", nil, 0o644)
	if o, ok := smbEntry(h, e); !ok || o.OK || o.Op != "read" || o.Path != "a" {
		t.Errorf("refused read: %+v", o)
	}
}

func TestIconOrder(t *testing.T) {
	stateDir = t.TempDir()
	loadState()
	if err := update(func(s *State) error {
		s.Users = []User{{Name: "amy", Groups: []string{}}, {Name: "bob", Groups: []string{}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := routes()
	ask := func(who, method, path, body string) (int, string) {
		c := httptest.NewRecorder()
		s := view()
		newSession(c, s.user(who))
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-NAS", "1")
		r.AddCookie(c.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if c, b := ask("amy", "POST", "/api/me/desk", `{"home":["settings","s3","files"],"widgets":[{"id":"cpu","x":2,"y":0,"w":2,"h":1}]}`); c != 200 {
		t.Fatal(c, b)
	}
	if c, b := ask("amy", "POST", "/api/me/desk", `{"told":true}`); c != 200 { // leaves the rest alone
		t.Fatal(c, b)
	}
	loadState() // as after a restart
	if _, b := ask("amy", "GET", "/api/hello", ""); !strings.Contains(b, `"desk":{"home":["settings","s3","files"],"widgets":[{"id":"cpu","x":2,"y":0,"w":2,"h":1,"p":0}],"told":true}`) {
		t.Error("the home page is gone: " + b)
	}
	if _, b := ask("bob", "GET", "/api/hello", ""); !strings.Contains(b, `"widgets":null,"told":false`) {
		t.Error("the home page of someone else: " + b)
	}
	many := `"a0"`
	for i := 1; i <= 100; i++ {
		many += fmt.Sprintf(`,"a%d"`, i)
	}
	for _, x := range []string{`"a","a"`, `"<b>"`, `""`, many} {
		if c, _ := ask("amy", "POST", "/api/me/desk", `{"home":[`+x+`]}`); c != 400 {
			t.Errorf("accepted %.40s", x)
		}
	}
	if c, _ := ask("amy", "GET", "/api/store", ""); c != 403 {
		t.Error("the store is for administrators, but it answered ", c)
	}
}
