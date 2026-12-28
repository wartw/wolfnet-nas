package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"nasos/internal/link"
)

// Site is a machine that runs virtual machines. The NAS logs in over SSH and
// uses the commands that the platform itself comes with, so no licence for a
// backup interface is needed. Every disk is read whole; only new data is
// stored.
type Site struct {
	Kind    string   `json:"kind"` // see siteKinds
	Addr    string   `json:"addr"` // host or host:port
	User    string   `json:"user"`
	Key     string   `json:"key,omitempty"` // private
	Pub     string   `json:"pub"`
	HostKey string   `json:"hostKey"` // the first one seen, or what the person confirmed
	All     bool     `json:"all"`     // also machines that are made later
	VMs     []string `json:"vms"`
}

type SiteVM struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"` // running, off, other
	Note  string `json:"note"`
}

// siteKind knows the commands of one platform. sh runs a command; put stores
// the output of a command as one file of the backup.
type siteKind struct {
	name   string
	list   func(sh shell) ([]SiteVM, error)
	backup func(sh shell, vm SiteVM, put putFunc) error
}

type (
	shell   func(cmd string) (string, error)
	putFunc func(file, cmd string) error
)

var siteKinds = map[string]siteKind{
	"proxmox": {"Proxmox VE", pveList, pveBackup},
	"libvirt": {"KVM（libvirt）、HPE VM Essentials", virtList, virtBackup},
	"esxi":    {"VMware ESXi", esxList, esxBackup},
	"xcpng":   {"XCP-ng、XenServer", xenList, xenBackup},
	"hyperv":  {"Hyper-V、Azure Local", hvList, hvBackup},
}

// q makes one word for a Unix shell.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

const snapName = "nas-backup"

// ---- Proxmox VE ----

func pveList(sh shell) ([]SiteVM, error) {
	o, err := sh(`pvesh get /cluster/resources --type vm --output-format json; echo; hostname`)
	if err != nil {
		return nil, err
	}
	i := strings.LastIndex(strings.TrimSpace(o), "\n")
	if i < 0 {
		return nil, errors.New("看不懂 Proxmox VE 的回應")
	}
	host := strings.TrimSpace(strings.TrimSpace(o)[i:])
	var l []struct {
		VMID     int
		Name     string
		Node     string
		Status   string
		Type     string
		Template int
	}
	if err := json.Unmarshal([]byte(o[:i]), &l); err != nil {
		return nil, fmt.Errorf("看不懂 Proxmox VE 的回應：%w", err)
	}
	r := []SiteVM{}
	for _, v := range l {
		if v.Template != 0 || v.Node != host { // others in the cluster are backed up on their own node
			continue
		}
		s := SiteVM{ID: strconv.Itoa(v.VMID), Name: v.Name, State: "off"}
		if v.Status == "running" {
			s.State = "running"
		}
		if v.Type == "lxc" {
			s.Note = "LXC 容器"
		}
		r = append(r, s)
	}
	return r, nil
}

func pveBackup(_ shell, v SiteVM, put putFunc) error {
	ext := ".vma"
	if v.Note != "" {
		ext = ".tar"
	}
	return put("vzdump-"+v.ID+ext, "vzdump "+q(v.ID)+" --mode snapshot --compress 0 --stdout")
}

// ---- KVM with libvirt ----

func virtList(sh shell) ([]SiteVM, error) {
	o, err := sh(`export LC_ALL=C; for u in $(virsh -c qemu:///system list --all --uuid); do printf '%s\t%s\t%s\n' "$u" "$(virsh -c qemu:///system domstate "$u" | head -1)" "$(virsh -c qemu:///system domname "$u" | head -1)"; done`)
	if err != nil {
		return nil, err
	}
	r := []SiteVM{}
	for _, l := range strings.Split(strings.TrimSpace(o), "\n") {
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 {
			s := SiteVM{ID: f[0], Name: f[2], State: "other"}
			switch f[1] {
			case "running", "paused":
				s.State = "running"
			case "shut off":
				s.State = "off"
			}
			r = append(r, s)
		}
	}
	return r, nil
}

