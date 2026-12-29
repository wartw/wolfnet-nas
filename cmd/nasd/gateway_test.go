package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGatewayCheck(t *testing.T) {
	fw := func(p string, a, b int) Forward {
		return Forward{ID: p, Name: "x" + p, Proto: p, From: a, To: b, Host: "10.0.0.2", Port: 80}
	}
	bad := map[string]Gateway{
		"host twice":     {Rules: []ProxyRule{{Host: "a.example.com", Scheme: "http", To: "10.0.0.1", Port: 80}, {Host: "A.example.com", Scheme: "http", To: "10.0.0.1", Port: 80}}},
		"ip as name":     {Rules: []ProxyRule{{Host: "10.0.0.1", Scheme: "http", To: "10.0.0.1", Port: 80}}},
		"overlap":        {Forwards: []Forward{fw("tcp", 40000, 40010), fw("both", 40010, 40011)}},
		"too many":       {Forwards: []Forward{fw("tcp", 10000, 12000)}},
		"proxy header":   {Rules: []ProxyRule{{Host: "a.b", Scheme: "http", To: "x", Port: 1, Headers: []ProxyHeader{{"x-nas-gate", "1"}}}}},
		"header newline": {Rules: []ProxyRule{{Host: "a.b", Scheme: "http", To: "x", Port: 1, Headers: []ProxyHeader{{"A", "1\r\nB: 2"}}}}},
		"container name": {Forwards: []Forward{{Name: "x", Proto: "tcp", From: 41000, Host: "container:--format", Port: 1}}},
		"allow":          {Forwards: []Forward{{Name: "x", Proto: "tcp", From: 41000, Host: "a", Port: 1, Allow: []string{"10.0.0.0/33"}}}},
	}
	for n, g := range bad {
		if g.HTTPS = 44300; g.check(Gateway{}) == nil {
			t.Error(n, "was accepted")
		}
	}
	g := Gateway{HTTPS: 44300, Rules: []ProxyRule{{Host: "NAS.example.com", Self: true}}, Forwards: []Forward{fw("tcp", 40000, 40010), fw("udp", 40010, 0)}}
	if err := g.check(Gateway{}); err != nil {
		t.Fatal(err)
	}
	if r := g.Rules[0]; r.Host != "nas.example.com" || r.Port != 5001 || r.Scheme != "https" {
		t.Error(r)
	}
	if len(g.ports()) != 13 {
		t.Error(g.ports())
	}
}

func TestProxyRules(t *testing.T) {
	var got *http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r; io.WriteString(w, "hi") }))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	mk := func(host string, f func(*ProxyRule)) gateRule {
		r := ProxyRule{Host: host, Scheme: "http", To: u.Hostname(), Port: port}
		f(&r)
		return gateRule{r, prefixes(r.Allow), r.handler(gateConf{Secret: "s3"})}
	}
	g := &gate{}
	s := &gateState{conf: gateConf{HTTPS: 8443}, rules: []gateRule{
		mk("*.example.com", func(r *ProxyRule) { r.Plain = true }),
		mk("self.example.com", func(r *ProxyRule) { r.Self, r.Plain = true, true }),
		mk("tls.example.com", func(*ProxyRule) {}),
		mk("lan.example.com", func(r *ProxyRule) { r.Allow, r.Plain = []string{"10.0.0.0/8"}, true }),
		mk("dead.example.com", func(r *ProxyRule) { r.Port, r.Plain = 1, true }),
	}}
	g.st.Store(s)
	ask := func(host string) *httptest.ResponseRecorder {
		got = nil
		r := httptest.NewRequest("GET", "http://"+host+"/a?b=1", nil)
		r.RemoteAddr = "192.0.2.7:999"
		r.Header.Set(gateHeader, "forged")
		r.Header.Set("X-Forwarded-For", "6.6.6.6")
		r.Header.Set("X-Real-Ip", "6.6.6.6")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	if w := ask("app.example.com"); w.Code != 200 || got.Host != "app.example.com" || got.Header.Get("X-Forwarded-For") != "192.0.2.7" || got.Header.Get("X-Real-Ip") != "192.0.2.7" || got.Header.Get(gateHeader) != "" {
		t.Error(w.Code, got)
	}
	if ask("self.example.com"); got.Header.Get(gateHeader) != "s3" {
		t.Error("no proof for the own page")
	}
	if w := ask("tls.example.com"); w.Code != 308 || w.Header().Get("Location") != "https://tls.example.com:8443/a?b=1" {
		t.Error(w.Code, w.Header())
	}
	for h, c := range map[string]int{"lan.example.com": 403, "a.b.example.com": 404, "example.com": 404, "other.org": 404, "dead.example.com": 502} {
		if w := ask(h); w.Code != c || got != nil {
			t.Error(h, w.Code)
		}
	}
}

