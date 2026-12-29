package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Graphics cards and other PCI devices: drivers, use in containers, and
// handing a whole device to a virtual machine.

const pciDir = "/sys/bus/pci/devices"

type PCIDev struct {
	Addr    string   `json:"addr"`
	Name    string   `json:"name"`
	Class   string   `json:"class"`  // gpu, audio, net, usb, storage, other
	Vendor  string   `json:"vendor"` // amd, nvidia, intel, or the number
	ID      string   `json:"id"`
	Driver  string   `json:"driver"`
	Group   string   `json:"group"` // IOMMU
	With    []string `json:"with"`  // others of the group that have to go along
	Render  string   `json:"render"`
	Blocked string   `json:"blocked"` // why no machine may have it
	Reserve bool     `json:"reserve"` // kept for machines from the next start on
	VM      string   `json:"vm"`
	Busy    int      `json:"busy"` // percent, -1: unknown
	MemUsed int64    `json:"memUsed"`
	MemAll  int64    `json:"memAll"`
	Temp    int      `json:"temp"`
	Note    string   `json:"note"`
}

func sysRead(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func linkBase(p string) string {
	l, err := os.Readlink(p)
	if err != nil {
		return ""
	}
	return filepath.Base(l)
}

func pciClass(c string) string {
	c = strings.TrimPrefix(c, "0x")
	switch {
	case strings.HasPrefix(c, "03"), strings.HasPrefix(c, "12"):
		return "gpu"
	case strings.HasPrefix(c, "0403"), strings.HasPrefix(c, "0401"):
		return "audio"
	case strings.HasPrefix(c, "02"):
		return "net"
	case strings.HasPrefix(c, "0c03"):
		return "usb"
	case strings.HasPrefix(c, "01"):
		return "storage"
	case strings.HasPrefix(c, "06"), strings.HasPrefix(c, "05"), strings.HasPrefix(c, "08"), strings.HasPrefix(c, "0c05"), strings.HasPrefix(c, "11"):
		return "" // parts of the mainboard
	}
	return "other"
}

func iommuOn() bool {
	es, _ := os.ReadDir("/sys/kernel/iommu_groups")
	return len(es) > 0
}

// pciNames reads "lspci -Dmm": address "class" "vendor" "device" …
func pciNames(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, `"`)
		if len(f) > 5 {
			m[strings.TrimSpace(f[0])] = f[3] + " " + f[5]
		}
	}
	return m
}

func pciList() []PCIDev {
	es, _ := os.ReadDir(pciDir)
	out := []PCIDev{}
	names := map[string]string{}
	if o, err := run("lspci", "-Dmm"); err == nil {
		names = pciNames(o)
	}
	usedNet := map[string]bool{}
	for _, i := range interfaces() {
		if ips, ok := i["ips"].([]string); ok && len(ips) > 0 {
			usedNet[fmt.Sprint(i["name"])] = true
		}
	}
	s := view()
	st := domStates()
	groups := map[string][]string{}
	for _, e := range es {
		d := filepath.Join(pciDir, e.Name())
		p := PCIDev{Addr: e.Name(), Class: pciClass(sysRead(d + "/class")), Driver: linkBase(d + "/driver"), Group: linkBase(d + "/iommu_group"), Busy: -1, With: []string{}}
		ven, dev := strings.TrimPrefix(sysRead(d+"/vendor"), "0x"), strings.TrimPrefix(sysRead(d+"/device"), "0x")
		p.ID = ven + ":" + dev
		p.Vendor = firstOf(map[string]string{"10de": "nvidia", "1002": "amd", "1022": "amd", "8086": "intel"}[ven], ven)
		p.Name = firstOf(names[p.Addr], p.ID)
		if !strings.HasPrefix(sysRead(d+"/class"), "0x06") && p.Group != "" {
			groups[p.Group] = append(groups[p.Group], p.Addr)
		}
		if p.Class == "" {
			continue
		}
		if r, _ := filepath.Glob(d + "/drm/renderD*"); len(r) > 0 {
			p.Render = "/dev/dri/" + filepath.Base(r[0])
		}
		p.Reserve = sysRead("/etc/driverctl.d/"+p.Addr) == "vfio-pci"
		nets, _ := filepath.Glob(d + "/net/*")
		if v, _ := filepath.Glob(d + "/virtio*/net/*"); len(v) > 0 {
			nets = append(nets, v...)
		}
		for _, n := range nets {
			if b := filepath.Base(n); usedNet[b] || linkBase(n+"/master") != "" {
				p.Blocked = "NAS 正在使用這張網路卡"
			}
		}
		if p.Class == "storage" {
			if b, _ := filepath.Glob(d + "/ata*/host*/target*/*/block/*"); len(b) > 0 {
				p.Blocked = "上面接著 NAS 的硬碟"
			}
			for _, g := range []string{"/host*/target*/*/block/*", "/nvme/nvme*/nvme*n*", "/virtio*/block/*"} {
				if b, _ := filepath.Glob(d + g); len(b) > 0 {
					p.Blocked = "上面接著 NAS 的硬碟"
				}
			}
		}
		for _, v := range s.VMs {
			if slices.Contains(v.PCI, p.Addr) && (p.VM == "" || st[v.ID] == "running") {
				p.VM = v.Name
			}
		}
		if p.Class == "gpu" {
			gpuUse(&p, d)
		}
		out = append(out, p)
	}
	for i := range out {
		for _, o := range groups[out[i].Group] {
			if o != out[i].Addr {
				out[i].With = append(out[i].With, o)
			}
		}
	}
	return out
}

