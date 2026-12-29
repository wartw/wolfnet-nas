package main

import (
	"archive/tar"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/websocket"
)

// Virtual machines run under libvirt. nasd owns their settings and defines
// them anew at every start, so libvirt's copy never has to be edited. The files
// of a machine are in /<volume>/.vms/<id>/.

type VMDisk struct {
	File string `json:"file"` // name in the folder of the machine
	Bus  string `json:"bus"`  // virtio, sata, scsi, ide
	GB   int    `json:"gb"`
	IOPS int    `json:"iops"` // 0: no limit
	SSD  bool   `json:"ssd"`
	// Volume is where the file is; empty means with the machine itself.
	Volume string `json:"volume,omitempty"`
}

type VMNic struct {
	Net   string `json:"net"`   // nat, bridge:<if>, direct:<if>
	Model string `json:"model"` // virtio, e1000e, rtl8139
	MAC   string `json:"mac"`
}

type VMSnap struct {
	Name string    `json:"name"` // as in the images
	Desc string    `json:"desc"`
	At   time.Time `json:"at"`
	Auto bool      `json:"auto"`
}

type VM struct {
	ID     string   `json:"id"` // a UUID
	Name   string   `json:"name"`
	Desc   string   `json:"desc"`
	OS     string   `json:"os"` // linux, windows, other
	Volume string   `json:"volume"`
	CPUs   int      `json:"cpus"`
	MemMB  int      `json:"memMB"`
	Compat bool     `json:"compat"` // a CPU that other hosts have too
	UEFI   bool     `json:"uefi"`
	Secure bool     `json:"secure"`
	TPM    bool     `json:"tpm"`
	Disks  []VMDisk `json:"disks"`
	ISOs   []string `json:"isos"`
	CDBoot bool     `json:"cdBoot"` // try the CD first
	Nics   []VMNic  `json:"nics"`
	USB    []string `json:"usb"` // 046d:c52b
	PCI    []string `json:"pci"` // 0000:01:00.0
	Video  string   `json:"video"`
	Weight int      `json:"weight"` // share of the CPU, 100 is normal
	Auto   bool     `json:"auto"`
	Users  []string `json:"users"` // may see, start and stop it
	Snaps  []VMSnap `json:"snaps"`
	Every  int      `json:"every"` // hours between snapshots, 0: none
	Keep   int      `json:"keep"`
}

type VMInfo struct {
	VM
	State string   `json:"state"` // running, paused, off, …
	CPU   float64  `json:"cpu"`   // percent of its CPUs
	Used  int64    `json:"used"`  // memory in use, bytes
	Space int64    `json:"space"` // on disk
	IPs   []string `json:"ips"`
	Dirty bool     `json:"dirty"` // changes wait for the next start
}

const (
	vmRun     = "/run/nas-vm"
	vmMaxDisk = 65536 // GB
)