type virtDisk struct {
	Type   string `xml:"type,attr"`
	Device string `xml:"device,attr"`
	Source struct {
		File string `xml:"file,attr"`
		Dev  string `xml:"dev,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
}

func virtDisks(x string) (r []virtDisk, err error) {
	var d struct {
		Disks []virtDisk `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(x), &d); err != nil {
		return nil, err
	}
	for _, k := range d.Disks {
		if k.Device != "disk" && k.Device != "" {
			continue
		}
		if k.Type != "file" || k.Source.File == "" {
			return nil, fmt.Errorf("磁碟 %s 不是檔案（%s）。請改用虛擬機裡的代理程式備份", k.Target.Dev, k.Type)
		}
		r = append(r, k)
	}
	if len(r) == 0 {
		return nil, errors.New("這台虛擬機沒有磁碟")
	}
	return r, nil
}

func virtBackup(sh shell, v SiteVM, put putFunc) (err error) {
	vs := "virsh -c qemu:///system "
	id := q(v.ID)
	x, err := sh(vs + "dumpxml --security-info " + id)
	if err != nil {
		return err
	}
	ds, err := virtDisks(x)
	if err != nil {
		return err
	}
	// Changes go to an extra file while the disk is read. commit puts them back.
	commit := func(ds []virtDisk) (err error) {
		for _, d := range ds {
			if _, e := sh(vs + "blockcommit " + id + " " + q(d.Target.Dev) + " --active --pivot --wait"); e != nil {
				err = errors.Join(err, fmt.Errorf("磁碟 %s 的暫存變更沒有合併：%w", d.Target.Dev, e))
				continue
			}
			sh("rm -f -- " + q(d.Source.File))
		}
		return err
	}
	// Left over from a backup that was cut off.
	if left := slices.DeleteFunc(slices.Clone(ds), func(d virtDisk) bool { return !strings.HasSuffix(d.Source.File, "."+snapName) }); len(left) > 0 {
		if v.State != "running" {
			return errors.New("上次的備份中斷，虛擬機還在使用暫存檔。請先開機再備份，NAS 會自動合併")
		}
		if err := commit(left); err != nil {
			return err
		}
		if x, err = sh(vs + "dumpxml --security-info " + id); err != nil {
			return err
		}
		if ds, err = virtDisks(x); err != nil {
			return err
		}
	}
	if err := put("domain.xml", vs+"dumpxml --security-info --migratable "+id); err != nil {
		return err
	}
	if v.State == "running" {
		a := vs + "snapshot-create-as " + id + " " + snapName + " --disk-only --atomic --no-metadata"
		tmp := []virtDisk{}
		for _, d := range ds {
			t := d
			t.Source.File += "." + snapName
			tmp = append(tmp, t)
			a += " --diskspec " + q(d.Target.Dev+",snapshot=external,file="+strings.ReplaceAll(t.Source.File, ",", ",,"))
		}
		// CD drives and the like stay as they are.
		var all struct {
			Disks []virtDisk `xml:"devices>disk"`
		}
		xml.Unmarshal([]byte(x), &all)
		for _, d := range all.Disks {
			if d.Device != "disk" && d.Device != "" {
				a += " --diskspec " + q(d.Target.Dev+",snapshot=no")
			}
		}
		// With the guest agent the file systems are at rest for a moment.
		if _, err := sh(a + " --quiesce"); err != nil {
			if _, err := sh(a); err != nil {
				return fmt.Errorf("無法建立快照：%w", err)
			}
		}
		defer func() { err = errors.Join(err, commit(tmp)) }()
	}
	for _, d := range ds {
		// A disk can build on other files (linked clones). They all belong to it.
		o, err := sh("LC_ALL=C qemu-img info -U --output=json --backing-chain " + q(d.Source.File))
		if err != nil {
			return err
		}
		var chain []struct{ Filename string }
		if err := json.Unmarshal([]byte(o), &chain); err != nil || len(chain) == 0 {
			return errors.New("看不懂磁碟的格式")
		}
		for i, c := range chain {
			n := d.Target.Dev + "-" + path.Base(c.Filename)
			if i > 0 {
				n = fmt.Sprintf("%s-base%d-%s", d.Target.Dev, i, path.Base(c.Filename))
			}
			if err := put(n, "cat -- "+q(c.Filename)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- VMware ESXi ----

var reESX = regexp.MustCompile(`^(\d+)\s+(.+?)\s+\[([^\]]+)\]\s+(.+\.vmx)\s`)

func esxList(sh shell) ([]SiteVM, error) {
	o, err := sh("vim-cmd vmsvc/getallvms; echo ---; esxcli --formatter=csv --format-param=fields=ConfigFile vm process list")
	if err != nil {
		return nil, err
	}
	l, on, _ := strings.Cut(o, "\n---")
	r := []SiteVM{}
	for _, x := range strings.Split(l, "\n") {
		if m := reESX.FindStringSubmatch(x + " "); m != nil {
			s := SiteVM{ID: m[1], Name: m[2], State: "off", Note: "/vmfs/volumes/" + m[3] + "/" + m[4]}
			if strings.Contains(on, "/"+m[4]) {
				s.State = "running"
			}
			r = append(r, s)
		}
	}
	return r, nil
}

func esxBackup(sh shell, v SiteVM, put putFunc) (err error) {
	dir := path.Dir(v.Note)
	id := q(v.ID)
	// The files as they are before the snapshot. From then on nothing writes to them.
	o, err := sh("cd " + q(dir) + " && ls -1")
	if err != nil {
		return err
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSpace(o), "\n") {
		if slices.Contains([]string{".vmx", ".vmdk", ".nvram", ".vmsd", ".vmxf"}, path.Ext(f)) && !strings.HasSuffix(f, "-ctk.vmdk") {
			files = append(files, f)
		}
	}
	if !slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, ".vmdk") }) {
		return errors.New("虛擬機的資料夾裡沒有磁碟檔。vSAN 或磁碟放在別處時，請改用虛擬機裡的代理程式備份")
	}
	if v.State == "running" {
		// No memory; at rest if VMware Tools can do it, else as after a power cut.
		if _, err := sh("vim-cmd vmsvc/snapshot.create " + id + " " + snapName + " 'made by the NAS' 0 1"); err != nil {
			if _, err := sh("vim-cmd vmsvc/snapshot.create " + id + " " + snapName + " 'made by the NAS' 0 0"); err != nil {
				return fmt.Errorf("無法建立快照：%w", err)
			}
		}
		// The command returns before the work is done.
		n, err := waitFor(sh, "vim-cmd vmsvc/snapshot.get "+id, func(o string) string {
			if m := reESXSnap.FindStringSubmatch(o); m != nil {
				return m[1]
			}
			return ""
		})
		if err != nil {
			return errors.New("快照沒有出現")
		}
		defer func() {
			if _, e := sh("vim-cmd vmsvc/snapshot.remove " + id + " " + n); e != nil {
				err = errors.Join(err, fmt.Errorf("快照沒有刪除，請到 ESXi 刪除「%s」：%w", snapName, e))
			}
		}()
	}
	for _, f := range files {
		if err := put(f, "cat "+q(dir+"/"+f)); err != nil {
			return err
		}
	}
	return nil
}

var reESXSnap = regexp.MustCompile(`(?s)Snapshot Name\s*:\s*` + snapName + `\s.*?Snapshot Id\s*:\s*(\d+)`)

func waitFor(sh shell, cmd string, f func(string) string) (string, error) {
	var err error
	for i := 0; i < 60; i++ {
		var o string
		if o, err = sh(cmd); err == nil {
			if r := f(o); r != "" {
				return r, nil
			}
		}
		time.Sleep(siteWait)
	}
	return "", cmp.Or(err, errors.New("timeout"))
}

var siteWait = 2 * time.Second

// ---- XCP-ng ----

func xenList(sh shell) ([]SiteVM, error) {
	o, err := sh(`for u in $(xe vm-list is-control-domain=false is-a-snapshot=false is-a-template=false params=uuid --minimal | tr , ' '); do printf '%s\t%s\t%s\n' "$u" "$(xe vm-param-get uuid="$u" param-name=power-state)" "$(xe vm-param-get uuid="$u" param-name=name-label)"; done`)
	if err != nil {
		return nil, err
	}
	r := []SiteVM{}
	for _, l := range strings.Split(strings.TrimSpace(o), "\n") {
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 {
			s := SiteVM{ID: f[0], Name: f[2], State: "other"}
			switch f[1] {
			case "running", "paused":
				s.State = "running"
			case "halted":
				s.State = "off"
			}
			r = append(r, s)
		}
	}
	return r, nil
}

func xenBackup(sh shell, v SiteVM, put putFunc) (err error) {
	id := v.ID
	if v.State != "off" {
		o, err := sh("xe vm-snapshot uuid=" + q(id) + " new-name-label=" + snapName)
		if err != nil {
			return fmt.Errorf("無法建立快照：%w", err)
		}
		if id = strings.TrimSpace(o); !reUUID.MatchString(id) {
			return errors.New("看不懂 XCP-ng 的回應")
		}
		defer func() {
			if _, e := sh("xe snapshot-uninstall snapshot-uuid=" + id + " force=true"); e != nil {
				err = errors.Join(err, fmt.Errorf("快照沒有刪除，請到 XCP-ng 刪除「%s」：%w", snapName, e))
			}
		}()
		if _, err := sh("xe template-param-set is-a-template=false ha-always-run=false uuid=" + id); err != nil {
			return err
		}
	}
	return put("vm.xva", "xe vm-export uuid="+q(id)+" filename= compress=false")
}

var reUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// ---- Hyper-V ----

// ps wraps a script so that every shell of Windows passes it on unchanged.
func ps(script string) string {
	u := []byte{}
	for _, r := range "$ProgressPreference='SilentlyContinue';$ErrorActionPreference='Stop';[Console]::OutputEncoding=[Text.Encoding]::UTF8;" + script {
		if r > 0xffff {
			r = '?'
		}
		u = append(u, byte(r), byte(r>>8))
	}
	return "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + b64(string(u))
}

func hvList(sh shell) ([]SiteVM, error) {
	o, err := sh(ps(`ConvertTo-Json -Compress @(Get-VM | ForEach-Object { @{id=$_.Id.ToString(); name=$_.Name; state=$_.State.ToString()} })`))
	if err != nil {
		return nil, err
	}
	r := []SiteVM{}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(o), "\ufeff")), &r); err != nil {
		return nil, fmt.Errorf("看不懂 Hyper-V 的回應：%w", err)
	}
	for i := range r {
		r[i].State = map[string]string{"Running": "running", "Paused": "running", "Saved": "off", "Off": "off"}[r[i].State]
		if r[i].State == "" {
			r[i].State = "other"
		}
	}
	return r, nil
}

