package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The page asks once before an upload and creates empty folders. Neither may
// leave the folder that was chosen, or show a share that is read-only.

func askHave(t *testing.T, w *worker, dest string, names ...string) (int, map[string]haveFile, int64) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"dest": dest, "names": names})
	rec := httptest.NewRecorder()
	w.have(rec, httptest.NewRequest("POST", "/have", bytes.NewReader(b)))
	var out struct {
		Free int64
		Have []haveFile
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	m := map[string]haveFile{}
	for _, f := range out.Have {
		m[f.Name] = f
	}
	return rec.Code, m, out.Free
}

func TestHave(t *testing.T) {
	w, d := testWorker(t)
	os.MkdirAll(filepath.Join(d, "docs", "trip", "day 1"), 0o755)
	f := filepath.Join(d, "docs", "trip", "day 1", "一.jpg")
	os.WriteFile(f, []byte("12345"), 0o644)
	at := time.UnixMilli(1700000000123)
	os.Chtimes(f, at, at)
	code, m, free := askHave(t, w, "/docs", "a.txt", "none.txt", "trip/day 1/一.jpg", "trip/day 1", "gone/b.txt", "gone/c.txt")
	if code != 200 || len(m) != 3 || free <= 0 {
		t.Fatal(code, m, free)
	}
	if x := m["trip/day 1/一.jpg"]; x.Size != 5 || x.Mtime != 1700000000123 || x.Dir || x.Lock {
		t.Errorf("%+v", x)
	}
	if !m["trip/day 1"].Dir {
		t.Error("a folder was not seen as one")
	}
	if code, m, _ := askHave(t, w, "/docs/trip", "../a.txt", "../../ro/a.txt", "../../outside.txt", "/../a.txt"); code != 200 || len(m) != 0 {
		t.Error("looked outside the chosen folder:", code, m)
	}
	if code, m, _ := askHave(t, w, "/docs", "up/outside.txt"); code != 200 || len(m) != 0 {
		t.Error("followed a link out of the share:", code, m)
	}
	for dest, want := range map[string]int{"/ro": 403, "/nothing": 404, "/docs/a.txt": 400, "/docs/gone": 404, "/": 404} {
		if code, _, _ := askHave(t, w, dest, "a.txt"); code != want {
			t.Errorf("%s: %d, not %d", dest, code, want)
		}
	}
}

func TestMkdirs(t *testing.T) {
	w, d := testWorker(t)
	if r := post(w, opReq{Op: "mkdirs", Paths: []string{"/docs/trip/empty/deep", "/docs/trip", "/docs/trip/empty/deep"}}); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	if i, err := os.Stat(filepath.Join(d, "docs", "trip", "empty", "deep")); err != nil || !i.IsDir() {
		t.Error(err)
	}
	for _, p := range []string{"/ro/x", "/docs/up/x", "/docs/a.txt/x", "/docs/" + uploadTmp + "x", "/docs/" + strings.Repeat("長", 90)} {
		if r := post(w, opReq{Op: "mkdirs", Paths: []string{p}}); r.Code == 200 {
			t.Error("created", p)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "x")); err == nil {
		t.Error("left the share")
	}
}

func TestUploadRefusals(t *testing.T) {
	w, d := testWorker(t)
	os.Mkdir(filepath.Join(d, "docs", "dir"), 0o755)
	send := func(p, extra string) (int, string, int) {
		b := strings.NewReader(strings.Repeat("x", 1<<20))
		rec := httptest.NewRecorder()
		w.put(rec, httptest.NewRequest("PUT", "/put?"+url.Values{"path": {p}}.Encode()+extra, io.MultiReader(b)))
		return rec.Code, rec.Body.String(), b.Len()
	}
	for _, c := range []struct {
		path, extra, says string
		code              int
	}{
		{"/docs/a.txt", "", "同名", 409},
		{"/docs/a.txt/b.txt", "&mkdir=1", "種類不同", 400},
		{"/docs/dir", "&overwrite=1", "同名", 0},
		{"/docs/" + strings.Repeat("長", 90) + ".txt", "", "太長", 400},
		{"/docs/" + uploadTmp + "mine", "", "權限", 403},
		{"/ro/new.txt", "", "權限", 403},
	} {
		code, says, rest := send(c.path, c.extra)
		if code == 200 || c.code != 0 && code != c.code || !strings.Contains(says, c.says) {
			t.Errorf("%s: %d %s", c.path, code, says)
		}
		if rest != 0 {
			t.Errorf("%s: the browser would see a broken line, %d bytes were not read", c.path, rest)
		}
	}
	es, _ := os.ReadDir(filepath.Join(d, "docs"))
	if slices.ContainsFunc(es, func(e os.DirEntry) bool { return hidden(e.Name()) }) {
		t.Error("a temporary file was left behind")
	}
	rec := httptest.NewRecorder()
	w.partInfo(rec, httptest.NewRequest("GET", "/part?path=/docs/a.txt&size=9&mtime=1", nil))
	if s := rec.Body.String(); !strings.Contains(s, `"size":5`) || !strings.Contains(s, `"dir":false`) || !strings.Contains(s, `"mtime":`) {
		t.Error(s)
	}
}
