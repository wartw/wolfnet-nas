package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UPS support uses Network UPS Tools. "usb" watches a UPS on this machine and
// can share it with other devices; "snmp" does the same for a UPS with a network
// card; "net" follows a UPS that another NAS shares.

type UPSConf struct {
	Mode    string `json:"mode"` // off, usb, snmp, net
	Driver  string `json:"driver"`
	Host    string `json:"host"`
	Name    string `json:"name"`
	User    string `json:"user"`
	Pass    string `json:"pass,omitempty"`
	Share   bool   `json:"share"`
	Minutes int    `json:"minutes"` // on battery before shutdown; 0 = until the battery is low
	Local   string `json:"local,omitempty"`

	SNMP SNMPConf `json:"snmp"`
}

type SNMPConf struct {
	Host      string `json:"host"`
	Version   string `json:"version"` // v1, v2c, v3
	Community string `json:"community,omitempty"`
	User      string `json:"user"`
	AuthProto string `json:"authProto"`
	AuthPass  string `json:"authPass,omitempty"`
	PrivProto string `json:"privProto"` // empty = not encrypted
	PrivPass  string `json:"privPass,omitempty"`
}

// attached is true when this NAS talks to the UPS itself.
func (c UPSConf) attached() bool { return c.Mode == "usb" || c.Mode == "snmp" }

// public returns the settings without their secrets.
func (c UPSConf) public() UPSConf {
	c.Pass, c.Local, c.SNMP.Community, c.SNMP.AuthPass, c.SNMP.PrivPass = "", "", "", "", ""
	return c
}

func (c SNMPConf) check() error {
	if net.ParseIP(c.Host) == nil && !reDomain.MatchString(strings.ToLower(c.Host)) {
		return errors.New("UPS 的位址不正確")
	}
	secret := func(what, v string, min int) error {
		if len(v) < min || len(v) > 64 {
			return fmt.Errorf("%s要有 %d 到 64 個字元", what, min)
		}
		for _, r := range v {
			if r <= ' ' || r > '~' || strings.ContainsRune("\"\\#", r) {
				return fmt.Errorf("%s不能有空格、引號、#、\\ 或中文", what)
			}
		}
		return nil
	}
	switch c.Version {
	case "v1", "v2c":
		return secret("社群名稱", c.Community, 1)
	case "v3":
		if !slices.Contains([]string{"MD5", "SHA", "SHA256", "SHA384", "SHA512"}, c.AuthProto) || !slices.Contains([]string{"", "DES", "AES", "AES192", "AES256"}, c.PrivProto) {
			return errors.New("不支援的 SNMP 加密方式")
		}
		if err := secret("SNMP 帳號", c.User, 1); err != nil {
			return err
		}
		if err := secret("驗證密碼", c.AuthPass, 8); err != nil {
			return err
		}
		if c.PrivProto != "" {
			return secret("加密密碼", c.PrivPass, 8)
		}
		return nil
	}
	return errors.New("不支援的 SNMP 版本")
}

// probe asks the UPS once, with a private copy of the settings, so that a
// mistake does not disturb the UPS that is set up now.
func (c SNMPConf) probe() error {
	dir, err := os.MkdirTemp("", "nas-ups-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := writeFile(dir+"/ups.conf", "[ups]\n"+c.driver(), 0o600); err != nil {
		return err
	}
	out, _ := runOpt(cmdOpt{Timeout: 25 * time.Second, Env: []string{"NUT_CONFPATH=" + dir, "NUT_STATEPATH=" + dir}}, "/lib/nut/snmp-ups", "-a", "ups", "-d", "1", "-u", "root")
	if parseUPS(out).Raw == "" {
		return errors.New("連不到 UPS，請確認位址、SNMP 版本和密碼，以及 UPS 的網路卡已開啟 SNMP。原本的設定沒有變更")
	}
	return nil
}

