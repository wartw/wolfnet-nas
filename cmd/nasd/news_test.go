package main

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"nasos"
	"nasos/internal/relnotes"
)

func TestNewer(t *testing.T) {
	for _, x := range [][2]string{{"0.7.10", "0.7.9"}, {"0.7.9", "0.7.4"}, {"0.8.0", "0.7.10"}, {"1.0.0", "0.99.99"}} {
		if !newer(x[0], x[1]) || newer(x[1], x[0]) || newer(x[0], x[0]) {
			t.Error(x)
		}
	}
}

// The notes travel in the head of an update file. They need a good signature,
// but an update without good notes is still installed.
func TestNotesInHead(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	head := func(f func(map[string]string)) (updHead, error) {
		m := map[string]string{"version": "0.7.10", "sha256": strings.Repeat("a", 64), "notes": "## 0.7.10\n\n- **x**：y"}
		m["sig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, updHead{Version: m["version"], SHA256: m["sha256"]}.signed()))
		m["notesSig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, relnotes.Signed(m["version"], m["sha256"], m["notes"])))
		f(m)
		b, _ := json.Marshal(m)
		return readHead(bufio.NewReaderSize(strings.NewReader(updMagic+string(b)+"\ndata"), 64<<10), pub)
	}
	if h, err := head(func(map[string]string) {}); err != nil || h.Notes == "" || h.NotesSig != "" {
		t.Error("good notes", h, err)
	}
	for what, f := range map[string]func(map[string]string){
		"none":         func(m map[string]string) { delete(m, "notes"); delete(m, "notesSig") },
		"no signature": func(m map[string]string) { delete(m, "notesSig") },
		"changed":      func(m map[string]string) { m["notes"] += "!" },
		"other file": func(m map[string]string) {
			m["notesSig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, relnotes.Signed("0.7.10", strings.Repeat("b", 64), m["notes"])))
		},
		"file signature": func(m map[string]string) { m["notesSig"] = m["sig"] },
		"nonsense":       func(m map[string]string) { m["notesSig"] = "?" },
	} {
		if h, err := head(f); err != nil || h.Version != "0.7.10" || h.Notes != "" {
			t.Error(what, h, err)
		}
	}
	if _, err := head(func(m map[string]string) { m["version"] = "0.7.11" }); err == nil {
		t.Error("the signature of the file must still count")
	}
}

// What the accounts are told, with the page's own requests.
func TestNewsWindows(t *testing.T) {
	stateDir = t.TempDir()
	loadState()
	defer func(v string) { version, updates.st = v, UpdateStatus{} }(version)
	updates.st = UpdateStatus{}
	version = "0.7.8"
	if err := update(func(s *State) error {
		s.Users = []User{{Name: "amy", Admin: true, Groups: []string{}}, {Name: "bob", Groups: []string{}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := routes()
	ask := func(who, body string) (n newsView, code int) {
		c := httptest.NewRecorder()
		s := view()
		newSession(c, s.user(who))
		r := httptest.NewRequest("GET", "/api/me/news", nil)
		if body != "" {
			r = httptest.NewRequest("POST", "/api/me/news", strings.NewReader(body))
		}
		r.Header.Set("X-NAS", "1")
		r.AddCookie(c.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		json.Unmarshal(w.Body.Bytes(), &n)
		return n, w.Code
	}
	get := func(who string) newsView { n, _ := ask(who, ""); return n }
	restart := func(ran, now string) { version = now; loadState(); loadUpdates(); afterUpdate(ran) }

	// The first version with these windows comes from 0.7.4, over several versions.
	restart("0.7.4", "0.7.8")
	for _, who := range []string{"amy", "bob"} {
		n := get(who)
		if n.Done == nil || n.Done.From != "0.7.4" || versionsOf(n.Done.Notes) != "0.7.8 0.7.7 0.7.6 0.7.5" {
			t.Fatalf("%s: %+v", who, n.Done)
		}
		if len(n.Notes) < 7 || n.Notes[0].Version != "0.7.8" {
			t.Error("the whole list:", versionsOf(n.Notes))
		}
	}
	if _, c := ask("amy", `{"read":"0.7.8"}`); c != 200 || get("amy").Done != nil {
		t.Error("shown again after it was closed")
	}
	restart("0.7.8", "0.7.8")
	if get("amy").Done != nil || get("bob").Done == nil {
		t.Error("each account counts by itself, also after a restart")
	}
	ask("bob", `{"read":"0.7.99"}`)
	if get("bob").Done == nil {
		t.Error("a version that does not run cannot be read")
	}
	if _, c := ask("bob", `{"read":"<b>"}`); c != 400 {
		t.Error("nonsense accepted")
	}

	// A new version, first with automatic updates, then without.
	notes := "# x\n\n## 0.7.10\n\n- **a**：b（[#13](https://github.com/wartw/wolfnet-nas/pull/13)）\n\n## 0.7.9\n\n- c\n\n## 0.7.8\n\n- d\n"
	setNext(updHead{Version: "0.7.10", Notes: notes})
	if n := get("amy"); n.Next == nil || n.Next.Show || !n.Next.Auto || versionsOf(n.Next.Notes) != "0.7.10 0.7.9" {
		t.Errorf("automatic: %+v", n.Next)
	}
	update(func(s *State) error { s.Updates.NoSelf = true; return nil })
	if n := get("amy"); !n.Next.Show || n.Next.Auto || n.Next.Notes[0].Lines[0].PR[0] != 13 {
		t.Errorf("by hand: %+v", n.Next)
	}
	if n := get("bob"); n.Next != nil || n.Fail != nil || n.Busy {
		t.Errorf("someone who cannot install: %+v", n)
	}
	restart("0.7.8", "0.7.8")
	if n := get("amy"); n.Next == nil || !n.Next.Show || len(n.Next.Notes) != 2 {
		t.Error("the notes must survive a restart")
	}
	ask("amy", `{"offer":"0.7.10"}`)
	if n := get("amy"); n.Next == nil || n.Next.Show {
		t.Error("later means later, but the list keeps it")
	}
	setNext(updHead{Version: "0.7.11"}) // without notes
	if n := get("amy"); !n.Next.Show || n.Next.Notes == nil || len(n.Next.Notes) != 0 {
		t.Errorf("no notes: %+v", n.Next)
	}
	avoid("0.7.11")
	if n := get("amy"); n.Next.Show || !n.Next.Bad {
		t.Error("a version that failed is not offered again")
	}
	if b, _ := json.Marshal(updateStatus()); strings.Contains(string(b), "pull/13") {
		t.Error("the page 更新 loads the notes again and again")
	}

	// It failed and went back, once with the usual result, once by the fallback.
	fail := func(told bool) {
		b, _ := json.Marshal(UpdateItem{Name: selfName, From: "0.7.8", To: "0.7.11", Time: time.Now(), Err: "E: no package", Told: told})
		os.WriteFile(updResult(), b, 0o600)
		followUpdate()
	}
	for _, told := range []bool{false, true} {
		update(func(s *State) error { s.Updates.Bad = nil; return nil })
		fail(told)
		if view().Updates.Bad["nasd"] != "0.7.11" {
			t.Error("it would be installed again, told:", told)
		}
		restart("0.7.11", "0.7.8")
		n := get("amy")
		if n.Fail == nil || n.Fail.To != "0.7.11" || !strings.Contains(n.Fail.Err, "no package") {
			t.Fatalf("failure: %+v", n.Fail)
		}
		b, _ := json.Marshal(map[string]any{"fail": n.Fail.Time})
		if ask("amy", string(b)); get("amy").Fail != nil {
			t.Error("failure shown again")
		}
	}
	if get("bob").Done.From != "0.7.4" {
		t.Error("a failed update must not change what bob has read")
	}

	// Then it works. What was closed before does not matter.
	record(UpdateItem{Name: selfName, From: "0.7.8", To: "0.7.11"})
	restart("0.7.8", "0.7.11")
	setNext(updHead{Version: "0.7.11"})
	if n := get("amy"); n.Fail != nil || n.Next != nil || n.Done == nil || n.Done.From != "0.7.8" {
		t.Errorf("after it worked: %+v", n)
	}
	if n := get("bob"); n.Done.From != "0.7.4" {
		t.Errorf("bob missed two updates: %+v", n.Done)
	}
	// Back to an older one by hand: nothing to tell.
	ask("amy", `{"read":"0.7.11"}`)
	restart("0.7.11", "0.7.8")
	if n := get("amy"); n.Done != nil {
		t.Errorf("older: %+v", n.Done)
	}
	if u := publicUser(view().Users[0]); u.Seen != (Seen{}) {
		t.Error("the list of users shows it")
	}
}

func versionsOf(l []relnotes.Version) string {
	s := []string{}
	for _, v := range l {
		s = append(s, v.Version)
	}
	return strings.Join(s, " ")
}

// Every part of the real file can be shown.
func TestNewsOfThisVersion(t *testing.T) {
	l := relnotes.Parse(nasos.Changelog)
	if len(l) == 0 || l[0].Version != version {
		t.Fatal(versionsOf(l))
	}
	for _, v := range l {
		items := 0
		for _, x := range v.Lines {
			if x.Item {
				items++
			}
			if x.Item && (x.Name == "" || len(x.PR) == 0) || strings.ContainsAny(x.Name+x.Text, "[]*`") || strings.Contains(x.Text, "http") || strings.HasSuffix(x.Text, "）") && len(x.PR) == 0 {
				t.Errorf("%s: %+v", v.Version, x)
			}
		}
		if items == 0 {
			t.Error(v.Version, "has no change")
		}
	}
}
