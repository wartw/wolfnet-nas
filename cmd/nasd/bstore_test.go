package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreOnlyAdds(t *testing.T) {
	b := bstore{dir: filepath.Join(t.TempDir(), "repo")}
	do := func(m, p, body string) int {
		w := httptest.NewRecorder()
		b.ServeHTTP(w, httptest.NewRequest(m, p, strings.NewReader(body)))
		return w.Code
	}
	if c := do("POST", "/?create=true", ""); c != 200 {
		t.Fatal(c)
	}
	h := sha256.Sum256([]byte("abc"))
	n := hex.EncodeToString(h[:])
	for _, x := range []struct {
		m, p, b string
		c       int
	}{
		{"POST", "/config", "x", 200}, {"POST", "/config", "y", 403}, {"DELETE", "/config", "", 403},
		{"POST", "/data/" + n, "abd", 500}, {"POST", "/data/" + n, "abc", 200}, {"POST", "/data/" + n, "abc", 403}, {"DELETE", "/data/" + n, "", 403},
		{"POST", "/snapshots/" + n, "abc", 200}, {"DELETE", "/snapshots/" + n, "", 403},
		{"POST", "/locks/" + n, "abc", 200}, {"DELETE", "/locks/" + n, "", 200},
		{"GET", "/data/" + n, "", 200}, {"GET", "/data/../config", "", 404}, {"GET", "/other/" + n, "", 404}, {"DELETE", "/", "", 404},
	} {
		if c := do(x.m, x.p, x.b); c != x.c {
			t.Errorf("%s %s: %d, want %d", x.m, x.p, c, x.c)
		}
	}
	if m, _ := filepath.Glob(b.dir + "/data/*/tmp-*"); len(m) != 0 {
		t.Error("left over:", m)
	}
}

// With restic at hand, the whole way: back up through the server, read from the disk.
func TestStoreWithRestic(t *testing.T) {
	bin := os.Getenv("RESTIC")
	if bin == "" {
		t.Skip("RESTIC is not set")
	}
	d := t.TempDir()
	b := bstore{dir: d + "/repo"}
	srv := httptest.NewServer(http.StripPrefix("/r", b))
	defer srv.Close()
	r := func(repo string, a ...string) string {
		c := exec.Command(bin, a...)
		c.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD=x", "RESTIC_CACHE_DIR="+d+"/cache", "NO_PROXY=127.0.0.1")
		o, err := c.CombinedOutput()
		if err != nil {
			t.Errorf("%v: %v\n%s", a, err, o)
		}
		return string(o)
	}
	far := "rest:" + srv.URL + "/r/"
	os.WriteFile(d+"/f", []byte("hello"), 0o600)
	r(far, "init")
	r(far, "backup", d+"/f")
	r(far, "backup", d+"/f")
	if o := r(b.dir, "dump", "latest", d+"/f"); !strings.Contains(o, "hello") {
		t.Error(o)
	}
	r(b.dir, "check", "--read-data")
	r(b.dir, "forget", "--keep-last", "1", "--prune")
}
