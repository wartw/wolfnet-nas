package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// "nasd proxy" is the process that faces the internet. It runs as its own user
// without rights on the NAS and only knows what nasd wrote into its settings.
// SIGHUP reads them again; connections that are open stay open.

type pemPair struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

type gateConf struct {
	Version  string      `json:"version"`
	Secret   string      `json:"secret"`
	HTTP     int         `json:"http"`
	HTTPS    int         `json:"https"`
	Rules    []ProxyRule `json:"rules"`
	Forwards []Forward   `json:"forwards"`
	Default  pemPair     `json:"default"`
	Certs    []pemPair   `json:"certs"`
	Fns      []gateFn    `json:"fns"`
}

const (
	gateFile   = "/run/nas-proxy.json"
	gateStatus = "/run/nas-proxy/status.json"
	acmePort   = 5080
	udpIdle    = 2 * time.Minute
	udpMax     = 4096
)

type gateRule struct {
	ProxyRule
	allow []netip.Prefix
	h     http.Handler
}

type gateFwd struct {
	Forward
	allow []netip.Prefix
}

type gateState struct {
	conf  gateConf
	rules []gateRule
	tcp   map[int]gateFwd
	udp   map[int]gateFwd
	fns   map[int]gateFn
	certs []*tls.Certificate
	def   *tls.Certificate
}

type gate struct {
	st     atomic.Pointer[gateState]
	mu     sync.Mutex
	open   map[string]io.Closer
	errs   map[string]string
	web    *http.Server
	plain  *http.Server
	webL   *feedListener
	plainL *feedListener
	fn     *http.Server
	fnL    *feedListener
}

func prefixes(l []string) []netip.Prefix {
	var out []netip.Prefix
	for _, x := range l {
		if p, err := parseNet(x); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// parseNet reads an address or a network.
func parseNet(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return p, fmt.Errorf("位址 %s 不正確，請填 IP 或網段，例如 192.168.1.0/24", s)
	}
	return p.Masked(), nil
}

func mayPass(allow []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return len(allow) == 0 || slices.ContainsFunc(allow, func(p netip.Prefix) bool { return p.Contains(a) })
}

func remoteAddr(s string) netip.Addr {
	a, _ := netip.ParseAddrPort(s)
	return a.Addr().Unmap()
}

func loadGate(c gateConf) (*gateState, error) {
	s := &gateState{conf: c, tcp: map[int]gateFwd{}, udp: map[int]gateFwd{}, fns: map[int]gateFn{}}
	load := func(p pemPair) *tls.Certificate {
		x, err := tls.X509KeyPair([]byte(p.Cert), []byte(p.Key))
		if err != nil {
			return nil
		}
		if x.Leaf == nil {
			x.Leaf, _ = x509.ParseCertificate(x.Certificate[0])
		}
		return &x
	}
	if s.def = load(c.Default); s.def == nil {
		return nil, errors.New("no usable default certificate")
	}
	for _, p := range c.Certs {
		if x := load(p); x != nil {
			s.certs = append(s.certs, x)
		}
	}
	for _, r := range c.Rules {
		s.rules = append(s.rules, gateRule{r, prefixes(r.Allow), r.handler(c)})
	}
	for _, f := range c.Fns {
		f.h = f.handler()
		s.fns[f.Port] = f
	}
	for _, f := range c.Forwards {
		g := gateFwd{f, prefixes(f.Allow)}
		for p := f.From; p <= f.To; p++ {
			if f.Proto != "udp" {
				s.tcp[p] = g
			}
			if f.Proto != "tcp" {
				s.udp[p] = g
			}
		}
	}
	return s, nil
}

func (s *gateState) cert(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if h.ServerName != "" {
		for _, c := range s.certs {
			if c.Leaf.VerifyHostname(h.ServerName) == nil && time.Now().Before(c.Leaf.NotAfter) {
				return c, nil
			}
		}
	}
	return s.def, nil
}

// find picks the rule for a host name: the exact name before a wildcard.
func (s *gateState) find(host string) *gateRule {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	var wild *gateRule
	for i := range s.rules {
		r := &s.rules[i]
		if r.Host == host {
			return r
		}
		if x, ok := strings.CutPrefix(r.Host, "*"); ok && strings.HasSuffix(host, x) && !strings.Contains(strings.TrimSuffix(host, x), ".") && len(host) > len(x) {
			wild = r
		}
	}
	return wild
}

func (r ProxyRule) handler(c gateConf) http.Handler {
	to := &url.URL{Scheme: r.Scheme, Host: net.JoinHostPort(r.addr(), strconv.Itoa(r.Port))}
	wait := time.Duration(r.Timeout) * time.Second
	if wait <= 0 {
		wait = 5 * time.Minute
	}
	own := r.Self
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: !r.Verify},
			ForceAttemptHTTP2:     true,
			ResponseHeaderTimeout: wait,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   32,
			DisableCompression:    true,
		},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(to)
			p.SetXForwarded()
			if !r.OwnHost {
				p.Out.Host = p.In.Host
			}
			ip := remoteAddr(p.In.RemoteAddr).String()
			p.Out.Header.Set("X-Real-Ip", ip)
			p.Out.Header.Del(gateHeader)
			for _, x := range r.Headers {
				if x.Value == "" {
					p.Out.Header.Del(x.Name)
				} else {
					p.Out.Header.Set(x.Name, x.Value)
				}
			}
			if own {
				p.Out.Header.Set("X-Real-Ip", ip)
				p.Out.Header.Set(gateHeader, c.Secret)
			}
		},
		ModifyResponse: func(x *http.Response) error {
			if r.HSTS && x.Request.Header.Get("X-Forwarded-Proto") == "https" {
				x.Header.Set("Strict-Transport-Security", "max-age=31536000")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, q *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				panic(http.ErrAbortHandler)
			}
			fmt.Fprintf(os.Stderr, "%s: %v\n", r.Host, err)
			gatePage(w, http.StatusBadGateway, "服務沒有回應", "NAS 已經收到你的連線，但後面的服務沒有回應。它可能還沒啟動。")
		},
	}
}

