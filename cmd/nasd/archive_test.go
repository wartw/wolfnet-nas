package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestResume(t *testing.T) {
	w, d := testWorker(t)
	body := strings.Repeat("0123456789", 1000)
	send := func(at int, b string, short int, extra string) (int, map[string]any) {
		q := url.Values{"path": {"/docs/影片.mp4"}, "size": {strconv.Itoa(len(body))}, "mtime": {"1700000000000"}, "at": {strconv.Itoa(at)}}
		r := httptest.NewRequest("PUT", "/part?"+q.Encode()+extra, io.MultiReader(strings.NewReader(b), &broken{short > 0}))
		rec := httptest.NewRecorder()
		w.partPut(rec, r)
		m := map[string]any{}
		json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	info := func() float64 {
		rec := httptest.NewRecorder()
		q := url.Values{"path": {"/docs/影片.mp4"}, "size": {strconv.Itoa(len(body))}, "mtime": {"1700000000000"}}
		w.partInfo(rec, httptest.NewRequest("GET", "/part?"+q.Encode(), nil))
		m := map[string]any{}
		json.Unmarshal(rec.Body.Bytes(), &m)
		return m["have"].(float64)
	}
	if _, m := send(0, body[:3000], 1, ""); m["have"] != 3000.0 { // the line breaks here
		t.Fatal("first piece", m)
	}
	f := filepath.Join(d, "docs", "影片.mp4")
	if _, err := os.Stat(f); err == nil {
		t.Error("half a file is visible")
	}
	if info() != 3000 {
		t.Error("have", info())
	}
	if _, m := send(1000, "wrong", 0, ""); m["have"] != 3000.0 {
		t.Error("wrote at the wrong place", m)
	}
	if _, m := send(3000, body[3000:]+"more", 0, ""); m["done"] != true {
		t.Error("end", m)
	}
	b, err := os.ReadFile(f)
	i, _ := os.Stat(f)
	if err != nil || string(b) != body || i.ModTime().Unix() != 1700000000 {
		t.Error("content", err, len(b))
	}
	if c, _ := send(0, body, 0, ""); c != 409 {
		t.Error("silent overwrite", c)
	}
	if _, m := send(0, body, 0, "&overwrite=1"); m["done"] != true {
		t.Error("overwrite", m)
	}
	l, _ := filepath.Glob(filepath.Join(d, "docs", ".~upload-*"))
	if len(l) > 0 {
		t.Error("left", l)
	}
	old := filepath.Join(d, "docs", ".~upload-r-aa")
	os.WriteFile(old, nil, 0o600)
	os.Chtimes(old, time.Now(), time.Now().Add(-8*24*time.Hour))
	w.list(httptest.NewRecorder(), httptest.NewRequest("GET", "/list?path=/docs", nil))
	if _, err := os.Stat(old); err == nil {
		t.Error("an old piece stays")
	}
}

type broken struct{ on bool }

func (b *broken) Read([]byte) (int, error) {
	if b.on {
		return 0, io.ErrUnexpectedEOF
	}
	return 0, io.EOF
}

func TestArchives(t *testing.T) {
	if _, err := exec.LookPath("bsdtar"); err != nil {
		t.Skip("no bsdtar")
	}
	w, d := testWorker(t)
	doc := filepath.Join(d, "docs")
	run := func(q arcReq) arcJob {
		t.Helper()
		j, err := w.startArc(q)
		if err != nil {
			return arcJob{State: "failed", Error: err.Error()}
		}
		for range 200 {
			arcs.Lock()
			c := *j
			arcs.Unlock()
			if c.State != "running" {
				return c
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("does not end")
		return arcJob{}
	}
	os.MkdirAll(doc+"/資料/子", 0o755)
	os.WriteFile(doc+"/資料/子/中文.txt", []byte("內容"), 0o600)
	os.WriteFile(doc+"/資料/@evil", []byte("x"), 0o644)
	os.WriteFile(doc+"/@evil", []byte("y"), 0o644)
	for _, f := range []string{"zip", "7z", "tar.gz"} {
		q := arcReq{Op: "compress", Paths: []string{"/docs/資料", "/docs/@evil"}, Dest: "/docs", Name: "備份", Format: f}
		if f == "zip" {
			q.Password = "祕密 pw"
		}
		j := run(q)
		if j.State != "done" || j.Path != "/docs/備份."+f {
			t.Fatal(f, j)
		}
		x := arcReq{Op: "extract", Paths: []string{j.Path}, Dest: "/docs"}
		if f == "zip" {
			if k := run(x); k.State != "failed" || !strings.Contains(k.Error, "密碼") {
				t.Error("without the password", k)
			}
			x.Password = q.Password
		}
		k := run(x)
		b, _ := os.ReadFile(filepath.Join(d, k.Path, "資料/子/中文.txt"))
		if k.State != "done" || string(b) != "內容" {
			t.Error(f, k)
		}
		if i, err := os.Stat(filepath.Join(d, k.Path, "資料/子/中文.txt")); err != nil || i.Mode().Perm() != 0o660 {
			t.Error("rights", i, err)
		}
	}
	// Names from Windows, a folder of its own, and one that wants out.
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, n := range []string{"\xb4\xfa\xb8\xd5/\xa4\xa4\xa4\xe5\xa5\\.txt"} {
		o, _ := z.CreateHeader(&zip.FileHeader{Name: n, NonUTF8: true})
		o.Write([]byte("hi"))
	}
	z.Close()
	os.WriteFile(doc+"/win.zip", b.Bytes(), 0o644)
	if j := run(arcReq{Op: "extract", Paths: []string{"/docs/win.zip"}, Dest: "/docs"}); j.Path != "/docs/測試" {
		t.Error("Big5", j)
	}
	if _, err := os.Stat(doc + "/測試/中文功.txt"); err != nil {
		t.Error(err)
	}
	b.Reset()
	z = zip.NewWriter(&b)
	o, _ := z.Create("../../escape.txt")
	o.Write([]byte("bad"))
	h := &zip.FileHeader{Name: "l"}
	h.SetMode(fs.ModeSymlink | 0o777)
	o, _ = z.CreateHeader(h)
	o.Write([]byte(d))
	o, _ = z.Create("l/through.txt")
	o.Write([]byte("bad"))
	z.Close()
	os.WriteFile(doc+"/evil.zip", b.Bytes(), 0o644)
	run(arcReq{Op: "extract", Paths: []string{"/docs/evil.zip"}, Dest: "/docs"})
	for _, n := range []string{"escape.txt", "through.txt", "docs/escape.txt"} {
		if _, err := os.Stat(filepath.Join(d, n)); err == nil {
			t.Error("left the folder:", n)
		}
	}
	os.WriteFile(doc+"/bad.zip", []byte("nothing"), 0o644)
	if j := run(arcReq{Op: "extract", Paths: []string{"/docs/bad.zip"}, Dest: "/docs"}); j.State != "failed" {
		t.Error("broken archive", j)
	}
	if j := run(arcReq{Op: "extract", Paths: []string{"/docs/win.zip"}, Dest: "/ro"}); j.State != "failed" {
		t.Error("read-only share", j)
	}
	if l, _ := filepath.Glob(doc + "/.~upload-*"); len(l) > 0 {
		t.Error("left", l)
	}
}
