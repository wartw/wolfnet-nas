package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSessionsSurviveRestart(t *testing.T) {
	stateDir = t.TempDir()
	loadState()
	defer func() { sessions.m, sessions.file = map[string]*session{}, "" }()
	hash := map[string]string{"amy": hashPass("one"), "bob": hashPass("one"), "eve": hashPass("one")}
	if err := update(func(s *State) error {
		for n, h := range hash {
			s.Users = append(s.Users, User{Name: n, Hash: h, Groups: []string{}})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loadSessions(version)
	file := stateDir + "/sessions.json"
	in := func(who string) *http.Cookie {
		w := httptest.NewRecorder()
		s := view()
		newSession(w, s.user(who))
		return w.Result().Cookies()[0]
	}
	who := func(c *http.Cookie) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(c)
		if u := sessionUser(r); u != nil {
			return u.Name
		}
		return ""
	}
	restart := func(ran string) { sessions.m = nil; loadState(); loadSessions(ran) }
	is := func(what string, c *http.Cookie, want string) {
		t.Helper()
		if got := who(c); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}

	amy, bob, eve := in("amy"), in("bob"), in("eve")
	b, _ := os.ReadFile(file)
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 || strings.Contains(string(b), amy.Value) || strings.Contains(string(b), hash["amy"]) {
		t.Fatal("the file must be for root only and hold no secret", err, string(b))
	}
	restart(version)
	is("after a restart", amy, "amy")
	is("a made-up cookie", &http.Cookie{Name: "nas_sid", Value: "x"}, "")
	is("the hash from the file as a cookie", &http.Cookie{Name: "nas_sid", Value: sessionKey(amy.Value)}, "")

	// Signed out stays signed out.
	endSession(amy.Value)
	is("signed out", amy, "")
	restart(version)
	is("signed out, then a restart", amy, "")
	dropSessions("bob")
	restart(version)
	is("dropped, then a restart", bob, "")

	// The screen, rescue mode and a copy of the settings change the file of the
	// settings while nasd does not run or without telling the page.
	old := hash["eve"]
	set := func(h string) { update(func(s *State) error { s.user("eve").Hash = h; return nil }) }
	set(hashPass("two"))
	is("another password", eve, "")
	set(old)
	is("the old password came back with old settings", eve, "")
	eve = in("eve")
	set(hashPass("two"))
	restart(version) // nobody opened the page meanwhile
	set(old)
	restart(version)
	is("old settings after a reset", eve, "")
	eve = in("eve")
	update(func(s *State) error { s.user("eve").Disabled = true; return nil })
	is("disabled", eve, "")
	update(func(s *State) error { s.user("eve").Disabled = false; return nil })
	is("allowed again", eve, "")

	// A version that did not know the file ran in between.
	eve = in("eve")
	saved, _ := os.ReadFile(file)
	for _, ran := range []string{"0.7.8", "", "nonsense"} {
		os.WriteFile(file, saved, 0o600)
		restart(ran)
		is("after version "+ran, eve, "")
	}
	os.WriteFile(file, saved, 0o600)
	restart("0.7.10")
	is("after a newer one", eve, "eve")

	// Limits, and a clock that jumps back.
	for what, set := range map[string]func(*session){
		"idle":        func(s *session) { s.Seen = time.Now().Add(-13 * time.Hour) },
		"old":         func(s *session) { s.Born = time.Now().Add(-15 * 24 * time.Hour) },
		"future":      func(s *session) { s.Born = time.Now().Add(48 * time.Hour) },
		"seen future": func(s *session) { s.Seen = time.Now().Add(48 * time.Hour) },
	} {
		eve = in("eve")
		set(sessions.m[sessionKey(eve.Value)])
		saveSessions()
		restart(version)
		is(what, eve, "")
	}

	// A broken file means that nobody is signed in, and nothing worse.
	for _, x := range []string{"", "{", "null", "[]", `{"a":null}`, `{"` + strings.Repeat("a", 64) + `":null}`, "\x00\x00"} {
		eve = in("eve")
		os.WriteFile(file, []byte(x), 0o600)
		restart(version)
		is("broken file "+x, eve, "")
		eve = in("eve")
		restart(version)
		is("signing in after it "+x, eve, "eve")
	}

	// What cannot be written must not leave an old list behind.
	eve = in("eve")
	os.Mkdir(file+".nasd-tmp", 0o700)
	endSession(eve.Value)
	os.Remove(file + ".nasd-tmp")
	restart(version)
	is("signed out while the disk was full", eve, "")
}
