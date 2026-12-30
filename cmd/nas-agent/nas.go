package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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

// myIP is the address this computer has on its way to the NAS. With one
// address on the internet for a whole house, it tells the computers apart.
func (n *nas) myIP() string {
	c, err := net.Dial("udp", n.addr()) // sends nothing
	if err != nil {
		return ""
	}
	defer c.Close()
	h, _, _ := net.SplitHostPort(c.LocalAddr().String())
	return h
}

func (n *nas) next() { n.mu.Lock(); n.at++; n.mu.Unlock() }

// answer is what the NAS said instead of OK.
type answer struct {
	code int
	text string
	wait time.Duration // how long it wants to be left alone, 0: not said
}

func (a *answer) Error() string {
	return fmt.Sprintf("%d %s: %s", a.code, http.StatusText(a.code), a.text)
}

// badKey: the NAS answers, but does not know the key of this computer.
func badKey(err error) bool {
	var a *answer
	return errors.As(err, &a) && a.code == http.StatusUnauthorized
}

// trouble says in words for the person why the NAS refuses this computer and
// what helps. "" for everything else, such as a NAS that is off.
func trouble(err error) string {
	var a *answer
	if !errors.As(err, &a) {
		return ""
	}
	const again = "請在 NAS 的「其他電腦」按這台電腦的「更多」，選「重新安裝備份程式」，再到這台電腦安裝新的。"
	switch {
	case a.code == http.StatusUnauthorized && strings.Contains(a.text, link.Deleted):
		return "這台電腦已經從 NAS 刪除，所以不能備份。要繼續備份，請在 NAS 的「其他電腦」按「新增」，再到這台電腦安裝一次。不備份了，請移除這個程式。"
	case a.code == http.StatusUnauthorized && strings.Contains(a.text, link.Replaced):
		return "NAS 重新產生過這台電腦的安裝程式，這一份已經失效。" + again
	case a.code == http.StatusUnauthorized:
		return "這台電腦的備份金鑰已經失效。" + again + "如果清單上沒有這台電腦，請按「新增」。"
	case a.code == http.StatusTooManyRequests:
		wait := a.wait
		if wait == 0 {
			wait = 30 * time.Minute // a NAS before 0.7.8 does not say
		}
		return fmt.Sprintf("這個網路位址用錯誤的備份金鑰試了太多次，NAS 暫時不接受。請等 %d 分鐘再試。還是不行的話，請在 NAS 的「其他電腦」重新產生安裝程式。", int((wait+time.Minute-1)/time.Minute))
	}
	return ""
}

// pause is the time until the next try after n answers in a row that the key
// is not good. Only a person can change that, and installing a new program
// starts the service again, so there is no hurry.
func pause(n int) time.Duration {
	l := []time.Duration{1, 2, 5, 10, 20, 30}
	return l[min(max(n, 1), len(l))-1] * time.Minute
}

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
					x := &answer{code: w.StatusCode, text: strings.TrimSpace(string(b))}
					if s, e := strconv.Atoi(w.Header.Get("Retry-After")); e == nil && s > 0 {
						x.wait = time.Duration(s) * time.Second
					}
					err = x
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
	_, a, err := n.hello()
	return a, err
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

func (n *nas) repo() (string, func(), error) {
	return link.Door(n.code, n.transport(), n.addr, n.next)
}

// ---- the service ----

// work is the backup under way, for a stop of the service.
var work underway

type underway struct {
	mu     sync.Mutex
	leave  bool
	cancel context.CancelFunc
	done   chan struct{}
}

// begin is false if the service is stopping. over says that the backup has
// ended and is written down.
func (u *underway) begin(cancel context.CancelFunc) (over func(), ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.leave {
		return nil, false
	}
	done := make(chan struct{})
	u.cancel, u.done = cancel, done
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		close(done)
		u.cancel, u.done = nil, nil
	}, true
}

func (u *underway) leaving() bool { u.mu.Lock(); defer u.mu.Unlock(); return u.leave }

// halt breaks a backup off and waits until it has cleaned up behind itself.
func (u *underway) halt(limit time.Duration) {
	u.mu.Lock()
	u.leave = true
	cancel, done := u.cancel, u.done
	u.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// loop works for as long as the service runs.
func loop() error {
	c, err := readCode()
	if err != nil {
		return err
	}
	spare(c)
	stamped = true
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
	const (
		unknown = iota
		good
		away
		refused
	)
	was, bad := unknown, 0
	var tell teller
	var lost time.Time // when the NAS went away, and with what
	var lostBy error
	for {
		mu.Lock()
		rep := describe()
		rep.Run, rep.IP, rep.Diag = mem.Last, n.myIP(), true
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
			is, wait := away, time.Minute
			if badKey(err) {
				bad++
				is, wait = refused, pause(bad)
			} else {
				bad = 0
			}
			switch {
			case is == refused:
				tell.tell(n, "refused", err, 24*time.Hour)
			case lost.IsZero():
				lost, lostBy = time.Now(), err
			}
			if is != was {
				logln("NAS:", err, trouble(err))
				if is == refused {
					showRefused(true)
				}
			}
			was = is
			time.Sleep(wait)
			continue
		}
		if was == away || was == refused {
			logln("NAS: connected again")
		}
		if was == unknown || was == refused {
			showRefused(false)
		}
		was, bad = good, 0
		if !lost.IsZero() && time.Since(lost) > 10*time.Minute {
			tell.tell(n, "away", fmt.Errorf("from %s to now: %w", lost.Format("2006-01-02 15:04:05"), lostBy), time.Hour)
		}
		lost = time.Time{}
		if o.Diag {
			tell.tell(n, "asked", nil, 90*time.Second)
		}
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
				logln("update:", err)
			} else {
				logln("updated, starting again")
				return restart()
			}
		}
		if start {
			var ctx context.Context
			mu.Lock()
			ctx, cancel = context.WithCancel(context.Background())
			over, ok := work.begin(cancel)
			if !ok { // the service is about to stop
				mu.Unlock()
				time.Sleep(time.Minute)
				continue
			}
			cur = &link.Run{ID: o.Run, State: "running"}
			mu.Unlock()
			go func() {
				defer over()
				r := n.backup(ctx, o, func(part float64, done, total int64) {
					mu.Lock()
					cur.Part, cur.Bytes, cur.Total = part, done, total
					mu.Unlock()
				})
				r.ID = o.Run
				if r.State == "stopped" && work.leaving() {
					return // not written down, so it is made again after the next start
				}
				logln("backup:", r.State, r.Message)
				mu.Lock()
				cancel()
				mem.Last, cur = &r, nil
				if err := mem.save(); err != nil {
					logln(err)
				}
				mu.Unlock()
				if r.State == "failed" {
					tell.tell(n, "failed", errors.New(r.Message), 10*time.Minute)
				}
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
	if err := os.Rename(self, old); err != nil && !errors.Is(err, os.ErrNotExist) { // a repair puts a lost one back
		return err
	}
	if err := os.Rename(t, self); err != nil {
		os.Rename(old, self)
		return err
	}
	return nil
}
