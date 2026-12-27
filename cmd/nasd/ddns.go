package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DDNS keeps one host name pointed at the address of this NAS.
type DDNS struct {
	ID       string    `json:"id"`
	Provider string    `json:"provider"`
	Host     string    `json:"host"`
	User     string    `json:"user"`
	Secret   string    `json:"secret,omitempty"`
	URL      string    `json:"url"`
	V4       bool      `json:"v4"`
	V6       bool      `json:"v6"`
	Off      bool      `json:"off"`
	Last4    string    `json:"last4"`
	Last6    string    `json:"last6"`
	At       time.Time `json:"at"`
	Error    string    `json:"error"`
	Fails    int       `json:"fails"`
}

type ddnsKind struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	User   string `json:"user"` // label of the field, empty: not used
	Secret string `json:"secret"`
	URL    string `json:"-"` // of services that speak the DynDNS protocol
	Hint   string `json:"hint"`
}

var ddnsKinds = []ddnsKind{
	{"cloudflare", "Cloudflare", "", "API Token", "", "Token 要有這個網域的 DNS 編輯權限。記錄不存在時會自動建立"},
	{"duckdns", "DuckDNS", "", "Token", "", "免費。主機名稱填 xxx.duckdns.org"},
	{"dnspod", "DNSPod", "", "Token（ID,Token）", "", "在 DNSPod 控制台建立 Token，格式是 ID,Token。要先建立好記錄"},
	{"noip", "No-IP", "帳號", "密碼", "https://dynupdate.no-ip.com/nic/update", "免費主機名稱要每 30 天到 No-IP 確認一次"},
	{"dynu", "Dynu", "帳號", "密碼或 IP 更新密碼", "https://api.dynu.com/nic/update", ""},
	{"desec", "deSEC", "網域名稱", "Token", "https://update.dedyn.io/", ""},
	{"dyndns", "DynDNS（Dyn）", "帳號", "Client Key", "https://members.dyndns.org/nic/update", ""},
	{"ovh", "OVH", "帳號", "密碼", "https://www.ovh.com/nic/update", ""},
	{"strato", "STRATO", "帳號", "密碼", "https://dyndns.strato.com/nic/update", ""},
	{"dyndns2", "其他相容 DynDNS 的服務", "帳號", "密碼", "", "網址填服務商提供的更新網址，不含問號後的部分"},
	{"custom", "自訂網址", "", "密碼（選填）", "", "網址裡的 {ip}、{ip6}、{host}、{secret} 會換成實際內容"},
}

func ddnsKindOf(id string) *ddnsKind {
	for i := range ddnsKinds {
		if ddnsKinds[i].ID == id {
			return &ddnsKinds[i]
		}
	}
	return nil
}

var webClient = &http.Client{Timeout: 20 * time.Second}

func webDo(method, u string, body any, head map[string]string) (int, string, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case url.Values:
		rd = strings.NewReader(b.Encode())
	default:
		x, _ := json.Marshal(b)
		rd = bytes.NewReader(x)
	}
	r, err := http.NewRequest(method, u, rd)
	if err != nil {
		return 0, "", errors.New("網址不正確")
	}
	r.Header.Set("User-Agent", "nasd/"+version)
	switch body.(type) {
	case nil:
	case url.Values:
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	default:
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range head {
		r.Header.Set(k, v)
	}
	p, err := webClient.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address can hold a token
		}
		return 0, "", err
	}
	defer p.Body.Close()
	b, err := io.ReadAll(io.LimitReader(p.Body, 1<<20))
	return p.StatusCode, strings.TrimSpace(string(b)), err
}

func basicAuth(u, p string) map[string]string {
	return map[string]string{"Authorization": "Basic " + b64(u+":"+p)}
}

// Two services each, so that one that is down or wrong does not matter.
var ipServices = map[bool][]string{
	false: {"https://api.ipify.org", "https://ipv4.icanhazip.com", "https://checkip.amazonaws.com"},
	true:  {"https://api6.ipify.org", "https://ipv6.icanhazip.com"},
}

func publicIP(v6 bool) (string, error) {
	var last error
	for _, u := range ipServices[v6] {
		c, b, err := webDo("GET", u, nil, nil)
		if err == nil && c == 200 {
			if a, e := netip.ParseAddr(b); e == nil && a.Is6() == v6 && a.IsGlobalUnicast() && !a.IsPrivate() {
				return a.String(), nil
			}
			err = errors.New("查詢服務回答的不是公開 IP")
		}
		if err != nil {
			last = err
		}
	}
	if last == nil {
		last = errors.New("查詢服務沒有回應")
	}
	return "", fmt.Errorf("查不到對外的 %s 位址：%w", map[bool]string{false: "IPv4", true: "IPv6"}[v6], last)
}

