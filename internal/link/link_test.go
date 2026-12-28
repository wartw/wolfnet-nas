package link

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCode(t *testing.T) {
	c := Code{[]string{"10.0.0.2:5510"}, "pin", "h1", "secret"}
	if d, err := Parse(" " + c.String() + "\n"); err != nil || d.Addrs[0] != c.Addrs[0] || d.Token != c.Token {
		t.Error(d, err)
	}
	for _, s := range []string{"", "x", "e30"} {
		if _, err := Parse(s); err == nil {
			t.Error(s)
		}
	}
}

func TestPin(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	get := func(c *tls.Config) error {
		r, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: c}}).Get(s.URL)
		if err == nil {
			r.Body.Close()
		}
		return err
	}
	if err := get(TLS(Pin(s.Certificate()))); err != nil {
		t.Error(err)
	}
	if get(TLS("other")) == nil {
		t.Error("talks to anyone")
	}
}
