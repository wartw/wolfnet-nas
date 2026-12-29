package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nasos"
	"nasos/internal/relnotes"
)

// oldRead is how versions 0.4.0 to 0.7.8 read an update file.
func oldRead(r io.Reader, key ed25519.PublicKey) (string, []byte, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	if m, err := br.ReadString('\n'); err != nil || m != magic {
		return "", nil, fmt.Errorf("magic: %v", err)
	}
	var h struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
		Sig     string `json:"sig"`
	}
	l, err := br.ReadSlice('\n')
	if err != nil {
		return "", nil, err
	}
	if err := json.Unmarshal(l, &h); err != nil {
		return "", nil, err
	}
	sig, _ := base64.StdEncoding.DecodeString(h.Sig)
	if !ed25519.Verify(key, []byte(magic+h.Version+"\n"+h.SHA256+"\n"), sig) {
		return "", nil, fmt.Errorf("signature")
	}
	b, err := io.ReadAll(br)
	if s := sha256.Sum256(b); hex.EncodeToString(s[:]) != h.SHA256 {
		return "", nil, fmt.Errorf("checksum")
	}
	return h.Version, b, err
}

func TestOldVersionsReadTheFile(t *testing.T) {
	d := t.TempDir()
	pub, key, _ := ed25519.GenerateKey(nil)
	os.WriteFile(d+"/key", []byte(base64.StdEncoding.EncodeToString(key.Seed())+"\n"), 0o600)
	in, out := filepath.Join(d, "nas-0.7.9-amd64.tar.gz"), d+"/x.nas"
	os.WriteFile(in, []byte("the archive\nof the program"), 0o600)
	if err := work([]string{d + "/key", in, out}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	if v, b, err := oldRead(f, pub); err != nil || v != "0.7.9" || string(b) != "the archive\nof the program" {
		t.Error(v, string(b), err)
	}

	// However long the notes get, the line stays short enough.
	long := "# x\n\n"
	for i := 2000; i > 0; i-- {
		long += fmt.Sprintf("## 0.8.%d\n\n- **<名稱>**：\"內容\"\\\n\n", i)
	}
	one := "## 0.8.1\n\n" + strings.Repeat("- <&>\n", 20000)
	for what, x := range map[string]struct {
		md   string
		want bool
	}{"this one": {nasos.Changelog, true}, "many": {long, true}, "one huge version": {one, false}, "empty": {"", false}} {
		b, err := makeHead(key, "0.8.0", strings.Repeat("0", 64), x.md)
		var h struct{ Notes, NotesSig string }
		if err != nil || json.Unmarshal(b, &h) != nil || len(b) >= headMax || strings.Contains(string(b), "\n") {
			t.Fatal(what, len(b), err)
		}
		sig, _ := base64.StdEncoding.DecodeString(h.NotesSig)
		if (h.Notes != "") != x.want || x.want && !ed25519.Verify(pub, relnotes.Signed("0.8.0", strings.Repeat("0", 64), h.Notes), sig) {
			t.Errorf("%s: notes of %d bytes, signature %d", what, len(h.Notes), len(sig))
		}
		t.Log(what, len(b), len(relnotes.Parse(h.Notes)))
	}
}
