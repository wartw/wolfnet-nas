// echo is the service behind the proxy in gateway_test.py: HTTP on 80 with an
// "Upgrade: echo", TCP and UDP on 7000 to 7002. It tells who it thinks asked.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			c, b, _ := w.(http.Hijacker).Hijack()
			io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
			io.Copy(c, b)
			c.Close()
			return
		}
		if r.URL.Path == "/slow" {
			for i := range 3 {
				fmt.Fprintln(w, "part", i)
				w.(http.Flusher).Flush()
				time.Sleep(time.Second)
			}
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		json.NewEncoder(w).Encode(map[string]any{"host": r.Host, "headers": r.Header, "remote": r.RemoteAddr, "body": n})
	})
	for p := 7000; p <= 7002; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() { fmt.Fprintf(c, "%d ", p); io.Copy(c, c); c.Close() }()
			}
		}()
		u, _ := net.ListenPacket("udp", fmt.Sprintf(":%d", p))
		go func() {
			b := make([]byte, 65535)
			for {
				n, a, err := u.ReadFrom(b)
				if err != nil {
					return
				}
				u.WriteTo(append(fmt.Appendf(nil, "%d ", p), b[:n]...), a)
			}
		}()
	}
	panic(http.ListenAndServe(":80", nil))
}
