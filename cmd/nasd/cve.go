package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

/*
Critical flaws without a fix

Canonical publishes one ready-made file for each Ubuntu release with every
known flaw of every package. Ubuntu's own "pro cves" reads the same file. The
search on ubuntu.com, which was used before, is built from a database for each
request and often ends in a 504.

The file is about 120 MB of JSON when unpacked, so it is read as a stream and
only what counts is kept. The ETag tells whether there is a newer one.
*/

// Changed only by tests.
var (
	cveURL  = "https://security-metadata.canonical.com/oval/com.ubuntu.%s.pkg.json.xz"
	cveHTTP = http.Client{Timeout: 15 * time.Minute}
	// Comes with libarchive-tools. It also checks the sums inside the file.
	cveUnpack = []string{"bsdcat"}
)

const (
	cveEvery  = 6 * time.Hour // between two looks, unless one failed
	cveMaxXZ  = 200 << 20     // more than this cannot be right
	cveMaxRaw = 2 << 30
)

type cveList struct {
	Published time.Time
	Tag       string
	Open      []OpenCVE
}

var errCVESame = errors.New("the file is the one with this tag")

// fetchCVEs reads the list for one Ubuntu release. With the tag of the last
// one it ends with errCVESame when there is nothing new.
func fetchCVEs(code, tag string, have func(pkg string) bool) (*cveList, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf(cveURL, code), nil)
	if err != nil {
		return nil, err
	}
	if tag != "" {
		q.Header.Set("If-None-Match", tag)
	}
	resp, err := cveHTTP.Do(q)
	if err != nil {
		return nil, cveNetErr(err, "連不到 Ubuntu 的漏洞資料伺服器")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && tag != "":
		return nil, errCVESame
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("Ubuntu 沒有提供這個版本的漏洞資料")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("Ubuntu 的漏洞資料伺服器回應 %s", resp.Status)
	}
	in := &keepErr{r: resp.Body, max: cveMaxXZ}
	c := exec.CommandContext(ctx, cveUnpack[0], cveUnpack[1:]...)
	c.Stdin = in
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("無法解開漏洞資料：%w", err)
	}
	l, err := readCVEs(io.LimitReader(out, cveMaxRaw), have)
	if err != nil {
		cancel() // do not wait for the rest
	}
	if e := c.Wait(); err == nil {
		err = e
	}
	if in.err != nil {
		return nil, cveNetErr(in.err, "下載漏洞資料時中斷")
	}
	if err != nil {
		log.Print("Ubuntu 漏洞資料：", err)
		return nil, errors.New("Ubuntu 的漏洞資料不完整")
	}
	l.Tag = resp.Header.Get("ETag")
	return l, nil
}

func cveNetErr(err error, other string) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New("Ubuntu 的漏洞資料伺服器沒有在時限內回應")
	}
	return errors.New(other)
}

// keepErr remembers why the download ended early. exec only tells that it did.
type keepErr struct {
	r   io.Reader
	max int64
	err error
}

func (k *keepErr) Read(p []byte) (int, error) {
	n, err := k.r.Read(p)
	if k.max -= int64(n); k.max < 0 {
		return 0, errors.New("the file is too large")
	}
	if err != nil && err != io.EOF && !errors.Is(err, context.Canceled) {
		k.err = err
	}
	return n, err
}

// cveFix is what the file says about one flaw in one source package.
type cveFix struct {
	Fixed  *string `json:"source_fixed_version"`
	Status string  `json:"status"`
}

func (f cveFix) open() bool { return f.Fixed == nil && f.Status != "not-vulnerable" }

// readCVEs picks the critical flaws without a fix in the packages that count.
func readCVEs(r io.Reader, have func(pkg string) bool) (*cveList, error) {
	d := json.NewDecoder(r)
	published := ""
	critical, left := map[string]bool{}, map[string][]string{} // left: CVE to packages
	flaws, pkgs := 0, 0
	skip := func() error { return d.Decode(new(json.RawMessage)) }
	err := eachKey(d, func(k string) error {
		switch k {
		case "published_at":
			return d.Decode(&published)
		case "security_issues":
			return eachKey(d, func(k string) error {
				if k != "cves" {
					return skip()
				}
				return eachKey(d, func(id string) error {
					var c struct {
						Priority string `json:"ubuntu_priority"`
					}
					if err := d.Decode(&c); err != nil {
						return err
					}
					flaws++
					if c.Priority == "critical" {
						critical[id] = true
					}
					return nil
				})
			})
		case "packages":
			return eachKey(d, func(name string) error {
				pkgs++
				if !have(name) {
					return skip()
				}
				var p struct {
					CVEs map[string]cveFix `json:"cves"`
				}
				if err := d.Decode(&p); err != nil {
					return err
				}
				for id, f := range p.CVEs {
					if f.open() {
						left[id] = append(left[id], name)
					}
				}
				return nil
			})
		}
		return skip()
	})
	if err != nil {
		return nil, err
	}
	// Reading on to the end is what gets the sums checked.
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("something after the end: %v", err)
	}
	l := &cveList{Published: cveTime(published)}
	if flaws == 0 || pkgs == 0 || l.Published.IsZero() {
		return nil, fmt.Errorf("%d flaws, %d packages, published %q", flaws, pkgs, published)
	}
	by := map[string][]string{}
	for id, ps := range left {
		if critical[id] {
			for _, p := range ps {
				by[p] = append(by[p], id)
			}
		}
	}
	l.Open = []OpenCVE{}
	for _, p := range slices.Sorted(maps.Keys(by)) {
		slices.Sort(by[p])
		l.Open = append(l.Open, OpenCVE{p, by[p]})
	}
	return l, nil
}

