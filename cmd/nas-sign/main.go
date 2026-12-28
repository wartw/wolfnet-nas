// nas-sign makes the update file (.nas) that nasd accepts.
//
//	nas-sign new-key FILE            makes a key and prints its public half
//	nas-sign KEYFILE nas-X.Y.Z-amd64.tar.gz OUT.nas
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const magic = "NASUPDATE1\n"

func main() {
	if err := work(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "nas-sign:", err)
		os.Exit(1)
	}
}

func work(a []string) error {
	if len(a) == 2 && a[0] == "new-key" {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(a[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(key.Seed())); err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		return nil
	}
	if len(a) != 3 {
		return fmt.Errorf("usage: nas-sign KEYFILE nas-X.Y.Z-amd64.tar.gz OUT.nas")
	}
	b, err := os.ReadFile(a[0])
	if err != nil {
		return err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("%s is not a key", a[0])
	}
	m := regexp.MustCompile(`^nas-(\d+\.\d+\.\d+)-amd64\.tar\.gz$`).FindStringSubmatch(filepath.Base(a[1]))
	if m == nil {
		return fmt.Errorf("the file name must be nas-X.Y.Z-amd64.tar.gz")
	}
	in, err := os.Open(a[1])
	if err != nil {
		return err
	}
	defer in.Close()
	h := sha256.New()
	if _, err := io.Copy(h, in); err != nil {
		return err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(magic+m[1]+"\n"+sum+"\n"))
	head, err := json.Marshal(map[string]string{"version": m[1], "sha256": sum, "sig": base64.StdEncoding.EncodeToString(sig)})
	if err != nil {
		return err
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return err
	}
	out, err := os.Create(a[2])
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "%s%s\n", magic, head); err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
