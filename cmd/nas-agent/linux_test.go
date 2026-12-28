//go:build linux

package main

import (
	"bufio"
	"strings"
	"testing"
)

func TestMounts(t *testing.T) {
	in := `22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
23 22 0:21 / /proc rw - proc proc rw
24 22 8:1 / /boot/efi rw - vfat /dev/sda1 rw
25 22 8:2 /srv/data /export/data rw - ext4 /dev/sda2 rw
26 22 8:17 / /mnt/my\040disk rw - xfs /dev/sdb1 rw
27 22 8:17 / /var/lib/x/very/long rw - xfs /dev/sdb1 rw
28 22 0:40 /@ /pool rw - btrfs /dev/sdc rw,subvol=/@
29 22 0:40 /@home /home rw - btrfs /dev/sdc rw,subvol=/@home
30 22 8:33 / /media/amy/STICK rw - vfat /dev/sdd1 rw
31 22 7:1 / /snap/core/1 ro - squashfs /dev/loop1 ro
32 22 0:50 / /var/lib/docker/overlay2/a/merged rw - overlay overlay rw`
	ms, err := parseMounts(bufio.NewScanner(strings.NewReader(in)))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ms {
		got = append(got, m.at)
	}
	if w := "/|/boot/efi|/mnt/my disk|/pool|/home"; strings.Join(got, "|") != w {
		t.Errorf("got %q", got)
	}
}
