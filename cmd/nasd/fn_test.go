package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFnCompile(t *testing.T) {
	js, err := compileFn("interface A { n: number }\nexport default { fetch(r: Request): Response { return new Response('é') } }", true)
	if err != nil || strings.Contains(js, "interface") || !strings.Contains(js, "é") {
		t.Fatal(js, err)
	}
	if _, err := compileFn("export default {\n  fetch( { }\n", false); err == nil || !strings.Contains(err.Error(), "行有錯") {
		t.Fatal(err)
	}
	if _, err := compileFn("const x: number = 1", false); err == nil {
		t.Fatal("TypeScript taken for JavaScript")
	}
}

func TestCapText(t *testing.T) {
	if g := capText("a\"b\\c\n\x01中"); g != `"a\"b\\c\x0a\x01中"` {
		t.Fatal(g)
	}
}

func TestFnTable(t *testing.T) {
	x := fnTable([]int{990, 991}, []int{991}, nameservers("# x\nnameserver 127.0.0.53\nnameserver fe80::1%eth0\nsearch a\n"))
	for _, w := range []string{"meta skuid { 990, 991 } jump fn", "meta skuid { 991 } counter reject", "ip daddr 127.0.0.53 meta l4proto", "ip6 daddr fe80::1 meta l4proto", "fib daddr type { local"} {
		if !strings.Contains(x, w) {
			t.Error("missing", w, x)
		}
	}
	if strings.Contains(fnTable(nil, nil, nil), "chain") {
		t.Error("rules without functions")
	}
}

