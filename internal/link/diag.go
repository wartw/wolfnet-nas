package link

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Diag is what a computer tells about itself when a backup or the connection
// fails. It never holds a key, a password or the name of a file of the person.
// It may come from somebody who has no good key, so the NAS trusts none of it.
type Diag struct {
	Why       string     `json:"why"`       // refused, failed, away, asked
	At        time.Time  `json:"at"`        // the clock of the computer
	Mode      string     `json:"mode"`      // service, or program: opened by a person
	ID        string     `json:"id"`        // which computer of the NAS it takes itself for
	Key       string     `json:"key"`       // see KeyPrint
	Installed time.Time  `json:"installed"` // when it got this key
	Version   string     `json:"version"`
	OS        string     `json:"os"`
	Arch      string     `json:"arch"`
	System    string     `json:"system"`
	Name      string     `json:"name"`
	IP        string     `json:"ip"`
	Boot      string     `json:"boot"`
	Paths     []DiagPath `json:"paths"`
	Drives    []Drive    `json:"drives"`
	Disks     []Disk     `json:"disks"`
	Facts     []string   `json:"facts"`  // "name: value" about the system
	Checks    []DiagLine `json:"checks"` // the result of its test
	Errors    []string   `json:"errors"` // the last error, from the outside to the cause
	Last      *Run       `json:"last"`
	Log       []string   `json:"log"` // the newest lines
}

// DiagPath is one address of the NAS as seen from the computer.
type DiagPath struct {
	Addr   string `json:"addr"`
	Result string `json:"result"`
	MS     int64  `json:"ms"`
}

type DiagLine struct {
	State string `json:"state"`
	Name  string `json:"name"`
	Text  string `json:"text"`
}

// DiagMax is what the NAS takes at most.
const DiagMax = 96 << 10

// KeyPrint tells keys apart without giving one away: a key has 200 random
// bits, so nobody finds it from this.
func KeyPrint(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:4])
}

// Plain leaves only what can stand in a line of text: no control characters,
// and none that turn the direction of the text around.
func Plain(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r == unicode.ReplacementChar || !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}

// Clean cuts everything down to what a real computer would send.
func (d *Diag) Clean() {
	for s, most := range map[*string]int{&d.Why: 10, &d.Mode: 10, &d.ID: 20, &d.Key: 8, &d.Version: 20, &d.OS: 10, &d.Arch: 10, &d.System: 100, &d.Name: 64, &d.IP: 45, &d.Boot: 10} {
		*s = Plain(*s, most)
	}
	d.Paths, d.Drives, d.Disks = first(d.Paths, 16), first(d.Drives, 26), first(d.Disks, 32)
	d.Facts, d.Checks, d.Errors, d.Log = first(d.Facts, 40), first(d.Checks, 40), first(d.Errors, 20), first(d.Log, 300)
	for i := range d.Paths {
		d.Paths[i].Addr, d.Paths[i].Result = Plain(d.Paths[i].Addr, 80), Plain(d.Paths[i].Result, 300)
	}
	for i := range d.Drives {
		x := &d.Drives[i]
		x.Name, x.Label, x.FS = Plain(x.Name, 40), Plain(x.Label, 40), Plain(x.FS, 20)
	}
	for i := range d.Disks {
		d.Disks[i].Name, d.Disks[i].Model = Plain(d.Disks[i].Name, 40), Plain(d.Disks[i].Model, 80)
	}
	for i := range d.Checks {
		x := &d.Checks[i]
		x.State, x.Name, x.Text = Plain(x.State, 10), Plain(x.Name, 40), Plain(x.Text, 500)
	}
	for _, l := range [][]string{d.Facts, d.Errors, d.Log} {
		for i := range l {
			l[i] = Plain(l[i], 500)
		}
	}
	if d.Last != nil {
		d.Last.ID, d.Last.State, d.Last.Message = Plain(d.Last.ID, 20), Plain(d.Last.State, 10), Plain(d.Last.Message, 500)
	}
}

func first[T any](l []T, n int) []T { return l[:min(len(l), n)] }

// Reasons names Diag.Why.
var Reasons = map[string]string{"refused": "NAS 不接受備份金鑰", "failed": "備份失敗", "away": "曾經連不上 NAS", "asked": "手動取得"}

// Text is the whole of it, to read or to send to somebody.
func (d Diag) Text() string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	when := func(t time.Time) string {
		if t.IsZero() {
			return "不明"
		}
		return t.Format("2006-01-02 15:04:05 -07:00")
	}
	size := func(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }
	mode := "背景服務"
	if d.Mode != "service" {
		mode = "有人打開程式"
	}
	why := Reasons[d.Why]
	if why == "" {
		why = "不明"
	}
	p("原因：%s（%s）\n電腦時間：%s", why, mode, when(d.At))
	p("電腦名稱：%s\n系統：%s（%s %s，%s 開機）\n內網 IP：%s", d.Name, d.System, d.OS, d.Arch, d.Boot, d.IP)
	p("備份程式版本：%s\n代號：%s\n金鑰指紋：%s（不是金鑰，只用來比對）\n取得金鑰的時間：%s", d.Version, d.ID, d.Key, when(d.Installed))
	p("\n== 檢查結果")
	for _, x := range d.Checks {
		p("[%s] %s：%s", x.State, x.Name, x.Text)
	}
	p("\n== 連到 NAS 的路徑")
	for _, x := range d.Paths {
		p("%s：%s（%d 毫秒）", x.Addr, x.Result, x.MS)
	}
	p("\n== 磁碟")
	for _, x := range d.Disks {
		p("%s：%s，%s", x.Name, x.Model, size(x.Size))
	}
	for _, x := range d.Drives {
		s := ""
		if x.System {
			s = "，系統"
		}
		p("%s：%s，共 %s，可用 %s%s", x.Name, x.FS, size(x.Size), size(x.Free), s)
	}
	p("\n== 系統")
	for _, x := range d.Facts {
		p("%s", x)
	}
	p("\n== 上次備份")
	if d.Last == nil {
		p("沒有記錄")
	} else {
		p("%s，%s，%s", d.Last.ID, d.Last.State, d.Last.Message)
	}
	p("\n== 最近一次錯誤（由外到內）")
	for _, x := range d.Errors {
		p("%s", x)
	}
	p("\n== 備份程式的記錄（最近 %d 行）", len(d.Log))
	for _, x := range d.Log {
		p("%s", x)
	}
	return b.String()
}
