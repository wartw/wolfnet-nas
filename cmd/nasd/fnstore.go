package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

/*
The files of a function

"nasd fn-store" is a process of its own for each function that may use S3
buckets or folders. It runs under the account of the administrator who owns the
function, never as root, and it holds the S3 key, which the function never sees.
It speaks the small HTTP protocol of workerd's `bucket` service (see
src/workerd/server/server/services/bucket.rs there), so the function gets R2's
own API. A bucket goes to the S3 server of the NAS; a folder is read directly,
and every file is one object.
*/

type storeBind struct {
	Bind   string `json:"bind"`
	Bucket string `json:"bucket,omitempty"`
	Dir    string `json:"dir,omitempty"`
	RW     bool   `json:"rw"`
}

type storeConf struct {
	ID     string      `json:"id"`
	S3     string      `json:"s3"` // address of the S3 server
	Region string      `json:"region"`
	Access string      `json:"access"`
	Secret string      `json:"secret"`
	Binds  []storeBind `json:"binds"`
}

type refusal struct {
	status int
	code   string
	msg    string
}

func (r refusal) Error() string { return r.code + ": " + r.msg }

func refuse(status int, code, msg string) error { return refusal{status, code, msg} }

// object is what both kinds of store tell about one file.
type object struct {
	Key      string `json:"key"`
	Size     int64  `json:"size"`
	ETag     string `json:"etag"`
	Version  string `json:"version"`
	Modified int64  `json:"modified"` // milliseconds
	head     http.Header
}

type listing struct {
	Objects  []object `json:"objects"`
	Prefixes []string `json:"prefixes"`
	Token    *string  `json:"token"`
	Order    string   `json:"order"`
}

type s3Part struct {
	Part int    `json:"part"`
	ETag string `json:"etag"`
	Size int64  `json:"size"`
}

type listAsk struct {
	prefix, after, delim, token string
	max                         int
}

type store interface {
	get(w http.ResponseWriter, r *http.Request, key string) error
	put(r *http.Request, key string) (object, error)
	remove(key string) error
	list(q listAsk) (listing, error)
	begin(r *http.Request, key string) (string, error)
	part(r *http.Request, key, id string, n int) (string, error)
	parts(key, id string) ([]s3Part, error)
	complete(key, id string, l []s3Part) (object, error)
	abort(key, id string) error
}

func storeMain() error {
	syscall.Umask(0o007)
	if os.Getuid() == 0 {
		return errors.New("fn-store must not run as root")
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "conf"))
	if err != nil {
		return err
	}
	var c storeConf
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	l, err := net.FileListener(os.NewFile(3, "listener"))
	if err != nil {
		return err
	}
	return http.Serve(l, storeHandler(c))
}

type storeServer struct {
	m  map[string]store
	rw map[string]bool
}

func storeHandler(c storeConf) http.Handler {
	s := storeServer{map[string]store{}, map[string]bool{}}
	for _, b := range c.Binds {
		s.rw[b.Bind] = b.RW
		if b.Bucket != "" {
			s.m[b.Bind] = &s3Store{c, b.Bucket, &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, MaxIdleConnsPerHost: 16, DisableCompression: true}}}
			continue
		}
		r, err := os.OpenRoot(b.Dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fn-store:", err)
			continue
		}
		s.m[b.Bind] = &dirStore{r, c.ID}
	}
	return s
}

func (s storeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := s.serve(w, r)
	if err == nil {
		return
	}
	var f refusal
	if !errors.As(err, &f) {
		f = refusal{500, "InternalError", err.Error()}
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR):
			f = refusal{404, "NoSuchKey", "no such key"}
		case errors.Is(err, fs.ErrPermission):
			f = refusal{403, "AccessDenied", "沒有權限"}
		case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
			f = refusal{507, "InsufficientStorage", "儲存空間不足"}
		}
		if f.status != 404 {
			fmt.Fprintln(os.Stderr, r.Method, r.URL.Path, err)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.status)
	json.NewEncoder(w).Encode(map[string]string{"code": f.code, "message": f.msg})
}

