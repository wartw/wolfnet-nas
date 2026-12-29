package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nasos/internal/link"
)

func TestTrouble(t *testing.T) {
	code, text, after := 200, "", ""
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if after != "" {
			w.Header().Set("Retry-After", after)
		}
		http.Error(w, text, code)
	}))
	s.StartTLS()
	defer s.Close()
	n := &nas{code: link.Code{Addrs: []string{s.Listener.Addr().String()}, Pin: link.Pin(s.Certificate()), ID: "h1", Token: "t"}}
	for _, c := range []struct {
		code        int
		text, after string
		bad         bool
		say         string
	}{
		{401, "the code is no longer valid", "", true, "備份金鑰已經失效"}, // a NAS before 0.7.8
		{401, "the code is no longer valid, " + link.Replaced, "", true, "重新產生過"},
		{401, "the code is no longer valid, " + link.Deleted, "", true, "已經從 NAS 刪除"},
		{429, "too many tries", "", false, "請等 30 分鐘"}, // same
		{429, "too many tries", "61", false, "請等 2 分鐘"},
		{500, "x", "", false, ""},
	} {
		code, text, after = c.code, c.text, c.after
		_, err := n.ping()
		if err == nil || badKey(err) != c.bad || !strings.Contains(trouble(fmt.Errorf("x: %w", err)), c.say) || c.say == "" && trouble(err) != "" {
			t.Errorf("%d %s: %v, %q", c.code, c.text, err, trouble(err))
		}
	}
	if e := errors.New("401"); badKey(e) || trouble(e) != "" {
		t.Error("takes any error for an answer of the NAS")
	}
}

func TestPause(t *testing.T) {
	last := time.Duration(0)
	for i := 1; i < 50; i++ {
		p := pause(i)
		if p < last || p > 30*time.Minute {
			t.Fatal(i, p)
		}
		last = p
	}
	if pause(0) != time.Minute || pause(1) != time.Minute || last != 30*time.Minute {
		t.Error(pause(1), last)
	}
}