var (
	vmMu     sync.Mutex // one change to a machine at a time
	vmBusy   = map[string]string{}
	reVMID   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	reVMFile = regexp.MustCompile(`^disk[0-9a-f]{1,8}\.qcow2$`)
	reISO    = regexp.MustCompile(`^[^/\x00-\x1f]{1,200}\.(iso|ISO|img)$`)
	reMAC    = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	reUSB    = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{4}$`)
	rePCI    = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	vmPkgs   = []string{"libvirt-daemon-system", "qemu-system-x86", "qemu-system-modules-spice", "qemu-utils", "ovmf", "swtpm-tools", "dnsmasq-base", "pciutils", "usbutils", "driverctl"}
)

func vmReady() bool { _, err := os.Stat("/usr/bin/virsh"); return err == nil }

func (s *State) vm(id string) *VM {
	for i := range s.VMs {
		if s.VMs[i].ID == id {
			return &s.VMs[i]
		}
	}
	return nil
}

func vmRoot(vol string) string { return path.Join("/", vol, ".vms") }

// vols are the volumes that hold something of the machine, its own first.
func (v VM) vols() []string {
	l := []string{v.Volume}
	for _, d := range v.Disks {
		if n := v.diskVol(d); !slices.Contains(l, n) {
			l = append(l, n)
		}
	}
	return l
}
func (v VM) diskVol(d VMDisk) string { return firstOf(d.Volume, v.Volume) }
func (v VM) disk(d VMDisk) string    { return path.Join(vmRoot(v.diskVol(d)), v.ID, d.File) }
func (v VM) dir() string             { return path.Join(vmRoot(v.Volume), v.ID) }
func (v VM) dom() string             { return "nas-" + v.ID }
func (v VM) sock() string            { return vmRun + "/" + v.ID + ".vnc" }
func isoDir(vol string) string       { return path.Join(vmRoot(vol), "iso") }

func newUUID() string {
	h := []byte(randHex(16))
	h[12], h[16] = '4', '8'
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:])
}

func newMAC() string {
	h := randHex(3)
	return "52:54:00:" + h[:2] + ":" + h[2:4] + ":" + h[4:]
}

func virsh(args ...string) (string, error) {
	return runOpt(cmdOpt{Timeout: 2 * time.Minute, Env: []string{"LC_ALL=C"}}, "virsh", append([]string{"-q", "-c", "qemu:///system"}, args...)...)
}

// ---- checks ----

func hostCPU() (cpus int, memMB int) {
	b, _ := os.ReadFile("/proc/cpuinfo")
	cpus = strings.Count("\n"+string(b), "\nprocessor")
	m, _ := os.ReadFile("/proc/meminfo")
	var kb int
	fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(string(m), "MemTotal:")), "%d", &kb)
	return cpus, kb / 1024
}

func (v *VM) check(s State) error {
	v.Name = strings.TrimSpace(v.Name)
	if v.Name == "" || len(v.Name) > 100 || oneLine("名稱", v.Name) != nil || len(v.Desc) > 1000 {
		return errors.New("請填虛擬機名稱")
	}
	for _, o := range s.VMs {
		if o.ID != v.ID && strings.EqualFold(o.Name, v.Name) {
			return errors.New("已經有同名的虛擬機")
		}
	}
	if !slices.Contains([]string{"linux", "windows", "other"}, v.OS) {
		return errors.New("請選擇作業系統類型")
	}
	cpus, mem := hostCPU()
	if v.CPUs < 1 || v.CPUs > cpus {
		return fmt.Errorf("處理器要在 1 到 %d 之間", cpus)
	}
	if v.MemMB < 128 || v.MemMB > mem-512 {
		return fmt.Errorf("記憶體要在 128 MB 到 %d MB 之間，要留一些給 NAS", mem-512)
	}
	if v.Secure && !v.UEFI {
		return errors.New("安全開機需要 UEFI")
	}
	if len(v.Disks) > 8 || len(v.Nics) > 8 || len(v.ISOs) > 2 {
		return errors.New("最多 8 顆磁碟、8 張網路卡和 2 個映像檔")
	}
	ide := 0
	seen := map[string]bool{}
	for _, d := range v.Disks {
		if !reVMFile.MatchString(d.File) || seen[d.File] {
			return errors.New("磁碟檔名不正確")
		}
		seen[d.File] = true
		if !slices.Contains([]string{"virtio", "sata", "scsi", "ide"}, d.Bus) || d.GB < 1 || d.GB > vmMaxDisk || d.IOPS < 0 || d.IOPS > 1e6 {
			return errors.New("磁碟設定不正確")
		}
		if d.Bus == "ide" {
			ide++
		}
	}
	if ide > 0 && (v.UEFI || ide+len(v.ISOs) > 4) {
		return errors.New("IDE 磁碟最多 4 個（含光碟），而且不能和 UEFI 一起使用")
	}
	for _, f := range v.ISOs {
		if !reISO.MatchString(f) {
			return errors.New("映像檔名稱不正確")
		}
		if _, err := os.Stat(path.Join(isoDir(v.Volume), f)); err != nil {
			return fmt.Errorf("找不到映像檔 %s", f)
		}
	}
	for i := range v.Nics {
		n := &v.Nics[i]
		if n.MAC == "" {
			n.MAC = newMAC()
		}
		n.MAC = strings.ToLower(n.MAC)
		if b, err := strconv.ParseUint(n.MAC[:2], 16, 8); !reMAC.MatchString(n.MAC) || err != nil || b&1 != 0 {
			return errors.New("MAC 位址不正確")
		}
		if !slices.Contains([]string{"virtio", "e1000e", "rtl8139"}, n.Model) {
			return errors.New("網路卡型號不正確")
		}
		if k, f, _ := strings.Cut(n.Net, ":"); n.Net != "nat" && (k != "bridge" && k != "direct" || !reIf.MatchString(f)) {
			return errors.New("請選擇虛擬機的網路")
		}
		if f, ok := strings.CutPrefix(n.Net, "bridge:"); ok {
			if _, err := net.InterfaceByName(bridgeName(f)); err != nil {
				return fmt.Errorf("請先到「網路」把 %s 設成讓虛擬機共用", f)
			}
		}
		for _, o := range s.VMs {
			for _, m := range o.Nics {
				if o.ID != v.ID && m.MAC == n.MAC {
					return fmt.Errorf("MAC 位址 %s 已經給「%s」使用", n.MAC, o.Name)
				}
			}
		}
	}
	for _, u := range v.USB {
		if !reUSB.MatchString(u) {
			return errors.New("USB 裝置不正確")
		}
	}
	for _, p := range v.PCI {
		if !rePCI.MatchString(p) {
			return errors.New("PCI 裝置不正確")
		}
	}
	if v.Video == "" {
		v.Video = "virtio"
	}
	if !slices.Contains([]string{"virtio", "vga", "none"}, v.Video) {
		return errors.New("顯示卡類型不正確")
	}
	if v.Weight == 0 {
		v.Weight = 100
	}
	if v.Weight < 10 || v.Weight > 1000 {
		return errors.New("處理器優先權不正確")
	}
	v.Users = slices.DeleteFunc(v.Users, func(u string) bool { return s.user(u) == nil })
	if v.Every < 0 || v.Every > 8760 || v.Every > 0 && (v.Keep < 1 || v.Keep > 200) {
		return errors.New("快照排程不正確")
	}
	return nil
}

// ---- the machine as libvirt wants it ----

func xmlText(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (v VM) xml() string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	q := func(s string) string { return "'" + xmlText(s) + "'" }
	p("<domain type='kvm'>")
	p("<name>%s</name><uuid>%s</uuid><title>%s</title>", v.dom(), v.ID, xmlText(v.Name))
	p("<memory unit='MiB'>%d</memory><vcpu>%d</vcpu>", v.MemMB, v.CPUs)
	p("<cputune><shares>%d</shares></cputune>", v.Weight*1024/100)
	mach := "q35"
	for _, d := range v.Disks {
		if d.Bus == "ide" {
			mach = "pc"
		}
	}
	if v.UEFI {
		yn := map[bool]string{true: "yes", false: "no"}[v.Secure]
		code, vars := "OVMF_CODE_4M.fd", "OVMF_VARS_4M.fd"
		if v.Secure {
			code, vars = "OVMF_CODE_4M.ms.fd", "OVMF_VARS_4M.ms.fd"
		}
		p("<os><type arch='x86_64' machine='%s'>hvm</type><loader readonly='yes' secure='%s' type='pflash'>/usr/share/OVMF/%s</loader><nvram template='/usr/share/OVMF/%s'>%s</nvram><bootmenu enable='yes' timeout='2000'/></os>", mach, yn, code, vars, xmlText(v.dir()+"/nvram.fd"))
	} else {
		p("<os><type arch='x86_64' machine='%s'>hvm</type><bootmenu enable='yes' timeout='2000'/></os>", mach)
	}
	p("<features><acpi/><apic/>")
	if v.Secure {
		p("<smm state='on'/>")
	}
	if v.OS == "windows" {
		p("<hyperv mode='custom'><relaxed state='on'/><vapic state='on'/><spinlocks state='on' retries='8191'/><vpindex state='on'/><runtime state='on'/><synic state='on'/><stimer state='on'/><frequencies state='on'/></hyperv>")
	}
	if len(v.PCI) > 0 {
		p("<kvm><hidden state='on'/></kvm>")
	}
	p("</features>")
	top := fmt.Sprintf("<topology sockets='1' dies='1' cores='%d' threads='1'/>", v.CPUs)
	if v.Compat {
		p("<cpu mode='custom' match='exact'><model fallback='allow'>qemu64</model>%s<feature policy='optional' name='ssse3'/><feature policy='optional' name='sse4.1'/><feature policy='optional' name='sse4.2'/><feature policy='optional' name='popcnt'/><feature policy='optional' name='aes'/></cpu>", top)
	} else {
		p("<cpu mode='host-passthrough' migratable='on'>%s</cpu>", top)
	}
	if v.OS == "windows" {
		p("<clock offset='localtime'><timer name='rtc' tickpolicy='catchup'/><timer name='pit' tickpolicy='delay'/><timer name='hpet' present='no'/><timer name='hypervclock' present='yes'/></clock>")
	} else {
		p("<clock offset='utc'><timer name='rtc' tickpolicy='catchup'/><timer name='pit' tickpolicy='delay'/><timer name='hpet' present='no'/></clock>")
	}
	p("<on_poweroff>destroy</on_poweroff><on_reboot>restart</on_reboot><on_crash>restart</on_crash><devices><emulator>/usr/bin/qemu-system-x86_64</emulator>")
	scsi := false
	n := map[string]int{}
	dev := func(bus string) string {
		pre := map[string]string{"virtio": "vd", "sata": "sd", "scsi": "sd", "ide": "hd"}[bus]
		n[pre]++
		return pre + string(rune('a'+n[pre]-1))
	}
	boot := 1
	if v.CDBoot {
		boot += len(v.ISOs)
	}
	for i, d := range v.Disks {
		scsi = scsi || d.Bus == "scsi"
		disc := " discard='unmap'"
		rot := ""
		if d.SSD && d.Bus != "virtio" {
			rot = " rotation_rate='1'"
		}
		lim := ""
		if d.IOPS > 0 {
			lim = fmt.Sprintf("<iotune><total_iops_sec>%d</total_iops_sec></iotune>", d.IOPS)
		}
		p("<disk type='file' device='disk'><driver name='qemu' type='qcow2'%s/><source file=%s/><target dev='%s' bus='%s'%s/>%s<boot order='%d'/></disk>", disc, q(v.disk(d)), dev(d.Bus), d.Bus, rot, lim, boot+i)
	}
	cdbus := "sata"
	if mach == "pc" {
		cdbus = "ide"
	}
	for i, f := range v.ISOs {
		o := boot + len(v.Disks) + i
		if v.CDBoot {
			o = 1 + i
		}
		p("<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file=%s/><target dev='%s' bus='%s'/><readonly/><boot order='%d'/></disk>", q(path.Join(isoDir(v.Volume), f)), dev(cdbus), cdbus, o)
	}
	if scsi {
		p("<controller type='scsi' index='0' model='virtio-scsi'/>")
	}
	for _, x := range v.Nics {
		k, f, _ := strings.Cut(x.Net, ":")
		switch k {
		case "bridge":
			p("<interface type='bridge'><source bridge='%s'/>", bridgeName(f))
		case "direct":
			p("<interface type='direct'><source dev='%s' mode='bridge'/>", f)
		default:
			p("<interface type='network'><source network='default'/>")
		}
		p("<mac address='%s'/><model type='%s'/></interface>", x.MAC, x.Model)
	}
	p("<channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel>")
	p("<serial type='pty'/><console type='pty'/>")
	if v.TPM {
		p("<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>")
	}
	p("<controller type='usb' model='qemu-xhci' ports='15'/><input type='tablet' bus='usb'/><input type='keyboard' bus='usb'/>")
	if v.Video != "none" {
		p("<graphics type='vnc'><listen type='socket' socket=%s/></graphics><video><model type='%s'/></video>", q(v.sock()), v.Video)
	} else {
		p("<video><model type='none'/></video>")
	}
	for _, u := range v.USB {
		a, c, _ := strings.Cut(u, ":")
		p("<hostdev mode='subsystem' type='usb'><source startupPolicy='optional'><vendor id='0x%s'/><product id='0x%s'/></source></hostdev>", a, c)
	}
	for _, d := range v.PCI {
		p("<hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0x%s' bus='0x%s' slot='0x%s' function='0x%s'/></source></hostdev>", d[0:4], d[5:7], d[8:10], d[11:])
	}
	p("<memballoon model='virtio'><stats period='10'/></memballoon><rng model='virtio'><backend model='random'>/dev/urandom</backend></rng></devices></domain>")
	return b.String()
}

// ---- state ----

func domStates() map[string]string {
	m := map[string]string{}
	if !vmReady() {
		return m
	}
	out, err := virsh("list", "--all")
	if err != nil {
		return m
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && strings.HasPrefix(f[1], "nas-") {
			st := strings.Join(f[2:], " ")
			m[strings.TrimPrefix(f[1], "nas-")] = map[string]string{"shut off": "off", "in shutdown": "stopping", "idle": "running", "crashed": "off", "pmsuspended": "paused"}[st]
			if m[strings.TrimPrefix(f[1], "nas-")] == "" {
				m[strings.TrimPrefix(f[1], "nas-")] = st
			}
		}
	}
	return m
}

func vmState(id string) string {
	return firstOf(domStates()[id], "off")
}

var vmCPU = struct {
	sync.Mutex
	at  map[string]time.Time
	ns  map[string]int64
	pct map[string]float64
}{at: map[string]time.Time{}, ns: map[string]int64{}, pct: map[string]float64{}}

// parseStats reads "virsh domstats --raw".
func parseStats(out string) map[string]map[string]string {
	all := map[string]map[string]string{}
	var cur map[string]string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if d, ok := strings.CutPrefix(l, "Domain: 'nas-"); ok {
			cur = map[string]string{}
			all[strings.TrimSuffix(d, "'")] = cur
		} else if k, v, ok := strings.Cut(l, "="); ok && cur != nil {
			cur[k] = v
		}
	}
	return all
}

func listVMs(u *User) []VMInfo {
	s := view()
	out := []VMInfo{}
	st := domStates()
	var stats map[string]map[string]string
	if slices.ContainsFunc(s.VMs, func(v VM) bool { return st[v.ID] == "running" }) {
		o, _ := virsh("domstats", "--raw", "--cpu-total", "--balloon", "--list-active")
		stats = parseStats(o)
	}
	for _, v := range s.VMs {
		if !v.seenBy(u) {
			continue
		}
		i := VMInfo{VM: v, State: firstOf(st[v.ID], "off"), IPs: []string{}}
		for _, d := range v.Disks {
			i.Space += blocks(v.disk(d))
		}
		if x := stats[v.ID]; x != nil {
			ns, _ := strconv.ParseInt(x["cpu.time"], 10, 64)
			vmCPU.Lock()
			if t := vmCPU.at[v.ID]; time.Since(t) > 2*time.Second {
				if d := ns - vmCPU.ns[v.ID]; !t.IsZero() && d >= 0 {
					vmCPU.pct[v.ID] = min(100, 100*float64(d)/float64(time.Since(t).Nanoseconds())/float64(max(1, v.CPUs)))
				}
				vmCPU.at[v.ID], vmCPU.ns[v.ID] = time.Now(), ns
			}
			i.CPU = vmCPU.pct[v.ID]
			vmCPU.Unlock()
			avail, _ := strconv.ParseInt(x["balloon.available"], 10, 64)
			usable, _ := strconv.ParseInt(x["balloon.usable"], 10, 64)
			if avail > 0 && usable > 0 {
				i.Used = (avail - usable) * 1024
			}
			b, _ := os.ReadFile(v.dir() + "/started.xml")
			i.Dirty = string(b) != v.xml()
			i.IPs = vmIPs(v)
		}
		if !u.Admin {
			i.Users, i.Disks, i.PCI, i.USB, i.Snaps = nil, nil, nil, nil, nil
		}
		out = append(out, i)
	}
	return out
}

func (v VM) seenBy(u *User) bool { return u.Admin || slices.Contains(v.Users, u.Name) }

func blocks(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	if x, ok := fi.Sys().(*syscall.Stat_t); ok {
		return x.Blocks * 512
	}
	return fi.Size()
}

var reIPLine = regexp.MustCompile(`(\d+\.\d+\.\d+\.\d+|[0-9a-f:]+:[0-9a-f:]+)/\d+`)

// vmIPs asks the leases of the NAT network, then the neighbours of the NAS.
func vmIPs(v VM) []string {
	l := []string{}
	for _, n := range v.Nics {
		if n.Net == "nat" {
			if o, err := virsh("domifaddr", v.dom()); err == nil {
				for _, m := range reIPLine.FindAllStringSubmatch(o, -1) {
					l = append(l, m[1])
				}
			}
			break
		}
	}
	o, _ := run("ip", "neigh")
	for _, x := range strings.Split(o, "\n") {
		f := strings.Fields(x)
		if len(f) > 4 && slices.ContainsFunc(v.Nics, func(n VMNic) bool { return n.Net != "nat" && slices.Contains(f, n.MAC) }) && !strings.HasPrefix(f[0], "fe80") && !slices.Contains(l, f[0]) {
			l = append(l, f[0])
		}
	}
	if len(l) == 0 && slices.ContainsFunc(v.Nics, func(n VMNic) bool { return n.Net != "nat" }) {
		// The agent in the guest knows, if there is one. Else wake the
		// neighbours; the answer is there the next time the page asks.
		if o, err := runOpt(cmdOpt{Timeout: 3 * time.Second}, "virsh", "-c", "qemu:///system", "domifaddr", v.dom(), "--source", "agent"); err == nil {
			for _, m := range reIPLine.FindAllStringSubmatch(o, -1) {
				if ip := net.ParseIP(m[1]); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
					l = append(l, m[1])
				}
			}
		}
		if len(l) == 0 {
			go wakeNeighbours()
		}
	}
	return l
}

var lastWake atomic.Int64

// wakeNeighbours sends every address in the networks that machines share with
// the NAS one empty packet, so that the kernel learns who has which address.
func wakeNeighbours() {
	now := time.Now().Unix()
	if o := lastWake.Load(); now-o < 60 || !lastWake.CompareAndSwap(o, now) {
		return
	}
	l, _ := net.Interfaces()
	for _, i := range l {
		if !strings.HasPrefix(i.Name, "vb-") {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || !p.Addr().Is4() || p.Bits() < 22 {
				continue
			}
			for x := p.Masked().Addr().Next(); p.Contains(x); x = x.Next() {
				if c, err := net.Dial("udp", net.JoinHostPort(x.String(), "9")); err == nil {
					c.Write([]byte{0})
					c.Close()
				}
				time.Sleep(2 * time.Millisecond) // the kernel only keeps some unanswered at a time
			}
		}
	}
}

// claim keeps two operations on one machine apart.
func vmClaim(id, what string) (func(), error) {
	vmMu.Lock()
	defer vmMu.Unlock()
	if w := vmBusy[id]; w != "" {
		return nil, errors.New("這台虛擬機正在" + w)
	}
	vmBusy[id] = what
	return func() { vmMu.Lock(); delete(vmBusy, id); vmMu.Unlock() }, nil
}

func getVM(id string) (VM, error) {
	s := view()
	if v := s.vm(id); v != nil {
		for _, n := range v.vols() {
			if !isMounted("/" + n) {
				return *v, fmt.Errorf("儲存空間 %s 目前無法使用", n)
			}
		}
		return *v, nil
	}
	return VM{}, errors.New("找不到這台虛擬機")
}

// ---- start and stop ----

// vmRunDir holds the sockets of the screens. QEMU makes them as its own user,
// so its group may add files here but not touch those of others.
func vmRunDir() error {
	if err := os.MkdirAll(vmRun, 0o700); err != nil {
		return err
	}
	if _, err := run("chown", "root:kvm", vmRun); err != nil {
		return err
	}
	return os.Chmod(vmRun, 0o770|os.ModeSticky)
}

func startVM(v VM) error {
	if vmState(v.ID) == "paused" {
		_, err := virsh("resume", v.dom())
		return err
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return errors.New("這台 NAS 的處理器沒有開啟虛擬化。請到主機板的 BIOS 開啟 Intel VT-x 或 AMD-V")
	}
	s := view()
	if err := v.check(s); err != nil {
		return err
	}
	if err := checkPassthrough(v, s); err != nil {
		return err
	}
	_, mem := hostCPU()
	used := v.MemMB
	st := domStates()
	for _, o := range s.VMs {
		if o.ID != v.ID && st[o.ID] != "" && st[o.ID] != "off" {
			used += o.MemMB
		}
	}
	if used > mem-512 {
		return fmt.Errorf("記憶體不夠：執行中的虛擬機加上這台要 %d MB，NAS 只有 %d MB", used, mem)
	}
	for _, n := range v.vols() {
		if freeSpace("/"+n) < 1<<30 {
			return fmt.Errorf("%s 的空間快滿了，虛擬機可能會損壞，所以沒有啟動", n)
		}
	}
	if err := vmRunDir(); err != nil {
		return err
	}
	if err := vmNets(); err != nil {
		return err
	}
	x := v.xml()
	f := v.dir() + "/started.xml"
	if err := writeFile(f, x, 0o600); err != nil {
		return err
	}
	if _, err := virsh("define", f); err != nil {
		return errors.New("虛擬機設定有問題：" + err.Error())
	}
	os.Remove(v.sock())
	if _, err := virsh("start", v.dom()); err != nil {
		return errors.New("沒有啟動：" + lastLine(err.Error()))
	}
	return nil
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimPrefix(l[len(l)-1], "error: ")
}

func vmPower(id, act string) error {
	v, err := getVM(id)
	if err != nil {
		return err
	}
	free, err := vmClaim(id, "切換狀態")
	if err != nil {
		return err
	}
	defer free()
	switch act {
	case "start":
		return startVM(v)
	case "shutdown":
		_, err = virsh("shutdown", v.dom())
	case "reboot":
		_, err = virsh("reboot", v.dom())
	case "off":
		_, err = virsh("destroy", v.dom())
	case "reset":
		_, err = virsh("reset", v.dom())
	case "pause":
		_, err = virsh("suspend", v.dom())
	default:
		return errors.New("不支援的動作")
	}
	if err != nil {
		return errors.New(lastLine(err.Error()))
	}
	return nil
}

// vmNets starts the NAT network and lets bridged machines pass Docker's rules.
func vmNets() error {
	if out, err := virsh("net-list", "--name"); err == nil && !slices.Contains(strings.Fields(out), "default") {
		if _, err := virsh("net-start", "default"); err != nil {
			return errors.New("虛擬機的 NAT 網路沒有啟動：" + lastLine(err.Error()))
		}
		virsh("net-autostart", "default")
	}
	// Docker drops forwarded packets, and with br_netfilter that includes
	// frames inside a bridge.
	rule := []string{"DOCKER-USER", "-i", "vb-+", "-o", "vb-+", "-j", "ACCEPT"}
	for _, t := range []string{"iptables", "ip6tables"} {
		if _, err := run(t, append([]string{"-w", "-C"}, rule...)...); err != nil {
			run(t, append([]string{"-w", "-I"}, rule...)...)
		}
	}
	return nil
}

// stopVMs shuts down the machines of a volume, or all.
func stopVMs(vol string, wait time.Duration) error {
	on := func() (l []VM) {
		st := domStates()
		for _, v := range view().VMs {
			if (vol == "" || slices.Contains(v.vols(), vol)) && st[v.ID] != "" && st[v.ID] != "off" {
				l = append(l, v)
			}
		}
		return
	}
	for _, v := range on() {
		virsh("resume", v.dom())
		virsh("shutdown", v.dom())
	}
	end := time.Now().Add(wait)
	for len(on()) > 0 && time.Now().Before(end) {
		time.Sleep(2 * time.Second)
	}
	for _, v := range on() {
		virsh("destroy", v.dom())
	}
	if len(on()) > 0 {
		return errors.New("還有虛擬機停不下來")
	}
	return nil
}

// ---- create, change, delete ----

func installVMs() (*Job, error) {
	return startOnce("安裝虛擬機功能", prepareVMs), nil
}

// prepareVMs gets what virtual machines need, if it is not there yet.
func prepareVMs(log func(string)) error {
	if !vmReady() {
		if err := online("http://archive.ubuntu.com/ubuntu/"); err != nil {
			return err
		}
		if err := aptInstall(log, vmPkgs...); err != nil {
			return err
		}
	}
	// nasd starts the machines itself, once their volume is there.
	if err := steps(log, []string{"systemctl", "enable", "--now", "libvirtd"}); err != nil {
		return err
	}
	if err := writeFile("/etc/default/libvirt-guests", "# Written by nasd\nON_BOOT=ignore\nON_SHUTDOWN=shutdown\nPARALLEL_SHUTDOWN=10\nSHUTDOWN_TIMEOUT=120\n", 0o644); err != nil {
		return err
	}
	run("systemctl", "enable", "--now", "libvirt-guests")
	return vmNets()
}

func aptInstall(log func(string), pkgs ...string) error {
	env := []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a"}
	if _, err := runOpt(cmdOpt{Timeout: 30 * time.Minute, Env: env, Log: log}, "apt-get", "-o", "DPkg::Lock::Timeout=600", "update", "-q"); err != nil {
		return err
	}
	_, err := runOpt(cmdOpt{Timeout: 2 * time.Hour, Env: env, Log: log}, "apt-get", append([]string{"-o", "DPkg::Lock::Timeout=600", "install", "-y", "-q", "--no-install-recommends"}, pkgs...)...)
	return err
}

func vmFolders(vol string) error {
	for _, d := range []string{vmRoot(vol), isoDir(vol)} {
		if err := os.MkdirAll(d, 0o711); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o711); err != nil {
			return err
		}
	}
	return nil
}

func newDisk(v VM, log func(string), d VMDisk) error {
	if free := freeSpace("/" + v.diskVol(d)); free < 2<<30 {
		return errors.New("儲存空間不夠")
	}
	if err := os.MkdirAll(path.Dir(v.disk(d)), 0o711); err != nil {
		return err
	}
	_, err := runOpt(cmdOpt{Timeout: 10 * time.Minute, Log: log}, "qemu-img", "create", "-q", "-f", "qcow2", "-o", "lazy_refcounts=on,extended_l2=off", v.disk(d), fmt.Sprintf("%dG", d.GB))
	return err
}

// saveVM creates a machine or changes one. A disk without a file is new; one
// that got bigger grows.
func saveVM(v VM, by string) error {
	if !vmReady() {
		return errors.New("請先安裝虛擬機功能")
	}
	s := view()
	old := s.vm(v.ID)
	if v.ID == "" {
		if s.volume(v.Volume) == nil || !isMounted("/"+v.Volume) {
			return errors.New("請選擇儲存空間")
		}
		if err := vmFolders(v.Volume); err != nil {
			return err
		}
		v.ID, v.Snaps = newUUID(), nil
	} else if old == nil {
		return errors.New("找不到這台虛擬機")
	} else {
		v.Volume, v.Snaps = old.Volume, old.Snaps
	}
	free, err := vmClaim(v.ID, "變更設定")
	if err != nil {
		return err
	}
	defer free()
	var fresh, grow []VMDisk
	for i := range v.Disks {
		d := &v.Disks[i]
		if d.File == "" {
			d.File = "disk" + randHex(3) + ".qcow2"
			if d.Volume == v.Volume {
				d.Volume = ""
			}
			if d.Volume != "" {
				if s.volumeOK(d.Volume) != nil {
					return errors.New("請選擇磁碟要放的儲存空間")
				}
				if err := vmFolders(d.Volume); err != nil {
					return err
				}
			}
			fresh = append(fresh, *d)
			continue
		}
		var o *VMDisk
		if old != nil {
			for j := range old.Disks {
				if old.Disks[j].File == d.File {
					o = &old.Disks[j]
				}
			}
		}
		if o == nil {
			return errors.New("找不到這顆磁碟")
		}
		d.Volume = o.Volume // moveDisk changes it
		if d.GB < o.GB {
			return errors.New("磁碟只能放大，縮小會損壞裡面的資料")
		}
		if d.GB > o.GB {
			grow = append(grow, *d)
		}
	}
	if err := v.check(s); err != nil {
		return err
	}
	st := vmState(v.ID)
	if old != nil && len(v.Snaps) > 0 && (len(fresh) > 0 || len(grow) > 0 || len(v.Disks) != len(old.Disks)) {
		return errors.New("有快照時不能新增、移除或放大磁碟，請先刪除快照")
	}
	if old != nil && st != "off" && len(v.Disks)-len(fresh) != len(old.Disks) {
		return errors.New("移除磁碟前請先把虛擬機關機")
	}
	if err := os.MkdirAll(v.dir(), 0o711); err != nil {
		return err
	}
	undo := func() {
		for _, d := range fresh {
			os.Remove(v.disk(d))
		}
		if old == nil {
			v.wipe()
		}
	}
	for _, d := range fresh {
		if err := newDisk(v, func(string) {}, d); err != nil {
			undo()
			return err
		}
	}
	for _, d := range grow {
		f := v.disk(d)
		if st == "off" {
			_, err = run("qemu-img", "resize", "-q", "-f", "qcow2", f, fmt.Sprintf("%dG", d.GB))
		} else {
			_, err = virsh("blockresize", v.dom(), f, fmt.Sprintf("%dG", d.GB))
		}
		if err != nil {
			undo()
			return err
		}
	}
	if err := update(func(s *State) error {
		if o := s.vm(v.ID); o != nil {
			*o = v
		} else {
			s.VMs = append(s.VMs, v)
		}
		return nil
	}); err != nil {
		undo()
		return err
	}
	if old != nil {
		for _, d := range old.Disks {
			if !slices.ContainsFunc(v.Disks, func(x VMDisk) bool { return x.File == d.File }) {
				os.Remove(v.disk(d))
				os.Remove(path.Dir(v.disk(d))) // when it was the last one there
			}
		}
		if st == "running" && !slices.Equal(old.ISOs, v.ISOs) {
			changeCD(*old, v)
		}
	}
	return nil
}

// changeCD swaps the discs of a running machine that keeps its drives.
func changeCD(old, v VM) {
	if len(old.ISOs) != len(v.ISOs) {
		return
	}
	out, err := virsh("domblklist", v.dom(), "--details")
	if err != nil {
		return
	}
	i := 0
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[1] == "cdrom" && i < len(v.ISOs) {
			virsh("change-media", v.dom(), f[2], path.Join(isoDir(v.Volume), v.ISOs[i]), "--update", "--live", "--force")
			i++
		}
	}
}

func deleteVM(id string) error {
	s := view()
	v := s.vm(id)
	if v == nil {
		return errors.New("找不到這台虛擬機")
	}
	free, err := vmClaim(id, "刪除")
	if err != nil {
		return err
	}
	defer free()
	if vmState(id) != "off" {
		return errors.New("請先把虛擬機關機")
	}
	for _, n := range v.vols() {
		if !isMounted("/" + n) {
			return fmt.Errorf("儲存空間 %s 目前無法使用，不能刪除", n)
		}
	}
	virsh("undefine", v.dom(), "--nvram", "--tpm")
	if err := v.wipe(); err != nil {
		return err
	}
	return update(func(s *State) error {
		s.VMs = slices.DeleteFunc(s.VMs, func(x VM) bool { return x.ID == id })
		return nil
	})
}

// wipe removes the folders of a machine on every volume.
func (v VM) wipe() error {
	var err error
	for _, n := range v.vols() {
		err = errors.Join(err, os.RemoveAll(path.Join(vmRoot(n), v.ID)))
	}
	return err
}

// moveDisk takes one disk to another volume. The old file goes only after the
// copy was compared with it and the settings point to the new one.
func moveDisk(id, file, vol string) (*Job, error) {
	v, err := getVM(id)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(v.Disks, func(d VMDisk) bool { return d.File == file })
	if i < 0 {
		return nil, errors.New("找不到這顆磁碟")
	}
	if err := view().volumeOK(vol); err != nil {
		return nil, err
	}
	old := v.Disks[i]
	if v.diskVol(old) == vol {
		return nil, errors.New("磁碟已經在這個儲存空間")
	}
	if vmState(id) != "off" {
		return nil, errors.New("請先把虛擬機關機再搬磁碟")
	}
	from, size := v.disk(old), blocks(v.disk(old))
	if freeSpace("/"+vol) < size+(2<<30) {
		return nil, errors.New("儲存空間 " + vol + " 不夠")
	}
	free, err := vmClaim(id, "搬移磁碟")
	if err != nil {
		return nil, err
	}
	to := old
	if to.Volume = vol; vol == v.Volume {
		to.Volume = ""
	}
	return startJob("搬移「"+v.Name+"」的磁碟到 "+vol, func(log func(string)) (err error) {
		defer free()
		if err := vmFolders(vol); err != nil {
			return err
		}
		dst := v.disk(to)
		if err := os.MkdirAll(path.Dir(dst), 0o711); err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			return errors.New("目的地已經有同名的檔案")
		}
		tmp := dst + ".part"
		defer os.Remove(tmp)
		stop := make(chan struct{})
		go func() {
			for t := time.NewTicker(2 * time.Second); ; {
				select {
				case <-stop:
					t.Stop()
					return
				case <-t.C:
					log(fmt.Sprintf("進度 %d%%\n", min(80, blocks(tmp)*80/max(1, size))))
				}
			}
		}()
		err = copyDisk(log, from, tmp)
		close(stop)
		if err != nil {
			return err
		}
		log("正在核對\n進度 82%\n")
		if _, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "cmp", from, tmp); err != nil {
			return errors.New("核對後內容不同，沒有搬移，原來的磁碟沒有變動")
		}
		if out, err := run("sync", tmp); err != nil {
			return errors.New(out)
		}
		if err := os.Rename(tmp, dst); err != nil {
			return err
		}
		if err := update(func(s *State) error {
			o := s.vm(id)
			if o == nil {
				return errors.New("找不到這台虛擬機")
			}
			for k := range o.Disks {
				if o.Disks[k].File == file {
					o.Disks[k].Volume = to.Volume
				}
			}
			return nil
		}); err != nil {
			os.Remove(dst)
			return err
		}
		os.Remove(from)
		if v.diskVol(old) != v.Volume {
			os.Remove(path.Dir(from)) // empty by now, or it stays
		}
		return nil
	}), nil
}

func copyDisk(log func(string), from, to string) error {
	_, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "cp", "--reflink=auto", "--sparse=always", from, to)
	return err
}

func cloneVM(id, name string) (*Job, error) {
	v, err := getVM(id)
	if err != nil {
		return nil, err
	}
	if vmState(id) != "off" {
		return nil, errors.New("請先把虛擬機關機再複製")
	}
	n := v
	n.ID, n.Name, n.Snaps, n.Auto, n.PCI, n.USB = newUUID(), name, nil, false, nil, nil
	n.Nics = slices.Clone(v.Nics)
	for i := range n.Nics {
		n.Nics[i].MAC = newMAC()
	}
	if err := n.check(view()); err != nil {
		return nil, err
	}
	free, err := vmClaim(id, "複製")
	if err != nil {
		return nil, err
	}
	return startJob("複製虛擬機 "+v.Name, func(log func(string)) (err error) {
		defer free()
		need := map[string]int64{}
		for _, d := range v.Disks {
			need[v.diskVol(d)] += blocks(v.disk(d))
		}
		for _, x := range v.vols() {
			if freeSpace("/"+x) < need[x]+(2<<30) {
				return errors.New("儲存空間 " + x + " 不夠")
			}
		}
		defer func() {
			if err != nil {
				n.wipe()
			}
		}()
		for _, x := range n.vols() {
			if err := os.MkdirAll(path.Join(vmRoot(x), n.ID), 0o711); err != nil {
				return err
			}
		}
		for _, d := range v.Disks {
			if err := copyDisk(log, v.disk(d), n.disk(d)); err != nil {
				return err
			}
			// The copy starts without the snapshots of the original.
			for _, x := range v.Snaps {
				run("qemu-img", "snapshot", "-d", x.Name, n.disk(d))
			}
		}
		if _, err := os.Stat(v.dir() + "/nvram.fd"); err == nil {
			if err := copyDisk(log, v.dir()+"/nvram.fd", n.dir()+"/nvram.fd"); err != nil {
				return err
			}
		}
		return update(func(s *State) error { s.VMs = append(s.VMs, n); return nil })
	}), nil
}

// ---- snapshots ----

// qmp sends one command to a running machine.
func qmp(v VM, cmd string, args any) (json.RawMessage, error) {
	b, _ := json.Marshal(map[string]any{"execute": cmd, "arguments": args})
	out, err := virsh("qemu-monitor-command", v.dom(), string(b))
	if err != nil {
		return nil, err
	}
	var r struct {
		Return json.RawMessage `json:"return"`
		Error  *struct{ Desc string }
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, err
	}
	if r.Error != nil {
		return nil, errors.New(r.Error.Desc)
	}
	return r.Return, nil
}

// diskNodes finds QEMU's names for the disks.
func diskNodes(v VM) (map[string]string, error) {
	b, err := qmp(v, "query-block", map[string]any{})
	if err != nil {
		return nil, err
	}
	var l []struct {
		Inserted *struct {
			File string `json:"file"`
			Node string `json:"node-name"`
		} `json:"inserted"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, x := range l {
		if x.Inserted != nil {
			m[path.Base(x.Inserted.File)] = x.Inserted.Node
		}
	}
	for _, d := range v.Disks {
		if m[d.File] == "" {
			return nil, errors.New("找不到執行中的磁碟，請先重新啟動虛擬機")
		}
	}
	return m, nil
}

