package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

/*
Root lock

Once it is on, nobody can become root on this machine: not at the console, not
over SSH, not through sudo, the boot menu, a scheduled script or a container.
Only nasd and the services it starts still run as root. There is no way back in
the page, because a way back would also serve an attacker who took over an
administrator account. It is applied again at every start and every hour, so
that a package update or a leftover setting cannot open it.

What it cannot stop: someone who opens the case, or starts the machine from
another disk.
*/

const (
	rootGrub   = "/etc/grub.d/09_nas"
	rootSSH    = "/etc/ssh/sshd_config.d/00-nas-root.conf"
	rootKernel = "/etc/default/grub.d/95-nas-root.cfg"

	// With "panic" a failed start ends in a restart, not in a root shell.
	rootKernelConf = "# Written by nasd (root lock)\nGRUB_DISABLE_RECOVERY=true\nGRUB_DISABLE_OS_PROBER=true\nGRUB_CMDLINE_LINUX=\"$GRUB_CMDLINE_LINUX panic=30\"\n"
)

var (
	// Programs that hand out root to those who may ask.
	rootTools = []string{"/usr/bin/sudo", "/usr/bin/su", "/usr/bin/pkexec", "/usr/bin/sg", "/usr/bin/newgrp", "/usr/lib/polkit-1/polkit-agent-helper-1"}
	// Members of these can reach root without a password.
	rootGroups = []string{"sudo", "admin", "wheel", "adm", "docker", "lxd", "disk", "libvirt", "kvm", "shadow", "systemd-journal"}
	rootUnits  = []string{"debug-shell.service", "getty@.service", "serial-getty@.service", "container-getty@.service", "console-getty.service"}
	reMenu     = regexp.MustCompile(`(?m)^\s*menuentry .*$`)
)

func rootLocked() bool { return !view().RootLock.IsZero() }

// hardened tells that scripts and containers must not get root on the host.
func hardened() bool { return rootLocked() || anyLive() }

// people are the accounts that someone could log in with, apart from those of
// the NAS, which never have a shell.
func people(passwd string, nas func(string) bool) []string {
	l := []string{}
	for _, x := range strings.Split(passwd, "\n") {
		f := strings.Split(x, ":")
		if len(f) < 7 || nas(f[0]) {
			continue
		}
		id, _ := strconv.Atoi(f[2])
		sh := filepath.Base(f[6])
		if f[2] == "0" || id >= 1000 && id < 60000 && sh != "nologin" && sh != "false" {
			l = append(l, f[0])
		}
	}
	return l
}