func gpuUse(p *PCIDev, d string) {
	num := func(f string) int64 { n, _ := strconv.ParseInt(sysRead(f), 10, 64); return n }
	switch {
	case p.Driver == "vfio-pci":
		p.Note = "保留給虛擬機"
	case p.Vendor == "nvidia" && p.Driver == "nvidia":
		out, err := runOpt(cmdOpt{Timeout: 10 * time.Second}, "nvidia-smi", "--id="+p.Addr, "--query-gpu=utilization.gpu,memory.used,memory.total,temperature.gpu", "--format=csv,noheader,nounits")
		if f := strings.Split(strings.TrimSpace(out), ", "); err == nil && len(f) == 4 {
			p.Busy, _ = strconv.Atoi(f[0])
			p.MemUsed, _ = strconv.ParseInt(f[1], 10, 64)
			p.MemAll, _ = strconv.ParseInt(f[2], 10, 64)
			p.MemUsed, p.MemAll = p.MemUsed<<20, p.MemAll<<20
			p.Temp, _ = strconv.Atoi(f[3])
		}
		if _, err := os.Stat("/usr/bin/nvidia-ctk"); err != nil {
			p.Note = "驅動程式已安裝，但 Docker 還不能使用"
		}
	case p.Vendor == "nvidia":
		p.Note = "還沒有安裝 NVIDIA 驅動程式"
	case p.Vendor == "amd":
		if _, err := os.Stat(d + "/gpu_busy_percent"); err == nil {
			p.Busy = int(num(d + "/gpu_busy_percent"))
		}
		p.MemUsed, p.MemAll = num(d+"/mem_info_vram_used"), num(d+"/mem_info_vram_total")
		fallthrough
	default:
		if t, _ := filepath.Glob(d + "/hwmon/hwmon*/temp1_input"); len(t) > 0 {
			p.Temp = int(num(t[0]) / 1000)
		}
		if p.Render == "" {
			p.Note = "核心沒有可用的驅動程式，或這張卡不能加速"
		}
	}
}

// ---- drivers ----

const (
	nvKey  = "/etc/apt/keyrings/nvidia-container-toolkit.asc"
	nvList = "/etc/apt/sources.list.d/nvidia-container-toolkit.list"
	nvRepo = "https://nvidia.github.io/libnvidia-container"
)

// nvBranch finds the installed branch, such as 580-server, in package names.
func nvBranch(pkgs string) string {
	for _, l := range strings.Fields(pkgs) {
		if b, ok := strings.CutPrefix(l, "libnvidia-compute-"); ok {
			return b
		}
	}
	return ""
}

func installGPU(vendor string) (*Job, error) {
	if !slices.ContainsFunc(pciList(), func(p PCIDev) bool { return p.Class == "gpu" && p.Vendor == vendor }) {
		return nil, errors.New("沒有偵測到這個廠牌的顯示卡")
	}
	switch vendor {
	case "nvidia":
		return startOnce("安裝 NVIDIA 驅動程式", installNvidia), nil
	case "amd", "intel":
		return startOnce("安裝顯示卡元件", func(log func(string)) error {
			// The drivers are part of the kernel; firmware and the video
			// libraries are not on every server.
			p := []string{"linux-firmware", "vainfo", "pciutils"}
			if vendor == "amd" {
				p = append(p, "mesa-va-drivers")
			} else {
				p = append(p, "intel-media-va-driver")
			}
			if err := aptInstall(log, p...); err != nil {
				return err
			}
			for _, g := range pciList() {
				if g.Class == "gpu" && g.Vendor == vendor && g.Render != "" {
					runOpt(cmdOpt{Timeout: time.Minute, Log: log}, "vainfo", "--display", "drm", "--device", g.Render)
					return nil
				}
			}
			log("元件裝好了，但還看不到可用的顯示卡。請重新開機再檢查\n")
			return nil
		}), nil
	}
	return nil, errors.New("不支援這個廠牌")
}