func snapVM(id, desc string, auto bool) error {
	v, err := getVM(id)
	if err != nil {
		return err
	}
	if len(desc) > 200 || oneLine("說明", desc) != nil {
		return errors.New("說明不正確")
	}
	if len(v.Disks) == 0 {
		return errors.New("這台虛擬機沒有磁碟")
	}
	if len(v.Snaps) >= 255 {
		return errors.New("一台虛擬機最多 255 個快照")
	}
	free, err := vmClaim(id, "建立快照")
	if err != nil {
		return err
	}
	defer free()
	for _, n := range v.vols() {
		if freeSpace("/"+n) < 2<<30 {
			return errors.New("儲存空間 " + n + " 不夠")
		}
	}
	now := time.Now()
	n := VMSnap{Name: "s" + strconv.FormatInt(now.UnixMilli(), 10), Desc: desc, At: now, Auto: auto}
	if vmState(id) == "off" {
		for i, d := range v.Disks {
			if _, err := run("qemu-img", "snapshot", "-c", n.Name, v.disk(d)); err != nil {
				for _, x := range v.Disks[:i] {
					run("qemu-img", "snapshot", "-d", n.Name, v.disk(x))
				}
				return err
			}
		}
	} else {
		nodes, err := diskNodes(v)
		if err != nil {
			return err
		}
		acts := []any{}
		for _, d := range v.Disks {
			acts = append(acts, map[string]any{"type": "blockdev-snapshot-internal-sync", "data": map[string]string{"device": nodes[d.File], "name": n.Name}})
		}
		// With the guest agent the file systems are quiet; without it the
		// snapshot is like after a power cut.
		_, froze := virsh("domfsfreeze", v.dom())
		_, err = qmp(v, "transaction", map[string]any{"actions": acts})
		if froze == nil {
			virsh("domfsthaw", v.dom())
		}
		if err != nil {
			return errors.New("快照沒有建立：" + lastLine(err.Error()))
		}
	}
	if _, err := os.Stat(v.dir() + "/nvram.fd"); err == nil {
		copyDisk(func(string) {}, v.dir()+"/nvram.fd", v.dir()+"/nvram-"+n.Name+".fd")
	}
	return update(func(s *State) error {
		if o := s.vm(id); o != nil {
			o.Snaps = append(o.Snaps, n)
		}
		return nil
	})
}