func (c SNMPConf) driver() string {
	o := "\tdriver = snmp-ups\n\tport = " + c.Host + "\n\tmibs = auto\n\tpollfreq = 15\n\tsnmp_retries = 2\n\tsnmp_timeout = 2\n\tsnmp_version = " + c.Version + "\n"
	if c.Version != "v3" {
		return o + "\tcommunity = \"" + c.Community + "\"\n"
	}
	level := "authNoPriv"
	if c.PrivProto != "" {
		level = "authPriv"
	}
	o += fmt.Sprintf("\tsecLevel = %s\n\tsecName = \"%s\"\n\tauthProtocol = %s\n\tauthPassword = \"%s\"\n", level, c.User, c.AuthProto, c.AuthPass)
	if c.PrivProto != "" {
		o += fmt.Sprintf("\tprivProtocol = %s\n\tprivPassword = \"%s\"\n", c.PrivProto, c.PrivPass)
	}
	return o
}

// dummy-ups plays back /etc/nut/nas-test.dev and exists for testing.
var upsDrivers = []string{"usbhid-ups", "nutdrv_qx", "blazer_usb", "bcmxcp_usb", "richcomm_usb", "tripplite_usb", "dummy-ups"}

func (c UPSConf) target() string {
	if c.Mode == "net" {
		return c.Name + "@" + c.Host
	}
	return "ups@localhost"
}

func upsFiles(c UPSConf) map[string]string {
	head := "# Written by nasd. Changes here are lost.\n"
	mon := func(user, pass, role string) string {
		return head + fmt.Sprintf("MONITOR %s 1 %s %s %s\nMINSUPPLIES 1\nSHUTDOWNCMD \"/sbin/shutdown -h +0\"\nPOLLFREQ 5\nPOLLFREQALERT 5\nHOSTSYNC 15\nDEADTIME 25\nPOWERDOWNFLAG /etc/killpower\nFINALDELAY 5\n", c.target(), user, pass, role)
	}
	switch c.Mode {
	case "usb", "snmp":
		port := "auto"
		if c.Driver == "dummy-ups" {
			port = "/etc/nut/nas-test.dev"
		}
		driver := "\tdriver = " + c.Driver + "\n\tport = " + port + "\n"
		if c.Mode == "snmp" {
			driver = c.SNMP.driver()
		}
		listen, users := "LISTEN 127.0.0.1 3493\n", fmt.Sprintf("[nasd]\n\tpassword = %s\n\tupsmon primary\n\tactions = SET\n\tinstcmds = ALL\n", c.Local)
		mode := "standalone"
		if c.Share {
			mode, listen = "netserver", "LISTEN 0.0.0.0 3493\n"
			// The fixed name and password that Synology devices look for.
			// They allow reading the state only.
			users += "[monuser]\n\tpassword = secret\n\tupsmon secondary\n"
		}
		return map[string]string{"nut.conf": head + "MODE=" + mode + "\n", "ups.conf": head + "maxretry = 3\n[ups]\n" + driver,
			"upsd.conf": head + listen, "upsd.users": head + users, "upsmon.conf": mon("nasd", c.Local, "primary")}
	case "net":
		return map[string]string{"nut.conf": head + "MODE=netclient\n", "ups.conf": head, "upsmon.conf": mon(c.User, c.Pass, "secondary")}
	}
	return map[string]string{"nut.conf": head + "MODE=none\n", "ups.conf": head}
}