func installNvidia(log func(string)) error {
	if err := aptInstall(log, "ubuntu-drivers-common", "curl", "ca-certificates"); err != nil {
		return err
	}
	env := []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a"}
	if _, err := runOpt(cmdOpt{Timeout: 2 * time.Hour, Env: env, Log: log}, "ubuntu-drivers", "install", "--gpgpu"); err != nil {
		return err
	}
	out, _ := run("dpkg-query", "-W", "-f", "${Package}\n", "libnvidia-compute-*")
	b := nvBranch(out)
	if b == "" {
		return errors.New("沒有適合這張顯示卡的驅動程式")
	}
	// The compute set lacks the video parts that media servers need.
	if err := aptInstall(log, "nvidia-utils-"+b, "libnvidia-encode-"+b, "libnvidia-decode-"+b); err != nil {
		return err
	}
	os.MkdirAll(filepath.Dir(nvKey), 0o755)
	if _, err := runOpt(cmdOpt{Timeout: time.Minute, Log: log}, "curl", "-fsSL", "--proto", "=https", "-o", nvKey, nvRepo+"/gpgkey"); err != nil {
		return errors.New("下載 NVIDIA 的套件金鑰失敗")
	}
	os.Chmod(nvKey, 0o644)
	if err := writeFile(nvList, "deb [signed-by="+nvKey+"] "+nvRepo+"/stable/deb/$(ARCH) /\n", 0o644); err != nil {
		return err
	}
	if err := aptInstall(log, "nvidia-container-toolkit"); err != nil {
		return err
	}
	if err := steps(log, []string{"nvidia-ctk", "runtime", "configure", "--runtime=docker"}, []string{"systemctl", "try-restart", "docker"}); err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Timeout: time.Minute, Log: log}, "nvidia-smi"); err != nil {
		event("warn", "NVIDIA 驅動程式裝好了，請重新開機讓它生效")
		log("驅動程式裝好了，請重新開機讓它生效\n")
	}
	return nil
}

// ---- containers ----

// gpuCompose is added to an app that may use the graphics cards.
func gpuCompose(services []string, l []PCIDev) (string, error) {
	o := map[string]any{}
	nv, dri := false, false
	for _, p := range l {
		if p.Class == "gpu" {
			nv = nv || p.Driver == "nvidia"
			dri = dri || p.Render != "" && p.Driver != "nvidia"
		}
	}
	if !nv && !dri {
		return "", errors.New("目前沒有 Docker 可以使用的顯示卡。請到「顯示卡」檢查驅動程式")
	}
	if nv {
		o["deploy"] = map[string]any{"resources": map[string]any{"reservations": map[string]any{"devices": []any{map[string]any{"driver": "nvidia", "count": "all", "capabilities": []string{"gpu"}}}}}}
		o["environment"] = map[string]string{"NVIDIA_DRIVER_CAPABILITIES": "all"}
	}
	if dri {
		d := []string{"/dev/dri:/dev/dri"}
		if _, err := os.Stat("/dev/kfd"); err == nil {
			d = append(d, "/dev/kfd:/dev/kfd")
		}
		o["devices"] = d
		g := []string{}
		for _, n := range []string{"render", "video"} {
			if x, err := user.LookupGroup(n); err == nil {
				g = append(g, x.Gid)
			}
		}
		o["group_add"] = g
	}
	m := map[string]any{}
	for _, s := range services {
		m[s] = o
	}
	b, err := json.MarshalIndent(map[string]any{"services": m}, "", " ")
	return string(b), err
}

func setAppGPU(id string, on bool) (*Job, error) {
	a, err := appByID(id)
	if err != nil {
		return nil, err
	}
	f := appDir(a) + "/gpu.yml"
	if on {
		out, err := runOpt(cmdOpt{Timeout: time.Minute}, "docker", "compose", "-p", "nas-"+a.ID, "--project-directory", appDir(a), "-f", appDir(a)+"/compose.yml", "config", "--services")
		if err != nil {
			return nil, err
		}
		t, err := gpuCompose(strings.Fields(out), pciList())
		if err != nil {
			return nil, err
		}
		if err := writeFile(f, t, 0o600); err != nil {
			return nil, err
		}
	}
	b := a
	b.GPU = on
	return startJob("變更 "+id+" 的顯示卡設定", func(log func(string)) error {
		if err := compose(b, log, "up", "-d"); err != nil {
			compose(a, log, "up", "-d")
			return err
		}
		if !on {
			os.Remove(f)
		}
		return update(func(s *State) error {
			for i := range s.Apps {
				if s.Apps[i].ID == id {
					s.Apps[i].GPU = on
				}
			}
			return nil
		})
	}), nil
}

