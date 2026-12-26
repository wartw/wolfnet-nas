package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

/*
Block storage (SAN)

The Linux kernel target (LIO) serves LUNs over iSCSI and Fibre Channel. Every
LUN has one fixed serial number, whatever path leads to it, so a server with
two or more connections recognises them as one disk and MPIO can switch
between them. Only registered hosts can log in, and each sees only its LUNs.
*/

type LUN struct {
	Name   string `json:"name"`
	Volume string `json:"volume"`
	SizeGB int    `json:"sizeGB"`
	Thin   bool   `json:"thin"`
	Num    int    `json:"num"`
	WWN    string `json:"wwn"`
}

type SANHost struct {
	Name string   `json:"name"`
	Type string   `json:"type"` // iscsi, fc
	ID   string   `json:"id"`   // initiator IQN, or WWPN
	User string   `json:"user,omitempty"`
	Pass string   `json:"pass,omitempty"`
	LUNs []string `json:"luns"`
}

type SAN struct {
	Enabled bool      `json:"enabled"`
	IQN     string    `json:"iqn"`
	Portals []string  `json:"portals"`
	FCPorts []string  `json:"fcPorts"`
	LUNs    []LUN     `json:"luns"`
	Hosts   []SANHost `json:"hosts"`
}

var (
	reLUN = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	reIQN = regexp.MustCompile(`^(iqn\.\d{4}-\d{2}\.[a-z0-9.-]+(:[a-z0-9.:_-]+)?|eui\.[0-9a-f]{16})$`)
	reWWN = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

const cfgTarget = "/sys/kernel/config/target"

func (l LUN) file() string    { return "/" + l.Volume + "/.luns/" + l.Name + ".img" }
func (l LUN) dataset() string { return l.Volume + "/lun-" + l.Name }

// store is the LIO backstore path and device of a LUN.
func (l LUN) store(s State) (kind, dev string) {
	if v := s.volume(l.Volume); v != nil && v.Kind == "zfs" {
		return "block", "/dev/zvol/" + l.dataset()
	}
	return "fileio", l.file()
}

func normWWN(s string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), ":", ""), "naa."), "0x")
}

type fcPort struct {
	WWPN  string `json:"wwpn"`
	State string `json:"state"`
	Speed string `json:"speed"`
}

func fcPorts() []fcPort {
	out := []fcPort{}
	ds, _ := filepath.Glob("/sys/class/fc_host/*")
	for _, d := range ds {
		out = append(out, fcPort{normWWN(sysStr(d + "/port_name")), sysStr(d + "/port_state"), sysStr(d + "/speed")})
	}
	return out
}

func targetcli(lines []string) (string, error) {
	return runOpt(cmdOpt{Stdin: strings.Join(lines, "\n") + "\n", Timeout: 2 * time.Minute, Env: []string{"HOME=/var/lib/nasd"}}, "targetcli")
}

