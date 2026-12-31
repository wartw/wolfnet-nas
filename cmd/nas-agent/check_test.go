package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nasos/internal/link"
)

func TestReport(t *testing.T) {
	r := newReport("測試")
	r.add(fine, "甲", "好。")
	if r.head() != "測試通過，可以正常備份" || r.count(wrong) != 0 {
		t.Error(r.head())
	}
	r.add(note, "乙", "%d%%。", 5)
	r.add(wrong, "丙", "壞。")
	if l := r.lines(); l != "[要處理] 丙：壞。\n[注意] 乙：5%。\n[正常] 甲：好。" {
		t.Error("what needs the person is not on top:\n" + l)
	}
	if !strings.Contains(r.head(), "1 項要處理") || !strings.Contains(r.text(), r.lines()) {
		t.Error(r.text())
	}
	r = newReport("修復")
	r.add(fixed, "甲", "好了。")
	if r.head() != "修好了 1 項" {
		t.Error(r.head())
	}
}

func TestHello(t *testing.T) {
	body := ""
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hello" || r.FormValue("os") != goos {
			t.Error(r.URL)
		}
		w.Write([]byte(body))
	}))
	defer s.Close()
	n := &nas{code: link.Code{Addrs: []string{s.Listener.Addr().String()}, Pin: link.Pin(s.Certificate()), ID: "h1", Token: "t"}}
	if h, _, err := n.hello(); err != nil || h.Name != "" {
		t.Error("a NAS before 0.7.12:", h, err)
	}
	b, _ := json.Marshal(link.Hello{Name: "書房", Free: 7})
	body = string(b)
	if h, a, err := n.hello(); err != nil || h.Name != "書房" || h.Free != 7 || a != n.code.Addrs[0] {
		t.Error(h, a, err)
	}
	if _, err := n.ping(); err != nil {
		t.Error(err)
	}
	n = &nas{code: link.Code{Addrs: n.code.Addrs, Pin: "other", ID: "h1", Token: "t"}}
	if _, _, err := n.hello(); err == nil || !strings.Contains(unreached(err), "不是原來那台 NAS") {
		t.Error(err)
	}
	s.Close()
	if _, _, err := n.hello(); err == nil || !strings.Contains(unreached(err), "連接埠沒有開") {
		t.Error(err)
	}
	if s := unreached(&net.OpError{Err: context.DeadlineExceeded}); !strings.Contains(s, "沒有回應") {
		t.Error(s)
	}
	if s := unreached(errors.New("x")); !strings.Contains(s, "連不上 NAS") {
		t.Error(s)
	}
}

func TestRoom(t *testing.T) {
	for _, c := range []struct {
		h    link.Hello
		used int64
		want state
	}{
		{link.Hello{Free: 100 << 30}, 50 << 30, fine},
		{link.Hello{Free: 100 << 30}, 97 << 30, note},
		{link.Hello{Free: 100 << 30, Good: true}, 200 << 30, fine}, // most of it is there already
		{link.Hello{Free: 100 << 30}, -1, fine},
		{link.Hello{Full: "NAS 的儲存空間不足"}, 1, wrong},
	} {
		r := newReport("測試")
		checkRoom(r, c.h, c.used)
		if len(r.list) != 1 || r.list[0].State != c.want {
			t.Errorf("%+v: %+v", c, r.list)
		}
	}
}

// A stop of the service waits for the backup, and starts no other.
func TestHalt(t *testing.T) {
	var u underway
	ctx, cancel := context.WithCancel(context.Background())
	over, ok := u.begin(cancel)
	if !ok || u.leaving() {
		t.Fatal("no start")
	}
	ended := false
	go func() { <-ctx.Done(); time.Sleep(50 * time.Millisecond); ended = true; over() }()
	u.halt(10 * time.Second)
	if !ended || !u.leaving() {
		t.Error("did not wait")
	}
	if _, ok := u.begin(cancel); ok {
		t.Error("starts another one")
	}
	u.halt(time.Hour) // nothing to wait for
}