func TestForwards(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { b, _ := io.ReadAll(c); c.Write([]byte("got " + string(b))); c.Close() }()
		}
	}()
	ul, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer ul.Close()
	go func() {
		b := make([]byte, 2000)
		for {
			n, a, err := ul.ReadFrom(b)
			if err != nil {
				return
			}
			ul.WriteTo(append([]byte("got "), b[:n]...), a)
		}
	}()
	f, _ := net.Listen("tcp", "127.0.0.1:0")
	port := f.Addr().(*net.TCPAddr).Port
	f.Close()
	g := &gate{open: map[string]io.Closer{}, errs: map[string]string{}}
	s := &gateState{tcp: map[int]gateFwd{port: {Forward: Forward{From: port, Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Tell: true}}},
		udp: map[int]gateFwd{port: {Forward: Forward{From: port, Host: "127.0.0.1", Port: ul.LocalAddr().(*net.UDPAddr).Port}}}}
	g.st.Store(s)
	g.listen(s)
	if len(g.errs) > 0 {
		t.Fatal(g.errs)
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("abc"))
	c.(*net.TCPConn).CloseWrite()
	b, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(b), "got PROXY TCP4 127.0.0.1 127.0.0.1 ") || !strings.HasSuffix(string(b), "\r\nabc") {
		t.Errorf("%q", b)
	}
	for _, a := range []string{"127.0.0.1", "127.0.0.9", "[::1]"} { // the answer has to come from the same address
		u, err := net.Dial("udp", a+":"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		u.SetDeadline(time.Now().Add(3 * time.Second))
		u.Write([]byte("x"))
		x := make([]byte, 100)
		if n, err := u.Read(x); err != nil || string(x[:n]) != "got x" {
			if a == "[::1]" && strings.Contains(err.Error(), "refused") {
				continue
			}
			t.Error(a, err, string(x[:n]))
		}
	}
	g.listen(&gateState{})
	if _, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		t.Error("port stayed open")
	}
}

func TestFirewall(t *testing.T) {
	s := State{Apps: []App{{ID: "blog", Port: 8080}}}
	f := Firewall{On: true, Deny: true, Rules: []FwRule{
		{Name: "bad", Src: []string{"10.0.0.66"}},
		{Name: "lan", Allow: true, Src: []string{"10.0.0.0/8", "fd00::/8"}, Services: []string{"web", "smb"}},
		{Name: "tw", Allow: true, Countries: []string{"TW"}, Services: []string{"app-blog"}, Proto: "both", Ports: "7000-7010, 7005-7020"},
		{Name: "off", Off: true, Allow: true},
	}}
	if err := f.check(s); err != nil {
		t.Fatal(err)
	}
	geo := []geoRange{{netip.MustParseAddr("1.160.0.0"), netip.MustParseAddr("1.175.255.255"), "TW"}, {netip.MustParseAddr("2001:b000::"), netip.MustParseAddr("2001:b7ff:ffff:ffff:ffff:ffff:ffff:ffff"), "TW"}}
	for _, x := range []struct {
		ip   string
		port int
		ok   bool
	}{{"10.0.0.5", 5001, true}, {"10.0.0.66", 5001, false}, {"10.0.0.5", 8080, false}, {"1.170.1.1", 8080, true}, {"1.170.1.1", 7015, true}, {"1.170.1.1", 5001, false}, {"2001:b011::1", 8080, true}, {"8.8.8.8", 8080, false}, {"fd00::5", 445, true}} {
		if f.verdict(s, geo, netip.MustParseAddr(x.ip), "", x.port) != x.ok {
			t.Error(x)
		}
	}
	now := time.Now()
	r := f.nft(s, geo, []Block{{IP: "9.9.9.9"}, {IP: "2001:db8::9", Until: now.Add(time.Hour)}, {IP: "7.7.7.7", Until: now.Add(-time.Hour)}}, now)
	for _, x := range []string{"elements = { 9.9.9.9 }", "2001:db8::9 timeout 3600s", "ip saddr @cTW4 tcp dport { 7000-7020, 8080 } counter accept", "ip saddr { 10.0.0.66/32 } counter drop"} {
		if !strings.Contains(r, x) {
			t.Error("missing", x)
		}
	}
	if strings.Contains(r, "7.7.7.7") {
		t.Error("expired block is still there")
	}
	if p, err := exec.LookPath("nft"); err == nil && os.Getuid() == 0 {
		n := t.TempDir() + "/r"
		os.WriteFile(n, []byte(r), 0o600)
		if out, err := exec.Command(p, "-c", "-f", n).CombinedOutput(); err != nil && !strings.Contains(string(out), "Operation not") {
			t.Error(string(out), r)
		}
	}
	gone := Firewall{Rules: []FwRule{{Name: "x", Allow: true, Services: []string{"app-gone"}}}}
	if gone.check(s) == nil {
		t.Error("a rule without its service would open everything")
	}
}

