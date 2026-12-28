package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func printOf(t *testing.T, b []byte) fprint {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := fingerprint(f)
	if err != nil {
		t.Fatal(err)
	}
	if q, ok := parsePrint(r.String()); !ok || q != r {
		t.Fatalf("%q does not read back: %+v", r.String(), q)
	}
	return r
}

func rnd(n int) []byte { b := make([]byte, n); rand.Read(b); return b }

func docx(n int) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("word/document.xml")
	w.Write(rnd(n)) // packed pictures look like this
	z.Close()
	return b.Bytes()
}

func TestEncrypted(t *testing.T) {
	text := bytes.Repeat([]byte("2026 年度報表，合計 1234 元\r\n"), 20000)
	mixed := func(b []byte, step int) []byte { // every other block encrypted
		b = bytes.Clone(b)
		for i := step; i < len(b); i += 2 * step {
			rand.Read(b[i:min(i+step, len(b))])
		}
		return b
	}
	d := docx(300_000)
	keepHead := append(bytes.Clone(d[:4096]), rnd(len(d)-4096)...)
	jpg := append([]byte("\xff\xd8\xff\xe0"), rnd(200_000)...)
	pdf := append(append([]byte("%PDF-1.7\n"), rnd(200_000)...), "\n%%EOF"...)
	for _, c := range []struct {
		what, name string
		old, now   []byte
		want       bool
	}{
		{"text encrypted", "a.txt", text, rnd(len(text)), true},
		{"small text encrypted", "a.txt", text[:900], rnd(912), true},
		{"document encrypted", "a.docx", d, rnd(len(d)), true},
		{"picture encrypted", "a.jpg", jpg, rnd(len(jpg)), true},
		{"header kept", "a.docx", d, keepHead, true},
		{"pdf with header kept", "a.pdf", pdf, append([]byte("%PDF-1.7\n"), rnd(200_000)...), true},
		{"every other block", "a.csv", text, mixed(text, fpPart), true},
		{"new file, name lies", "a.xlsx", nil, rnd(50_000), true},
		{"text edited", "a.txt", text, append([]byte("新的一行\n"), text...), false},
		{"document saved", "a.docx", d, docx(310_000), false},
		{"document with a password", "a.docx", d, append([]byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"), rnd(300_000)...), false},
		{"picture replaced", "a.jpg", jpg, append([]byte("\xff\xd8\xff\xe1"), rnd(150_000)...), false},
		{"key container changed", "a.hc", rnd(100_000), rnd(100_000), false},
		{"new unknown file", "a.bin", nil, rnd(50_000), false},
		{"unchanged", "a.txt", text, text, false},
		{"emptied", "a.txt", text, nil, false},
	} {
		var old *fprint
		if c.old != nil {
			p := printOf(t, c.old)
			old = &p
		}
		now := printOf(t, c.now)
		if got := encrypted(c.name, old, now); got != c.want {
			t.Errorf("%s: %v (was %+v, is %+v)", c.what, got, old, now)
		}
	}
}

func TestNoisy(t *testing.T) {
	for _, n := range []int{512, 1000, 4096, fpPart} {
		miss := 0
		for range 300 {
			if !noisy(rnd(n)) {
				miss++
			}
		}
		if miss > 20 { // of small files only
			t.Errorf("%d bytes: %d of 300 not seen as random", n, miss)
		}
		if noisy([]byte(strings.Repeat("報表 abc 123\n", n))[:n]) {
			t.Errorf("%d bytes of text seen as random", n)
		}
	}
}

func TestCountNoise(t *testing.T) {
	w, now := writer{"user", "test-amy"}, time.Now()
	for i := range noiseLimit - 1 {
		if countNoise(w, string(rune('a'+i)), now, noiseWindow) != nil {
			t.Fatal("too early")
		}
	}
	if countNoise(w, "a", now, noiseWindow) != nil {
		t.Fatal("same file counted twice")
	}
	if len(countNoise(w, "z", now, noiseWindow)) != noiseLimit {
		t.Fatal("no alarm")
	}
	for i := range noiseLimit * 2 {
		if countNoise(w, string(rune('A'+i)), now.Add(time.Duration(i)*2*time.Minute), noiseWindow) != nil {
			t.Fatal("alarm for slow changes")
		}
	}
}

func TestVersions(t *testing.T) {
	now := time.Now()
	s := verState{first: now, last: now}
	if s.due(now.Add(time.Second), time.Minute) || !s.due(now.Add(verQuiet), time.Minute) {
		t.Error("pause")
	}
	s = verState{first: now, last: now.Add(29 * time.Second)}
	if !s.due(now.Add(verLate), time.Minute) {
		t.Error("constant writing must not hold it back")
	}
	s.taken = now
	if s.due(now.Add(verLate), time.Minute) {
		t.Error("too often")
	}
	var l []Snap
	for i := range 60 * 24 * 40 {
		at := now.Add(-time.Duration(i) * time.Minute)
		l = append(l, Snap{Name: at.UTC().Format(snapFormat), Time: at, Ver: true})
	}
	n := len(l) - len(dropVersions(l, now))
	if n < 250 || n > 300 {
		t.Errorf("%d versions stay", n)
	}
	l[5000].Ver, l[5001].Left = false, 5
	for _, x := range dropVersions(l, now) {
		if x == l[5000].Name || x == l[5001].Name {
			t.Error("dropped a snapshot that is no version, or protected")
		}
	}
	u := &User{Name: "bob", Groups: []string{"acc"}}
	h := &Share{Lock: LockPolicy{On: true, Readers: []string{"g:acc"}}}
	if !mayOpenSnaps(u, h) || mayOpenSnaps(&User{Name: "eve"}, h) {
		t.Error("who may open snapshots")
	}
}
