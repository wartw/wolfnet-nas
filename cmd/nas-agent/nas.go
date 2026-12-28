package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"nasos/internal/link"
)

const goos, goarch = runtime.GOOS, runtime.GOARCH

// nas is the way to the NAS. It has several addresses; the one that worked
// last is tried first.
type nas struct {
	code link.Code
	mu   sync.Mutex
	at   int
	tr   *http.Transport
}

func (n *nas) transport() *http.Transport {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.tr == nil {
		n.tr = &http.Transport{TLSClientConfig: link.TLS(n.code.Pin), DialContext: (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 10 * time.Minute, MaxIdleConnsPerHost: 8, IdleConnTimeout: 2 * time.Minute}
	}
	return n.tr
}

func (n *nas) addr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.code.Addrs[n.at%len(n.code.Addrs)]
}

func (n *nas) next() { n.mu.Lock(); n.at++; n.mu.Unlock() }

// do tries every address once.
func (n *nas) do(limit time.Duration, method, path string, body []byte, use func(*http.Response) error) error {
	var err error
	for range n.code.Addrs {
		a := n.addr()
		ctx, stop := context.WithTimeout(context.Background(), limit)
		var r *http.Request
		if r, err = http.NewRequestWithContext(ctx, method, "https://"+a+path, bytes.NewReader(body)); err == nil {
			r.SetBasicAuth(n.code.ID, n.code.Token)
			var w *http.Response
			if w, err = n.transport().RoundTrip(r); err == nil {
				if w.StatusCode != 200 {
					b, _ := io.ReadAll(io.LimitReader(w.Body, 300))
					err = fmt.Errorf("%s: %s", w.Status, strings.TrimSpace(string(b)))
				} else {
					err = use(w)
				}
				w.Body.Close()
				stop()
				return err
			}
		}
		stop()
		n.next()
	}
	return err
}

func (n *nas) call(r link.Report) (o link.Orders, err error) {
	b, _ := json.Marshal(r)
	err = n.do(time.Minute, "POST", "/call", b, func(w *http.Response) error { return json.NewDecoder(io.LimitReader(w.Body, 1<<20)).Decode(&o) })
	return o, err
}

// ping changes nothing on the NAS.
func (n *nas) ping() (string, error) {
	err := n.do(20*time.Second, "GET", "/hello", nil, func(*http.Response) error { return nil })
	return n.addr(), err
}

// fetch gets a program and accepts only the one the NAS named.
func (n *nas) fetch(name, sum, to string) error {
	t := to + ".part"
	defer os.Remove(t)
	err := n.do(30*time.Minute, "GET", "/bin/"+name, nil, func(w *http.Response) error {
		os.Remove(t)
		o, err := os.OpenFile(t, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(o, h), w.Body)
		if err == nil {
			err = o.Sync()
		}
		if e := o.Close(); err == nil {
			err = e
		}
		if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
			err = errors.New("the download is damaged")
		}
		return err
	})
	if err != nil {
		return err
	}
	return os.Rename(t, to)
}

func fileSum(f string) string {
	o, err := os.Open(f)
	if err != nil {
		return ""
	}
	defer o.Close()
	h := sha256.New()
	if _, err := io.Copy(h, o); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func exe() string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}

func resticFile() string { return filepath.Join(stateDir, "restic"+exe()) }

// repo opens a door on this computer only: restic can't check a key by its
// hash, so the agent carries its requests to the NAS.
func (n *nas) repo() (string, func(), error) {
	b := make([]byte, 24)
	rand.Read(b)
	secret := "/" + hex.EncodeToString(b)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	p := &httputil.ReverseProxy{Transport: n.transport(), FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: "https", Host: n.addr()})
		r.Out.Host = n.addr()
		r.Out.SetBasicAuth(n.code.ID, n.code.Token)
	}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
		n.next()
		http.Error(w, "NAS not reached", http.StatusBadGateway)
	}}
	s := &http.Server{ReadHeaderTimeout: 15 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.Path, secret+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		r.URL.Path, r.URL.RawPath = "/repo/"+rest, ""
		p.ServeHTTP(w, r)
	})}
	go s.Serve(l)
	return "rest:http://" + l.Addr().String() + secret + "/", func() { s.Close() }, nil
}

// ---- the service ----

// loop works for as long as the service runs.
func loop() error {
	c, err := readCode()
	if err != nil {
		return err
	}
	n := &nas{code: c}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	sum := fileSum(self)
	var (
		mu     sync.Mutex
		mem    = readMemory()
		cur    *link.Run
		cancel context.CancelFunc
		tried  = map[string]time.Time{} // updates that did not work
	)
	quiet := false
	for {
		mu.Lock()
		rep := describe()
		rep.Run = mem.Last
		if cur != nil {
			x := *cur
			rep.Run = &x
		}
		mu.Unlock()
		if _, err := os.Stat(askFile()); err == nil {
			rep.Ask = true
		}
		o, err := n.call(rep)
		if err != nil {
			if !quiet {
				fmt.Println("NAS:", err)
			}
			quiet = true
			time.Sleep(time.Minute)
			continue
		}
		if quiet {
			fmt.Println("NAS: connected again")
		}
		quiet = false
		if rep.Ask {
			os.Remove(askFile())
		}
		mu.Lock()
		idle := cur == nil
		if !idle && o.Stop != "" && o.Stop == cur.ID {
			cancel()
		}
		start := idle && o.Run != "" && (mem.Last == nil || mem.Last.ID != o.Run)
		mu.Unlock()
		if idle && o.Agent != "" && o.Agent != sum && time.Since(tried[o.Agent]) > 6*time.Hour {
			tried[o.Agent] = time.Now()
			if err := n.update(self, o.Agent); err != nil {
				fmt.Println("update:", err)
			} else {
				fmt.Println("updated, starting again")
				return restart()
			}
		}
		if start {
			var ctx context.Context
			mu.Lock()
			ctx, cancel = context.WithCancel(context.Background())
			cur = &link.Run{ID: o.Run, State: "running"}
			mu.Unlock()
			go func() {
				r := n.backup(ctx, o, func(part float64, done, total int64) {
					mu.Lock()
					cur.Part, cur.Bytes, cur.Total = part, done, total
					mu.Unlock()
				})
				r.ID = o.Run
				fmt.Println("backup:", r.State, r.Message)
				mu.Lock()
				cancel()
				mem.Last, cur = &r, nil
				if err := mem.save(); err != nil {
					fmt.Println(err)
				}
				mu.Unlock()
			}()
			time.Sleep(2 * time.Second)
			continue
		}
		time.Sleep(time.Duration(min(max(o.Wait, 2), 300)) * time.Second)
	}
}

// update puts a new program in place if it can talk to the NAS.
func (n *nas) update(self, sum string) error {
	t := strings.TrimSuffix(self, exe()) + "-new" + exe()
	defer os.Remove(t)
	if err := n.fetch("nas-agent-"+goos+"-"+goarch+exe(), sum, t); err != nil {
		return err
	}
	if err := os.Chmod(t, 0o755); err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	if out, err := exec.CommandContext(ctx, t, "probe").CombinedOutput(); err != nil {
		return fmt.Errorf("the new version does not work here: %s", strings.TrimSpace(string(out)))
	}
	old := strings.TrimSuffix(self, exe()) + "-old" + exe()
	os.Remove(old)
	if err := os.Rename(self, old); err != nil {
		return err
	}
	if err := os.Rename(t, self); err != nil {
		os.Rename(old, self)
		return err
	}
	return nil
}