// sanScript lists the commands that lead from any earlier configuration to
// the wanted one. Creating what exists only prints a message, so the script
// can run again at any time without disturbing connected servers.
func sanScript(s State, exists func(string) bool) []string {
	c := s.SAN
	out := []string{"set global auto_add_default_portal=false auto_add_mapped_luns=false auto_save_on_exit=false auto_enable_tpgt=false"}
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	for _, l := range c.LUNs {
		k, dev := l.store(s)
		if !exists(dev) {
			continue
		}
		if k == "block" {
			add("/backstores/block create name=%s dev=%s wwn=%s", l.Name, dev, l.WWN)
			add("/backstores/block/%s set attribute emulate_tpu=1", l.Name)
		} else {
			add("/backstores/fileio create name=%s file_or_dev=%s write_back=false wwn=%s", l.Name, dev, l.WWN)
			add("/backstores/fileio/%s set attribute emulate_tpu=1", l.Name)
		}
	}
	fabric := func(root, kind string) {
		for _, l := range c.LUNs {
			if k, dev := l.store(s); exists(dev) {
				add("%s/luns create /backstores/%s/%s lun=%d add_mapped_luns=false", root, k, l.Name, l.Num)
			}
		}
		for _, h := range c.Hosts {
			if h.Type != kind {
				continue
			}
			id := h.ID
			if kind == "fc" {
				id = "naa." + id
			}
			add("%s/acls create %s add_mapped_luns=false", root, id)
			if kind == "iscsi" {
				add("%s/acls/%s set auth userid=%s password=%s", root, id, h.User, h.Pass)
			}
			for _, n := range h.LUNs {
				for _, l := range c.LUNs {
					if _, dev := l.store(s); l.Name == n && exists(dev) {
						add("%s/acls/%s create mapped_lun=%d tpg_lun_or_backstore=%d write_protect=0", root, id, l.Num, l.Num)
					}
				}
			}
		}
	}
	if len(c.Portals) > 0 {
		root := "/iscsi/" + c.IQN + "/tpg1"
		add("/iscsi create %s", c.IQN)
		add("%s set attribute authentication=1 generate_node_acls=0 cache_dynamic_acls=0", root)
		fabric(root, "iscsi")
		for _, p := range c.Portals {
			add("%s/portals create %s 3260", root, p)
		}
		add("%s enable", root)
	}
	for _, p := range c.FCPorts {
		add("/qla2xxx create naa.%s", p)
		fabric("/qla2xxx/naa."+p, "fc")
		add("/qla2xxx/naa.%s enable", p)
	}
	return out
}

func devExists(p string) bool { _, err := os.Stat(p); return err == nil }

func applySAN() error {
	s := view()
	if !s.SAN.Enabled {
		return nil
	}
	for _, m := range []string{"target_core_mod", "target_core_iblock", "target_core_file", "iscsi_target_mod"} {
		if _, err := run("modprobe", m); err != nil {
			return errors.New("核心沒有 iSCSI 目標模組，請安裝 linux-modules-extra 套件：" + err.Error())
		}
	}
	if len(s.SAN.FCPorts) > 0 {
		if _, err := run("modprobe", "tcm_qla2xxx"); err != nil {
			return fmt.Errorf("無法載入光纖通道目標模組：%w", err)
		}
	}
	run("mount", "-t", "configfs", "none", "/sys/kernel/config")
	missing := []string{}
	for _, l := range s.SAN.LUNs {
		_, dev := l.store(s)
		for i := 0; i < 20 && !devExists(dev); i++ {
			time.Sleep(500 * time.Millisecond)
		}
		if !devExists(dev) {
			missing = append(missing, l.Name)
		}
	}
	out, err := targetcli(sanScript(s, devExists))
	if err != nil {
		return err
	}
	if p := sanProblem(s); p != "" {
		return fmt.Errorf("%s：%s", p, lastLines(out, 12))
	}
	if len(missing) > 0 {
		return fmt.Errorf("LUN 的儲存空間無法使用：%s", strings.Join(missing, "、"))
	}
	return nil
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(l[max(0, len(l)-n):], "\n")
}

// sanProblem compares the kernel with the wanted configuration. targetcli
// reads commands from its input and reports success even when one failed.
func sanProblem(s State) string {
	c := s.SAN
	check := func(root, kind string) string {
		if sysStr(root+"/enable") != "1" {
			return "目標沒有啟用"
		}
		for _, h := range c.Hosts {
			if h.Type != kind {
				continue
			}
			id := h.ID
			if kind == "fc" {
				id = colonWWN(id)
			}
			for _, n := range h.LUNs {
				for _, l := range c.LUNs {
					_, dev := l.store(s)
					if l.Name == n && devExists(dev) && !devExists(fmt.Sprintf("%s/acls/%s/lun_%d", root, id, l.Num)) {
						return fmt.Sprintf("主機 %s 沒有對應到 %s", h.Name, n)
					}
				}
			}
		}
		return ""
	}
	if len(c.Portals) > 0 {
		root := cfgTarget + "/iscsi/" + c.IQN + "/tpgt_1"
		if p := check(root, "iscsi"); p != "" {
			return p
		}
		for _, p := range c.Portals {
			if !devExists(root + "/np/" + net.JoinHostPort(p, "3260")) {
				return "無法在 " + p + " 開放 iSCSI"
			}
		}
	}
	for _, p := range c.FCPorts {
		if e := check(cfgTarget+"/qla2xxx/"+colonWWN(p)+"/tpgt_1", "fc"); e != "" {
			return e
		}
	}
	return ""
}

