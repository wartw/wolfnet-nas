package link

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// Door opens the repository on this computer only: restic can't check a key by
// its hash, so its requests are carried to the NAS. down is called when the
// NAS was not reached.
func Door(c Code, t http.RoundTripper, addr func() string, down func()) (string, func(), error) {
	b := make([]byte, 24)
	rand.Read(b)
	secret := "/" + hex.EncodeToString(b)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	p := &httputil.ReverseProxy{Transport: t, FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		a := addr()
		r.SetURL(&url.URL{Scheme: "https", Host: a})
		r.Out.Host = a
		r.Out.SetBasicAuth(c.ID, c.Token)
	}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
		down()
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

// Offer is what a computer without a system gets to see of its backups.
type Offer struct {
	Name     string    `json:"name"`
	Password string    `json:"password"`
	Versions []Version `json:"versions"`
}

type Version struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Size  int64     `json:"size"`
	Boot  string    `json:"boot"`  // of images
	Parts []Part    `json:"parts"` // disk images; none for a backup of files
}

type Part struct {
	ID   string `json:"id"`
	File string `json:"file"`
	Size int64  `json:"size"`
}