// ---- whole devices for machines ----

func enableIOMMU() error {
	b, _ := os.ReadFile("/proc/cpuinfo")
	arg := "iommu=pt"
	if strings.Contains(string(b), "GenuineIntel") {
		arg = "intel_iommu=on iommu=pt"
	}
	if err := writeFile("/etc/default/grub.d/90-nas-iommu.cfg", "# Written by nasd\nGRUB_CMDLINE_LINUX_DEFAULT=\"$GRUB_CMDLINE_LINUX_DEFAULT "+arg+"\"\n", 0o644); err != nil {
		return err
	}
	_, err := runOpt(cmdOpt{Timeout: 5 * time.Minute}, "update-grub")
	return err
}

// family is a device with the others that share its IOMMU group.
func family(l []PCIDev, addr string) ([]PCIDev, error) {
	i := slices.IndexFunc(l, func(p PCIDev) bool { return p.Addr == addr })
	if i < 0 {
		return nil, errors.New("找不到裝置 " + addr)
	}
	out := []PCIDev{l[i]}
	for _, w := range l[i].With {
		j := slices.IndexFunc(l, func(p PCIDev) bool { return p.Addr == w })
		if j < 0 {
			return nil, errors.New(l[i].Name + " 和主機板的其他零件在同一組，不能單獨給虛擬機")
		}
		out = append(out, l[j])
	}
	for _, p := range out {
		if p.Blocked != "" {
			return nil, fmt.Errorf("%s 不能給虛擬機：%s", p.Name, p.Blocked)
		}
	}
	return out, nil
}

// reserveDev keeps a device away from the drivers of the NAS. It takes effect
// at the next start, because pulling a card from its driver can hang the system.
func reserveDev(addr string, on bool) error {
	if !rePCI.MatchString(addr) {
		return errors.New("裝置不正確")
	}
	if !vmReady() {
		return errors.New("請先安裝虛擬機功能")
	}
	l := pciList()
	if on && !iommuOn() {
		return errors.New("要先開啟 IOMMU。請按「開啟直通功能」並重新開機；BIOS 也要開啟 VT-d 或 AMD-Vi")
	}
	f, err := family(l, addr)
	if err != nil && on {
		return err
	}
	if !on {
		f = slices.DeleteFunc(l, func(p PCIDev) bool {
			return p.Addr != addr && !slices.ContainsFunc(l, func(q PCIDev) bool { return q.Addr == addr && slices.Contains(q.With, p.Addr) })
		})
	}
	for _, p := range f {
		if on {
			_, err = run("driverctl", "--noprobe", "set-override", p.Addr, "vfio-pci")
		} else if p.Reserve {
			_, err = run("driverctl", "--noprobe", "unset-override", p.Addr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func checkPassthrough(v VM, s State) error {
	if len(v.PCI) == 0 {
		return nil
	}
	if !iommuOn() {
		return errors.New("IOMMU 沒有開啟，不能把裝置直通給虛擬機")
	}
	l := pciList()
	st := domStates()
	for _, a := range v.PCI {
		f, err := family(l, a)
		if err != nil {
			return err
		}
		for _, p := range f {
			if !slices.Contains(v.PCI, p.Addr) {
				return fmt.Errorf("%s 和 %s 在同一組，要一起給這台虛擬機", p.Name, f[0].Name)
			}
			if p.Class == "gpu" && p.Driver != "vfio-pci" {
				return fmt.Errorf("%s 還由 NAS 使用。請先到「顯示卡」保留給虛擬機，再重新開機", p.Name)
			}
		}
		for _, o := range s.VMs {
			if o.ID != v.ID && slices.Contains(o.PCI, a) && firstOf(st[o.ID], "off") != "off" {
				return fmt.Errorf("%s 正由虛擬機「%s」使用", f[0].Name, o.Name)
			}
		}
	}
	return nil
}

type USBDev struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func usbList() []USBDev {
	out := []USBDev{}
	ds, _ := filepath.Glob("/sys/bus/usb/devices/*/idVendor")
	for _, f := range ds {
		d := filepath.Dir(f)
		if sysRead(d+"/bDeviceClass") == "09" {
			continue // hubs
		}
		id := sysRead(f) + ":" + sysRead(d+"/idProduct")
		n := strings.TrimSpace(sysRead(d+"/manufacturer") + " " + sysRead(d+"/product"))
		if !slices.ContainsFunc(out, func(u USBDev) bool { return u.ID == id }) {
			out = append(out, USBDev{id, firstOf(n, id)})
		}
	}
	return out
}