func (v VM) snap(name string) bool {
	return slices.ContainsFunc(v.Snaps, func(x VMSnap) bool { return x.Name == name })
}

func dropVMSnap(id, name string) error {
	v, err := getVM(id)
	if err != nil {
		return err
	}
	if !v.snap(name) {
		return errors.New("找不到這個快照")
	}
	free, err := vmClaim(id, "刪除快照")
	if err != nil {
		return err
	}
	defer free()
	if vmState(id) == "off" {
		for _, d := range v.Disks {
			if out, err := run("qemu-img", "snapshot", "-d", name, v.disk(d)); err != nil && !strings.Contains(out+err.Error(), "not found") {
				return err
			}
		}
	} else {
		nodes, err := diskNodes(v)
		if err != nil {
			return err
		}
		for _, d := range v.Disks {
			if _, err := qmp(v, "blockdev-snapshot-delete-internal-sync", map[string]string{"device": nodes[d.File], "name": name}); err != nil && !strings.Contains(err.Error(), "does not exist") {
				return err
			}
		}
	}
	os.Remove(v.dir() + "/nvram-" + name + ".fd")
	return update(func(s *State) error {
		if o := s.vm(id); o != nil {
			o.Snaps = slices.DeleteFunc(o.Snaps, func(x VMSnap) bool { return x.Name == name })
		}
		return nil
	})
}

