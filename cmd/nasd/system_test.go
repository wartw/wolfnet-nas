package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSysConf(t *testing.T) {
	for _, x := range []struct {
		c  SysConf
		ok bool
	}{
		{SysConf{}, true},
		{SysConf{Proxy: "http://u:p@10.0.0.1:3128", NoProxy: "nas.local, 10.1.0.0/16"}, true},
		{SysConf{Proxy: "http://10.0.0.1"}, false},
		{SysConf{Proxy: "http://a\"b:3128"}, false},
		{SysConf{Mirror: "https://mirror.example.org/ubuntu/"}, true},
		{SysConf{Mirror: "ftp://x/"}, false},
		{SysConf{Docker: []string{"https://docker.example.org"}}, true},
		{SysConf{Docker: []string{"docker.example.org"}}, false},
		{SysConf{Sleep: 7}, false},
		{SysConf{Power: []PowerRule{{Act: "off", Days: []int{1}, Hour: 23, Min: 30}}}, true},
		{SysConf{Power: []PowerRule{{Act: "off", Hour: 23, Min: 30}}}, false},
		{SysConf{Power: []PowerRule{{Act: "on", Date: "2028-02-29", Hour: 7}}}, true},
		{SysConf{Power: []PowerRule{{Act: "on", Date: "2027-02-29", Hour: 7}}}, false},
		{SysConf{Power: []PowerRule{{Act: "on", Date: "2027-1-5", Hour: 7}}}, false},
		{SysConf{Power: []PowerRule{{Act: "on", Date: "2027-01-05", Hour: 24}}}, false},
		{SysConf{Power: []PowerRule{{Act: "stop", Date: "2027-01-05"}}}, false},
		{SysConf{Hosts: []HostLine{{"10.0.0.5", "db  db.lan"}}}, true},
		{SysConf{Hosts: []HostLine{{"10.0.0.5", "db\n1.1.1.1 x;"}}}, false},
		{SysConf{Syslog: "tls://log.example.org:6514"}, true},
		{SysConf{Syslog: "log.example.org"}, false},
	} {
		if err := x.c.check(); (err == nil) != x.ok {
			t.Error(x.c, err)
		}
	}
}

func TestSystemFiles(t *testing.T) {
	a := hostsFile("127.0.0.1 localhost", []HostLine{{"10.0.0.5", "db"}})
	if a != "127.0.0.1 localhost\n# nas begin\n10.0.0.5\tdb\n# nas end\n" || hostsFile(a, nil) != "127.0.0.1 localhost\n" || hostsFile(a, []HostLine{{"10.0.0.5", "db"}}) != a {
		t.Errorf("%q", a)
	}
	s := sourcesFile("https://m.example.org/ubuntu", "noble")
	if !strings.Contains(s, "URIs: https://m.example.org/ubuntu/\nSuites: noble noble-updates\n") || !strings.Contains(s, "URIs: http://security.ubuntu.com/ubuntu/\nSuites: noble-security\n") {
		t.Error(s)
	}
	for m, c := range map[int]int{0: 0, 10: 120, 20: 240, 30: 241, 60: 242, 300: 250} {
		if standbyCode(m) != c {
			t.Error(m, standbyCode(m))
		}
	}
	l := syslogLine([]byte(`{"MESSAGE":"a\nb","PRIORITY":"3","SYSLOG_IDENTIFIER":"my app","_PID":"7","__REALTIME_TIMESTAMP":"1000000"}`), "nas")
	if l != "<27>1 1970-01-01T00:00:01.000Z nas my_app 7 - - a b" {
		t.Error(l)
	}
}

// A restart is planned like a shutdown, and one does not answer for the other.
func TestNextReboot(t *testing.T) {
	l := []PowerRule{{Act: "off", Days: []int{1}, Hour: 1}, {Act: "reboot", Days: []int{0, 1, 2, 3, 4, 5, 6}, Hour: 23, Min: 30}}
	now := time.Date(2027, 1, 1, 23, 30, 0, 0, time.UTC) // a Friday
	if g := nextPower(l, "reboot", now.Add(-time.Minute)); !g.Equal(now) {
		t.Fatal(g)
	}
	if g := nextPower(l, "off", now); g.Weekday() != time.Monday || g.Hour() != 1 {
		t.Fatal(g)
	}
}

func TestNextPower(t *testing.T) {
	now := time.Date(2027, 1, 6, 22, 0, 0, 0, time.UTC) // Wednesday
	l := []PowerRule{{Act: "off", Days: []int{3, 4}, Hour: 21}, {Act: "off", Days: []int{0}, Hour: 1}, {Act: "on", Days: []int{3}, Hour: 22}}
	if x := nextPower(l, "off", now); !x.Equal(time.Date(2027, 1, 7, 21, 0, 0, 0, time.UTC)) {
		t.Error(x)
	}
	if x := nextPower(l, "on", now); !x.Equal(time.Date(2027, 1, 13, 22, 0, 0, 0, time.UTC)) {
		t.Error(x)
	}
	if !nextPower(nil, "on", now).IsZero() {
		t.Error("nothing planned")
	}
}

func TestProxy(t *testing.T) {
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		t.Setenv(k, "")
	}
	setProxy(SysConf{Proxy: "http://10.0.0.1:3128", NoProxy: "example.net"})
	defer setProxy(SysConf{})
	f := http.DefaultTransport.(*http.Transport).Proxy
	for u, want := range map[string]bool{"https://github.com/": true, "http://192.168.1.5/": false, "https://example.net/": false} {
		r, _ := http.NewRequest("GET", u, nil)
		if p, _ := f(r); (p != nil) != want {
			t.Error(u, p)
		}
	}
}

func TestRoutesAndWake(t *testing.T) {
	c := NetConf{Ifs: []NetIf{{Name: "eno1", Kind: "port", Mode: "static", Addr: "192.168.1.10/24", Mode6: "off", WOL: true, Routes: []Route{{"10.8.0.0/16", "192.168.1.2"}}}}}
	if err := c.check([]string{"eno1"}); err != nil {
		t.Fatal(err)
	}
	p := c.plan()
	if !strings.Contains(p, `"wakeonlan": true`) || !strings.Contains(p, `"to": "10.8.0.0/16"`) {
		t.Error(p)
	}
	c.Ifs[0].Routes[0].To = "10.8.0.1/16"
	if c.check([]string{"eno1"}) == nil {
		t.Error("not a network")
	}
}