func colonWWN(w string) string {
	var p []string
	for i := 0; i+2 <= len(w); i += 2 {
		p = append(p, w[i:i+2])
	}
	return strings.Join(p, ":")
}

func saveSAN(q SAN) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	old := s.SAN
	local := map[string]bool{}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			local[n.IP.String()] = true
		}
	}
	if q.Enabled {
		for _, p := range q.Portals {
			if !local[p] {
				return fmt.Errorf("這台 NAS 沒有 IP %s", p)
			}
		}
		have := fcPorts()
		for i, p := range q.FCPorts {
			q.FCPorts[i] = normWWN(p)
			if !slices.ContainsFunc(have, func(f fcPort) bool { return f.WWPN == q.FCPorts[i] }) {
				return fmt.Errorf("找不到光纖通道埠 %s", p)
			}
		}
		if len(q.Portals)+len(q.FCPorts) == 0 {
			return errors.New("至少要選一條連線路徑")
		}
	}
	if old.Enabled {
		cmd := []string{}
		for _, p := range old.Portals {
			if !q.Enabled || !slices.Contains(q.Portals, p) {
				cmd = append(cmd, fmt.Sprintf("/iscsi/%s/tpg1/portals delete %s 3260", old.IQN, p))
			}
		}
		if len(old.Portals) > 0 && (!q.Enabled || len(q.Portals) == 0) {
			cmd = append(cmd, "/iscsi delete "+old.IQN)
		}
		for _, p := range old.FCPorts {
			if !q.Enabled || !slices.Contains(q.FCPorts, p) {
				cmd = append(cmd, "/qla2xxx delete naa."+p)
			}
		}
		if len(cmd) > 0 {
			if _, err := targetcli(cmd); err != nil {
				return err
			}
		}
	}
	// The FC adapter must give up its normal (initiator) role at driver load.
	fc := "/etc/modprobe.d/nas-fc-target.conf"
	first := false
	if len(q.FCPorts) > 0 && !devExists(fc) {
		if err := writeFile(fc, "options qla2xxx qlini_mode=disabled\n", 0o644); err != nil {
			return err
		}
		first = true
	}
	if err := update(func(s *State) error {
		s.SAN.Enabled, s.SAN.Portals, s.SAN.FCPorts = q.Enabled, q.Portals, q.FCPorts
		if s.SAN.IQN == "" {
			s.SAN.IQN = "iqn.2026-12.local.nas:" + randID(6)
		}
		return nil
	}); err != nil {
		return err
	}
	if first {
		run("update-initramfs", "-u")
		return errors.New("設定已儲存。光纖通道卡要切換成儲存端模式，請重新開機一次")
	}
	return applySAN()
}

