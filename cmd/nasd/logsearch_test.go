package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// What each call in the program can write, with 某名 for what is only known
// when it runs.
func texts(x ast.Expr) []string {
	switch x := x.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(x.Value); err == nil {
			return []string{s}
		}
	case *ast.ParenExpr:
		return texts(x.X)
	case *ast.BinaryExpr:
		out := []string{}
		for _, a := range texts(x.X) {
			for _, b := range texts(x.Y) {
				out = append(out, a+b)
			}
		}
		return out
	case *ast.IndexExpr:
		if m, ok := x.X.(*ast.CompositeLit); ok {
			out := []string{}
			for _, e := range m.Elts {
				out = append(out, texts(e.(*ast.KeyValueExpr).Value)...)
			}
			return out
		}
	case *ast.CallExpr:
		if f, ok := x.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "Sprintf" {
			t := texts(x.Args[0])[0]
			for _, v := range []string{"%s", "%v", "%d", "%.0f"} {
				t = strings.ReplaceAll(t, v, "某名")
			}
			return []string{strings.ReplaceAll(t, "%%", "%")}
		}
	}
	return []string{"某名"}
}

// Whoever writes a new event has to make sure that it lands somewhere.
func TestEveryEventHasCategory(t *testing.T) {
	set := token.NewFileSet()
	ps, err := parser.ParseDir(set, ".", func(i fs.FileInfo) bool { return !strings.HasSuffix(i.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range ps["main"].Files {
		ast.Inspect(f, func(x ast.Node) bool {
			c, ok := x.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, _ := c.Fun.(*ast.Ident)
			if name == nil {
				return true
			}
			at := set.Position(c.Pos())
			switch name.Name {
			case "audit", "event":
				for _, s := range texts(c.Args[1]) {
					n++
					switch {
					case strings.HasSuffix(at.Filename, "run.go"), strings.HasSuffix(at.Filename, "pcrefuse.go"), s == "開始某名": // the title of a job, and what TestCategories has
					case textCat(s) == "":
						t.Errorf("%s: no category for %q. Add it to logcat.go or use eventIn", at, s)
					}
				}
			case "startJob", "startOnce":
				for _, s := range texts(c.Args[0]) {
					if s != "某名" && s != "某名 某名" { // change.go, docker.go and storage.go; see TestCategories
						n++
						if textCat(s+"完成") == "" || textCat("開始"+s) == "" {
							t.Errorf("%s: no category for the job %q", at, s)
						}
					}
				}
			case "alert":
				k := texts(c.Args[0])[0]
				if n++; startCat(alertCats, k) == "" && !strings.HasSuffix(at.Filename, "fnloop.go") && !strings.HasSuffix(at.Filename, "pcs.go") {
					t.Errorf("%s: no category for the condition %q", at, k)
				}
			}
			return true
		})
	}
	if n < 250 {
		t.Fatal("only", n, "found")
	}
}

func TestCategories(t *testing.T) {
	for _, x := range []struct{ msg, cat, user, ip string }{
		{"amy 從 192.0.2.7 登入", "security", "amy", "192.0.2.7"},
		{"amy 從 fe80::1%eth0 登入", "security", "amy", "fe80::1%eth0"},
		{"帳號 amy 多次驗證密碼失敗，已封鎖 30 分鐘", "security", "", ""},
		{"192.0.2.9 多次登入失敗，已封鎖 30 分鐘", "security", "", ""},
		{"192.0.2.9 登入 SSH失敗 5 次，已自動封鎖", "security", "", ""},
		{"疑似勒索軟體：「更新」有 20 個檔案變成亂碼。已建立受保護的快照，並停止清除舊快照", "security", "", ""},
		{"amy（192.0.2.7）變更防火牆", "security", "amy", "192.0.2.7"},
		{"a.lee（2001:db8::5）刪除共享資料夾 更新", "share", "a.lee", "2001:db8::5"},
		{"amy（192.0.2.7）分享 備份/DDNS 虛擬機.txt", "share", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）變更 volume1 的硬碟：replace", "storage", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）開始檢查資料 volume1", "storage", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）開始升級 Ubuntu 大版本", "update", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）為 bob 建立 S3 金鑰", "share", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）虛擬機「備份「二」」：start", "app", "amy", "192.0.2.7"},
		{"amy（192.0.2.7）重新開機", "system", "amy", "192.0.2.7"},
		{"amy 下載了診斷報告", "system", "amy", ""},
		{"amy 鎖定了 root", "security", "amy", ""},
		{"amy 把 NAS 主程式改回上一版 0.7.8", "update", "amy", ""},
		{"volume1 已降級，有硬碟故障或遺失，請盡快更換", "storage", "", ""},
		{"volume1 已恢復正常", "storage", "", ""},
		{"Tailscale 已恢復正常", "net", "", ""},
		{"硬碟 sda（S1234）有故障風險，請備份並盡快更換：重新配置的磁區", "storage", "", ""},
		{"電腦「更新機」備份失敗：連線中斷", "backup", "", ""},
		{"192.0.2.9 在 10 分鐘內用了 30 組不同的錯誤備份金鑰，可能有人在猜", "backup", "", ""},
		{"備份電腦「a」的代碼現在由另一台電腦（b，192.0.2.8）使用", "backup", "", ""},
		{"升級成 RAID 1 volume1完成", "storage", "", ""},
		{"更換硬碟 volume1失敗：壞了", "storage", "", ""},
		{"更新 jellyfin完成", "update", "", ""},
		{"重新啟動 jellyfin完成", "app", "", ""},
		{"虛擬機「快照」的快照沒有建立：空間不足", "app", "", ""},
		{"以後才有的句子", "system", "", ""},
	} {
		e := Event{Msg: x.msg}
		e.fill()
		if e.Cat != x.cat || e.User != x.user || e.IP != x.ip {
			t.Errorf("%s: got %s %q %q", x.msg, e.Cat, e.User, e.IP)
		}
	}
	for _, w := range []string{"old", "gone", "wrong", "hook", "unknown"} {
		if m := (&badKey{Why: w, Name: "更新", IP: "192.0.2.1"}).message(); textCat(m) != "backup" {
			t.Error(m)
		}
	}
	for _, c := range logCats {
		if c != catSystem && textCat("") != "" {
			t.Error(c)
		}
	}
}

func evDir(t *testing.T) {
	old := stateDir
	stateDir = t.TempDir()
	reset := func() { evCache.Lock(); evCache.items, evCache.parts = nil, [2]evPart{}; evCache.Unlock() }
	reset()
	t.Cleanup(func() { stateDir = old; reset() })
}

func find(t *testing.T, s string) logFound {
	t.Helper()
	v, err := url.ParseQuery(s)
	if err != nil {
		t.Fatal(err)
	}
	q, err := readLogQuery(v)
	if err != nil {
		t.Fatal(err)
	}
	return searchEvents(q)
}

func TestSearchEvents(t *testing.T) {
	evDir(t)
	if f := find(t, ""); f.Total != 0 || f.All != 0 || f.Items == nil {
		t.Fatal(f)
	}
	// Two lines of an older version, one of a newer one and one that is broken.
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	os.WriteFile(eventFile()+".1", []byte(`{"t":"2026-12-01T08:00:00Z","level":"info","msg":"amy（192.0.2.7）刪除共享資料夾 照片"}`+"\n"), 0o600)
	os.WriteFile(eventFile(), []byte(`{"t":"2026-12-02T08:00:00Z","level":"error","msg":"volume1 已降級，有硬碟故障"}`+"\nbroken\n"+
		`{"t":"2026-12-03T08:00:00Z","level":"info","msg":"以後","cat":"news","x":{"y":1}}`+"\n"), 0o600)
	event("warn", "192.0.2.9 登入 SSH失敗 5 次，已自動封鎖")
	eventIn(catShare, "error", "exit status 1")
	logEvent(Event{Level: "info", Msg: "bob（192.0.2.8）儲存排程 Photos", User: "bob", IP: "192.0.2.8"})
	msgs := func(f logFound) string {
		s := []string{}
		for _, e := range f.Items {
			s = append(s, strings.Fields(e.Msg)[0])
		}
		return strings.Join(s, "|")
	}
	for _, x := range []struct {
		q     string
		total int
		first string
	}{
		{"", 6, "bob（192.0.2.8）儲存排程"},
		{"q=照片", 1, "amy（192.0.2.7）刪除共享資料夾"},
		{"q=PHOTOS+bob", 1, "bob（192.0.2.8）儲存排程"},
		{"q=192.0.2", 3, "bob（192.0.2.8）儲存排程"},
		{"q=photos+amy", 0, ""},
		{"q=%5B.*", 0, ""},
		{"level=error", 2, "exit"},
		{"level=bad", 3, "exit"},
		{"level=info&ops=1", 2, "bob（192.0.2.8）儲存排程"},
		{"cat=storage", 1, "volume1"},
		{"cat=system", 1, "以後"},
		{"ops=1&user=amy", 1, "amy（192.0.2.7）刪除共享資料夾"},
		{fmt.Sprintf("from=%d&to=%d", t0.Unix(), t0.Add(24*time.Hour).Unix()), 1, "amy（192.0.2.7）刪除共享資料夾"},
		{fmt.Sprintf("from=%d&to=%d", t0.Add(24*time.Hour).Unix(), t0.Add(72*time.Hour).Unix()), 2, "以後"},
	} {
		if f := find(t, x.q); f.Total != x.total || !strings.HasPrefix(msgs(f), x.first) {
			t.Errorf("%s: %d %s", x.q, f.Total, msgs(f))
		}
	}
	f := find(t, "cat=share")
	if want := map[string]int{"share": 2, "storage": 1, "system": 1, "security": 1, "backup": 1}; f.Total != 2 || f.All != 6 || !reflect.DeepEqual(f.Cats, want) {
		t.Error(f)
	}
	if f := find(t, "ops=1&q=amy"); !reflect.DeepEqual(f.Users, []string{"amy", "bob"}) || f.All != 2 {
		t.Error(f)
	}
	// The program before 0.7.10 reads the file that this one wrote.
	b, _ := os.ReadFile(eventFile())
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			T     time.Time `json:"t"`
			Level string    `json:"level"`
			Msg   string    `json:"msg"`
		}
		if json.Unmarshal([]byte(l), &e) == nil && e.Msg != "" && !e.T.IsZero() {
			n++
		}
	}
	if n != 5 || !strings.Contains(string(b), `"msg":"以後","cat":"news"`) {
		t.Error(n, string(b))
	}
	for _, bad := range []string{"from=x", "from=20&to=10", "level=x", "cat=x", "q=" + strings.Repeat("a", 501), "q=" + strings.Repeat("a+", 21)} {
		v, _ := url.ParseQuery(bad)
		if _, err := readLogQuery(v); err == nil {
			t.Error(bad)
		}
	}
}

func TestEventPages(t *testing.T) {
	evDir(t)
	for i := range 25 {
		event("info", fmt.Sprint("更新 ", i))
	}
	seen, before := []string{}, ""
	for {
		f := find(t, "limit=10&before="+before)
		if f.Total < 25 {
			t.Fatal(f.Total)
		}
		for _, e := range f.Items {
			seen = append(seen, e.Msg)
		}
		if !f.More {
			break
		}
		before = f.Items[len(f.Items)-1].ID
		event("info", "更新 later") // new ones do not move the pages
		if len(seen) == 20 {
			os.Rename(eventFile(), eventFile()+".1") // and neither does a new file
		}
	}
	if len(seen) != 25 || seen[0] != "更新 24" || seen[24] != "更新 0" {
		t.Fatal(len(seen), seen)
	}
	// The place where the page ended is no longer kept.
	os.Remove(eventFile() + ".1")
	event("info", "更新 new")
	if f := find(t, "before="+before); len(f.Items) != 0 || f.More {
		t.Error(f)
	}
	// A line that another process has not finished yet.
	h, _ := os.OpenFile(eventFile(), os.O_APPEND|os.O_WRONLY, 0)
	l := `{"t":"2026-12-03T08:00:00Z","level":"info","msg":"一半"}` + "\n"
	h.WriteString(l[:30])
	n := find(t, "").Total
	h.WriteString(l[30:])
	h.Close()
	if m := find(t, "").Total; m != n+1 {
		t.Error(n, m)
	}
}

// Both files full, and most of it without a category.
func TestSearchManyEvents(t *testing.T) {
	evDir(t)
	kinds := []string{"amy（192.0.2.7）修改共享資料夾 照片%d", "已更新 libssl%d 到 3.0", "volume1 檢查完成：沒有問題 %d", "電腦「筆電%d」備份完成", "amy 從 192.0.2.7 登入 %d", "沒有人認得的句子 %d"}
	n := 0
	for _, p := range []string{".1", ""} {
		var b strings.Builder
		for ; b.Len() < eventMax; n++ {
			j, _ := json.Marshal(map[string]any{"t": time.Unix(1790000000+int64(n), 0), "level": "info", "msg": fmt.Sprintf(kinds[n%len(kinds)], n)})
			b.Write(append(j, '\n'))
		}
		os.WriteFile(eventFile()+p, []byte(b.String()), 0o600)
	}
	t0 := time.Now()
	f := find(t, "")
	first := time.Since(t0)
	if f.All != n || !f.More {
		t.Fatal(f.All, n)
	}
	t0 = time.Now()
	for range 20 {
		f = find(t, "q=照片+192.0&cat=share")
	}
	each := time.Since(t0) / 20
	t.Logf("%d events: first %v, then %v", n, first, each)
	if f.Total == 0 || first > 10*time.Second || each > time.Second {
		t.Error(first, each, f.Total)
	}
}

func TestLogRights(t *testing.T) {
	s := &State{Users: []User{{Name: "boss", Admin: true}, {Name: "mon"}, {Name: "bob"}}}
	for _, p := range []string{"/api/logs", "/api/journal", "/api/events"} {
		if a := areasOf("GET", p); p == "/api/journal" && a != nil || p != "/api/journal" && !reflect.DeepEqual(a, []string{"monitor"}) {
			t.Error(p, a)
		}
		if s.allowed(&s.Users[2], "GET", p) || !s.allowed(&s.Users[0], "GET", p) {
			t.Error(p)
		}
	}
	w := httptest.NewRecorder()
	routes().ServeHTTP(w, httptest.NewRequest("GET", "/api/logs?q=x", nil))
	if w.Code != 401 {
		t.Error(w.Code)
	}
}

func TestJournalArgs(t *testing.T) {
	v := url.Values{"q": {`Fail --output=x $(reboot) a.b\E`}, "level": {"bad"}, "from": {"100"}, "to": {"200"}}
	q, err := readLogQuery(v)
	if err != nil {
		t.Fatal(err)
	}
	a := journalArgs("ssh", q, 0)
	if got := strings.Join(a[6:], " "); got != `-u ssh -p 0..4 --since=@100 --until=@200 --case-sensitive=no --grep=\$\(reboot\)` && got != `-u ssh -p 0..4 --since=@100 --until=@200 --case-sensitive=no --grep=\-\-output\=x` {
		t.Error(got)
	}
	if a := journalArgs("kernel", logQuery{to: time.Unix(200, 0)}, 150000042); strings.Join(a[6:], " ") != "_TRANSPORT=kernel --until=@150.000042" {
		t.Error(a)
	}
	if w := grepWord([]string{"é", "ab"}); w != "ab" {
		t.Error(w)
	}
	if s := journalTrouble("Journal file /var/log/journal/x/system.journal is truncated, ignoring file.\nNo journal files were found.\n"); s != "" {
		t.Error(s)
	}
	if s := journalTrouble("Failed to add filter for units\n"); s == "" {
		t.Error("must be told")
	}
	if _, err := searchJournal(t.Context(), "-u", "", q); err == nil {
		t.Error("unit")
	}
	if _, err := searchJournal(t.Context(), "ssh", "1;2", q); err == nil {
		t.Error("next")
	}
}

// A journal without an end: the search stops in time, says so, and leaves no
// program behind.
func TestSearchJournalStops(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(d+"/journalctl", []byte(`#!/bin/bash
[[ $* == *--grep=* ]] || { for i in {1..30}; do echo '{"__REALTIME_TIMESTAMP":"'$((100-i/4))'","MESSAGE":"line '$i'"}'; done; exit; }
echo '{"__REALTIME_TIMESTAMP":"7","MESSAGE":"needle"}'; echo $$ > `+d+`/pid; while :; do echo '{"__REALTIME_TIMESTAMP":"6","MESSAGE":"hay"}'; sleep 0.05; done
`), 0o755)
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	defer func(o time.Duration) { sysTimeout = o }(sysTimeout)
	sysTimeout = time.Second
	t0 := time.Now()
	f, err := searchJournal(t.Context(), "", "", logQuery{words: []string{"needle"}, limit: 5})
	if err != nil || !f.Slow || len(f.Items) != 1 || f.Next == "" || time.Since(t0) > 4*time.Second {
		t.Error(f, err, time.Since(t0))
	}
	pid, _ := os.ReadFile(d + "/pid")
	if _, err := os.Stat("/proc/" + strings.TrimSpace(string(pid))); err == nil {
		t.Error("still running")
	}
	sysTimeout = 10 * time.Second
	if f, err := searchJournal(t.Context(), "", "", logQuery{limit: 10}); err != nil || f.Slow || !f.More || len(f.Items) != 10 || f.Next != "98.3" {
		t.Error(f, err)
	}
	// The next page asks for the same time again and leaves out what was shown.
	if f, err := searchJournal(t.Context(), "", "98.3", logQuery{limit: 5}); err != nil || f.Items[0].Msg == "line 8" {
		t.Error(f, err)
	}
}

func TestReadSysLine(t *testing.T) {
	for in, want := range map[string]sysLine{
		`{"__REALTIME_TIMESTAMP":"5","PRIORITY":"3","SYSLOG_IDENTIFIER":"sshd","MESSAGE":"bad"}`:                                {5, "error", "sshd", "bad"},
		`{"__REALTIME_TIMESTAMP":"5","PRIORITY":"4","SYSLOG_IDENTIFIER":"x","MESSAGE":[27,91,51,49,109,104,105,255,27,91,109]}`: {5, "warn", "x", "hi�"},
		`{"__REALTIME_TIMESTAMP":"5","PRIORITY":"6","SYSLOG_IDENTIFIER":"nasd","MESSAGE":"warn: 停電了"}`:                          {5, "warn", "nasd", "停電了"},
		`{"__REALTIME_TIMESTAMP":"5","SYSLOG_IDENTIFIER":["a","b"],"MESSAGE":null}`:                                             {5, "info", "a", "（這一筆太長，沒有顯示）"},
	} {
		if l, ok := readSysLine([]byte(in), ""); !ok || l != want {
			t.Errorf("%s: %+v", in, l)
		}
	}
	if _, ok := readSysLine([]byte(`{"MESSAGE":""}`), ""); ok {
		t.Error("empty")
	}
}