func revertVM(id, name string) error {
	v, err := getVM(id)
	if err != nil {
		return err
	}
	if !v.snap(name) {
		return errors.New("找不到這個快照")
	}
	free, err := vmClaim(id, "還原快照")
	if err != nil {
		return err
	}
	defer free()
	if vmState(id) != "off" {
		return errors.New("還原快照前請先把虛擬機關機")
	}
	for _, d := range v.Disks {
		if _, err := run("qemu-img", "snapshot", "-a", name, v.disk(d)); err != nil {
			return err
		}
	}
	if f := v.dir() + "/nvram-" + name + ".fd"; blocks(f) > 0 {
		return copyDisk(func(string) {}, f, v.dir()+"/nvram.fd")
	}
	return nil
}

// vmLoop starts machines after boot and makes the planned snapshots.
func vmLoop() {
	time.Sleep(20 * time.Second)
	if s := view(); vmReady() && s.has("vms") {
		b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
		mark := vmRun + "/started-" + strings.TrimSpace(string(b))
		if _, err := os.Stat(mark); err != nil {
			for _, v := range view().VMs {
				if v.Auto && vmState(v.ID) == "off" {
					if err := vmPower(v.ID, "start"); err != nil {
						event("error", "虛擬機「"+v.Name+"」沒有啟動："+err.Error())
					}
					time.Sleep(5 * time.Second)
				}
			}
			vmRunDir()
			os.WriteFile(mark, nil, 0o600)
		}
	}
	for {
		s := view()
		for _, v := range s.VMs {
			if !s.has("vms") || v.Every == 0 || !isMounted("/"+v.Volume) {
				continue
			}
			var last time.Time
			auto := []VMSnap{}
			for _, x := range v.Snaps {
				if x.Auto {
					auto = append(auto, x)
					last = x.At
				}
			}
			if time.Since(last) < time.Duration(v.Every)*time.Hour {
				continue
			}
			err := snapVM(v.ID, "", true)
			k := ""
			if err != nil {
				k = err.Error()
			}
			alert("vmsnap:"+v.ID, k, "warn", "虛擬機「"+v.Name+"」的快照沒有建立："+k)
			for i := 0; err == nil && i <= len(auto)-v.Keep; i++ {
				dropVMSnap(v.ID, auto[i].Name)
			}
		}
		time.Sleep(time.Minute)
	}
}