func addLUN(l LUN) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	v := s.volume(l.Volume)
	if v == nil || !isMounted("/"+l.Volume) {
		return errors.New("請選擇儲存空間")
	}
	if !reLUN.MatchString(l.Name) {
		return errors.New("LUN 名稱只能用小寫英文、數字和 -，最多 31 字")
	}
	if l.SizeGB < 1 || l.SizeGB > 1<<20 {
		return errors.New("容量請用 1 GB 以上")
	}
	used := map[int]bool{}
	for _, o := range s.SAN.LUNs {
		if o.Name == l.Name {
			return errors.New("已有同名的 LUN")
		}
		used[o.Num] = true
	}
	for l.Num = 0; used[l.Num]; l.Num++ {
	}
	b := randHex(16)
	l.WWN = fmt.Sprintf("%s-%s-%s-%s-%s", b[:8], b[8:12], b[12:16], b[16:20], b[20:32])
	if v.Kind == "zfs" {
		if _, err := run("zfs", "list", l.dataset()); err == nil {
			return errors.New("ZFS 上已有同名的資料")
		}
		a := []string{"create", "-V", fmt.Sprintf("%dG", l.SizeGB), "-o", "volblocksize=16k", "-o", "volmode=dev"}
		if l.Thin {
			a = append(a, "-s")
		}
		if _, err := run("zfs", append(a, l.dataset())...); err != nil {
			return err
		}
	} else {
		_, _, avail := statfs("/" + l.Volume)
		if !l.Thin && avail < int64(l.SizeGB)<<30 {
			return errors.New("儲存空間剩餘容量不足")
		}
		d := filepath.Dir(l.file())
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if v.FS == "btrfs" {
			run("chattr", "+C", d) // random writes fragment copy-on-write files badly
		}
		f, err := os.OpenFile(l.file(), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		f.Close()
		cmd := []string{"truncate", "-s", fmt.Sprintf("%dG", l.SizeGB), l.file()}
		if !l.Thin {
			cmd = []string{"fallocate", "-l", fmt.Sprintf("%dG", l.SizeGB), l.file()}
		}
		if _, err := run(cmd[0], cmd[1:]...); err != nil {
			os.Remove(l.file())
			return err
		}
	}
	if err := update(func(s *State) error { s.SAN.LUNs = append(s.SAN.LUNs, l); return nil }); err != nil {
		return err
	}
	return applySAN()
}

func growLUN(name string, gb int) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	i := slices.IndexFunc(s.SAN.LUNs, func(l LUN) bool { return l.Name == name })
	if i < 0 {
		return errors.New("找不到 LUN")
	}
	l := s.SAN.LUNs[i]
	if gb <= l.SizeGB || gb > 1<<20 {
		return errors.New("只能放大，不能縮小")
	}
	var err error
	if k, _ := l.store(s); k == "block" {
		_, err = run("zfs", "set", fmt.Sprintf("volsize=%dG", gb), l.dataset())
	} else {
		if l.Thin {
			_, err = run("truncate", "-s", fmt.Sprintf("%dG", gb), l.file())
		} else {
			_, err = run("fallocate", "-l", fmt.Sprintf("%dG", gb), l.file())
		}
	}
	if err != nil {
		return err
	}
	return update(func(s *State) error { s.SAN.LUNs[i].SizeGB = gb; return nil })
}