// The signature was worked out with Amazon's own botocore.
func TestSignV4(t *testing.T) {
	r, _ := http.NewRequest("GET", "http://127.0.0.1:7070/bk/a%20b/%E4%B8%AD.txt?list-type=2&prefix=x%2Fy", nil)
	signV4(r, "us-east-1", "AKID", "secret", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if g := r.Header.Get("Authorization"); !strings.HasSuffix(g, "Signature=ed7511ce053cd90b44e13da938e3f6b7739be47c749b7bf469e5ca6716bc98ff") {
		t.Fatal(g)
	}
}

func TestPage(t *testing.T) {
	info := func(k string) (object, bool) { return object{Key: k}, true }
	var got []string
	after := ""
	for range 9 {
		l := page([]string{"d", "a/1", "a/2", "b", "c/1"}, listAsk{delim: "/", max: 2}, after, info)
		for _, o := range l.Objects {
			got = append(got, o.Key)
		}
		got = append(append(got, l.Prefixes...), "|")
		if l.Token == nil {
			break
		}
		after = *l.Token
	}
	if g := strings.Join(got, " "); g != "b a/ | d c/ |" {
		t.Fatal(g)
	}
}

func TestDirStore(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(dir+"/in/.zfs", 0o755)
	os.MkdirAll(dir+"/outside", 0o755)
	os.WriteFile(dir+"/outside/secret", []byte("no"), 0o644)
	os.Symlink(dir+"/outside", dir+"/in/link")
	os.Symlink("../outside/secret", dir+"/in/link2")
	s := httptest.NewServer(storeHandler(storeConf{ID: "x", Binds: []storeBind{{Bind: "F", Dir: dir + "/in", RW: true}, {Bind: "RO", Dir: dir + "/in"}}}))
	defer s.Close()
	do := func(m, p, body string, h ...string) (int, string, http.Header) {
		r, _ := http.NewRequest(m, s.URL+p, strings.NewReader(body))
		for i := 0; i < len(h); i += 2 {
			r.Header.Set(h[i], h[i+1])
		}
		a, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		return a.StatusCode, string(b), a.Header
	}
	const name = "%2Fa%2F%E4%B8%AD.txt"
	if c, b, _ := do("PUT", "/F"+name, "hello", "X-Meta-Workerd-R2", "{}", "Content-Type", "text/x"); c != 200 {
		t.Fatal(c, b)
	}
	c, b, h := do("GET", "/F"+name, "", "Range", "bytes=1-2")
	if c != 206 || b != "el" || h.Get("Content-Range") != "bytes 1-2/5" {
		t.Fatal(c, b, h)
	}
	if c, _, _ := do("PUT", "/F"+name, "x", "If-None-Match", "*"); c != 412 {
		t.Error("overwrote", c)
	}
	if c, _, _ := do("PUT", "/F"+name, "hello", "If-Match", h.Get("X-Version")); c != 200 {
		t.Error("refused the right version", c)
	}
	for _, p := range []string{"/F%2F..%2Foutside%2Fsecret", "/F%2Flink%2Fsecret", "/F%2F.zfs%2Fx", "/F%2F" + fnDir + "%2Fx", "/G%2Fx"} {
		for _, m := range []string{"GET", "PUT"} {
			if c, b, _ := do(m, p, "x"); c < 400 {
				t.Error(m, p, c, b)
			}
		}
	}
	if c, _, _ := do("GET", "/F%2Flink2", ""); c < 400 {
		t.Error("read over a link")
	}
	do("PUT", "/F%2Flink2", "x") // takes the place of the link
	if b, _ := os.ReadFile(dir + "/outside/secret"); string(b) != "no" {
		t.Error("a link led out")
	}
	do("DELETE", "/F%2Flink2", "")
	for m, q := range map[string]string{"PUT": "", "DELETE": "", "POST": "?uploads"} {
		if c, _, _ := do(m, "/RO"+name+q, "x"); c != 403 {
			t.Error(m, "on read only:", c)
		}
	}
	do("PUT", "/F%2Fb.txt", "2")
	_, b, _ = do("GET", "/?list&prefix=F%2F", "")
	var l listing
	json.Unmarshal([]byte(b), &l)
	if len(l.Objects) != 2 || l.Objects[0].Key != "F/a/中.txt" {
		t.Error(b)
	}
	_, b, _ = do("GET", "/?list&prefix=F%2F&delimiter=%2F", "")
	if !strings.Contains(b, `"prefixes":["F/a/"]`) || strings.Contains(b, "link") {
		t.Error(b)
	}
	if c, _, _ := do("DELETE", "/F%2Fb.txt", ""); c != 204 || exists(dir+"/in/b.txt") {
		t.Error("not deleted")
	}
	if c, _, _ := do("DELETE", "/F%2Fnothing", ""); c != 204 {
		t.Error("deleting nothing:", c)
	}
}

func TestOneRange(t *testing.T) {
	for _, x := range []struct {
		h       string
		from, n int64
		bad     bool
	}{{"", 0, 10, false}, {"bytes=2-", 2, 8, false}, {"bytes=-3", 7, 3, false}, {"bytes=-30", 0, 10, false}, {"bytes=8-99", 8, 2, false}, {"bytes=10-", 0, 0, true}, {"bytes=5-2", 0, 0, true}, {"x", 0, 0, true}} {
		f, n, _, err := oneRange(x.h, 10)
		if (err != nil) != x.bad || !x.bad && (f != x.from || n != x.n) {
			t.Error(x, f, n, err)
		}
	}
}

func TestNewFiles(t *testing.T) {
	dir := t.TempDir()
	r, _ := os.OpenRoot(dir)
	defer r.Close()
	os.WriteFile(dir+"/old", []byte("1"), 0o644)
	var known, before map[string]string
	look := func() string {
		now := map[string]string{}
		l, err := newFiles(FnDir{Bind: "F"}, r, "id", known, before, now)
		if err != nil {
			t.Fatal(err)
		}
		before = now
		if known == nil {
			known = now
		}
		s := []string{}
		for _, x := range l {
			known[x.name] = x.mark
			s = append(s, x.name)
		}
		return strings.Join(s, ",")
	}
	if g := look(); g != "" {
		t.Error("files from before were told:", g)
	}
	os.WriteFile(dir+"/new", []byte("1"), 0o644)
	os.WriteFile(dir+"/.~upload-1", []byte("1"), 0o644)
	if g := look(); g != "" {
		t.Error("told at once, may still be written:", g)
	}
	os.WriteFile(dir+"/new", []byte("12"), 0o644)
	if g := look(); g != "" {
		t.Error("told while it changes:", g)
	}
	if g := look(); g != "new" {
		t.Error("not told:", g)
	}
	if g := look(); g != "" {
		t.Error("told twice:", g)
	}
}

func TestFnGate(t *testing.T) {
	f := gateFn{ID: "abc", Key: "k1"}
	try := func(target string, h ...string) (*http.Request, bool, string) {
		r := httptest.NewRequest("GET", target, nil)
		for i := 0; i < len(h); i += 2 {
			r.Header.Set(h[i], h[i+1])
		}
		w := httptest.NewRecorder()
		ok := f.admits(w, r)
		return r, ok, w.Header().Get("Set-Cookie")
	}
	for _, p := range []string{"/", "/?key=", "/?key=k2"} {
		if _, ok, _ := try(p); ok {
			t.Error("let in:", p)
		}
	}
	if _, ok, _ := try("/", "Authorization", "Bearer "); ok {
		t.Error("let in with an empty key")
	}
	r, ok, c := try("/x?a=1&key=k1&b=%20", "Accept", "text/html")
	if !ok || r.URL.RawQuery != "a=1&b=%20" || c == "" || strings.Contains(c, "k1") {
		t.Error(ok, r.URL, c)
	}
	n, v := f.cookie()
	if _, ok, _ := try("/", "Cookie", n+"="+v); !ok {
		t.Error("cookie refused")
	}
	if r, ok, _ := try("/", "Authorization", "Bearer k1"); !ok || r.Header.Get("Authorization") != "" {
		t.Error("bearer")
	}
	if r, ok, _ := try("/", fnKeyHeader, "k1"); !ok || r.Header.Get(fnKeyHeader) != "" {
		t.Error("header")
	}
	h := http.Header{"Cookie": {"nas_sid=secret; a=1;" + n + "=" + v, " nas_sid=2"}}
	if strangerCookies(h); h.Get("Cookie") != "a=1" {
		t.Error(h)
	}
}

func TestFnLog(t *testing.T) {
	in := "2026-12-29T12:15:38+00:00 systemd[1]: Started nas-fn-x.service - NAS function x.\n2026-12-29T12:15:39+00:00 workerd[7]: » GET / 200\nmore\n2026-12-29T12:15:44+00:00 systemd[1]: nas-fn-x.service: Consumed 2.615s CPU time.\n2026-12-29T12:15:44+00:00 systemd[1]: Stopped nas-fn-x.service - NAS function x.\n"
	if got, want := cleanFnLog(in), "2026-12-29 12:15:38  — 啟動 —\n2026-12-29 12:15:39  » GET / 200\nmore\n2026-12-29 12:15:44  — 停止 —\n"; got != want {
		t.Errorf("%q", got)
	}
}

// TestFnRuntime runs a function with every binding in the real runtime, once
// ./build.sh has fetched it. What systemd adds is tested by test/fn_test.py.
func TestFnRuntime(t *testing.T) {
	l, _ := filepath.Glob("../../dist/cache/workerd-*")
	if len(l) == 0 {
		t.Skip("no workerd")
	}
	bin, _ := filepath.Abs(l[len(l)-1])
	dir := t.TempDir()
	for _, d := range []string{"files", "data/kv/blobs", "data/d1", "data/cron", "data/cache"} {
		os.MkdirAll(dir+"/"+d, 0o755)
	}
	f := Fn{ID: "x", Mem: 128, Date: fnDate, KV: []string{"KV"}, D1: []string{"DB"}, Dirs: []FnDir{{Bind: "FILES"}}, Crons: []string{"*/5 * * * *"},
		Vars: []FnVar{{Name: "HI", Value: "引號\" \\ \n換行"}}}
	js, err := compileFn(`export default {
  async fetch(r: Request, env: any) {
    await env.KV.put('k', 'v'); await env.DB.exec('create table if not exists t(a)'); await env.DB.prepare('insert into t values(?)').bind('中').run();
    await env.FILES.put('d/中.txt', 'body', { customMetadata: { x: 'é' }, httpMetadata: { contentType: 'text/x' } });
    const o = await env.FILES.get('d/中.txt', { range: { offset: 1, length: 2 } }), l = await env.FILES.list({ prefix: 'd/' });
    return Response.json({ hi: env.HI, kv: await env.KV.get('k'), db: await env.DB.prepare('select a from t').first('a'), f: await o.text(), size: o.size, l: l.objects.map((x: any) => x.key), cf: r.cf?.colo, url: r.url });
  },
  async scheduled(e: any) { console.log('cron', e.cron); },
  async queue(b: any, env: any) { console.log('got', b.messages[0].body.object.key); if (b.messages[0].body.object.key === 'bad') throw new Error('bad file'); },
}`, true)
	if err != nil {
		t.Fatal(err)
	}
	conf := strings.NewReplacer(`"/data/`, `"`+dir+`/data/`, "unix:/store.sock", "unix:"+dir+"/store.sock").Replace(f.config())
	files := map[string]string{"config.capnp": conf, "index.js": js}
	for _, n := range []string{"admin.js", "log.js"} {
		b, _ := fnFS.ReadFile("fn/" + n)
		files[n] = string(b)
	}
	for n, s := range files {
		os.WriteFile(dir+"/"+n, []byte(s), 0o644)
	}
	ul, err := net.Listen("unix", dir+"/store.sock")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ul, storeHandler(storeConf{ID: "x", Binds: []storeBind{{Bind: "FILES", Dir: dir + "/files", RW: true}}}))
	var out bytes.Buffer
	c := exec.Command(bin, "serve", "--experimental", "-s", "http=unix:"+dir+"/http.sock", "-s", "admin=unix:"+dir+"/admin.sock", dir+"/config.capnp", "config")
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	ask := func(sock, p, body string) string {
		h := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", dir+"/"+sock+".sock")
		}}}
		m := "GET"
		if body != "" {
			m = "POST"
		}
		r, _ := http.NewRequest(m, "http://nas:5600"+p, strings.NewReader(body))
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set(fnCfHeader, fnCf)
		a, err := h.Do(r)
		if err != nil {
			return err.Error()
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		return string(b)
	}
	for range 100 {
		if ask("admin", "/ping", "") == `{"ok":true}` {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	has := func(what, got string, want ...string) {
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q not in %s", what, w, got)
			}
		}
	}
	has("fetch", ask("http", "/a", ""), `"hi":"引號\" \\ \n換行"`, `"kv":"v"`, `"db":"中"`, `"f":"od"`, `"size":4`, `"l":["d/中.txt"]`, `"cf":"NAS"`, `"url":"https://nas:5600/a"`)
	has("next", ask("admin", "/next", "{}"), `"main":`)
	has("cron", ask("admin", "/cron", `{"cron":"x"}`), `"outcome":"ok"`)
	const msg = `{"queue":"files","messages":[{"id":"1","timestamp":1,"attempts":1,"body":{"object":{"key":"NAME"}}}]}`
	has("queue", ask("admin", "/queue", strings.Replace(msg, "NAME", "good", 1)), `"outcome":"ok"`)
	has("queue that fails", ask("admin", "/queue", strings.Replace(msg, "NAME", "bad", 1)), `"outcome":"exception"`)
	has("sql", ask("admin", "/d1", `{"db":"DB","sql":"select a, 1 as b from t"}`), `"columns":["a","b"]`, `[["中",1]]`)
	has("export", ask("admin", "/d1", `{"db":"DB","export":true}`), "CREATE TABLE t(a)", "INSERT INTO")
	has("many", ask("admin", "/d1", `{"db":"DB","sql":"PRAGMA defer_foreign_keys=TRUE;\ncreate table u(a);\ninsert into u values('x;y');\n-- end\n"}`), `"more":0`)
	has("many", ask("admin", "/d1", `{"db":"DB","sql":"insert into u values(2); insert into nowhere values(1);"}`), "error")
	has("all or nothing", ask("admin", "/d1", `{"db":"DB","sql":"select * from u"}`), `[["x;y"]]`)
	has("sql error", ask("admin", "/d1", `{"db":"DB","sql":"select nothing"}`), "error")
	has("kv list", ask("admin", "/kv", `{"ns":"KV","op":"list"}`), `"name":"k"`)
	has("kv get", ask("admin", "/kv", `{"ns":"KV","op":"get","key":"k"}`), `"value":"v"`)
	c.Process.Signal(os.Interrupt)
	<-done
	has("log", out.String(), "cron x", "got good", "✗ Error: bad file", "» GET /a 200")
	t.Log(out.String())
}