// lockRoot closes every way. It is safe to repeat.
func lockRoot(log func(string)) error {
	var errs []error
	try := func(name string, args ...string) {
		if out, err := run(name, args...); err != nil {
			errs = append(errs, fmt.Errorf("%s：%s", name, firstOf(lastLineOf(out), err.Error())))
		}
	}
	s := view()
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return err
	}
	log("停用系統帳號的登入\n")
	for _, u := range people(string(b), func(n string) bool { return s.user(n) != nil }) {
		try("passwd", "-l", u)
		if u != "root" { // programs that start a terminal for root need its shell
			try("usermod", "-s", "/usr/sbin/nologin", u)
			try("chage", "-E", "0", u)
			run("loginctl", "terminate-user", u)
			run("crontab", "-r", "-u", u)
		}
	}
	g, err := os.ReadFile("/etc/group")
	if err != nil {
		return err
	}
	for _, x := range strings.Split(string(g), "\n") {
		if f := strings.Split(x, ":"); len(f) == 4 && f[3] != "" && slices.Contains(rootGroups, f[0]) {
			for _, m := range strings.Split(f[3], ",") {
				id, err := findUser(m)
				if err != nil {
					continue
				}
				if n, _ := strconv.Atoi(id.Uid); n >= 1000 && n < 60000 {
					try("gpasswd", "-d", m, f[0])
				}
			}
		}
	}
	log("關閉 root 的 SSH 登入\n")
	if err := writeFile(rootSSH, "# Written by nasd: nobody gets a shell on this machine\nPermitRootLogin no\nAuthorizedKeysFile none\nAllowGroups "+grpSFTP+"\nPermitUserEnvironment no\nAllowTcpForwarding no\nAllowAgentForwarding no\nPermitTunnel no\n", 0o644); err != nil {
		errs = append(errs, err)
	} else if _, err := run("sshd", "-t"); err != nil {
		os.Remove(rootSSH)
		errs = append(errs, err)
	} else {
		run("systemctl", "reload", "ssh")
	}
	os.Remove("/root/.ssh/authorized_keys")
	os.Remove("/root/.ssh/authorized_keys2")
	run("loginctl", "terminate-user", "root")

	log("移除 sudo 等提升權限的程式\n")
	for _, p := range rootTools {
		noExec(p, "0700", try)
	}
	log("關閉主控台登入\n")
	for _, u := range rootUnits {
		run("systemctl", "mask", "--now", u)
	}
	out, _ := run("systemctl", "list-units", "--plain", "--no-legend", "--all", "*getty@*")
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			run("systemctl", "stop", f[0])
		}
	}
	// A disk with cloud-init settings could bring new accounts.
	if _, err := os.Stat("/etc/cloud"); err == nil {
		if err := os.WriteFile("/etc/cloud/cloud-init.disabled", nil, 0o644); err != nil {
			errs = append(errs, err)
		}
	}
	if err := startConsole(); err != nil {
		errs = append(errs, err)
	}
	if err := lockBoot(log, try); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func lastLineOf(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

// noExec changes the rights of a program in a way that package updates keep.
func noExec(p, mode string, try func(string, ...string)) {
	if _, err := os.Stat(p); err != nil {
		return
	}
	if out, err := run("dpkg-statoverride", "--list", p); err == nil {
		if strings.Contains(out, " "+strings.TrimPrefix(mode, "0")+" ") || strings.Contains(out, " "+mode+" ") {
			return
		}
		run("dpkg-statoverride", "--remove", p)
	}
	try("dpkg-statoverride", "--update", "--add", "root", "root", mode, p)
}

// lockBoot protects the boot menu: without a password its editor starts Linux
// with a root shell. Starting normally needs no password.
func lockBoot(log func(string), try func(string, ...string)) error {
	const linux = "/etc/grub.d/10_linux"
	if _, err := os.Stat("/boot/grub/grub.cfg"); err != nil {
		return errors.New("找不到 GRUB 開機選單，沒有保護開機參數")
	}
	if _, err := os.Stat(rootGrub); err == nil {
		b, _ := os.ReadFile("/boot/grub/grub.cfg")
		if bootSafe(string(b)) == nil {
			return nil
		}
	}
	log("保護開機選單\n")
	secret := make([]byte, 32) // nobody learns it
	rand.Read(secret)
	h, err := grubHash(hex.EncodeToString(secret))
	if err != nil {
		return err
	}
	// Ubuntu's script makes entries that would ask for the password. It is
	// switched off and used from here, so that updates of GRUB still count.
	script := `#!/bin/sh
# Written by nasd (root lock)
set -e
cat <<'EOF'
set superusers="nas"
password_pbkdf2 nas ` + h + `
EOF
t=$(mktemp)
trap 'rm -f "$t" "$t.out"' EXIT
sed -e 's/^CLASS="/&--unrestricted /' -e "s/echo \"submenu '/echo \"submenu --unrestricted '/" ` + linux + ` > "$t"
` + zfsRoot
	undo := func() {
		os.Remove(rootGrub)
		os.Remove(rootKernel)
		run("dpkg-statoverride", "--remove", linux)
		os.Chmod(linux, 0o755)
		runOpt(cmdOpt{Timeout: 5 * time.Minute}, "update-grub")
	}
	if err := writeFile(rootKernel, rootKernelConf, 0o644); err != nil {
		return err
	}
	if err := writeFile(rootGrub, script, 0o700); err != nil {
		return err
	}
	noExec(linux, "0644", try)
	if _, err := runOpt(cmdOpt{Timeout: 5 * time.Minute}, "update-grub"); err != nil {
		undo()
		return fmt.Errorf("更新開機選單失敗：%w", err)
	}
	b, err := os.ReadFile("/boot/grub/grub.cfg")
	if err == nil {
		err = bootSafe(string(b))
	}
	if err != nil {
		undo()
		return err
	}
	os.Chmod("/boot/grub/grub.cfg", 0o600)
	return nil
}

// bootSafe checks that the menu is protected and the machine still starts by itself.
func bootSafe(cfg string) error {
	if !strings.Contains(cfg, `set superusers="nas"`) || !strings.Contains(cfg, "password_pbkdf2 nas grub.pbkdf2.") {
		return errors.New("開機選單沒有加上密碼")
	}
	m := reMenu.FindString(cfg)
	if m == "" || !strings.Contains(m, "--unrestricted") {
		return errors.New("開機選單的格式不同，為避免無法開機，沒有加上保護")
	}
	return nil
}

// grubHash makes what grub-mkpasswd-pbkdf2 prints.
func grubHash(pw string) (string, error) {
	salt := make([]byte, 64)
	rand.Read(salt)
	k, err := pbkdf2.Key(sha512.New, pw, salt, 10000, 64)
	if err != nil {
		return "", err
	}
	return "grub.pbkdf2.sha512.10000." + strings.ToUpper(hex.EncodeToString(salt)) + "." + strings.ToUpper(hex.EncodeToString(k)), nil
}

// rootBlocks lists what has to be solved first.
func rootBlocks() []string {
	l := []string{}
	s := view()
	if !slices.ContainsFunc(s.Users, func(u User) bool { return u.Admin && !u.off() && u.From == "" }) {
		l = append(l, "至少要有一個可以登入的本機管理員")
	}
	for _, a := range s.Apps {
		if err := powersOf(a, true); err != nil {
			l = append(l, "應用程式 "+a.ID+"："+err.Error())
		}
	}
	for _, t := range s.Tasks {
		if t.Type == "script" && t.Enabled && t.Owner == "" {
			l = append(l, "排程「"+t.Name+"」要重新儲存一次。鎖定後指令會用儲存者的身分執行，不再是 root")
		}
	}
	return l
}

func startRootLock(by string) (*Job, error) {
	if rootLocked() {
		return nil, errors.New("root 已經鎖定")
	}
	if b := rootBlocks(); len(b) > 0 {
		return nil, errors.New(strings.Join(b, "\n"))
	}
	return startJob("鎖定 root", func(log func(string)) error {
		// First the promise, then the work: a power cut in between must
		// not leave it half done, so the next start finishes it.
		if err := update(func(s *State) error { s.RootLock = time.Now(); return nil }); err != nil {
			return err
		}
		event("warn", by+" 鎖定了 root")
		if err := lockRoot(log); err != nil {
			event("error", "鎖定 root 有項目沒有完成，會再試："+err.Error())
			return err
		}
		return nil
	}), nil
}

func rootLoop() {
	time.Sleep(10 * time.Second)
	for {
		if rootLocked() && updateStatus().Release.From == "" {
			k := ""
			if err := lockRoot(func(string) {}); err != nil {
				k = err.Error()
			}
			alert("rootlock", k, "error", "鎖定 root 有項目沒有完成："+k)
		}
		time.Sleep(time.Hour)
	}
}