func TestLoginLines(t *testing.T) {
	for l, ip := range map[string]string{
		"Failed password for invalid user a from b from 192.0.2.9 port 55 ssh2": "192.0.2.9",
		"Failed password for bob from 2001:db8::1 port 51234 ssh2":              "2001:db8::1",
	} {
		if m := reSSHFail.FindStringSubmatch(l); m == nil || m[1] != ip {
			t.Error(l, m)
		}
	}
	if m := reFTPFail.FindStringSubmatch(`Sat Dec 27 10:00:00 2026 [pid 3] [bob] FAIL LOGIN: Client "::ffff:192.0.2.9"`); m == nil || m[1] != "::ffff:192.0.2.9" {
		t.Error(m)
	}
	if m := lastMatch(reFTPFail)(`[pid 3] [FAIL LOGIN: Client "1.1.1.1"] FAIL LOGIN: Client "9.9.9.9"`); m != "9.9.9.9" {
		t.Error(m)
	}
	j := `  {"timestamp": "2026-12-27T10:00:00", "type": "Authentication", "Authentication": {"status": "NT_STATUS_WRONG_PASSWORD", "remoteAddress": "ipv4:192.0.2.9:4455", "clientAccount": "x"}}`
	if m := smbFail(j); m != "192.0.2.9" {
		t.Error(m)
	}
	if m := smbFail(strings.Replace(j, "WRONG_PASSWORD", "NO_SUCH_USER", 1)); m != "" {
		t.Error(m)
	}
}

// The proxy must stop at once, or the machine takes 90 s longer to shut down.
func TestFeedStops(t *testing.T) {
	f := newFeed()
	srv := &http.Server{Handler: http.NotFoundHandler()}
	go srv.Serve(f)
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	end := make(chan error, 1)
	go func() { end <- srv.Shutdown(ctx) }()
	select {
	case err := <-end:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
	a, b := net.Pipe()
	f.feed(a)
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Fatal("a late connection stays open")
	}
}

// The button of the page that shuts everyone out but the user.
func TestOnlyMe(t *testing.T) {
	f := Firewall{On: true, Deny: true, Rules: []FwRule{{Name: "me", Allow: true, Src: []string{"203.0.113.5"}, Proto: "tcp"}, {Off: true, Name: "lan", Allow: true, Src: []string{"192.168.0.0/16"}, Proto: "tcp"}}}
	if err := f.check(State{}); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]bool{"203.0.113.5": true, "203.0.113.6": false, "192.168.1.2": false, "2001:db8::1": false} {
		for _, p := range []int{5001, 445, 22, 8080} {
			if got := f.verdict(State{}, nil, netip.MustParseAddr(ip), "eth0", p); got != want {
				t.Error(ip, p, got)
			}
		}
	}
	s := f.nft(State{}, nil, nil, time.Now())
	if !strings.Contains(s, "ip saddr { 203.0.113.5 } ") && !strings.Contains(s, "ip saddr { 203.0.113.5/32 } ") || strings.Contains(s, "192.168.") {
		t.Error(s)
	}
}
