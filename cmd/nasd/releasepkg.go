package main

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Before an upgrade of Ubuntu: does the new release still have every package
// that the NAS is built from? A test keeps this list equal to install/packages.
var nasPkgs = strings.Fields(`mdadm lvm2 gdisk parted xfsprogs btrfs-progs zfsutils-linux zfs-zed smartmontools hdparm util-linux-extra pciutils
samba samba-vfs-modules smbclient wsdd-server avahi-daemon nfs-kernel-server vsftpd openssh-server acl attr rsync restic openssl curl ca-certificates
docker.io docker-compose-v2 targetcli-fb nut-server nut-client nut-snmp
nftables libarchive-tools fuse3 dosfstools fdisk initramfs-tools grub-common grub2-common grub-pc-bin grub-efi-amd64-bin grub-efi-amd64-signed shim-signed`)

var ubuntuArchive = "http://archive.ubuntu.com/ubuntu"

// neededPkgs are the packages above and those that a feature brought along.
func neededPkgs() []string {
	l := slices.Clone(nasPkgs)
	for _, p := range vmPkgs {
		if out, err := run("dpkg-query", "-W", "-f", "${db:Status-Status}", p); err == nil && out == "installed" {
			l = append(l, p)
		}
	}
	return l
}

// missingPkgs reads the lists of the release dist and returns what is not in them.
func missingPkgs(dist string, need []string) ([]string, error) {
	left := map[string]bool{}
	for _, p := range need {
		left[p] = true
	}
	hc := &http.Client{Timeout: 10 * time.Minute}
	for _, c := range []string{"main", "universe", "restricted"} {
		if err := func() error {
			r, err := hc.Get(fmt.Sprintf("%s/dists/%s/%s/binary-amd64/Packages.gz", ubuntuArchive, dist, c))
			if err != nil {
				return err
			}
			defer r.Body.Close()
			if r.StatusCode != 200 {
				return fmt.Errorf("Ubuntu 的伺服器回答 %d", r.StatusCode)
			}
			z, err := gzip.NewReader(io.LimitReader(r.Body, 200<<20))
			if err != nil {
				return err
			}
			s := bufio.NewScanner(z)
			s.Buffer(nil, 4<<20)
			n := 0
			for s.Scan() {
				if p, ok := strings.CutPrefix(s.Text(), "Package: "); ok {
					n++
					delete(left, p)
				}
			}
			if n == 0 && s.Err() == nil {
				return errors.New("套件清單是空的")
			}
			return s.Err()
		}(); err != nil {
			return nil, fmt.Errorf("讀不到新版 Ubuntu 的套件清單：%w", err)
		}
	}
	out := []string{}
	for p := range left {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}