// eachKey walks through one JSON object. fn has to read the value.
func eachKey(d *json.Decoder, fn func(key string) error) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	if t != json.Delim('{') {
		return fmt.Errorf("%v instead of an object", t)
	}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		if err := fn(k.(string)); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

// cveTime also takes a time without a zone, which is UTC.
func cveTime(s string) time.Time {
	s = strings.Replace(s, " ", "T", 1)
	for _, f := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

var cveBusy sync.Mutex

// listCVEs looks up serious holes that have no fix yet. When that fails, the
// last answer stays.
func listCVEs(now bool) {
	if !cveBusy.TryLock() {
		return
	}
	defer cveBusy.Unlock()
	out, err := run("dpkg-query", "-W", "-f", "${db:Status-Abbrev}|${Package}|${source:Package}\n")
	if err != nil {
		log.Print("Ubuntu 漏洞資料：", err)
		return
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	lookCVEs(osField("VERSION_CODENAME"), usedPkgs(out, string(kernel)), now)
}

var reKernelPkg = regexp.MustCompile(`^linux-.*?(\d+)\.(\d+)\.(\d+)-(\d+)(-|$)`)

// usedPkgs lists the source packages of what is installed. Of the kernels only
// the running and the newest one count: older ones stay on the disk as a spare,
// and the file lists every flaw since Ubuntu stopped to maintain them.
func usedPkgs(dpkg, running string) map[string]bool {
	abi := func(pkg string) (v []int) {
		if m := reKernelPkg.FindStringSubmatch(pkg); m != nil {
			for _, x := range m[1:5] {
				n, _ := strconv.Atoi(x)
				v = append(v, n)
			}
		}
		return
	}
	now := abi("linux-image-" + strings.TrimSpace(running))
	var last []int
	var l [][]string
	for _, s := range strings.Split(dpkg, "\n") {
		// The second letter is the state; removed packages can be listed too.
		if f := strings.Split(s, "|"); len(f) == 3 && len(f[0]) > 1 && f[0][1] == 'i' {
			l = append(l, f[1:])
			if v := abi(f[1]); strings.HasPrefix(f[1], "linux-image-") && slices.Compare(v, last) > 0 {
				last = v
			}
		}
	}
	have := map[string]bool{}
	for _, f := range l {
		if v := abi(f[0]); v != nil && last != nil && !slices.Equal(v, now) && !slices.Equal(v, last) {
			continue
		}
		have[f[1]] = true
		have[strings.TrimSuffix(f[1], "-signed")] = true
	}
	return have
}

// pkgKey changes with the packages, because the list is only about those.
func pkgKey(have map[string]bool) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(slices.Sorted(maps.Keys(have)), "\n"))))[:16]
}

func lookCVEs(code string, have map[string]bool, now bool) {
	setUpdates(func(s *UpdateStatus) { s.dropOldOpen(code) })
	st, key, tag := updateStatus(), pkgKey(have), ""
	if st.OpenPkgs == key {
		if tag = st.OpenTag; !now && st.OpenErr == "" && time.Since(st.OpenAt) < cveEvery {
			return
		}
	}
	at := time.Now()
	l, err := fetchCVEs(code, tag, func(p string) bool { return have[p] })
	if err != nil && err != errCVESame {
		log.Printf("Ubuntu 漏洞資料：%v，一小時後再試", err)
		setUpdates(func(s *UpdateStatus) { s.OpenErr, s.OpenTry = err.Error(), at })
		return
	}
	setUpdates(func(s *UpdateStatus) {
		if l != nil {
			s.Open, s.OpenPub, s.OpenTag, s.OpenPkgs = l.Open, l.Published, l.Tag, key
		}
		s.OpenAt, s.OpenErr, s.OpenTry = at, "", time.Time{}
	})
	pkgs := []string{}
	for _, o := range updateStatus().Open {
		pkgs = append(pkgs, o.Pkg)
	}
	m := ""
	if len(pkgs) > 0 {
		m = "這些套件有重大漏洞，但 Ubuntu 還沒發布修補，發布後會自動安裝：" + strings.Join(pkgs, "、")
	}
	alert("cve", strings.Join(pkgs, ","), "warn", m)
}

// dropOldOpen forgets a list that is about another Ubuntu release.
func (s *UpdateStatus) dropOldOpen(code string) {
	old := s.OpenFor != "" && s.OpenFor != code
	if s.OpenFor == "" { // written before 0.7.8, which did not keep the release
		for _, i := range s.History {
			old = old || i.Name == "Ubuntu" && i.Time.After(s.OpenAt)
		}
	}
	if old {
		s.Open, s.OpenAt, s.OpenPub, s.OpenTag, s.OpenPkgs = nil, time.Time{}, time.Time{}, "", ""
	}
	s.OpenFor = code
}
