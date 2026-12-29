package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTailFirewall(t *testing.T) {
	f := Firewall{On: true, Deny: true, Rules: []FwRule{{Name: "me", Allow: true, Src: []string{"192.168.1.20"}, Proto: "tcp"}}}
	off, on := State{Firewall: f}, State{Firewall: f, Tail: TailConf{On: true}}
	line := `iifname "tailscale0" counter accept`
	if x := f.nft(off, nil, nil, time.Now()); strings.Contains(x, "tailscale") {
		t.Error("Tailscale is let in though it is off")
	}
	x := f.nft(on, nil, nil, time.Now())
	if i := strings.Index(x, line); i < 0 || i > strings.Index(x, "\t\tcounter drop") || i < strings.Index(x, "192.168.1.20") {
		t.Errorf("wrong place for Tailscale:\n%s", x)
	}
	ip := netip.MustParseAddr("100.101.102.103")
	if !f.verdict(on, nil, ip, tailIf, 5001) || f.verdict(off, nil, ip, tailIf, 5001) || f.verdict(on, nil, ip, "eth0", 5001) {
		t.Error("only the device of Tailscale may pass")
	}
	f.Rules = append([]FwRule{{Name: "no smb", If: tailIf, Ports: "445", Proto: "tcp"}}, f.Rules...)
	if f.verdict(on, nil, ip, tailIf, 445) || !f.verdict(on, nil, ip, tailIf, 5001) {
		t.Error("a rule must still be able to block Tailscale")
	}
	if !isTail(ip) || !isTail(netip.MustParseAddr("fd7a:115c:a1e0::5")) || isTail(netip.MustParseAddr("192.168.1.1")) || realPort(tailIf) {
		t.Error("addresses of Tailscale")
	}
}

func TestTailConf(t *testing.T) {
	nets := []homeNet{{Net: "192.168.1.0/24"}}
	c := TailConf{Server: " https://hs.example.com/ ", Routes: []string{"192.168.1.0/24", "192.168.1.0/24", "10.1.0.0/16"}}
	if err := c.check(TailConf{Routes: []string{"10.1.0.0/16"}}, nets); err != nil || c.Server != "https://hs.example.com" || !slices.Equal(c.Routes, []string{"10.1.0.0/16", "192.168.1.0/24"}) {
		t.Error(c, err)
	}
	for _, r := range []string{"0.0.0.0/0", "10.1.0.0/16", "192.168.1.5/24", "x", "::/0", "192.168.1.0/24 --ssh"} {
		c := TailConf{Routes: []string{r}}
		if c.check(TailConf{}, nets) == nil {
			t.Error("route taken:", r)
		}
	}
	for _, s := range []string{"http://hs.example.com", "hs.example.com", "https://a@b.c", "https://x/y", "https://x\ny", "https://x?y", "--ssh"} {
		c := TailConf{Server: s}
		if c.check(TailConf{}, nets) == nil {
			t.Error("server taken:", s)
		}
	}
	c = TailConf{Server: "https://controlplane.tailscale.com"}
	if c.check(TailConf{}, nil) != nil || c.Server != "" {
		t.Error("Tailscale's own server is the default")
	}
	hs := TailConf{Server: "https://hs.example.com:8443"}
	for u, want := range map[string]bool{"https://login.tailscale.com/a/12ab": true, "http://login.tailscale.com/a/1": false, "https://login.tailscale.com.evil.example/a": false, "javascript:alert(1)": false, "": false, "https://x@login.tailscale.com/a": false} {
		if (TailConf{}.loginURL(u) != "") != want {
			t.Error(u)
		}
	}
	if hs.loginURL("https://hs.example.com:8443/register/x") == "" || hs.loginURL("https://login.tailscale.com/a/1") != "" {
		t.Error("login page of an own server")
	}
}

