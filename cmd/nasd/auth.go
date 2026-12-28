package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func hashPass(p string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	k := argon2.IDKey([]byte(p), salt, 2, 64<<10, 2, 32)
	return "argon2id$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(k)
}

func checkPass(hash, p string) bool {
	f := strings.Split(hash, "$")
	if len(f) != 3 {
		return false
	}
	salt, e1 := base64.RawStdEncoding.DecodeString(f[1])
	want, e2 := base64.RawStdEncoding.DecodeString(f[2])
	if e1 != nil || e2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(want, argon2.IDKey([]byte(p), salt, 2, 64<<10, 2, 32)) == 1
}

func totpCode(secret string, t time.Time) string {
	k, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(secret))
	if err != nil {
		return ""
	}
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(t.Unix()/30))
	m := hmac.New(sha1.New, k)
	m.Write(c[:])
	h := m.Sum(nil)
	o := h[19] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(h[o:])&0x7fffffff)%1000000)
}

func checkTOTP(secret, code string) bool {
	ok := false
	for _, d := range []time.Duration{-30, 0, 30} {
		w := totpCode(secret, time.Now().Add(d*time.Second))
		ok = ok || w != "" && subtle.ConstantTimeCompare([]byte(w), []byte(code)) == 1
	}
	return ok
}

// ---- brute force protection: 5 failures in 10 minutes block an address ----

type tries struct {
	n     int
	first time.Time
	until time.Time
}

var guard = struct {
	sync.Mutex
	m map[string]*tries
}{m: map[string]*tries{}}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	// The proxy on this machine tells who the visitor is, and proves itself.
	if x := r.Header.Get(gateHeader); x != "" && net.ParseIP(h).IsLoopback() && subtle.ConstantTimeCompare([]byte(x), []byte(gateSecret)) == 1 {
		if ip := net.ParseIP(r.Header.Get("X-Real-Ip")); ip != nil {
			return ip.String()
		}
	}
	return h
}

func blocked(key string) bool {
	guard.Lock()
	defer guard.Unlock()
	t := guard.m[key]
	return t != nil && time.Now().Before(t.until)
}

func failed(key, what string) {
	guard.Lock()
	now := time.Now()
	for k, t := range guard.m {
		if now.Sub(t.first) > 10*time.Minute && now.After(t.until) {
			delete(guard.m, k)
		}
	}
	t := guard.m[key]
	if t == nil {
		t = &tries{first: now}
		guard.m[key] = t
	}
	t.n++
	hit := t.n == 5
	guardAddr(key, "NAS 網頁")
	if t.n >= 5 {
		t.until = now.Add(30 * time.Minute)
	}
	guard.Unlock()
	if hit {
		event("warn", fmt.Sprintf("%s 多次%s失敗，已封鎖 30 分鐘", key, what))
	}
}

func cleared(key string) {
	guard.Lock()
	delete(guard.m, key)
	guard.Unlock()
}

// fake is checked for unknown users so that both cases take the same time.
var fake = hashPass("no such user")

func verify(name, pass string) *User {
	s := view()
	u := s.user(name)
	h := fake
	if d := s.Domain; u != nil && u.From == fromDomain && !u.off() {
		if d.Kind == "ad" && d.adLogin(u.Name, pass) {
			return u
		}
		if d.Kind == "ldap" && d.ldapLogin(u.Name, pass) {
			ldapSMB(u.Name, pass)
			return u
		}
		return nil
	}
	if u != nil {
		h = u.Hash
	}
	if !checkPass(h, pass) || u == nil || u.off() {
		return nil
	}
	return u
}

// ---- sessions ----

type session struct {
	user string
	seen time.Time
	born time.Time
}

var sessions = struct {
	sync.Mutex
	m map[string]*session
}{m: map[string]*session{}}

const sessionIdle = 12 * time.Hour

func newSession(w http.ResponseWriter, user string) {
	id := randID(32)
	now := time.Now()
	sessions.Lock()
	for k, s := range sessions.m {
		if now.Sub(s.seen) > sessionIdle {
			delete(sessions.m, k)
		}
	}
	sessions.m[id] = &session{user, now, now}
	sessions.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "nas_sid", Value: id, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func dropSessions(user, keep string) {
	sessions.Lock()
	for k, s := range sessions.m {
		if s.user == user && k != keep {
			delete(sessions.m, k)
		}
	}
	sessions.Unlock()
}

func sessionUser(r *http.Request) *User {
	c, err := r.Cookie("nas_sid")
	if err != nil {
		return nil
	}
	sessions.Lock()
	s := sessions.m[c.Value]
	if s != nil && (time.Since(s.seen) > sessionIdle || time.Since(s.born) > 14*24*time.Hour) {
		delete(sessions.m, c.Value)
		s = nil
	}
	if s != nil {
		s.seen = time.Now()
	}
	sessions.Unlock()
	if s == nil {
		return nil
	}
	v := view()
	u := v.user(s.user)
	if u == nil || u.off() {
		return nil
	}
	return u
}

// ---- WebDAV basic auth, with a short cache because clients resend it on
// every request and argon2 is deliberately slow ----

var davCache = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

func davKey(u *User, pass string) string {
	h := hmac.New(sha1.New, []byte(u.Hash))
	h.Write([]byte(u.Name + "\x00" + pass))
	return string(h.Sum(nil))
}

func basicUser(r *http.Request) *User {
	n, p, ok := r.BasicAuth()
	ip := clientIP(r)
	if !ok || blocked(ip) {
		return nil
	}
	s := view()
	if s.Guard.Blocked[n] != 0 {
		return nil
	}
	if u := s.user(n); u != nil && !u.off() {
		k := davKey(u, p)
		davCache.Lock()
		t, hit := davCache.m[k]
		davCache.Unlock()
		if hit && time.Since(t) < 5*time.Minute {
			return u
		}
	}
	u := verify(n, p)
	if u == nil {
		failed(ip, "登入")
		return nil
	}
	davCache.Lock()
	for k, t := range davCache.m {
		if time.Since(t) > 5*time.Minute {
			delete(davCache.m, k)
		}
	}
	davCache.m[davKey(u, p)] = time.Now()
	davCache.Unlock()
	return u
}