func gatePage(w http.ResponseWriter, code int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><body style="font:16px/1.6 system-ui,sans-serif;max-width:32rem;margin:18vh auto;padding:0 1.5rem"><h1 style="font-size:1.4rem">%s</h1><p>%s</p></body></html>`, title, title, text)
}

var acmeProxy = &httputil.ReverseProxy{
	Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(&url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(acmePort)})
		p.Out.Host = p.In.Host
	},
	ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { http.NotFound(w, nil) },
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s := g.st.Load()
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	rule := s.find(host)
	if r.TLS == nil && strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") && acmeBusy() {
		acmeProxy.ServeHTTP(w, r)
		return
	}
	if rule == nil {
		gatePage(w, http.StatusNotFound, "沒有這個網站", "這台 NAS 沒有設定這個名稱。")
		return
	}
	if !mayPass(rule.allow, remoteAddr(r.RemoteAddr)) {
		gatePage(w, http.StatusForbidden, "不允許連線", "你的 IP 不在允許的範圍內。")
		return
	}
	if r.TLS == nil && !rule.Plain {
		if s.conf.HTTPS != 443 {
			host = net.JoinHostPort(host, strconv.Itoa(s.conf.HTTPS))
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
		return
	}
	rule.h.ServeHTTP(w, r)
}

// acmeBusy tells whether the certificate tool waits for a visit right now.
func acmeBusy() bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(acmePort), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// feedListener hands connections of changing ports to one HTTP server.
type feedListener struct {
	c    chan net.Conn
	done chan struct{}
	once sync.Once
}

func newFeed() *feedListener {
	return &feedListener{c: make(chan net.Conn), done: make(chan struct{})}
}

func (f *feedListener) Accept() (net.Conn, error) {
	select {
	case c := <-f.c:
		return c, nil
	case <-f.done:
		return nil, net.ErrClosed
	}
}

func (f *feedListener) feed(c net.Conn) {
	select {
	case f.c <- c:
	case <-f.done:
		c.Close()
	}
}

// Close must end Accept: the server waits for that when it stops.
func (f *feedListener) Close() error   { f.once.Do(func() { close(f.done) }); return nil }
func (f *feedListener) Addr() net.Addr { return &net.TCPAddr{} }

func gateMain() error {
	g := &gate{open: map[string]io.Closer{}, errs: map[string]string{}, webL: newFeed(), plainL: newFeed(), fnL: newFeed()}
	if err := g.load(); err != nil {
		return err
	}
	g.web = &http.Server{Handler: g, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12,
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) { return g.st.Load().cert(h) }}}
	g.plain = &http.Server{Handler: g, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	g.fn = &http.Server{Handler: http.HandlerFunc(g.serveFn), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, TLSConfig: g.web.TLSConfig.Clone()}
	go g.web.ServeTLS(g.webL, "", "")
	go g.fn.ServeTLS(g.fnL, "", "")
	go g.plain.Serve(g.plainL)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	tick := time.NewTicker(15 * time.Second)
	for {
		select {
		case s := <-sig:
			if s != syscall.SIGHUP {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				go g.fn.Shutdown(ctx)
				g.web.Shutdown(ctx)
				return nil
			}
			if err := g.load(); err != nil {
				fmt.Fprintln(os.Stderr, "settings not used:", err)
			}
		case <-tick.C: // a port that was taken may be free now
			g.mu.Lock()
			bad := len(g.errs) > 0
			g.mu.Unlock()
			if bad {
				g.listen(g.st.Load())
			}
		}
	}
}

func (g *gate) load() error {
	b, err := os.ReadFile(gateFile)
	if err != nil {
		return err
	}
	var c gateConf
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	if c.Version != version {
		os.Exit(0) // systemd starts the new program
	}
	s, err := loadGate(c)
	if err != nil {
		return err
	}
	g.st.Store(s)
	g.listen(s)
	return nil
}

// listen opens the ports that are wanted and closes the others.
func (g *gate) listen(s *gateState) {
	g.mu.Lock()
	defer g.mu.Unlock()
	want := map[string]func() (io.Closer, error){}
	feed := func(port int, f *feedListener) func() (io.Closer, error) {
		return func() (io.Closer, error) {
			return acceptLoop(port, f.feed)
		}
	}
	if len(s.rules) > 0 {
		want[fmt.Sprintf("tcp:%d", s.conf.HTTPS)] = feed(s.conf.HTTPS, g.webL)
		if s.conf.HTTP > 0 {
			want[fmt.Sprintf("tcp:%d", s.conf.HTTP)] = feed(s.conf.HTTP, g.plainL)
		}
	}
	for p := range s.tcp {
		want[fmt.Sprintf("tcp:%d", p)] = func() (io.Closer, error) {
			return acceptLoop(p, func(c net.Conn) { g.forward(p, c.(*net.TCPConn)) })
		}
	}
	for p := range s.udp {
		want[fmt.Sprintf("udp:%d", p)] = func() (io.Closer, error) { return g.udp(p) }
	}
	for p := range s.fns {
		want[fmt.Sprintf("tcp:%d", p)] = feed(p, g.fnL)
	}
	// The web ports are named apart from the forwards, so that a port which
	// changes its purpose is opened again.
	name := func(k string) string {
		if len(s.rules) > 0 && k == fmt.Sprintf("tcp:%d", s.conf.HTTPS) {
			return "https:" + k[4:]
		}
		if len(s.rules) > 0 && k == fmt.Sprintf("tcp:%d", s.conf.HTTP) {
			return "http:" + k[4:]
		}
		if p, _ := strconv.Atoi(k[4:]); s.fns[p].Port != 0 && k[:4] == "tcp:" {
			return "fn:" + k[4:]
		}
		return k
	}
	keep := map[string]bool{}
	for k := range want {
		keep[name(k)] = true
	}
	for k, l := range g.open {
		if !keep[k] {
			l.Close()
			delete(g.open, k)
		}
	}
	g.errs = map[string]string{}
	for k, fn := range want {
		if g.open[name(k)] != nil {
			continue
		}
		l, err := fn()
		if err != nil {
			g.errs[k] = err.Error()
			if errors.Is(err, syscall.EADDRINUSE) {
				g.errs[k] = "這個連接埠被其他服務占用"
			}
			continue
		}
		g.open[name(k)] = l
	}
	b, _ := json.Marshal(map[string]any{"errors": g.errs, "at": time.Now().Unix()})
	os.WriteFile(gateStatus+".new", b, 0o644)
	os.Rename(gateStatus+".new", gateStatus)
}

func acceptLoop(port int, fn func(net.Conn)) (io.Closer, error) {
	l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(50 * time.Millisecond) // too many open files
				continue
			}
			go fn(c)
		}
	}()
	return l, nil
}

func (f Forward) target(port int) string {
	return net.JoinHostPort(f.addr(), strconv.Itoa(f.Port+port-f.From))
}

func (g *gate) forward(port int, c *net.TCPConn) {
	defer c.Close()
	f, ok := g.st.Load().tcp[port]
	from := remoteAddr(c.RemoteAddr().String())
	if !ok || !mayPass(f.allow, from) {
		return
	}
	x, err := net.DialTimeout("tcp", f.target(port), 10*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tcp %d: %v\n", port, err)
		return
	}
	o := x.(*net.TCPConn)
	defer o.Close()
	if f.Tell {
		if _, err := io.WriteString(o, proxyLine(c)); err != nil {
			return
		}
	}
	end := make(chan struct{})
	go func() {
		io.Copy(o, c)
		o.CloseWrite()
		close(end)
	}()
	if _, err := io.Copy(c, o); err != nil {
		return
	}
	c.CloseWrite()
	// The other direction may go on, but not for ever.
	select {
	case <-end:
	case <-time.After(time.Hour):
	}
}

// proxyLine is version 1 of the PROXY protocol.
func proxyLine(c net.Conn) string {
	a, _ := netip.ParseAddrPort(c.RemoteAddr().String())
	b, _ := netip.ParseAddrPort(c.LocalAddr().String())
	k := "TCP6"
	if a.Addr().Unmap().Is4() {
		k = "TCP4"
	}
	return fmt.Sprintf("PROXY %s %s %s %d %d\r\n", k, a.Addr().Unmap().WithZone(""), b.Addr().Unmap().WithZone(""), a.Port(), b.Port())
}

// ---- UDP ----

type udpGate struct {
	mu    sync.Mutex
	conns []*net.UDPConn
	peers map[string]*net.UDPConn
}

func (u *udpGate) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, c := range u.conns {
		c.Close()
	}
	for _, c := range u.peers {
		c.Close()
	}
	return nil
}

// udp answers from the address that the packet was sent to. A NAS with several
// network ports would otherwise answer from the wrong one.
func (g *gate) udp(port int) (io.Closer, error) {
	u := &udpGate{peers: map[string]*net.UDPConn{}}
	for _, n := range []string{"udp4", "udp6"} {
		c, err := net.ListenUDP(n, &net.UDPAddr{Port: port})
		if err != nil {
			if n == "udp6" && errors.Is(err, syscall.EAFNOSUPPORT) {
				continue
			}
			u.Close()
			return nil, err
		}
		u.conns = append(u.conns, c)
		if raw, err := c.SyscallConn(); err == nil {
			raw.Control(func(fd uintptr) {
				if n == "udp4" {
					syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)
				} else {
					syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_RECVPKTINFO, 1)
				}
			})
		}
	}
	for _, c := range u.conns {
		go g.udpRead(u, c, port)
	}
	return u, nil
}

func (g *gate) udpRead(u *udpGate, c *net.UDPConn, port int) {
	buf, oob := make([]byte, 65535), make([]byte, 128)
	for {
		n, on, _, from, err := c.ReadMsgUDPAddrPort(buf, oob)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue
		}
		f, ok := g.st.Load().udp[port]
		if !ok || !mayPass(f.allow, from.Addr()) {
			continue
		}
		info := pktReply(oob[:on])
		key := from.String() + string(info) + f.target(port)
		u.mu.Lock()
		o := u.peers[key]
		if o == nil && len(u.peers) < udpMax {
			if x, err := net.Dial("udp", f.target(port)); err == nil {
				o = x.(*net.UDPConn)
				u.peers[key] = o
				go func() {
					u.back(c, o, from, info)
					u.mu.Lock()
					delete(u.peers, key)
					u.mu.Unlock()
				}()
			}
		}
		u.mu.Unlock()
		if o != nil {
			o.SetReadDeadline(time.Now().Add(udpIdle))
			o.Write(buf[:n])
		}
	}
}

// back carries the answers until nothing came for a while.
func (u *udpGate) back(c, o *net.UDPConn, to netip.AddrPort, info []byte) {
	defer o.Close()
	buf := make([]byte, 65535)
	for {
		n, err := o.Read(buf)
		if errors.Is(err, syscall.ECONNREFUSED) {
			continue // the deadline still ends this
		}
		if err != nil {
			return
		}
		o.SetReadDeadline(time.Now().Add(udpIdle))
		c.WriteMsgUDPAddrPort(buf[:n], info, to)
	}
}

// pktReply turns the received packet information into one for the answer: the
// same local address, and the kernel chooses the interface.
func pktReply(oob []byte) []byte {
	l, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	for _, m := range l {
		switch {
		case m.Header.Level == syscall.IPPROTO_IP && m.Header.Type == syscall.IP_PKTINFO && len(m.Data) >= 12:
			// ifindex, address to answer from, address in the packet
			copy(m.Data[0:4], []byte{0, 0, 0, 0})
			return slices.Clone(oob[:syscall.CmsgSpace(12)])
		case m.Header.Level == syscall.IPPROTO_IPV6 && m.Header.Type == syscall.IPV6_PKTINFO && len(m.Data) >= 20:
			if m.Data[0] != 0xfe || m.Data[1]&0xc0 != 0x80 { // link-local needs its interface
				copy(m.Data[16:20], []byte{0, 0, 0, 0})
			}
			return slices.Clone(oob[:syscall.CmsgSpace(20)])
		}
	}
	return nil
}