func (s storeServer) serve(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	full := strings.TrimPrefix(r.URL.Path, "/")
	if full == "" {
		if !q.Has("list") {
			return refuse(404, "NoSuchKey", "no key")
		}
		name, prefix, _ := strings.Cut(q.Get("prefix"), "/")
		st := s.m[name]
		if st == nil {
			return refuse(404, "NoSuchBucket", name)
		}
		a := listAsk{prefix: prefix, after: strings.TrimPrefix(q.Get("start-after"), name+"/"), delim: q.Get("delimiter"), token: q.Get("token"), max: 1000}
		if n, err := strconv.Atoi(q.Get("max")); err == nil && n > 0 && n < 1000 {
			a.max = n
		}
		l, err := st.list(a)
		if err != nil {
			return err
		}
		l.Order = "utf-8"
		if l.Objects == nil {
			l.Objects = []object{}
		}
		if l.Prefixes == nil {
			l.Prefixes = []string{}
		}
		for i := range l.Objects {
			l.Objects[i].Key = name + "/" + l.Objects[i].Key
		}
		for i := range l.Prefixes {
			l.Prefixes[i] = name + "/" + l.Prefixes[i]
		}
		wjson(w, l)
		return nil
	}
	name, key, _ := strings.Cut(full, "/")
	st := s.m[name]
	if st == nil || key == "" {
		return refuse(404, "NoSuchKey", full)
	}
	if slices.ContainsFunc(strings.Split(key, "/"), func(p string) bool { return p == "." || p == ".." }) || strings.ContainsRune(key, 0) {
		return refuse(400, "InvalidObjectName", key)
	}
	id := q.Get("upload")
	reads := r.Method == "GET" || r.Method == "HEAD"
	if !reads && !s.rw[name] {
		return refuse(403, "AccessDenied", name+" 是唯讀的")
	}
	written := func(o object, err error) error {
		if err == nil {
			o.describe(w.Header())
		}
		return err
	}
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		id, err := st.begin(r, key)
		if err == nil {
			wjson(w, map[string]string{"uploadId": id})
		}
		return err
	case r.Method == "PUT" && id != "":
		n, err := strconv.Atoi(q.Get("part"))
		if err != nil {
			return refuse(400, "InvalidArgument", "part=<n>")
		}
		tag, err := st.part(r, key, id, n)
		if err == nil {
			wjson(w, map[string]string{"etag": tag})
		}
		return err
	case r.Method == "GET" && id != "":
		l, err := st.parts(key, id)
		if err == nil {
			wjson(w, append([]s3Part{}, l...))
		}
		return err
	case r.Method == "POST" && id != "":
		var l []s3Part
		if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&l) != nil {
			return refuse(400, "MalformedXML", "expected [{part, etag}]")
		}
		return written(st.complete(key, id, l))
	case r.Method == "DELETE" && id != "":
		if err := st.abort(key, id); err != nil {
			return err
		}
	case reads:
		return st.get(w, r, key)
	case r.Method == "PUT":
		return written(st.put(r, key))
	case r.Method == "DELETE":
		if err := st.remove(key); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	default:
		return refuse(501, "NotImplemented", r.Method)
	}
	w.WriteHeader(204)
	return nil
}

func (o object) describe(h http.Header) {
	h.Set("ETag", `"`+o.ETag+`"`)
	h.Set("X-Version", o.Version)
	h.Set("X-Modified", strconv.FormatInt(o.Modified, 10))
	h.Set("Last-Modified", time.UnixMilli(o.Modified).UTC().Format(http.TimeFormat))
	for k, v := range o.head {
		h[k] = v
	}
}

var contentHeaders = []string{"Content-Type", "Content-Language", "Content-Disposition", "Content-Encoding", "Cache-Control"}

// ---- a folder ----

const (
	fnMetaAttr  = "user.nas.r2" // metadata that R2 keeps with an object
	fnWroteAttr = "user.nas.fn" // "<function> <size> <mtime>": written by a function
	dirMax      = 200000
)

type dirStore struct {
	root *os.Root
	id   string
}