func hvBackup(sh shell, v SiteVM, put putFunc) (err error) {
	if !reUUID.MatchString(v.ID) {
		return errors.New("找不到虛擬機")
	}
	vm := `$v=Get-VM -Id '` + v.ID + `';`
	// The export needs room for a copy on the host. It goes next to the disks,
	// where there is more than on drive C.
	o, err := sh(ps(vm + `Get-VMSnapshot -VM $v -Name '` + snapName + `' -ErrorAction SilentlyContinue | Remove-VMSnapshot;` +
		`$b=(Get-VMHardDiskDrive -VM $v | Select-Object -First 1).Path; if(!$b){throw 'no disk'}; $d=Join-Path (Split-Path $b) 'nas-backup-` + v.ID + `'; if(Test-Path -LiteralPath $d){Remove-Item -Recurse -Force -LiteralPath $d};` +
		`New-Item -ItemType Directory $d | Out-Null; try { if($v.State -eq 'Off'){Export-VM -VM $v -Path $d} else {Checkpoint-VM -VM $v -SnapshotName '` + snapName + `'; try{Export-VMSnapshot -VMSnapshot (Get-VMSnapshot -VM $v -Name '` + snapName + `') -Path $d} finally {Get-VMSnapshot -VM $v -Name '` + snapName + `' | Remove-VMSnapshot}} } catch { Remove-Item -Recurse -Force -LiteralPath $d; throw }; $d`))
	if err != nil {
		return err
	}
	l := strings.Split(strings.TrimSpace(o), "\n")
	d := strings.TrimSpace(l[len(l)-1])
	if !strings.HasSuffix(d, "nas-backup-"+v.ID) || strings.Contains(d, `"`) {
		return errors.New("看不懂 Hyper-V 的回應")
	}
	defer sh(ps(`Remove-Item -Recurse -Force -LiteralPath '` + strings.ReplaceAll(d, "'", "''") + `'`))
	return put("export.tar", `tar.exe -cf - -C "`+d+`" .`)
}