func (d DDNS) push(ip4, ip6 string) error {
	switch d.Provider {
	case "cloudflare":
		return d.cloudflare(ip4, ip6)
	case "duckdns":
		q := url.Values{"domains": {strings.TrimSuffix(d.Host, ".duckdns.org")}, "token": {d.Secret}, "ip": {ip4}}
		if ip6 != "" {
			q.Set("ipv6", ip6)
		}
		_, b, err := webDo("GET", "https://www.duckdns.org/update?"+q.Encode(), nil, nil)
		if err == nil && !strings.HasPrefix(b, "OK") {
			err = errors.New("DuckDNS 拒絕更新，請檢查主機名稱和 Token")
		}
		return err
	case "dnspod":
		return d.dnspod(ip4, ip6)
	case "custom":
		u := strings.NewReplacer("{ip}", url.QueryEscape(ip4), "{ip6}", url.QueryEscape(ip6), "{host}", url.QueryEscape(d.Host), "{secret}", url.QueryEscape(d.Secret)).Replace(d.URL)
		c, b, err := webDo("GET", u, nil, nil)
		if err == nil && (c < 200 || c > 299) {
			err = fmt.Errorf("服務回答 %d：%.200s", c, b)
		}
		return err
	}
	// DynDNS protocol
	base := ddnsKindOf(d.Provider).URL
	if base == "" {
		base = d.URL
	}
	q := url.Values{"hostname": {d.Host}}
	if d.Provider == "desec" {
		q.Set("myipv4", ip4)
		q.Set("myipv6", ip6)
	} else {
		ips := strings.Trim(ip4+","+ip6, ",")
		q.Set("myip", ips)
	}
	c, b, err := webDo("GET", base+"?"+q.Encode(), nil, basicAuth(d.User, d.Secret))
	if err != nil {
		return err
	}
	word, _, _ := strings.Cut(b, " ")
	if word == "good" || word == "nochg" {
		return nil
	}
	if t := map[string]string{"badauth": "帳號或密碼不正確", "nohost": "這個帳號沒有此主機名稱", "notfqdn": "主機名稱不完整", "abuse": "更新太頻繁，被服務商封鎖", "!donator": "此功能要付費帳號", "911": "服務商暫時故障"}[word]; t != "" {
		return errors.New(t)
	}
	return fmt.Errorf("服務回答 %d：%.200s", c, b)
}