// fnHidden are names that belong to the NAS and not to the person.
func fnHidden(n string) bool {
	return hidden(n) || n == recycleDir || n == metaDir || n == ".snapshots"
}

func dirKey(key string) error {
	if !fs.ValidPath(key) || slices.ContainsFunc(strings.Split(key, "/"), fnHidden) {
		return refuse(400, "InvalidObjectName", key)
	}
	return nil
}

func fileObject(key string, i fs.FileInfo) object {
	v := fmt.Sprintf("%x-%x", i.ModTime().UnixNano(), i.Size())
	return object{Key: key, Size: i.Size(), ETag: v, Version: v, Modified: i.ModTime().UnixMilli()}
}

func (d *dirStore) open(key string) (*os.File, object, error) {
	if err := dirKey(key); err != nil {
		return nil, object{}, err
	}
	f, err := d.root.OpenFile(key, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, object{}, err
	}
	i, err := f.Stat()
	if err == nil && !i.Mode().IsRegular() {
		err = fs.ErrNotExist
	}
	if err != nil {
		f.Close()
		return nil, object{}, err
	}
	o := fileObject(key, i)
	o.head = http.Header{}
	b := make([]byte, 64<<10)
	if n, err := unix.Fgetxattr(int(f.Fd()), fnMetaAttr, b); err == nil {
		var h map[string]string
		if json.Unmarshal(b[:n], &h) == nil {
			for k, v := range h {
				o.head.Set(k, v)
			}
		}
	}
	if o.head.Get("Content-Type") == "" {
		if t := mime.TypeByExtension(strings.ToLower(path.Ext(key))); t != "" {
			o.head.Set("Content-Type", t)
		}
	}
	return f, o, nil
}

func (d *dirStore) get(w http.ResponseWriter, r *http.Request, key string) error {
	f, o, err := d.open(key)
	if err != nil {
		return err
	}
	defer f.Close()
	from, n, partial, err := oneRange(r.Header.Get("Range"), o.Size)
	if err != nil {
		return err
	}
	o.describe(w.Header())
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, from+n-1, o.Size))
		w.WriteHeader(206)
	}
	if r.Method != "HEAD" {
		io.Copy(w, io.NewSectionReader(f, from, n))
	}
	return nil
}

// oneRange reads "bytes=a-b", "bytes=a-" or "bytes=-n".
func oneRange(h string, size int64) (from, n int64, partial bool, err error) {
	if h == "" {
		return 0, size, false, nil
	}
	bad := refuse(416, "InvalidRange", h)
	s, ok := strings.CutPrefix(h, "bytes=")
	a, b, ok2 := strings.Cut(s, "-")
	if !ok || !ok2 {
		return 0, 0, false, bad
	}
	if a == "" {
		k, err := strconv.ParseInt(b, 10, 64)
		if err != nil || k <= 0 || size == 0 {
			return 0, 0, false, bad
		}
		k = min(k, size)
		return size - k, k, true, nil
	}
	from, err = strconv.ParseInt(a, 10, 64)
	if err != nil || from >= size {
		return 0, 0, false, bad
	}
	to := size - 1
	if b != "" {
		x, err := strconv.ParseInt(b, 10, 64)
		if err != nil || x < from {
			return 0, 0, false, bad
		}
		to = min(to, x)
	}
	return from, to - from + 1, true, nil
}

