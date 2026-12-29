package main

import (
	"slices"
	"testing"
)

func TestAbsentPkgs(t *testing.T) {
	need := []string{"samba", "nftables", "docker.io", "docker-compose-v2", "restic"}
	if l := absentPkgs(need, "samba installed\nnftables config-files\ndocker.io installed\ndocker-compose-v2 installed\n"); !slices.Equal(l, []string{"nftables", "restic"}) {
		t.Fatal(l)
	}
	if l := absentPkgs(need, "samba installed\nnftables installed\nrestic installed\ndocker-ce installed\n"); len(l) != 0 {
		t.Fatal(l)
	}
	for c, p := range cmdPkgs {
		if !slices.Contains(nasPkgs, p) {
			t.Errorf("%s: %s is not a package of the NAS", c, p)
		}
	}
	if fetchCmd("nft", nil) {
		t.Fatal("a test must not install anything")
	}
}

func TestTooMany(t *testing.T) {
	if !tooMany("Error response from daemon: toomanyrequests: You have reached your unauthenticated pull rate limit") || tooMany("manifest unknown") {
		t.Fatal("rate limit not recognised")
	}
}
