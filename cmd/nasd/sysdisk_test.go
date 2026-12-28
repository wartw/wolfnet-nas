package main

import "testing"

func TestMirrorLeaves(t *testing.T) {
	l := mirrorLeaves(`  pool: nas-system
 state: DEGRADED
config:

	NAME                     STATE     READ WRITE CKSUM
	nas-system               DEGRADED     0     0     0
	  mirror-0               DEGRADED     0     0     0
	    replacing-0          DEGRADED     0     0     0
	      1234567890         UNAVAIL      0     0     0  was /dev/sda4
	      /dev/sdc4          ONLINE       0     0     0  (resilvering)
	    /dev/sdb4            ONLINE       0     0     0

errors: No known data errors
`)
	if len(l) != 3 || l[0] != (zleaf{"1234567890", "UNAVAIL"}) || l[2] != (zleaf{"/dev/sdb4", "ONLINE"}) {
		t.Fatal(l)
	}
}

func TestReEFI(t *testing.T) {
	s := reEFI.ReplaceAllString("UUID=A / ext4 x 0 1\nUUID=B /boot ext4 d 0 2\nUUID=C /boot/efi vfat u 0 1\n", "UUID=D${1}")
	if s != "UUID=A / ext4 x 0 1\nUUID=B /boot ext4 d 0 2\nUUID=D /boot/efi vfat u 0 1\n" {
		t.Fatal(s)
	}
}