// put writes beside the file and gives it its name at the end, so that nobody
// ever sees half of it.
func (d *dirStore) put(r *http.Request, key string) (object, error) {
	if err := dirKey(key); err != nil {
		return object{}, err
	}
	if m, absent := r.Header.Get("If-Match"), r.Header.Get("If-None-Match"); m != "" || absent != "" {
		i, err := d.root.Stat(key)
		if err == nil && absent != "" || m != "" && (err != nil || fileObject(key, i).Version != m) {
			return object{}, refuse(412, "PreconditionFailed", key)
		}
	}
	dir := path.Dir(key)
	if err := d.root.MkdirAll(dir, 0o770); err != nil {
		return object{}, err
	}
	tmp := path.Join(dir, uploadTmp+randHex(8))
	f, err := d.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o660)
	if err != nil {
		return object{}, err
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			d.root.Remove(tmp)
		}
	}()
	n, err := io.Copy(f, r.Body)
	if err != nil {
		return object{}, err
	}
	if r.ContentLength >= 0 && n != r.ContentLength {
		return object{}, io.ErrUnexpectedEOF
	}
	keep := map[string]string{}
	for k, v := range r.Header {
		if strings.HasPrefix(k, "X-Meta-") || slices.Contains(contentHeaders, k) {
			keep[k] = v[0]
		}
	}
	if len(keep) > 0 {
		b, _ := json.Marshal(keep)
		if err := unix.Fsetxattr(int(f.Fd()), fnMetaAttr, b, 0); errors.Is(err, unix.E2BIG) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.ERANGE) {
			return object{}, refuse(400, "MetadataTooLarge", "這個檔案的附加資料太大")
		}
	}
	i, err := f.Stat()
	if err != nil {
		return object{}, err
	}
	unix.Fsetxattr(int(f.Fd()), fnWroteAttr, []byte(wroteMark(d.id, i)), 0)
	if err := f.Sync(); err != nil {
		return object{}, err
	}
	if old, err := d.root.Lstat(key); err == nil && old.IsDir() {
		return object{}, refuse(400, "InvalidObjectName", "已有同名的資料夾")
	}
	if err := d.root.Rename(tmp, key); err != nil {
		return object{}, err
	}
	ok = true
	return fileObject(key, i), nil
}

// wroteMark lets nasd tell the files of a function from those of people, so
// that a function which writes into the folder it watches does not call itself
// for ever. Once somebody changes the file, the mark no longer fits.
func wroteMark(id string, i fs.FileInfo) string {
	return fmt.Sprint(id, " ", i.Size(), " ", i.ModTime().UnixNano())
}

func (d *dirStore) remove(key string) error {
	if err := dirKey(key); err != nil {
		return err
	}
	if i, err := d.root.Lstat(key); err != nil || i.IsDir() {
		return err // R2 knows no folders, so there is nothing to delete
	}
	return d.root.Remove(key)
}

var errFull = errors.New("too many files")

