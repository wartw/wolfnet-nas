package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
)

/*
The screen of the NAS shows its address and a short menu instead of a login.
It is for someone who stands in front of the machine and can no longer reach
the page, like the reset button of other NAS systems. It never opens a shell.
The Linux console has no Chinese letters, so this is in English.
*/

const consoleUnit = "/etc/systemd/system/nas-console.service"

func startConsole() error {
	u := "# Written by nasd (root lock)\n[Unit]\nDescription=NAS console menu\nAfter=nasd.service systemd-user-sessions.service plymouth-quit-wait.service\nConditionPathExists=/dev/tty1\n\n[Service]\nExecStart=/opt/nas/bin/nasd console\nRestart=always\nRestartSec=2\nStandardInput=tty-force\nStandardOutput=tty\nStandardError=journal\nTTYPath=/dev/tty1\nTTYReset=yes\nTTYVHangup=yes\nTTYVTDisallocate=yes\nKillMode=process\nIgnoreSIGPIPE=no\n\n[Install]\nWantedBy=multi-user.target\n"
	if b, _ := os.ReadFile(consoleUnit); string(b) != u {
		if err := writeFile(consoleUnit, u, 0o644); err != nil {
			return err
		}
		if _, err := run("systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	_, err := run("systemctl", "enable", "--now", "nas-console")
	return err
}

func consoleMain() error {
	in := bufio.NewReader(os.Stdin)
	ask := func(q string) string {
		fmt.Print(q)
		l, err := in.ReadString('\n')
		if err != nil {
			os.Exit(0) // systemd starts it again
		}
		return strings.TrimSpace(l)
	}
	for {
		fmt.Print("\033c")
		host, _ := os.Hostname()
		fmt.Printf("\n  %s - NAS %s\n\n  Open in a browser:\n", host, version)
		n := 0
		for _, i := range interfaces() {
			ips, _ := i["ips"].([]string)
			for _, a := range ips {
				if a, _, _ = strings.Cut(a, "/"); !strings.Contains(a, ":") {
					fmt.Printf("    https://%s:5001   (%v)\n", a, i["name"])
					n++
				}
			}
		}
		if n == 0 {
			fmt.Println("    No address yet. Check the network cable.")
		}
		fmt.Print("\n  1  Set the network back to automatic (DHCP)\n  2  New password for an administrator\n  3  Turn the firewall off\n  4  Restart\n  5  Shut down\n  6  Update from a USB stick\n\n")
		switch ask("  Number, or Enter to refresh: ") {
		case "1":
			if ask("  Type YES to reset the network: ") == "YES" {
				say(consoleDHCP())
			}
		case "2":
			if err := loadState(); err != nil {
				say(err)
				break
			}
			for _, u := range view().Users {
				if u.Admin && !u.off() && u.From == "" {
					fmt.Println("    " + u.Name)
				}
			}
			name := ask("  Which administrator? ")
			s := view()
			if u := s.user(name); u == nil || !u.Admin {
				say(fmt.Errorf("no such administrator"))
				break
			}
			if ask("  Type YES to replace the password of "+name+": ") != "YES" {
				break
			}
			p, err := newPassword(name)
			run("systemctl", "restart", "nasd")
			event("warn", "在 NAS 的螢幕前重設了管理員 "+name+" 的密碼")
			if err != nil {
				say(err)
			} else {
				ask("  New password: " + p + "\n  Write it down, then press Enter. ")
			}
		case "3":
			if ask("  Type YES to turn the firewall off: ") == "YES" {
				event("warn", "在 NAS 的螢幕前關閉了防火牆")
				say(firewallRescue())
			}
		case "4":
			if ask("  Type YES to restart: ") == "YES" {
				run("systemctl", "reboot")
				time.Sleep(time.Minute)
			}
		case "5":
			if ask("  Type YES to shut down: ") == "YES" {
				run("systemctl", "poweroff")
				time.Sleep(time.Minute)
			}
		case "6":
			if err := consoleUSB(ask); err != nil {
				fmt.Println("  Failed:", err)
				time.Sleep(4 * time.Second)
			} else {
				time.Sleep(30 * time.Second)
			}
		}
	}
}

func say(err error) {
	if err != nil {
		fmt.Println("  Failed:", err)
	} else {
		fmt.Println("  Done.")
	}
	time.Sleep(4 * time.Second)
}

// consoleDHCP works while nasd runs: it asks nasd by a file, because only one
// process may write the settings.
func consoleDHCP() error {
	event("warn", "在 NAS 的螢幕前把網路改回自動取得")
	if err := os.WriteFile(netReset(), nil, 0o600); err != nil {
		return err
	}
	_, err := run("systemctl", "restart", "nasd")
	time.Sleep(10 * time.Second)
	return err
}
