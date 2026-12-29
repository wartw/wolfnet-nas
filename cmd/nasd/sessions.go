package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Who is signed in on the page. The list is also kept in a file, so that an
// update or a restart signs nobody out. The file has no cookie in it, only
// hashes, and only root can read it.

type session struct {
	User string    `json:"user"`
	Cred string    `json:"cred"` // which password it was opened with
	Seen time.Time `json:"seen"`
	Born time.Time `json:"born"`
}

var sessions = struct {
	sync.Mutex
	m     map[string]*session // by the hash of the cookie
	file  string              // set by the running service only
	saved time.Time
}{m: map[string]*session{}}

const (
	sessionIdle  = 12 * time.Hour
	sessionMax   = 14 * 24 * time.Hour
	sessionSave  = 5 * time.Minute // how old "seen" in the file may get
	sessionSince = "0.7.9"         // older versions do not know the file
)

func sessionKey(cookie string) string {
	h := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(h[:])
}

// credOf changes with the password, whoever changes it: the page, the screen,
// rescue mode, or settings that come back from a copy.
func credOf(u *User) string {
	h := sha256.Sum256([]byte("session\x00" + u.Name + "\x00" + u.From + "\x00" + u.Hash))
	return hex.EncodeToString(h[:])
}

func (s *session) over(now time.Time) bool {
	return now.Sub(s.Seen) > sessionIdle || now.Sub(s.Born) > sessionMax
}

// loadSessions runs once at the start. ran is the version that ran before. An
// older one did not note who signed out, so then the file counts for nothing.
func loadSessions(ran string) {
	f := filepath.Join(stateDir, "sessions.json")
	m := map[string]*session{}
	if b, err := os.ReadFile(f); err == nil && (ran == sessionSince || newer(ran, sessionSince)) {
		if json.Unmarshal(b, &m) != nil || m == nil {
			m = map[string]*session{} // everybody signs in again
		}
	}
	now, v := time.Now(), view()
	for k, s := range m {
		// A clock that went back would make a session last longer.
		if s == nil || len(k) != 64 || s.over(now) || s.Seen.After(now.Add(sessionSave)) || s.Born.After(now.Add(sessionSave)) {
			delete(m, k)
		} else if u := v.user(s.User); u == nil || u.off() || s.Cred != credOf(u) {
			delete(m, k) // changed while nasd did not run
		}
	}
	sessions.Lock()
	sessions.m, sessions.file = m, f
	sessions.Unlock()
	saveSessions()
}

var sessionWrite sync.Mutex // the newest list is written last

func saveSessions() {
	sessionWrite.Lock()
	defer sessionWrite.Unlock()
	sessions.Lock()
	f := sessions.file
	b, _ := json.Marshal(sessions.m)
	sessions.saved = time.Now()
	sessions.Unlock()
	if f == "" {
		return
	}
	if err := writeFile(f, string(b), 0o600); err != nil {
		// Without a file everybody signs in again. An old one could let
		// somebody in who has signed out.
		os.Remove(f)
		log.Print("登入狀態沒有存檔：", err)
	}
}

func newSession(w http.ResponseWriter, u *User) {
	id := randID(32)
	now := time.Now()
	sessions.Lock()
	for k, s := range sessions.m {
		if s.over(now) {
			delete(sessions.m, k)
		}
	}
	sessions.m[sessionKey(id)] = &session{u.Name, credOf(u), now, now}
	sessions.Unlock()
	saveSessions()
	http.SetCookie(w, &http.Cookie{Name: "nas_sid", Value: id, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func endSession(cookie string) {
	sessions.Lock()
	delete(sessions.m, sessionKey(cookie))
	sessions.Unlock()
	saveSessions()
}

func dropSessions(user string) {
	sessions.Lock()
	for k, s := range sessions.m {
		if s.User == user {
			delete(sessions.m, k)
		}
	}
	sessions.Unlock()
	saveSessions()
}

func sessionUser(r *http.Request) *User {
	c, err := r.Cookie("nas_sid")
	if err != nil {
		return nil
	}
	k, now := sessionKey(c.Value), time.Now()
	sessions.Lock()
	s := sessions.m[k]
	if s == nil {
		sessions.Unlock()
		return nil
	}
	if s.over(now) {
		delete(sessions.m, k)
		sessions.Unlock()
		return nil
	}
	name, cred := s.User, s.Cred
	s.Seen = now
	save := now.Sub(sessions.saved) > sessionSave
	if save {
		sessions.saved = now
	}
	sessions.Unlock()
	if save {
		go saveSessions()
	}
	v := view()
	u := v.user(name)
	if u == nil || u.off() || subtle.ConstantTimeCompare([]byte(cred), []byte(credOf(u))) != 1 {
		endSession(c.Value)
		return nil
	}
	return u
}

// ranBefore is the version that ran last on this system.
func ranBefore() string {
	b, _ := os.ReadFile(versionFile())
	return strings.TrimSpace(string(b))
}