// ---- images ----

type ISOFile struct {
	Volume string `json:"volume"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
}

func listISOs() []ISOFile {
	l := []ISOFile{}
	for _, v := range view().Volumes {
		es, _ := os.ReadDir(isoDir(v.Name))
		for _, e := range es {
			if fi, err := e.Info(); err == nil && reISO.MatchString(e.Name()) {
				l = append(l, ISOFile{v.Name, e.Name(), fi.Size()})
			}
		}
	}
	return l
}

// openShared opens a file of a shared folder. Links that lead out of the
// folder do not work.
func openShared(p string) (*os.File, error) {
	h, rel := shareOf(view(), p)
	if h == nil || shareLocked(*h) || rel == "" {
		return nil, errors.New("找不到檔案")
	}
	r, err := os.OpenRoot(h.path())
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.Open(rel)
	if err != nil {
		return nil, errors.New("找不到檔案")
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("這不是檔案")
	}
	return f, nil
}

// stage copies a file of a shared folder to where only the NAS can change it.
func stage(log func(string), from, to string, mode os.FileMode) error {
	f, err := openShared(from)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if freeSpace(path.Dir(to)) < fi.Size()+(1<<30) {
		return errors.New("儲存空間不夠")
	}
	log("複製 " + path.Base(from) + "\n")
	o, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(o, f)
	return errors.Join(err, o.Close())
}

const virtioISO = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"

// addISO takes an image from a shared folder or from the internet.
func addISO(vol, from string) (*Job, error) {
	if view().volumeOK(vol) != nil {
		return nil, errors.New("請選擇儲存空間")
	}
	if from == "virtio-win" {
		from = virtioISO
	}
	web := strings.HasPrefix(from, "https://") || strings.HasPrefix(from, "http://")
	name := path.Base(from)
	if web {
		u, err := url.Parse(from)
		if err != nil {
			return nil, errors.New("網址不正確")
		}
		name = path.Base(u.Path)
	}
	if !reISO.MatchString(name) {
		return nil, errors.New("檔名要以 .iso 或 .img 結尾")
	}
	if !web {
		f, err := openShared(from)
		if err != nil {
			return nil, err
		}
		f.Close()
	}
	to := path.Join(isoDir(vol), name)
	if _, err := os.Stat(to); err == nil {
		return nil, errors.New("已經有同名的映像檔")
	}
	return startJob("加入映像檔 "+name, func(log func(string)) error {
		if err := vmFolders(vol); err != nil {
			return err
		}
		t := to + ".part"
		defer os.Remove(t)
		if web {
			if _, err := runOpt(cmdOpt{Timeout: 12 * time.Hour, Log: log}, "curl", "-fSL", "--no-progress-meter", "--proto", "=http,https", "--max-redirs", "8", "-o", t, "--", from); err != nil {
				return errors.New("下載失敗，請檢查網址")
			}
		} else if err := stage(log, from, t, 0o644); err != nil {
			return err
		}
		os.Chmod(t, 0o644)
		return os.Rename(t, to)
	}), nil
}

func (s State) volumeOK(n string) error {
	if s.volume(n) == nil || !isMounted("/"+n) {
		return errors.New("儲存空間無法使用")
	}
	return nil
}

func deleteISO(vol, name string) error {
	s := view()
	if s.volumeOK(vol) != nil || !reISO.MatchString(name) {
		return errors.New("找不到映像檔")
	}
	for _, v := range s.VMs {
		if v.Volume == vol && slices.Contains(v.ISOs, name) {
			return fmt.Errorf("虛擬機「%s」還在使用這個映像檔", v.Name)
		}
	}
	return os.Remove(path.Join(isoDir(vol), name))
}

// ---- import and export ----

type imgInfo struct {
	Format  string `json:"format"`
	Size    int64  `json:"virtual-size"`
	Backing string `json:"backing-filename"`
	Data    *struct {
		Data struct {
			File    string `json:"data-file"`
			Extents []struct {
				Filename string `json:"filename"`
			} `json:"extents"`
		} `json:"data"`
	} `json:"format-specific"`
}

// asQemu runs a program that reads a foreign image as a user without rights: an
// image can name other files on this machine as its parts.
func asQemu(o cmdOpt, name string, args ...string) (string, error) {
	return runOpt(o, "setpriv", append([]string{"--reuid", "libvirt-qemu", "--regid", "kvm", "--clear-groups", "--no-new-privs", name}, args...)...)
}

func probeImage(f string) (imgInfo, error) {
	var i imgInfo
	out, err := asQemu(cmdOpt{Timeout: time.Minute}, "qemu-img", "info", "--output=json", f)
	if err != nil {
		return i, errors.New("看不懂這個磁碟映像檔")
	}
	if err := json.Unmarshal([]byte(out), &i); err != nil {
		return i, err
	}
	if !slices.Contains([]string{"raw", "qcow2", "vmdk", "vdi", "vpc", "vhdx"}, i.Format) {
		return i, errors.New("不支援這種磁碟格式：" + i.Format)
	}
	if i.Backing != "" || i.Data != nil && i.Data.Data.File != "" {
		return i, errors.New("這個映像檔還需要另一個檔案，請先合併成單一檔案")
	}
	if i.Data != nil {
		for _, e := range i.Data.Data.Extents {
			if path.Clean(e.Filename) != path.Clean(f) {
				return i, errors.New("這個 VMDK 的資料在另一個檔案。請改用 OVA，或先轉成單一檔案的 VMDK")
			}
		}
	}
	return i, nil
}

// importVM builds a machine from a disk image or an OVA file.
func importVM(v VM, from string) (*Job, error) {
	if !vmReady() {
		return nil, errors.New("請先安裝虛擬機功能")
	}
	s := view()
	if err := s.volumeOK(v.Volume); err != nil {
		return nil, err
	}
	v.ID, v.Snaps, v.Disks = newUUID(), nil, nil
	if err := v.check(s); err != nil {
		return nil, err
	}
	f, err := openShared(from)
	if err != nil {
		return nil, err
	}
	f.Close()
	return startJob("匯入虛擬機 "+v.Name, func(log func(string)) (err error) {
		if err := vmFolders(v.Volume); err != nil {
			return err
		}
		if err := os.MkdirAll(v.dir(), 0o711); err != nil {
			return err
		}
		tmp := v.dir() + "/import"
		if err := os.Mkdir(tmp, 0o755); err != nil {
			return err
		}
		defer func() {
			os.RemoveAll(tmp)
			if err != nil {
				os.RemoveAll(v.dir())
			}
		}()
		var files []string
		if strings.EqualFold(path.Ext(from), ".ova") {
			h, err := openShared(from)
			if err != nil {
				return err
			}
			defer h.Close()
			if files, err = unpackOVA(log, h, tmp, &v); err != nil {
				return err
			}
		} else {
			if err := stage(log, from, tmp+"/image", 0o644); err != nil {
				return err
			}
			files = []string{tmp + "/image"}
		}
		if len(files) == 0 || len(files) > 8 {
			return errors.New("檔案裡沒有磁碟，或超過 8 顆")
		}
		bus := "virtio"
		if v.OS != "linux" {
			bus = "sata" // starts without extra drivers
		}
		for _, x := range files {
			i, err := probeImage(x)
			if err != nil {
				return err
			}
			d := VMDisk{File: "disk" + randHex(3) + ".qcow2", Bus: bus, GB: int((i.Size + (1 << 30) - 1) >> 30)}
			log(fmt.Sprintf("轉換磁碟（%s，%d GB）\n", i.Format, d.GB))
			out := tmp + "/out"
			w, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			w.Close()
			if _, err := run("chown", "libvirt-qemu:kvm", out); err != nil {
				return err
			}
			// The folder is closed to that user, so it gets an empty file.
			if _, err := asQemu(cmdOpt{Timeout: 48 * time.Hour, Log: log}, "qemu-img", "create", "-q", "-f", "qcow2", out, strconv.FormatInt(i.Size, 10)); err != nil {
				return err
			}
			if _, err := asQemu(cmdOpt{Timeout: 48 * time.Hour, Log: log}, "qemu-img", "convert", "-n", "-f", i.Format, "-O", "qcow2", x, out); err != nil {
				return errors.New("轉換磁碟失敗：" + lastLine(err.Error()))
			}
			os.Remove(x)
			if err := os.Rename(out, v.disk(d)); err != nil {
				return err
			}
			if i.Size%(1<<30) != 0 {
				if _, err := run("qemu-img", "resize", "-q", "-f", "qcow2", v.disk(d), fmt.Sprintf("%dG", d.GB)); err != nil {
					return err
				}
			}
			v.Disks = append(v.Disks, d)
		}
		if err := v.check(view()); err != nil {
			return err
		}
		return update(func(s *State) error { s.VMs = append(s.VMs, v); return nil })
	}), nil
}

type ovf struct {
	Refs []struct {
		ID   string `xml:"id,attr"`
		Href string `xml:"href,attr"`
	} `xml:"References>File"`
	Disks []struct {
		ID  string `xml:"diskId,attr"`
		Ref string `xml:"fileRef,attr"`
	} `xml:"DiskSection>Disk"`
	Items []struct {
		Type  int    `xml:"ResourceType"`
		N     int64  `xml:"VirtualQuantity"`
		Units string `xml:"AllocationUnits"`
	} `xml:"VirtualSystem>VirtualHardwareSection>Item"`
}

// unpackOVA takes the disks and the size of the machine out of the archive.
func unpackOVA(log func(string), r io.Reader, dir string, v *VM) ([]string, error) {
	t := tar.NewReader(r)
	got := map[string]string{}
	var desc *ovf
	var total int64
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("OVA 檔案不完整")
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if strings.EqualFold(path.Ext(h.Name), ".ovf") {
			b, err := io.ReadAll(io.LimitReader(t, 4<<20))
			if err != nil {
				return nil, err
			}
			desc = &ovf{}
			if err := xml.Unmarshal(b, desc); err != nil {
				return nil, errors.New("OVA 裡的說明檔不正確")
			}
			continue
		}
		if !slices.Contains([]string{".vmdk", ".vhd", ".vhdx", ".img", ".qcow2", ".raw", ".vdi"}, strings.ToLower(path.Ext(h.Name))) {
			continue
		}
		if total += h.Size; freeSpace(dir) < h.Size+(1<<30) {
			return nil, errors.New("儲存空間不夠")
		}
		log("解開 " + path.Base(h.Name) + "\n")
		f := filepath.Join(dir, "part"+strconv.Itoa(len(got)))
		o, err := os.OpenFile(f, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(o, t)
		if err = errors.Join(err, o.Close()); err != nil {
			return nil, errors.New("OVA 檔案不完整")
		}
		got[h.Name] = f
	}
	if desc == nil {
		return nil, errors.New("這不是 OVA 檔案")
	}
	cpus, mem := hostCPU()
	for _, i := range desc.Items {
		switch i.Type {
		case 3:
			if i.N > 0 {
				v.CPUs = min(int(i.N), cpus)
			}
		case 4:
			mb := i.N
			switch u := strings.ToLower(strings.ReplaceAll(i.Units, " ", "")); {
			case strings.Contains(u, "2^30") || u == "gigabytes":
				mb *= 1024
			case strings.Contains(u, "2^10") || u == "kilobytes":
				mb /= 1024
			case u == "byte" || u == "bytes":
				mb >>= 20
			}
			if mb > 0 {
				v.MemMB = int(max(128, min(mb, int64(mem-512))))
			}
		}
	}
	var out []string
	for _, d := range desc.Disks {
		for _, r := range desc.Refs {
			if r.ID == d.Ref {
				if f := got[r.Href]; f != "" {
					out = append(out, f)
				}
			}
		}
	}
	return out, nil
}

// exportVM writes an OVA file that VMware, VirtualBox and others can read.
func exportVM(id, share, by string) (*Job, error) {
	v, err := getVM(id)
	if err != nil {
		return nil, err
	}
	s := view()
	h := s.share(share)
	if h == nil || shareLocked(*h) {
		return nil, errors.New("請選擇共享資料夾")
	}
	if vmState(id) != "off" {
		return nil, errors.New("請先把虛擬機關機再匯出")
	}
	if len(v.Disks) == 0 {
		return nil, errors.New("這台虛擬機沒有磁碟")
	}
	uid, gid, err := ids(by)
	if err != nil {
		return nil, err
	}
	free, err := vmClaim(id, "匯出")
	if err != nil {
		return nil, err
	}
	return startJob("匯出虛擬機 "+v.Name, func(log func(string)) error {
		defer free()
		tmp := v.dir() + "/export"
		os.RemoveAll(tmp)
		if err := os.Mkdir(tmp, 0o700); err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		var sizes []int64
		for i, d := range v.Disks {
			f := fmt.Sprintf("%s/disk%d.vmdk", tmp, i+1)
			log(fmt.Sprintf("轉換磁碟 %d\n", i+1))
			if _, err := runOpt(cmdOpt{Timeout: 48 * time.Hour, Log: log}, "qemu-img", "convert", "-f", "qcow2", "-O", "vmdk", "-o", "subformat=streamOptimized", v.disk(d), f); err != nil {
				return err
			}
			fi, err := os.Stat(f)
			if err != nil {
				return err
			}
			sizes = append(sizes, fi.Size())
		}
		root, err := os.OpenRoot(h.path())
		if err != nil {
			return err
		}
		defer root.Close()
		name := strings.Map(func(r rune) rune {
			if strings.ContainsRune(`/\:*?"<>|`, r) {
				return '_'
			}
			return r
		}, v.Name) + "-" + time.Now().Format("20060102-1504") + ".ova"
		w, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o660)
		if err != nil {
			return err
		}
		log("寫入 " + name + "\n")
		err = writeOVA(w, v, tmp, sizes)
		u, _ := strconv.Atoi(uid)
		g, _ := strconv.Atoi(gid)
		w.Chown(u, g)
		if err = errors.Join(err, w.Close()); err != nil {
			root.Remove(name)
			return err
		}
		return nil
	}), nil
}