func TestTailStatus(t *testing.T) {
	var s tailStatus
	if err := json.Unmarshal([]byte(`{"BackendState":"Running","AuthURL":"","Health":null,"CurrentTailnet":{"Name":"me@example.com"},
	 "Self":{"HostName":"nas","DNSName":"nas.tail1.ts.net.","TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"],"AllowedIPs":["100.64.0.1/32","192.168.1.0/24"],"Online":true,"KeyExpiry":"2027-01-10T00:00:00Z"},
	 "Peer":{"a":{"HostName":"localhost","DNSName":"phone.tail1.ts.net.","OS":"iOS","TailscaleIPs":["100.64.0.2"],"Online":true,"Active":true,"Relay":"hkg"},
	         "b":{"HostName":"pc","DNSName":"","OS":"windows","Online":true,"Active":true,"CurAddr":"198.51.100.7:41641","Relay":"tok"},"c":{"HostName":"a-old","Online":false}}}`), &s); err != nil {
		t.Fatal(err)
	}
	i := tailInfo{TailConf: TailConf{On: true, Joined: true, Routes: []string{"10.0.0.0/24", "192.168.1.0/24"}}}
	i.fill(s)
	if i.State != "up" || !i.Online || i.Name != "nas.tail1.ts.net" || i.Net != "me@example.com" || !slices.Equal(i.Approved, []string{"192.168.1.0/24"}) {
		t.Errorf("%+v", i)
	}
	if d := i.Devices; len(d) != 3 || d[0].Name != "pc" || d[0].Way != "direct" || d[1].Name != "phone" || d[1].Way != "relay" || d[2].Online {
		t.Errorf("%+v", i.Devices)
	}
	at := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	if k, _ := tailWatch(i, at("2026-12-20T00:00:00Z")); k != "" {
		t.Error("too early")
	}
	if k, m := tailWatch(i, at("2026-12-29T00:00:00Z")); k != "expiry" || !strings.Contains(m, "1 月 10 日") {
		t.Error(k, m)
	}
	i.State = "login"
	if k, _ := tailWatch(i, time.Now()); k != "login" {
		t.Error("a lost login must be told")
	}
	if i.Joined = false; true {
		if k, _ := tailWatch(i, time.Now()); k != "" {
			t.Error("the first login is no news")
		}
	}
	u := tailUnitFor(State{Sys: SysConf{Proxy: "http://u:p%20w@proxy:3128"}}, "1.2.3")
	if !strings.Contains(u, `Environment="HTTPS_PROXY=http://u:p%%20w@proxy:3128"`) || !strings.Contains(u, "--no-logs-no-support") {
		t.Error(u)
	}
}

func TestJudgeReach(t *testing.T) {
	a := func(s string) netip.Addr { x, _ := netip.ParseAddr(s); return x }
	lan := []portIP{{"eth0", a("192.168.1.10"), false}}
	for _, x := range []struct {
		own             []portIP
		router, outside string
		hops            []string
		want            string
	}{
		{[]portIP{{"eth0", a("1.0.0.2"), true}}, "", "", nil, "port"},
		{lan, "1.0.0.2", "1.0.0.2", nil, "router"},
		{lan, "1.0.0.2", "", nil, "router"},
		{lan, "1.0.0.2", "1.0.0.3", nil, "unsure"},
		{lan, "100.70.1.2", "1.0.0.2", nil, "shared"},
		{lan, "192.168.0.2", "1.0.0.2", nil, "nested"},
		{lan, "", "1.0.0.2", []string{"192.168.1.1", "100.64.0.1"}, "likely"},
		{lan, "", "1.0.0.2", []string{"192.168.1.1", "1.0.0.9"}, "unsure"},
		{lan, "", "1.0.0.2", nil, "unsure"},
		{lan, "", "", nil, "offline"},
		{lan, "0.0.0.0", "1.0.0.2", []string{"192.168.1.1"}, "none"},
		{lan, "0.0.0.0", "1.0.0.2", []string{"192.168.1.1", "100.64.0.1"}, "likely"},
		{lan, "0.0.0.0", "", []string{"192.168.1.1"}, "unsure"},
		{append(lan, portIP{"eth0", a("2606:4700::1"), true}), "100.70.1.2", "", nil, "shared"},
	} {
		h := []netip.Addr{}
		for _, y := range x.hops {
			h = append(h, a(y))
		}
		if got := judgeReach(x.own, a(x.router), a(x.outside), h); got != x.want {
			t.Errorf("%+v: %s", x, got)
		}
	}
	const table = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth1\t00000000\t0102A8C0\t0003\t0\t0\t200\t00000000\t0\t0\t0\n" + "eth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"eth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" + "docker0\t00000000\t010011AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	if g := parseGateway(table); g != a("192.168.1.1") {
		t.Error(g)
	}
	if parseGateway("").IsValid() {
		t.Error("no route")
	}
}