func saveUPS(c UPSConf) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	old := s.UPS
	switch c.Mode {
	case "off":
	case "usb", "snmp":
		if c.Mode == "usb" && !slices.Contains(upsDrivers, c.Driver) {
			return errors.New("不支援的 UPS 驅動程式")
		}
		if c.Mode == "snmp" {
			// An empty secret keeps the stored one, but never sends it to another address.
			if o := old.SNMP; o.Host == c.SNMP.Host {
				for _, f := range [][2]*string{{&c.SNMP.Community, &o.Community}, {&c.SNMP.AuthPass, &o.AuthPass}, {&c.SNMP.PrivPass, &o.PrivPass}} {
					if *f[0] == "" {
						*f[0] = *f[1]
					}
				}
			}
			if err := c.SNMP.check(); err != nil {
				return err
			}
			if err := c.SNMP.probe(); err != nil {
				return err
			}
		}
		c.Local = old.Local
		if c.Local == "" {
			c.Local = randID(16)
		}
	case "net":
		if c.Pass == "" {
			c.Pass = old.Pass
		}
		if net.ParseIP(c.Host) == nil && !reDomain.MatchString(strings.ToLower(c.Host)) {
			return errors.New("主機不正確")
		}
		if !reUser.MatchString(c.Name) || !reUser.MatchString(c.User) {
			return errors.New("UPS 名稱或帳號不正確")
		}
		if c.Pass == "" || strings.ContainsAny(c.Pass, " \t\r\n\"\\#") {
			return errors.New("密碼不能空白，也不能有空格、引號、# 或 \\")
		}
	default:
		return errors.New("不支援的模式")
	}
	if c.Minutes < 0 || c.Minutes > 600 {
		return errors.New("分鐘數請用 0 到 600")
	}
	for n, t := range upsFiles(c) {
		if err := writeFile("/etc/nut/"+n, t, 0o640); err != nil {
			return err
		}
		if _, err := run("chown", "root:nut", "/etc/nut/"+n); err != nil {
			return err
		}
	}
	if err := update(func(s *State) error { s.UPS = c; return nil }); err != nil {
		return err
	}
	run("systemctl", "daemon-reload")
	run("systemctl", "stop", "nut-monitor", "nut-server")
	if c.Mode == "off" {
		run("systemctl", "disable", "nut-monitor", "nut-server")
		run("systemctl", "stop", "nut-driver@ups")
		run("systemctl", "restart", "nut-driver-enumerator")
		return nil
	}
	units := []string{"nut-monitor"}
	if c.attached() {
		run("systemctl", "restart", "nut-driver-enumerator")
		if _, err := run("systemctl", "restart", "nut-driver@ups"); err != nil {
			if c.Mode == "snmp" {
				return errors.New("設定已儲存，但 UPS 的監看程式沒有啟動，請再試一次")
			}
			return errors.New("找不到 UPS，請確認 USB 線已接好，或換一個驅動程式")
		}
		units = []string{"nut-server", "nut-monitor"}
	}
	for _, u := range units {
		if _, err := run("systemctl", "enable", u); err != nil {
			return err
		}
		if _, err := run("systemctl", "restart", u); err != nil {
			return err
		}
	}
	for i := 0; i < 20; i++ {
		if _, err := readUPS(c); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return errors.New("設定已儲存，但還讀不到 UPS 的狀態")
}

type UPSState struct {
	Status  string  `json:"status"` // online, battery, low, unknown
	Raw     string  `json:"raw"`
	Charge  float64 `json:"charge"`
	Runtime int     `json:"runtime"`
	Load    float64 `json:"load"`
	Model   string  `json:"model"`
	Since   int64   `json:"since"` // when the power failed
	Error   string  `json:"error,omitempty"`
}

func readUPS(c UPSConf) (UPSState, error) {
	out, err := runOpt(cmdOpt{Timeout: 10 * time.Second}, "upsc", c.target())
	if err != nil {
		return UPSState{Status: "unknown"}, err
	}
	return parseUPS(out), nil
}

