package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	w, d := testWorker(t)
	srv := httptest.NewServer(http.HandlerFunc(w.watch))
	defer srv.Close()
	r, err := http.Get(srv.URL + "/?path=/docs")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	l := make(chan string, 10)
	go func() {
		s := bufio.NewScanner(r.Body)
		for s.Scan() {
			l <- s.Text()
		}
	}()
	next := func(wait time.Duration) string {
		select {
		case s := <-l:
			return s
		case <-time.After(wait):
			return "nothing"
		}
	}
	if s := next(time.Second); s != "ready" {
		t.Fatal(s)
	}
	os.WriteFile(filepath.Join(d, "docs", ".~upload-r-1"), []byte("x"), 0o600)
	if s := next(700 * time.Millisecond); s != "nothing" {
		t.Error("told of a hidden file:", s)
	}
	os.WriteFile(filepath.Join(d, "docs", "new.txt"), []byte("x"), 0o600)
	if s := next(time.Second); s != "changed" {
		t.Error(s)
	}
}

func TestEmptyShare(t *testing.T) {
	d := t.TempDir()
	if !emptyShare(d) {
		t.Error("empty")
	}
	for _, n := range []string{recycleDir, ".snapshots", metaDir} {
		os.Mkdir(filepath.Join(d, n), 0o700)
	}
	if !emptyShare(d) {
		t.Error("only our own folders")
	}
	os.WriteFile(filepath.Join(d, "a"), nil, 0o600)
	if emptyShare(d) {
		t.Error("has a file")
	}
}