func deleteLUN(name string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	i := slices.IndexFunc(s.SAN.LUNs, func(l LUN) bool { return l.Name == name })
	if i < 0 {
		return errors.New("找不到 LUN")
	}
	for _, h := range s.SAN.Hosts {
		if slices.Contains(h.LUNs, name) {
			return fmt.Errorf("主機「%s」還在使用這個 LUN，請先取消對應", h.Name)
		}
	}
	l := s.SAN.LUNs[i]
	k, _ := l.store(s)
	if s.SAN.Enabled {
		cmd := []string{}
		if len(s.SAN.Portals) > 0 {
			cmd = append(cmd, fmt.Sprintf("/iscsi/%s/tpg1/luns delete %d", s.SAN.IQN, l.Num))
		}
		for _, p := range s.SAN.FCPorts {
			cmd = append(cmd, fmt.Sprintf("/qla2xxx/naa.%s/luns delete %d", p, l.Num))
		}
		if _, err := targetcli(append(cmd, fmt.Sprintf("/backstores/%s delete %s", k, l.Name))); err != nil {
			return err
		}
	}
	var err error
	if k == "block" {
		for i := 0; i < 5; i++ {
			if _, err = run("zfs", "destroy", "-r", l.dataset()); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
	} else {
		err = os.Remove(l.file())
	}
	if err != nil {
		applySAN()
		return err
	}
	return update(func(s *State) error { s.SAN.LUNs = slices.Delete(s.SAN.LUNs, i, i+1); return nil })
}

func saveHost(h SANHost, create bool) (SANHost, error) {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if strings.TrimSpace(h.Name) == "" || oneLine("名稱", h.Name) != nil {
		return h, errors.New("請輸入主機名稱")
	}
	if h.Type == "fc" {
		h.ID = normWWN(h.ID)
		if !reWWN.MatchString(h.ID) {
			return h, errors.New("WWPN 應為 16 位十六進位，例如 21:00:00:24:ff:00:00:01")
		}
	} else {
		h.Type, h.ID = "iscsi", strings.ToLower(strings.TrimSpace(h.ID))
		if !reIQN.MatchString(h.ID) || len(h.ID) > 223 {
			return h, errors.New("IQN 格式不正確，例如 iqn.1991-05.com.microsoft:server1")
		}
	}
	for _, n := range h.LUNs {
		if !slices.ContainsFunc(s.SAN.LUNs, func(l LUN) bool { return l.Name == n }) {
			return h, fmt.Errorf("找不到 LUN %s", n)
		}
	}
	i := slices.IndexFunc(s.SAN.Hosts, func(o SANHost) bool { return o.ID == h.ID })
	if create {
		if i >= 0 {
			return h, errors.New("這台主機已經登記過了")
		}
		if h.Type == "iscsi" {
			// Windows accepts CHAP secrets of 12 to 16 characters only.
			h.User, h.Pass = "nas"+randID(4), randID(10)
		}
	} else {
		if i < 0 {
			return h, errors.New("找不到主機")
		}
		h.User, h.Pass = s.SAN.Hosts[i].User, s.SAN.Hosts[i].Pass
		if err := unmap(s, s.SAN.Hosts[i], h.LUNs); err != nil {
			return h, err
		}
	}
	if err := update(func(s *State) error {
		if create {
			s.SAN.Hosts = append(s.SAN.Hosts, h)
		} else {
			s.SAN.Hosts[i] = h
		}
		return nil
	}); err != nil {
		return h, err
	}
	return h, applySAN()
}

func aclRoots(s State, h SANHost) []string {
	out := []string{}
	if !s.SAN.Enabled {
		return out
	}
	if h.Type == "iscsi" && len(s.SAN.Portals) > 0 {
		out = append(out, "/iscsi/"+s.SAN.IQN+"/tpg1/acls/"+h.ID)
	}
	if h.Type == "fc" {
		for _, p := range s.SAN.FCPorts {
			out = append(out, "/qla2xxx/naa."+p+"/acls/naa."+h.ID)
		}
	}
	return out
}

func unmap(s State, h SANHost, keep []string) error {
	cmd := []string{}
	for _, r := range aclRoots(s, h) {
		for _, l := range s.SAN.LUNs {
			if slices.Contains(h.LUNs, l.Name) && !slices.Contains(keep, l.Name) {
				cmd = append(cmd, fmt.Sprintf("%s delete %d", r, l.Num))
			}
		}
	}
	if len(cmd) == 0 {
		return nil
	}
	_, err := targetcli(cmd)
	return err
}

func deleteHost(id string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	i := slices.IndexFunc(s.SAN.Hosts, func(h SANHost) bool { return h.ID == id })
	if i < 0 {
		return errors.New("找不到主機")
	}
	cmd := []string{}
	for _, r := range aclRoots(s, s.SAN.Hosts[i]) {
		cmd = append(cmd, deleteCmd(r))
	}
	if len(cmd) > 0 {
		if _, err := targetcli(cmd); err != nil {
			return err
		}
	}
	return update(func(s *State) error { s.SAN.Hosts = slices.Delete(s.SAN.Hosts, i, i+1); return nil })
}

// deleteCmd turns ".../acls/<id>" into the command that deletes it.
func deleteCmd(r string) string {
	i := strings.LastIndex(r, "/")
	return r[:i] + " delete " + r[i+1:]
}

// sanSessions counts the live connections of each iSCSI host.
func sanSessions(s State) map[string]int {
	out := map[string]int{}
	for _, h := range s.SAN.Hosts {
		if h.Type != "iscsi" {
			continue
		}
		info := sysStr(cfgTarget + "/iscsi/" + s.SAN.IQN + "/tpgt_1/acls/" + h.ID + "/info")
		out[h.ID] = strings.Count(info, "TARG_CONN_STATE_LOGGED_IN")
	}
	return out
}