func parseUPS(out string) UPSState {
	u := UPSState{Status: "unknown", Charge: -1, Runtime: -1, Load: -1}
	mfr := ""
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "ups.status":
			u.Raw = v
			f := strings.Fields(v)
			switch {
			case slices.Contains(f, "OB") && slices.Contains(f, "LB"):
				u.Status = "low"
			case slices.Contains(f, "OB"):
				u.Status = "battery"
			case slices.Contains(f, "OL"):
				u.Status = "online"
			}
		case "battery.charge":
			u.Charge, _ = strconv.ParseFloat(v, 64)
		case "battery.runtime":
			r, _ := strconv.ParseFloat(v, 64)
			u.Runtime = int(r)
		case "ups.load":
			u.Load, _ = strconv.ParseFloat(v, 64)
		case "ups.mfr", "device.mfr":
			mfr = v
		case "ups.model", "device.model":
			u.Model = v
		}
	}
	u.Model = strings.TrimSpace(mfr + " " + u.Model)
	return u
}

var upsNow struct {
	sync.Mutex
	s UPSState
}

func upsLoop() {
	// The packages switch these on when they are installed or upgraded, and
	// without a UPS they only fail.
	if c := view().UPS; c.Mode == "off" || c.Mode == "" {
		run("systemctl", "disable", "--now", "nut-monitor", "nut-server")
		run("systemctl", "reset-failed", "nut-monitor", "nut-server")
	}
	last, failed := "", 0
	var since time.Time
	asked := false
	for range time.Tick(5 * time.Second) {
		c := view().UPS
		if !c.attached() && c.Mode != "net" {
			last, failed, asked, since = "", 0, false, time.Time{}
			continue
		}
		u, err := readUPS(c)
		if err != nil {
			u.Error = err.Error()
			if failed++; failed == 6 {
				event("warn", "讀不到 UPS 的狀態，停電時可能無法自動關機")
			}
		} else {
			if failed >= 6 {
				event("info", "UPS 已恢復連線")
			}
			failed = 0
			if u.Status != last && last != "" || last == "" && u.Status != "online" {
				switch u.Status {
				case "battery":
					event("warn", fmt.Sprintf("停電了，正在使用 UPS 電池，剩餘 %.0f%%", u.Charge))
				case "low":
					event("error", "UPS 電池快用完，系統即將關機")
				case "online":
					event("info", "電力已恢復")
				}
			}
			last = u.Status
			if u.Status == "battery" || u.Status == "low" {
				if since.IsZero() {
					since = time.Now()
				}
			} else {
				since, asked = time.Time{}, false
			}
		}
		if !since.IsZero() {
			u.Since = since.Unix()
			// Also when the UPS stopped answering during the power failure.
			if c.Minutes > 0 && !asked && time.Since(since) >= time.Duration(c.Minutes)*time.Minute {
				asked = true
				event("error", fmt.Sprintf("停電已超過 %d 分鐘，系統現在關機", c.Minutes))
				var err error
				if c.attached() {
					// Tells connected devices first, then shuts this one down.
					_, err = run("upsmon", "-c", "fsd")
				}
				if c.Mode == "net" || err != nil {
					run("shutdown", "-h", "+0")
				}
			}
		}
		upsNow.Lock()
		upsNow.s = u
		upsNow.Unlock()
	}
}

func scanUPS() string {
	out, _ := runOpt(cmdOpt{Timeout: 40 * time.Second}, "nut-scanner", "-U", "-q")
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "driver" {
			if d := strings.Trim(strings.TrimSpace(v), `"`); slices.Contains(upsDrivers, d) {
				return d
			}
		}
	}
	return ""
}

func lvmFilter() {
	// Disks inside LUNs belong to the servers that use them. Without this
	// the NAS could activate a guest's volume group and damage it.
	const f = "/etc/lvm/lvmlocal.conf"
	b, _ := os.ReadFile(f)
	if strings.Contains(string(b), "nasd") {
		return
	}
	writeFile(f, string(b)+"\n# nasd: never touch LVM inside LUNs\ndevices {\n\tglobal_filter = [ \"r|^/dev/zd|\", \"r|^/dev/zvol/|\" ]\n}\n", 0o644)
}
