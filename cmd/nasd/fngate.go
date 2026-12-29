package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// The addresses of functions belong to the proxy process, like everything that
// may face the internet. Each function has a port of its own, so that pages of
// one never share an origin with another or with the NAS. Browsers keep
// cookies by name and not by port, though, so the proxy takes the NAS's own
// cookies out in both directions.

type gateFn struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
	Open bool   `json:"open"`
	Key  string `json:"key"`
	h    http.Handler
}

const (
	fnKeyHeader = "X-Function-Key"
	fnCfHeader  = "X-Nas-Cf"
	fnCf        = `{"colo":"NAS","httpProtocol":"HTTP/2"}` // request.cf
	fnCookie    = "nasfn_"
)

func fnGates(s State) (l []gateFn) {
	for _, f := range s.Fns {
		if f.On {
			l = append(l, gateFn{ID: f.ID, Name: f.Name, Port: f.Port, Open: f.Open, Key: f.Key})
		}
	}
	return l
}

func (f gateFn) cookie() (name, value string) {
	h := hmac.New(sha256.New, []byte(f.Key))
	h.Write([]byte("cookie " + f.ID))
	return fnCookie + f.ID, hex.EncodeToString(h.Sum(nil))
}

func sameText(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// admits looks for the key and takes it out, so that the function does not
// see it. A browser gets a cookie for the pages after the first.
func (f gateFn) admits(w http.ResponseWriter, r *http.Request) bool {
	ok := f.Open
	if sameText(r.Header.Get(fnKeyHeader), f.Key) {
		ok = true
	}
	if t, is := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); is && sameText(t, f.Key) {
		ok = true
		r.Header.Del("Authorization")
	}
	name, value := f.cookie()
	if c, err := r.Cookie(name); err == nil && sameText(c.Value, value) {
		ok = true
	}
	if q := r.URL.Query(); q.Has("key") && sameText(q.Get("key"), f.Key) {
		ok = true
		var keep []string // the rest stays as it was written
		for _, p := range strings.Split(r.URL.RawQuery, "&") {
			if k, _, _ := strings.Cut(p, "="); k != "key" {
				keep = append(keep, p)
			}
		}
		r.URL.RawQuery = strings.Join(keep, "&")
		if !f.Open && r.Method == "GET" && strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		}
	}
	r.Header.Del(fnKeyHeader)
	return ok
}

func ownCookie(name string) bool { return name == "nas_sid" || strings.HasPrefix(name, fnCookie) }

// strangerCookies are those of a request that do not belong to the NAS.
func strangerCookies(h http.Header) {
	var keep []string
	for _, l := range h["Cookie"] {
		for _, c := range strings.Split(l, ";") {
			c = strings.TrimSpace(c)
			if n, _, _ := strings.Cut(c, "="); c != "" && !ownCookie(strings.TrimSpace(n)) {
				keep = append(keep, c)
			}
		}
	}
	h.Del("Cookie")
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
}

func (f gateFn) handler() http.Handler {
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: 10 * time.Second}
				return d.DialContext(ctx, "unix", fnRun+"/"+f.ID+"/http.sock")
			},
			ResponseHeaderTimeout: 15 * time.Minute, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second, DisableCompression: true,
		},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "http", Host: "function"})
			p.Out.Host = p.In.Host
			for k := range p.Out.Header {
				if strings.HasPrefix(k, "Cf-") || strings.HasPrefix(k, "X-Nas-") {
					p.Out.Header.Del(k)
				}
			}
			ip := remoteAddr(p.In.RemoteAddr)
			// Its own rules for host names lead here over the local machine.
			if x := p.In.Header.Get("X-Real-Ip"); ip.IsLoopback() && x != "" {
				ip = remoteAddr(net.JoinHostPort(x, "0"))
			}
			p.SetXForwarded()
			for _, k := range []string{"X-Forwarded-For", "X-Real-Ip", "Cf-Connecting-Ip"} {
				p.Out.Header.Set(k, ip.String())
			}
			p.Out.Header.Set("X-Forwarded-Proto", "https")
			p.Out.Header.Set(fnCfHeader, fnCf)
			strangerCookies(p.Out.Header)
		},
		ModifyResponse: func(x *http.Response) error {
			var keep []string
			for _, c := range x.Header["Set-Cookie"] {
				if n, _, _ := strings.Cut(c, "="); !ownCookie(strings.TrimSpace(n)) {
					keep = append(keep, c)
				}
			}
			x.Header.Del("Set-Cookie")
			for _, c := range keep {
				x.Header.Add("Set-Cookie", c)
			}
			// These hold for the whole name, so for the NAS too.
			x.Header.Del("Strict-Transport-Security")
			x.Header.Del("Clear-Site-Data")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				panic(http.ErrAbortHandler)
			}
			fmt.Fprintf(os.Stderr, "function %s: %v\n", f.ID, err)
			gatePage(w, http.StatusBadGateway, "函式沒有回應", "它可能正在啟動或已經停止。請到 NAS 的「無伺服器」看記錄。")
		},
	}
}

func (g *gate) serveFn(w http.ResponseWriter, r *http.Request) {
	a, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if a == nil {
		http.NotFound(w, r)
		return
	}
	_, p, _ := net.SplitHostPort(a.String())
	port, _ := strconv.Atoi(p)
	f, ok := g.st.Load().fns[port]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !f.admits(w, r) {
		gatePage(w, http.StatusUnauthorized, "需要金鑰", "請用 NAS 上顯示的完整網址開啟，網址裡有金鑰。")
		return
	}
	f.h.ServeHTTP(w, r)
}
