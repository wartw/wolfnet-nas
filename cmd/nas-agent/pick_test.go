package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPick(t *testing.T) {
	// Disk 0: EFI, C, recovery, E. Disk 1: D. Disk 2: J on exFAT. Disk 9 is virtual.
	ps := []part{{"", "FAT32", 0}, {"C:", "NTFS", 0}, {"", "NTFS", 0}, {"E:", "NTFS", 0}, {"D:", "NTFS", 1}, {"J:", "exFAT", 2}, {"", "NTFS", 9}, {"S:", "NTFS", -1}}
	h, w, err := pick(ps, nil, "C:")
	if err != nil || len(w) != 0 || !slices.Equal(h, []how{plain, frozen, frozen, blank, leave, leave, leave, leave}) {
		t.Fatal(h, w, err)
	}
	h, w, err = pick(ps, []string{"D:", "J:", "X:"}, "C:")
	if err != nil || h[4] != frozen || h[5] != plain || h[3] != blank || len(w) != 2 {
		t.Fatal(h, w, err)
	}
	if _, _, err := pick(ps, []string{"S:"}, "C:"); err == nil {
		t.Fatal("a drive over two disks went through")
	}
	if _, _, err := pick(ps[2:3], nil, "C:"); err == nil {
		t.Fatal("no system drive, no error")
	}
	if !readable("", 977<<20, shadowNoRoom) || readable("C:", 977<<20, shadowNoRoom) || readable("", 500<<30, shadowNoRoom) {
		t.Fatal("wrong volumes are read without a shadow copy")
	}
}

func TestSealed(t *testing.T) {
	exe := strings.Repeat("MZ", 5000)
	if c, at := sealed([]byte(exe)); c != "" || at != len(exe) {
		t.Fatal(c, at)
	}
	if c, at := sealed([]byte(exe + seal + "abc_DEF-1\n")); c != "abc_DEF-1" || at != len(exe) {
		t.Fatal(c, at)
	}
}
