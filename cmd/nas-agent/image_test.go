package main

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"
)

func TestDiskImage(t *testing.T) {
	const size, at, vol, cl = 5<<20 + 512, 1<<20 + 512, 3<<20 + 4096, 4096
	r := rand.New(rand.NewPCG(1, 2))
	fill := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(r.Uint32()) | 1
		}
		return b
	}
	raw, snap := fill(size), fill(vol)
	used := func(c int64) bool { return c%7 != 3 && (c < 100 || c > 400) }
	want := bytes.Clone(raw)
	for i := range snap {
		if used(int64(i / cl)) {
			want[at+i] = snap[i]
		} else {
			want[at+i] = 0
		}
	}
	d, err := newImage(bytes.NewReader(raw), size, []span{{at: at, size: vol, src: bytes.NewReader(snap), used: used, cluster: cl}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(d)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("not the same", err, len(got))
	}
	// A disk that stops early is an error, not a short backup.
	d, _ = newImage(bytes.NewReader(raw[:size-10]), size, nil)
	if _, err := io.ReadAll(d); err == nil {
		t.Error("a short disk went through")
	}
	if _, err := newImage(nil, 100, []span{{at: 0, size: 60}, {at: 50, size: 10}}); err == nil {
		t.Error("spans on top of each other")
	}
}
