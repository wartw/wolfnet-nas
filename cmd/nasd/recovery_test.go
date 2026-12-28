package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func TestRecoveryKey(t *testing.T) {
	k, _ := ecdh.X25519().GenerateKey(rand.Reader)
	text := recoveryText(k)
	for _, s := range []string{text, strings.ToLower(text), " " + strings.ReplaceAll(text, "-", " ") + "\n", strings.TrimPrefix(text, "NAS-")} {
		if p, err := parseRecovery(s); err != nil || !p.Equal(k) {
			t.Errorf("%q: %v", s, err)
		}
	}
	bad := []byte(text)
	if bad[10] == 'A' {
		bad[10] = 'B'
	} else {
		bad[10] = 'A'
	}
	for _, s := range []string{"", "correct horse battery", text[:40], string(bad)} {
		if _, err := parseRecovery(s); err == nil {
			t.Errorf("%q taken", s)
		}
	}
	pub := base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
	s, err := seal(pub, "volume1/a", []byte("密碼 123"))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := unseal(k, "volume1/a", s); err != nil || string(b) != "密碼 123" {
		t.Error(string(b), err)
	}
	if _, err := unseal(k, "volume1/b", s); err == nil {
		t.Error("moved to another folder")
	}
	o, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if _, err := unseal(o, "volume1/a", s); err == nil {
		t.Error("opened with another key")
	}
	if s2, _ := seal(pub, "volume1/a", []byte("密碼 123")); s2 == s {
		t.Error("sealed the same way twice")
	}
}