func (d DDNS) cloudflare(ip4, ip6 string) error {
	api := "https://api.cloudflare.com/client/v4/zones"
	head := map[string]string{"Authorization": "Bearer " + d.Secret}
	type item struct{ ID, Name, Content string }
	do := func(m, u string, body any, out any) error {
		_, b, err := webDo(m, u, body, head)
		if err != nil {
			return err
		}
		var r struct {
			Success bool
			Errors  []struct{ Message string }
			Result  json.RawMessage
		}
		if json.Unmarshal([]byte(b), &r) != nil || !r.Success {
			t := "回答不正確"
			if len(r.Errors) > 0 {
				t = r.Errors[0].Message
			}
			return errors.New("Cloudflare：" + t)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	}
	// The zone is the longest part of the name that the token can see.
	var zone []item
	for n := d.Host; strings.Contains(n, "."); _, n, _ = strings.Cut(n, ".") {
		if err := do("GET", api+"?name="+url.QueryEscape(n), nil, &zone); err != nil {
			return err
		}
		if len(zone) > 0 {
			break
		}
	}
	if len(zone) == 0 {
		return errors.New("Cloudflare：這個 Token 看不到此網域")
	}
	recs := api + "/" + zone[0].ID + "/dns_records"
	for _, x := range [][2]string{{"A", ip4}, {"AAAA", ip6}} {
		if x[1] == "" {
			continue
		}
		var l []item
		if err := do("GET", recs+"?type="+x[0]+"&name="+url.QueryEscape(d.Host), nil, &l); err != nil {
			return err
		}
		var err error
		if len(l) == 0 {
			err = do("POST", recs, map[string]any{"type": x[0], "name": d.Host, "content": x[1], "ttl": 60, "proxied": false}, nil)
		} else if l[0].Content != x[1] {
			err = do("PATCH", recs+"/"+l[0].ID, map[string]any{"content": x[1]}, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d DDNS) dnspod(ip4, ip6 string) error {
	call := func(act string, q url.Values, out any) error {
		q.Set("login_token", d.Secret)
		q.Set("format", "json")
		_, b, err := webDo("POST", "https://dnsapi.cn/"+act, q, nil)
		if err != nil {
			return err
		}
		var r struct {
			Status struct{ Code, Message string }
		}
		if json.Unmarshal([]byte(b), &r) != nil || r.Status.Code != "1" {
			return errors.New("DNSPod：" + r.Status.Message)
		}
		return json.Unmarshal([]byte(b), out)
	}
	f := strings.Split(d.Host, ".")
	var last error
	for i := 0; i+2 <= len(f); i++ {
		dom, sub := strings.Join(f[i:], "."), strings.Join(f[:i], ".")
		if sub == "" {
			sub = "@"
		}
		done := 0
		last = nil
		for _, x := range [][2]string{{"A", ip4}, {"AAAA", ip6}} {
			if x[1] == "" {
				continue
			}
			var l struct {
				Records []struct {
					ID, Value string
					LineID    string `json:"line_id"`
				}
			}
			if last = call("Record.List", url.Values{"domain": {dom}, "sub_domain": {sub}, "record_type": {x[0]}}, &l); last != nil || len(l.Records) == 0 {
				break
			}
			done++
			if r := l.Records[0]; r.Value != x[1] {
				if err := call("Record.Modify", url.Values{"domain": {dom}, "sub_domain": {sub}, "record_id": {r.ID}, "record_type": {x[0]}, "record_line_id": {r.LineID}, "value": {x[1]}}, &struct{}{}); err != nil {
					return err
				}
			}
		}
		if done > 0 && last == nil {
			return nil
		}
	}
	if last == nil {
		last = errors.New("DNSPod：找不到這筆記錄")
	}
	return last
}

func saveDDNS(d DDNS) error {
	k := ddnsKindOf(d.Provider)
	d.Host = strings.ToLower(strings.TrimSpace(d.Host))
	switch {
	case k == nil:
		return errors.New("沒有這個 DDNS 服務")
	case !reFQDN.MatchString(d.Host):
		return errors.New("主機名稱要像 nas.example.com")
	case !d.V4 && !d.V6:
		return errors.New("IPv4 和 IPv6 至少要選一個")
	case oneLine("帳號", d.User+d.Secret+d.URL) != nil:
		return errors.New("帳號、密碼或網址有不能用的字元")
	}
	if k.ID == "custom" || k.ID == "dyndns2" {
		if u, err := url.Parse(d.URL); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
			return errors.New("請填更新網址")
		}
	}
	d.Last4, d.Last6, d.Error, d.Fails, d.At = "", "", "", 0, time.Time{}
	err := update(func(s *State) error {
		for i := range s.DDNS {
			if s.DDNS[i].ID == d.ID {
				if d.Secret == "" {
					d.Secret = s.DDNS[i].Secret
				}
				s.DDNS[i] = d
				return nil
			}
		}
		if d.ID != "" {
			return errors.New("找不到這筆設定")
		}
		d.ID = randHex(4)
		s.DDNS = append(s.DDNS, d)
		return nil
	})
	if err != nil {
		return err
	}
	go runDDNS()
	return nil
}

var ddnsMu sync.Mutex

// runDDNS sends an update when the address changed, and every 25 days in any
// case, because some services drop names that are not renewed.
func runDDNS() {
	ddnsMu.Lock()
	defer ddnsMu.Unlock()
	ips, errs := map[bool]string{}, map[bool]error{}
	for _, d := range view().DDNS {
		if d.Off {
			continue
		}
		var err error
		get := func(v6 bool) string {
			if _, ok := ips[v6]; !ok {
				ips[v6], errs[v6] = publicIP(v6)
			}
			if errs[v6] != nil {
				err = errs[v6]
			}
			return ips[v6]
		}
		var a, b string
		if d.V4 {
			a = get(false)
		}
		if d.V6 {
			b = get(true)
		}
		if err == nil && d.Error == "" && a == d.Last4 && b == d.Last6 && time.Since(d.At) < 25*24*time.Hour {
			continue
		}
		// A refusal is asked again less and less often, up to once in 4 hours.
		if d.Fails > 3 && time.Since(d.At) < min(4*time.Hour, time.Duration(d.Fails)*5*time.Minute) {
			continue
		}
		if err == nil {
			err = d.push(a, b)
		}
		n := d.Fails + 1
		if err == nil {
			event("info", "DDNS "+d.Host+" 已更新為 "+strings.Trim(a+" "+b, " "))
			n = 0
		} else if n == 3 {
			event("warn", "DDNS "+d.Host+" 連續更新失敗："+err.Error())
		}
		update(func(s *State) error {
			for i := range s.DDNS {
				x := &s.DDNS[i]
				if x.ID != d.ID || x.Provider != d.Provider || x.Host != d.Host {
					continue
				}
				x.At, x.Fails, x.Error = time.Now(), n, ""
				if err != nil {
					x.Error = err.Error()
				} else {
					x.Last4, x.Last6 = a, b
				}
			}
			return nil
		})
	}
}

func ddnsLoop() {
	for {
		runDDNS()
		time.Sleep(5 * time.Minute)
	}
}
