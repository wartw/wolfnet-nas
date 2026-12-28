package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// bstore is the restic REST server for one computer that is backed up here. It
// only takes new files: a computer that was broken into can neither remove
// nor replace what it sent before. The NAS itself removes old versions, on
// the disk.
type bstore struct {
	dir  string // of the repository
	full func(n int64) error
}

var (
	bTypes   = []string{"data", "keys", "locks", "snapshots", "index"}
	reBlob   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errThere = errors.New("exists")
)

const restV2 = "application/vnd.x.restic.rest.v2"

// where is the place of a file; restic opens the same layout from the disk.
func (b bstore) where(typ, name string) string {
	if typ == "data" {
		return filepath.Join(b.dir, typ, name[:2], name)
	}
	return filepath.Join(b.dir, typ, name)
}

// make prepares an empty repository.
func (b bstore) make() error {
	for _, t := range bTypes {
		if err := os.MkdirAll(filepath.Join(b.dir, t), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// ServeHTTP gets the path below the repository.
func (b bstore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.Trim(r.URL.Path, "/")
	typ, name, sub := strings.Cut(p, "/")
	switch {
	case p == "" && r.Method == "POST" && r.FormValue("create") == "true":
		if err := b.make(); err != nil {
			http.Error(w, "cannot create", 500)
		}
	case p == "config":
		b.file(w, r, "config", "", filepath.Join(b.dir, "config"))
	case !sub && isType(typ) && r.Method == "GET":
		b.list(w, r, typ)
	case sub && isType(typ) && reBlob.MatchString(name):
		b.file(w, r, typ, name, b.where(typ, name))
	default:
		http.NotFound(w, r)
	}
}

func isType(t string) bool {
	for _, x := range bTypes {
		if x == t {
			return true
		}
	}
	return false
}

func (b bstore) list(w http.ResponseWriter, r *http.Request, typ string) {
	type entry struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	out := []entry{}
	dirs := []string{filepath.Join(b.dir, typ)}
	if typ == "data" {
		d, err := os.ReadDir(dirs[0])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		dirs = nil
		for _, e := range d {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(b.dir, typ, e.Name()))
			}
		}
	}
	for _, d := range dirs {
		es, err := os.ReadDir(d)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		for _, e := range es {
			if fi, err := e.Info(); err == nil && reBlob.MatchString(e.Name()) {
				out = append(out, entry{e.Name(), fi.Size()})
			}
		}
	}
	if r.Header.Get("Accept") == restV2 {
		w.Header().Set("Content-Type", restV2)
		json.NewEncoder(w).Encode(out)
		return
	}
	names := make([]string, len(out))
	for i, e := range out {
		names[i] = e.Name
	}
	w.Header().Set("Content-Type", "application/vnd.x.restic.rest.v1")
	json.NewEncoder(w).Encode(names)
}

func (b bstore) file(w http.ResponseWriter, r *http.Request, typ, name, f string) {
	switch r.Method {
	case "GET", "HEAD":
		o, err := os.Open(f)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer o.Close()
		fi, err := o.Stat()
		if err != nil {
			http.Error(w, "cannot read", 500)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", fi.ModTime(), o)
	case "POST":
		if b.full != nil && typ != "locks" {
			if err := b.full(max(r.ContentLength, 0)); err != nil {
				http.Error(w, err.Error(), http.StatusInsufficientStorage)
				return
			}
		}
		switch err := b.save(r.Body, name, f); {
		case errors.Is(err, errThere):
			http.Error(w, "exists already", http.StatusForbidden)
		case err != nil:
			http.Error(w, "not stored", 500)
		}
	case "DELETE":
		// Locks come and go with every run. Nothing else goes.
		if typ != "locks" {
			http.Error(w, "append only", http.StatusForbidden)
			return
		}
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			http.Error(w, "not removed", 500)
		}
	default:
		http.Error(w, "Method Not Allowed", 405)
	}
}

// save writes a file whole or not at all. The name of a file is its hash.
func (b bstore) save(r io.Reader, name, f string) error {
	if _, err := os.Lstat(f); err == nil {
		return errThere
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return err
	}
	t, err := os.CreateTemp(filepath.Dir(f), "tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(t.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(t, h), r)
	if err == nil && name != "" && hex.EncodeToString(h.Sum(nil)) != name {
		err = errors.New("damaged on the way")
	}
	if err == nil {
		err = t.Sync()
	}
	if e := t.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	// Link does not replace a file that arrived at the same time.
	if err := os.Link(t.Name(), f); errors.Is(err, os.ErrExist) {
		return errThere
	} else if err != nil {
		return err
	}
	return nil
}