// ---- SSH ----

func siteKey() (priv, pub string, err error) {
	p, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	b, err := ssh.MarshalPrivateKey(k, "nas-backup")
	if err != nil {
		return "", "", err
	}
	s, err := ssh.NewPublicKey(p)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(b)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s))) + " nas-backup", nil
}

var errNewHost = errors.New("new host key")

// dial connects. seen gets the key of a host that is not known yet.
func (s Site) dial(seen *string) (*ssh.Client, error) {
	k, err := ssh.ParsePrivateKey([]byte(s.Key))
	if err != nil {
		return nil, err
	}
	addr := s.Addr
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), "22")
	}
	c := &ssh.ClientConfig{User: s.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(k)}, Timeout: 15 * time.Second, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
		if s.HostKey == "" && seen != nil {
			*seen = got
			return errNewHost
		}
		if got != s.HostKey {
			return errors.New("主機的識別金鑰變了")
		}
		return nil
	}}
	if t, _, _ := strings.Cut(s.HostKey, " "); t != "" {
		c.HostKeyAlgorithms = []string{t}
		if t == ssh.KeyAlgoRSA {
			c.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		}
	}
	n, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("連不上 %s：%w", s.Addr, err)
	}
	n.SetDeadline(time.Now().Add(30 * time.Second))
	sc, ch, rq, err := ssh.NewClientConn(n, addr, c)
	if err != nil {
		n.Close()
		if seen != nil && *seen != "" {
			return nil, errNewHost
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, errors.New("主機不接受 NAS 的金鑰。請先在主機上執行畫面中的指令")
		}
		return nil, err
	}
	n.SetDeadline(time.Time{})
	return ssh.NewClient(sc, ch, rq), nil
}