// A router that speaks UPnP. The address in its answers is of the machine
// that runs the test, so 127.0.0.1 stands for the router.
func TestRouterIP(t *testing.T) {
	lo := netip.MustParseAddr("127.0.0.1")
	evil, ext := false, "100.70.1.2"
	var web *httptest.Server
	web = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/d.xml":
			ctl := "/ctl"
			if evil {
				ctl = "http://192.0.2.9/ctl"
			}
			fmt.Fprintf(w, `<?xml version="1.0" encoding="gb2312"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><deviceList><device><deviceList><device><serviceList><service><serviceType>urn:schemas-upnp-org:service:WANPPPConnection:1</serviceType><controlURL>%s</controlURL></service></serviceList></device></deviceList></device></deviceList></device></root>`, ctl)
		case "/ctl":
			if r.Header.Get("SOAPAction") != `"urn:schemas-upnp-org:service:WANPPPConnection:1#GetExternalIPAddress"` {
				w.WriteHeader(500)
			}
			fmt.Fprint(w, `<s:Envelope><s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>`+ext+`</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`)
		}
	}))
	defer web.Close()
	u, _ := url.Parse(web.URL)
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	loc := "http://192.0.2.9/d.xml" // not the router: must be passed over
	go func() {
		b := make([]byte, 2000)
		for n := 0; ; n++ {
			_, from, err := c.ReadFromUDP(b)
			if err != nil {
				return
			}
			l := loc
			if n > 0 {
				l = "http://127.0.0.1:" + u.Port() + "/d.xml"
			}
			c.WriteToUDP([]byte("HTTP/1.1 200 OK\r\nLOCATION: "+l+"\r\n\r\n"), from)
		}
	}()
	port := uint16(c.LocalAddr().(*net.UDPAddr).Port)
	if a, err := upnpIP(lo, port); err != nil || a.String() != "100.70.1.2" {
		t.Error(a, err)
	}
	ext = ""
	if a, err := upnpAsk(web.URL+"/d.xml", lo); err != nil || a != noneIP {
		t.Error("a router without an address", a, err)
	}
	ext, evil = "1.2.3.4", true
	if a, err := upnpAsk(web.URL+"/d.xml", lo); err == nil {
		t.Error("asked another machine", a)
	}

	p, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	go func() {
		b := make([]byte, 100)
		n, from, err := p.ReadFromUDP(b)
		if err == nil && n == 2 {
			p.WriteToUDP([]byte{0, 128, 0, 0, 0, 0, 0, 9, 1, 0, 0, 2}, from)
		}
	}()
	if a := natPMP(p.LocalAddr().(*net.UDPAddr).AddrPort()); a.String() != "1.0.0.2" {
		t.Error(a)
	}
}

func TestHopOf(t *testing.T) {
	in := []byte{0x45, 0, 0, 32, 0, 0, 0, 0, 1, 1, 0, 0, 192, 168, 1, 10, 1, 1, 1, 1, 8, 0, 0, 0, 0x12, 0x34, 0, 2}
	b := append([]byte{0x45, 0, 0, 60, 0, 0, 0, 0, 60, 1, 0, 0, 100, 64, 0, 1, 192, 168, 1, 10, 11, 0, 0, 0, 0, 0, 0, 0}, in...)
	if n, a := hopOf(b, 0x1234); n != 2 || a.String() != "100.64.0.1" {
		t.Error(n, a)
	}
	for i := range b { // cut short: no crash
		hopOf(b[:i], 0x1234)
	}
	if n, _ := hopOf(b, 1); n != 0 {
		t.Error("the packet of somebody else")
	}
}