func writeOVA(w io.Writer, v VM, dir string, sizes []int64) error {
	t := tar.NewWriter(w)
	add := func(name string, size int64, r io.Reader) error {
		if err := t.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0o644, ModTime: time.Now(), Format: tar.FormatGNU}); err != nil {
			return err
		}
		_, err := io.Copy(t, r)
		return err
	}
	d := v.ovf(sizes)
	if err := add("vm.ovf", int64(len(d)), strings.NewReader(d)); err != nil {
		return err
	}
	for i, n := range sizes {
		f, err := os.Open(fmt.Sprintf("%s/disk%d.vmdk", dir, i+1))
		if err != nil {
			return err
		}
		err = add(fmt.Sprintf("disk%d.vmdk", i+1), n, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return t.Close()
}

func (v VM) ovf(sizes []int64) string {
	var refs, disks, items strings.Builder
	n := 10
	for i, z := range sizes {
		fmt.Fprintf(&refs, `<File ovf:id="file%d" ovf:href="disk%d.vmdk" ovf:size="%d"/>`, i+1, i+1, z)
		fmt.Fprintf(&disks, `<Disk ovf:diskId="disk%d" ovf:fileRef="file%d" ovf:capacity="%d" ovf:capacityAllocationUnits="byte * 2^30" ovf:format="http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"/>`, i+1, i+1, v.Disks[i].GB)
		fmt.Fprintf(&items, `<Item><rasd:AddressOnParent>%d</rasd:AddressOnParent><rasd:ElementName>Disk %d</rasd:ElementName><rasd:HostResource>ovf:/disk/disk%d</rasd:HostResource><rasd:InstanceID>%d</rasd:InstanceID><rasd:Parent>3</rasd:Parent><rasd:ResourceType>17</rasd:ResourceType></Item>`, i, i+1, i+1, n)
		n++
	}
	for i := range v.Nics {
		fmt.Fprintf(&items, `<Item><rasd:AutomaticAllocation>true</rasd:AutomaticAllocation><rasd:Connection>VM Network</rasd:Connection><rasd:ElementName>Network %d</rasd:ElementName><rasd:InstanceID>%d</rasd:InstanceID><rasd:ResourceSubType>E1000</rasd:ResourceSubType><rasd:ResourceType>10</rasd:ResourceType></Item>`, i+1, n)
		n++
	}
	osid := map[string]string{"windows": "103", "linux": "101", "other": "1"}[v.OS]
	return `<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1" xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData">
<References>` + refs.String() + `</References>
<DiskSection><Info>Disks</Info>` + disks.String() + `</DiskSection>
<NetworkSection><Info>Networks</Info><Network ovf:name="VM Network"><Description>VM Network</Description></Network></NetworkSection>
<VirtualSystem ovf:id="vm"><Info>A virtual machine</Info><Name>` + xmlText(v.Name) + `</Name><OperatingSystemSection ovf:id="` + osid + `"><Info>System</Info></OperatingSystemSection>
<VirtualHardwareSection><Info>Hardware</Info><System><vssd:ElementName>Virtual Hardware Family</vssd:ElementName><vssd:InstanceID>0</vssd:InstanceID><vssd:VirtualSystemIdentifier>vm</vssd:VirtualSystemIdentifier><vssd:VirtualSystemType>vmx-10</vssd:VirtualSystemType></System>
<Item><rasd:ElementName>CPU</rasd:ElementName><rasd:InstanceID>1</rasd:InstanceID><rasd:ResourceType>3</rasd:ResourceType><rasd:VirtualQuantity>` + strconv.Itoa(v.CPUs) + `</rasd:VirtualQuantity></Item>
<Item><rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits><rasd:ElementName>Memory</rasd:ElementName><rasd:InstanceID>2</rasd:InstanceID><rasd:ResourceType>4</rasd:ResourceType><rasd:VirtualQuantity>` + strconv.Itoa(v.MemMB) + `</rasd:VirtualQuantity></Item>
<Item><rasd:Address>0</rasd:Address><rasd:ElementName>SATA Controller</rasd:ElementName><rasd:InstanceID>3</rasd:InstanceID><rasd:ResourceSubType>AHCI</rasd:ResourceSubType><rasd:ResourceType>20</rasd:ResourceType></Item>
` + items.String() + `
</VirtualHardwareSection></VirtualSystem></Envelope>
`
}

// ---- screen ----

// vmScreen joins the browser's WebSocket with the VNC socket of a machine.
func vmScreen(w http.ResponseWriter, r *http.Request, u *User) {
	v, err := getVM(r.PathValue("id"))
	if err != nil || !v.seenBy(u) {
		fail(w, 404, errors.New("找不到這台虛擬機"))
		return
	}
	// Browsers send the page that opens a WebSocket; others are refused.
	if o, err := url.Parse(r.Header.Get("Origin")); err != nil || o.Host != r.Host {
		fail(w, 403, errors.New("要求被拒絕"))
		return
	}
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(context.Background(), "unix", v.sock())
	if err != nil {
		fail(w, 409, errors.New("虛擬機沒有在執行"))
		return
	}
	defer c.Close()
	audit(&call{r, w, u}, "開啟虛擬機「"+v.Name+"」的畫面")
	websocket.Server{Handshake: func(c *websocket.Config, _ *http.Request) error {
		if slices.Contains(c.Protocol, "binary") {
			c.Protocol = []string{"binary"}
		} else {
			c.Protocol = nil
		}
		return nil
	}, Handler: func(ws *websocket.Conn) {
		ws.PayloadType = websocket.BinaryFrame
		go func() { io.Copy(c, ws); c.Close() }()
		io.Copy(ws, c)
	}}.ServeHTTP(w, r)
}