// keepAlive notices a host that is gone while a command says nothing.
func keepAlive(c *ssh.Client, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(30 * time.Second):
		}
		ok := make(chan error, 1)
		go func() { _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); ok <- err }()
		select {
		case err := <-ok:
			if err != nil {
				c.Close()
				return
			}
		case <-time.After(2 * time.Minute):
			c.Close()
			return
		}
	}
}

func sshOut(c *ssh.Client, cmd string) (string, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	var o, e bytes.Buffer
	s.Stdout, s.Stderr = &o, &e
	if err := s.Run(cmd); err != nil {
		return o.String(), errors.New(cmp.Or(lastLine(e.String()), lastLine(o.String()), err.Error()))
	}
	return o.String(), nil
}

// sshStream gives the output of a command. The end only comes if the command
// went well: after an error, fail runs before the reader returns.
type sshStream struct {
	s    *ssh.Session
	out  io.Reader
	e    bytes.Buffer
	n    int64
	fail func()
	err  error
	at   func(int64)
}

func startStream(c *ssh.Client, cmd string, fail func()) (*sshStream, error) {
	s, err := c.NewSession()
	if err != nil {
		return nil, err
	}
	r := &sshStream{s: s, fail: fail}
	s.Stderr = &r.e
	if r.out, err = s.StdoutPipe(); err == nil {
		err = s.Start(cmd)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return r, nil
}

func (r *sshStream) Read(p []byte) (int, error) {
	n, err := r.out.Read(p)
	r.n += int64(n)
	if r.at != nil {
		r.at(r.n)
	}
	if err == nil {
		return n, nil
	}
	if err == io.EOF {
		if err = r.s.Wait(); err == nil {
			return n, io.EOF
		}
		err = errors.New(cmp.Or(lastLine(r.e.String()), err.Error()))
	}
	r.err = err
	r.fail()
	return n, err
}

// backupSite makes a version of every chosen machine.
func (p PC) backupSite(ctx context.Context, log func(string), prog func(vm string, n int64)) (warn []string, err error) {
	k, ok := siteKinds[p.Site.Kind]
	if !ok {
		return nil, errors.New("不支援的平台")
	}
	c, err := p.Site.dial(nil)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := make(chan struct{})
	defer close(stop)
	go keepAlive(c, stop)
	sh := func(cmd string) (string, error) { return sshOut(c, cmd) }
	vms, err := k.list(sh)
	if err != nil {
		return nil, err
	}
	if _, err := p.resticOut("cat", "config", "--no-lock"); err != nil {
		if _, err := p.resticOut("init"); err != nil {
			return nil, err
		}
	}
	for _, id := range p.Site.VMs {
		if !p.Site.All && !slices.ContainsFunc(vms, func(v SiteVM) bool { return v.ID == id }) {
			warn = append(warn, "虛擬機 "+id+" 已經不在主機上")
		}
	}
	good := 0
	for _, v := range vms {
		if !p.Site.All && !slices.Contains(p.Site.VMs, v.ID) {
			continue
		}
		if ctx.Err() != nil {
			return warn, ctx.Err()
		}
		log("備份 " + v.Name + "\n")
		set := randHex(8)
		n := 0
		err := k.backup(sh, v, func(file, cmd string) error {
			err := p.keepStream(ctx, c, v, set, file, cmd, func(n int64) { prog(v.Name, n) })
			if err == nil {
				n++
				log("  " + file + "\n")
			}
			return err
		})
		if err == nil {
			err = p.markSet(v, set, n)
		}
		if err != nil {
			warn = append(warn, v.Name+"："+err.Error())
			log("  失敗：" + err.Error() + "\n")
			continue
		}
		good++
	}
	if good == 0 && len(warn) > 0 {
		return nil, errors.New(strings.Join(warn, "；"))
	}
	return warn, nil
}

func (p PC) keepStream(ctx context.Context, c *ssh.Client, v SiteVM, set, file, cmd string, at func(int64)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in, err := startStream(c, cmd, func() { cancel(); time.Sleep(3 * time.Second) })
	if err != nil {
		return err
	}
	defer in.s.Close()
	in.at = at
	r := p.restic(ctx, append(vmTags(v), "--tag", "part:"+set, "--stdin", "--stdin-filename", file)...)
	r.Stdin, r.WaitDelay = in, 20*time.Second
	r.Cancel = func() error { return r.Process.Signal(os.Interrupt) }
	var e strings.Builder
	r.Stderr = &e
	err = r.Run()
	if in.err != nil {
		return in.err
	}
	if err != nil {
		return errors.New(cmp.Or(lastLine(e.String()), err.Error()))
	}
	return nil
}

// markSet ends a version that has several parts. Without the mark it does not
// count, see versions.
func (p PC) markSet(v SiteVM, set string, parts int) error {
	if parts == 0 {
		return errors.New("沒有資料")
	}
	r := p.restic(context.Background(), append(vmTags(v), "--tag", "set:"+set, "--stdin", "--stdin-filename", "done")...)
	r.Stdin = strings.NewReader("ok\n")
	var e strings.Builder
	r.Stderr = &e
	if err := r.Run(); err != nil {
		return errors.New(cmp.Or(lastLine(e.String()), err.Error()))
	}
	return nil
}

func vmTags(v SiteVM) []string {
	return []string{"backup", "--json", "--host", "vm", "--tag", "vm:" + v.ID, "--tag", "name:" + strings.ReplaceAll(v.Name, ",", " ")}
}

func (s *Site) check() error {
	if _, ok := siteKinds[s.Kind]; !ok {
		return errors.New("請選擇平台")
	}
	s.Addr, s.User = strings.TrimSpace(s.Addr), strings.TrimSpace(s.User)
	h, port, err := net.SplitHostPort(s.Addr)
	if err != nil {
		h, port = strings.Trim(s.Addr, "[]"), "22"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || h == "" || strings.ContainsAny(h, " /@") {
		return errors.New("主機位址不正確")
	}
	if s.User == "" || strings.ContainsAny(s.User, " :@/") {
		return errors.New("請輸入主機的帳號")
	}
	return nil
}

// siteLook connects to the host and lists its machines. A host that is new
// gives its key first; the person has to accept it.
func siteLook(id, accept string) (map[string]any, error) {
	s := view()
	p := s.pc(id)
	if p == nil || p.Site == nil {
		return nil, errors.New("找不到這台主機")
	}
	var seen string
	c, err := p.Site.dial(&seen)
	if errors.Is(err, errNewHost) {
		k, _, _, _, e := ssh.ParseAuthorizedKey([]byte(seen))
		if e != nil {
			return nil, e
		}
		fp := ssh.FingerprintSHA256(k)
		if accept != fp {
			return map[string]any{"new": fp}, nil
		}
		if err := update(func(s *State) error {
			o := s.pc(id)
			if o == nil || o.Site == nil {
				return errors.New("找不到這台主機")
			}
			o.Site.HostKey = seen
			return nil
		}); err != nil {
			return nil, err
		}
		p.Site.HostKey = seen
		c, err = p.Site.dial(nil)
	}
	if err != nil {
		return nil, err
	}
	defer c.Close()
	t := time.AfterFunc(2*time.Minute, func() { c.Close() })
	defer t.Stop()
	l, err := siteKinds[p.Site.Kind].list(func(cmd string) (string, error) { return sshOut(c, cmd) })
	if err != nil {
		return nil, fmt.Errorf("讀不到虛擬機：%w", err)
	}
	return map[string]any{"vms": l}, nil
}

func (p PC) startSite() error {
	if p.Site.HostKey == "" {
		return errors.New("請先連接主機")
	}
	if err := p.claim(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &link.Run{ID: randID(8), State: "running"}
	p.live(func(l *pcLive) bool { l.Report.Run, l.cancel, l.Stop = run, cancel, ""; return false })
	startJob("備份「"+p.Name+"」的虛擬機", func(log func(string)) error {
		defer cancel()
		last := time.Now()
		warn, err := p.backupSite(ctx, log, func(vm string, n int64) {
			if time.Since(last) > time.Second {
				last = time.Now()
				p.live(func(l *pcLive) bool {
					l.Seen, l.Report.Run = last, &link.Run{ID: run.ID, State: "running", Message: vm, Bytes: n}
					return false
				})
			}
		})
		r := link.Run{ID: run.ID, State: "done", Part: 1}
		switch {
		case ctx.Err() != nil:
			r.State, err = "stopped", errors.New("已停止")
		case err != nil:
			r.State, r.Message = "failed", err.Error()
		case len(warn) > 0:
			r.State, r.Message = "warning", strings.Join(warn, "；")
		}
		now := time.Now()
		p.live(func(l *pcLive) bool {
			l.Report.Run, l.Last, l.LastAt, l.Seen, l.cancel, l.busy = nil, &r, now, now, nil, false
			if r.State == "done" || r.State == "warning" {
				l.GoodAt = now
			}
			return true
		})
		p.ended(r)
		return err
	})
	return nil
}

// partTo gives the disk files of a version back into a shared folder, under
// the names that the platform knows.
func (h PC) partTo(ver, share string) (*Job, error) {
	vs, err := h.versions()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(vs, func(v PCVersion) bool { return v.ID == ver })
	if i < 0 || len(vs[i].Parts) == 0 {
		return nil, errors.New("找不到這個版本")
	}
	v := vs[i]
	s := view()
	sh := s.share(share)
	if sh == nil || shareLocked(*sh) {
		return nil, errors.New("請選擇目的資料夾")
	}
	if freeSpace(sh.path())-v.Size < 1<<30 {
		// The images are sparse, so this can be too careful.
		return nil, fmt.Errorf("空間不夠，最多需要 %d GB", v.Size>>30+1)
	}
	name := safeName(cmp.Or(v.Name, h.Name)) + "-" + v.Time.Local().Format("20060102-150405")
	dst := path.Join(sh.path(), name)
	return startJob("還原「"+cmp.Or(v.Name, h.Name)+"」的磁碟檔", func(log func(string)) error {
		if err := os.Mkdir(dst, 0o700); err != nil {
			return errors.New("資料夾「" + name + "」已經存在")
		}
		for _, p := range v.Parts {
			log(p.File + "\n")
			if _, err := h.resticOut("restore", p.ID, "--no-lock", "--sparse", "--target", dst); err != nil {
				return err
			}
		}
		if _, err := runOpt(cmdOpt{Timeout: time.Hour}, "chown", "-R", "-h", "root:root", dst); err != nil {
			return err
		}
		_, err := runOpt(cmdOpt{Timeout: time.Hour}, "setfacl", "-R", "-P", "--set", aclSpec(*sh), dst)
		return err
	}), nil
}