// walkFiles names the regular files below dir. With flat it stays in dir and
// names its folders with a slash at the end.
func walkFiles(f fs.FS, dir string, flat bool, limit int, fn func(key string, d fs.DirEntry)) error {
	n := 0
	err := fs.WalkDir(f, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil // vanished, or not readable for this account
		}
		if p == dir {
			return nil
		}
		if fnHidden(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if n++; n > limit {
			return errFull
		}
		if d.IsDir() {
			if flat {
				fn(p+"/", d)
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			fn(p, d)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	return err
}

func (d *dirStore) list(q listAsk) (listing, error) {
	dir := "."
	if i := strings.LastIndex(q.prefix, "/"); i >= 0 {
		dir = q.prefix[:i]
	}
	if !fs.ValidPath(dir) || dir != "." && dirKey(dir) != nil {
		return listing{}, nil
	}
	after := max(q.after, q.token)
	found := map[string]fs.DirEntry{}
	err := walkFiles(d.root.FS(), dir, q.delim == "/", dirMax, func(k string, e fs.DirEntry) {
		if strings.HasPrefix(k, q.prefix) {
			found[k] = e
		}
	})
	if errors.Is(err, errFull) {
		return listing{}, refuse(400, "InvalidArgument", fmt.Sprintf("資料夾裡的檔案超過 %d 個，請用 prefix 縮小範圍", dirMax))
	}
	if err != nil {
		return listing{}, err
	}
	keys := make([]string, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	return page(keys, q, after, func(k string) (object, bool) {
		i, err := found[k].Info()
		if err != nil {
			return object{}, false
		}
		return fileObject(k, i), true
	}), nil
}

// page cuts one answer out of all names. A token is the last name of the page
// before.
func page(keys []string, q listAsk, after string, info func(string) (object, bool)) (l listing) {
	slices.Sort(keys)
	last, group := "", ""
	for _, k := range keys {
		name, isGroup := k, false
		if q.delim != "" {
			if i := strings.Index(k[len(q.prefix):], q.delim); i >= 0 {
				name, isGroup = k[:len(q.prefix)+i+len(q.delim)], true
			}
		}
		if after != "" && name <= after || isGroup && name == group {
			continue
		}
		if len(l.Objects)+len(l.Prefixes) == q.max {
			l.Token = &last
			return l
		}
		if isGroup {
			group = name
			l.Prefixes = append(l.Prefixes, name)
		} else if o, ok := info(k); ok {
			l.Objects = append(l.Objects, o)
		} else {
			continue
		}
		last = name
	}
	return l
}

var errNoParts = refuse(501, "NotImplemented", "資料夾不支援分段上傳，請直接用 put")

func (d *dirStore) begin(*http.Request, string) (string, error)             { return "", errNoParts }
func (d *dirStore) part(*http.Request, string, string, int) (string, error) { return "", errNoParts }
func (d *dirStore) parts(string, string) ([]s3Part, error)                  { return nil, errNoParts }
func (d *dirStore) complete(string, string, []s3Part) (object, error)       { return object{}, errNoParts }
func (d *dirStore) abort(string, string) error                              { return errNoParts }

// ---- a bucket of the S3 server ----

type s3Store struct {
	c      storeConf
	bucket string
	http   *http.Client
}

// awsEscape encodes as signatures want it: everything but the unreserved.
func awsEscape(s string, slash bool) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || slash && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// signV4 signs a request to S3. The body is not part of the signature: it only
// goes to this machine.
func signV4(r *http.Request, region, access, secret string, now time.Time) {
	mac := func(k []byte, s string) []byte {
		h := hmac.New(sha256.New, k)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	at := now.UTC().Format("20060102T150405Z")
	scope := at[:8] + "/" + region + "/s3/aws4_request"
	r.Header.Set("X-Amz-Date", at)
	r.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	names, head := []string{"host"}, map[string]string{"host": r.URL.Host}
	for k, v := range r.Header {
		n := strings.ToLower(k)
		if strings.HasPrefix(n, "x-amz-") || strings.HasPrefix(n, "if-") {
			names, head[n] = append(names, n), strings.TrimSpace(strings.Join(v, ","))
		}
	}
	slices.Sort(names)
	var hs strings.Builder
	for _, n := range names {
		hs.WriteString(n + ":" + head[n] + "\n")
	}
	signed := strings.Join(names, ";")
	sum := sha256.Sum256([]byte(strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, hs.String(), signed, "UNSIGNED-PAYLOAD"}, "\n")))
	k := mac([]byte("AWS4"+secret), at[:8])
	for _, x := range []string{region, "s3", "aws4_request"} {
		k = mac(k, x)
	}
	sig := hex.EncodeToString(mac(k, "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func (s *s3Store) do(ctx context.Context, method, key string, q map[string]string, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	names := []string{}
	for k := range q {
		names = append(names, k)
	}
	slices.Sort(names)
	qs := []string{}
	for _, k := range names {
		qs = append(qs, awsEscape(k, false)+"="+awsEscape(q[k], false))
	}
	u, err := url.Parse(s.c.S3)
	if err != nil {
		return nil, err
	}
	u.Path = "/" + s.bucket
	if key != "" {
		u.Path += "/" + key
	}
	u.RawPath, u.RawQuery = awsEscape(u.Path, true), strings.Join(qs, "&")
	r, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	r.URL.RawPath = u.RawPath
	for k, v := range h {
		r.Header[k] = v
	}
	if body != nil {
		r.ContentLength = size
		if size == 0 {
			r.Body = http.NoBody
		}
	}
	signV4(r, s.c.Region, s.c.Access, s.c.Secret, time.Now())
	a, err := s.http.Do(r)
	if err != nil {
		return nil, fmt.Errorf("S3 伺服器沒有回應：%w", bareErr(err))
	}
	if a.StatusCode < 300 {
		return a, nil
	}
	defer a.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(a.Body, 1<<16))
	var x struct{ Code, Message string }
	xml.Unmarshal(b, &x)
	if x.Code == "" {
		x.Code = map[int]string{404: "NoSuchKey", 412: "PreconditionFailed", 416: "InvalidRange", 403: "AccessDenied"}[a.StatusCode]
	}
	if x.Code == "AccessDenied" {
		fmt.Fprintln(os.Stderr, "S3 沒有權限：儲存桶", s.bucket)
	}
	return nil, refusal{a.StatusCode, firstOf(x.Code, "InternalError"), x.Message}
}

func s3Object(key string, h http.Header) object {
	t, _ := http.ParseTime(h.Get("Last-Modified"))
	tag := strings.Trim(h.Get("ETag"), `"`)
	o := object{Key: key, ETag: tag, Version: tag, Modified: t.UnixMilli(), head: http.Header{}}
	for _, k := range contentHeaders {
		if v := h.Get(k); v != "" {
			o.head.Set(k, v)
		}
	}
	for k, v := range h {
		if n, ok := strings.CutPrefix(k, "X-Amz-Meta-"); ok {
			o.head["X-Meta-"+n] = v
		}
	}
	return o
}

func (s *s3Store) get(w http.ResponseWriter, r *http.Request, key string) error {
	h := http.Header{}
	if v := r.Header.Get("Range"); v != "" {
		h.Set("Range", v)
	}
	a, err := s.do(r.Context(), r.Method, key, nil, h, nil, 0)
	if err != nil {
		return err
	}
	defer a.Body.Close()
	s3Object(key, a.Header).describe(w.Header())
	w.Header().Set("Content-Length", strconv.FormatInt(a.ContentLength, 10))
	if v := a.Header.Get("Content-Range"); v != "" {
		w.Header().Set("Content-Range", v)
	}
	w.WriteHeader(a.StatusCode)
	io.Copy(w, a.Body)
	return nil
}

func toS3(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		if n, ok := strings.CutPrefix(k, "X-Meta-"); ok {
			out["X-Amz-Meta-"+n] = v
		} else if slices.Contains(contentHeaders, k) || k == "If-None-Match" {
			out[k] = v
		} else if k == "If-Match" {
			out[k] = []string{`"` + strings.Trim(v[0], `"`) + `"`}
		}
	}
	return out
}

func (s *s3Store) head(key string) (object, error) {
	a, err := s.do(context.Background(), "HEAD", key, nil, nil, nil, 0)
	if err != nil {
		return object{}, err
	}
	a.Body.Close()
	return s3Object(key, a.Header), nil
}

func (s *s3Store) put(r *http.Request, key string) (object, error) {
	if r.ContentLength < 0 {
		return object{}, refuse(411, "MissingContentLength", key)
	}
	a, err := s.do(r.Context(), "PUT", key, nil, toS3(r.Header), r.Body, r.ContentLength)
	if err != nil {
		return object{}, err
	}
	a.Body.Close()
	tag := strings.Trim(a.Header.Get("ETag"), `"`)
	return object{ETag: tag, Version: tag, Modified: time.Now().UnixMilli()}, nil
}

func (s *s3Store) remove(key string) error {
	a, err := s.do(context.Background(), "DELETE", key, nil, nil, nil, 0)
	if err == nil {
		a.Body.Close()
	}
	return err
}

func (s *s3Store) xml(method, key string, q map[string]string, h http.Header, body string, out any) error {
	var b io.Reader
	if body != "" {
		b = strings.NewReader(body)
	}
	a, err := s.do(context.Background(), method, key, q, h, b, int64(len(body)))
	if err != nil {
		return err
	}
	defer a.Body.Close()
	x, err := io.ReadAll(io.LimitReader(a.Body, 32<<20))
	if err != nil {
		return err
	}
	// Completing an upload can fail after the status went out.
	if bytes.Contains(x, []byte("<Error>")) {
		var e struct{ Code, Message string }
		if xml.Unmarshal(x, &e) == nil && e.Code != "" {
			return refusal{400, e.Code, e.Message}
		}
	}
	return xml.Unmarshal(x, out)
}

func (s *s3Store) list(q listAsk) (l listing, err error) {
	a := map[string]string{"list-type": "2", "encoding-type": "url", "prefix": q.prefix, "max-keys": strconv.Itoa(q.max)}
	for k, v := range map[string]string{"delimiter": q.delim, "start-after": q.after, "continuation-token": q.token} {
		if v != "" {
			a[k] = v
		}
	}
	var x struct {
		EncodingType          string
		IsTruncated           bool
		NextContinuationToken string
		Contents              []struct {
			Key, ETag    string
			Size         int64
			LastModified time.Time
		}
		CommonPrefixes []struct{ Prefix string }
	}
	if err := s.xml("GET", "", a, nil, "", &x); err != nil {
		return l, err
	}
	name := func(n string) string {
		if x.EncodingType == "url" {
			if d, err := url.QueryUnescape(n); err == nil {
				return d
			}
		}
		return n
	}
	for _, c := range x.Contents {
		tag := strings.Trim(c.ETag, `"`)
		l.Objects = append(l.Objects, object{Key: name(c.Key), Size: c.Size, ETag: tag, Version: tag, Modified: c.LastModified.UnixMilli()})
	}
	for _, c := range x.CommonPrefixes {
		l.Prefixes = append(l.Prefixes, name(c.Prefix))
	}
	if x.IsTruncated && x.NextContinuationToken != "" {
		l.Token = &x.NextContinuationToken
	}
	return l, nil
}

func (s *s3Store) begin(r *http.Request, key string) (string, error) {
	var x struct{ UploadId string }
	err := s.xml("POST", key, map[string]string{"uploads": ""}, toS3(r.Header), "", &x)
	return x.UploadId, err
}

func (s *s3Store) part(r *http.Request, key, id string, n int) (string, error) {
	if r.ContentLength < 0 {
		return "", refuse(411, "MissingContentLength", key)
	}
	a, err := s.do(r.Context(), "PUT", key, map[string]string{"partNumber": strconv.Itoa(n), "uploadId": id}, nil, r.Body, r.ContentLength)
	if err != nil {
		return "", err
	}
	a.Body.Close()
	return strings.Trim(a.Header.Get("ETag"), `"`), nil
}

func (s *s3Store) parts(key, id string) (l []s3Part, err error) {
	at := ""
	for {
		var x struct {
			IsTruncated          bool
			NextPartNumberMarker string
			Part                 []struct {
				PartNumber int
				ETag       string
				Size       int64
			}
		}
		q := map[string]string{"uploadId": id}
		if at != "" {
			q["part-number-marker"] = at
		}
		if err := s.xml("GET", key, q, nil, "", &x); err != nil {
			return nil, err
		}
		for _, p := range x.Part {
			l = append(l, s3Part{p.PartNumber, strings.Trim(p.ETag, `"`), p.Size})
		}
		if !x.IsTruncated || x.NextPartNumberMarker == "" || x.NextPartNumberMarker == at {
			return l, nil
		}
		at = x.NextPartNumberMarker
	}
}

func (s *s3Store) complete(key, id string, l []s3Part) (object, error) {
	var b strings.Builder
	b.WriteString("<CompleteMultipartUpload>")
	for _, p := range l {
		fmt.Fprintf(&b, "<Part><PartNumber>%d</PartNumber><ETag>", p.Part)
		xml.EscapeText(&b, []byte(`"`+p.ETag+`"`))
		b.WriteString("</ETag></Part>")
	}
	b.WriteString("</CompleteMultipartUpload>")
	var x struct{ ETag string }
	if err := s.xml("POST", key, map[string]string{"uploadId": id}, nil, b.String(), &x); err != nil {
		return object{}, err
	}
	return s.head(key)
}

func (s *s3Store) abort(key, id string) error {
	a, err := s.do(context.Background(), "DELETE", key, map[string]string{"uploadId": id}, nil, nil, 0)
	if err == nil {
		a.Body.Close()
	}
	return err
}
