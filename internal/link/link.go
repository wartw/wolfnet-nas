// Package link is what the NAS and the agent on a computer say to each other.
//
// The agent always calls, so a computer needs no open port. It knows the NAS
// by the hash of its key, not by a name or an authority.
package link

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// Port is where the NAS takes backups.
const Port = "5510"

// What the NAS adds when it refuses a key that once worked.
const (
	Replaced = "a newer program was made for this computer"
	Deleted  = "this computer was deleted on the NAS"
)

// Code is what a person copies from the NAS to the computer.
type Code struct {
	Addrs []string `json:"a"` // host:port, tried in turn
	Pin   string   `json:"p"` // see Pin
	ID    string   `json:"i"`
	Token string   `json:"t"`
}

func (c Code) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func Parse(s string) (c Code, err error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || json.Unmarshal(b, &c) != nil || len(c.Addrs) == 0 || c.Pin == "" || c.ID == "" || c.Token == "" {
		return Code{}, errors.New("the code is not complete, copy it again from the NAS")
	}
	return c, nil
}

// Pin names a key the way curl --pinnedpubkey does.
func Pin(c *x509.Certificate) string {
	h := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(h[:])
}

// TLS accepts exactly the NAS with this key.
func TLS(pin string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The name and the issuer say nothing here; VerifyConnection checks
		// the key, also when a session is resumed.
		InsecureSkipVerify: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || Pin(s.PeerCertificates[0]) != pin {
				return errors.New("this is not the NAS that made the code")
			}
			return nil
		},
	}
}

// Report is what the agent tells with every call.
type Report struct {
	Version string   `json:"version"`
	OS      string   `json:"os"` // linux, windows
	Arch    string   `json:"arch"`
	Name    string   `json:"name"`         // of the computer
	IP      string   `json:"ip,omitempty"` // of the computer in its own network
	System  string   `json:"system"`
	Boot    string   `json:"boot"` // uefi, bios
	Drives  []Drive  `json:"drives,omitempty"`
	Disks   []Disk   `json:"disks"`
	Notes   []string `json:"notes"` // what a restore of the whole computer can't bring back
	Ask     bool     `json:"ask"`   // somebody at the computer wants a backup now
	Run     *Run     `json:"run"`
	Diag    bool     `json:"diag"` // it can send a Diag
}

type Disk struct {
	Name  string `json:"name"`
	Model string `json:"model"`
	Size  int64  `json:"size"`
}

// Drive is a volume of Windows with a letter, on a disk that can be backed up.
type Drive struct {
	Name   string `json:"name"` // C:
	Label  string `json:"label"`
	FS     string `json:"fs"`
	Size   int64  `json:"size"`
	Free   int64  `json:"free"`
	System bool   `json:"system"`
}

// Run is a backup, under way or over.
type Run struct {
	ID      string  `json:"id"`
	State   string  `json:"state"` // running, done, warning, failed, stopped
	Message string  `json:"message"`
	Part    float64 `json:"part"` // 0 to 1
	Bytes   int64   `json:"bytes"`
	Total   int64   `json:"total"`
	Added   int64   `json:"added"` // new data after removing doubles
}

// Orders is the answer.
type Orders struct {
	Agent    string `json:"agent"`  // hash of the program that the computer should run
	Restic   string `json:"restic"` // same, of restic
	Password string `json:"password"`
	Plan     Plan   `json:"plan"`
	Run      string `json:"run"`            // a backup to make; the agent makes each one once
	Stop     string `json:"stop"`           // a backup to give up
	Wait     int    `json:"wait"`           // seconds until the next call
	Diag     bool   `json:"diag,omitempty"` // somebody at the NAS wants a Diag
}

// Hello is what the agent asks for to test itself. It starts nothing. A NAS
// before 0.7.12 answers with an empty page.
type Hello struct {
	Diag    bool   `json:"diag"` // the NAS takes a Diag
	Name    string `json:"name"` // of the computer on the NAS
	Plan    Plan   `json:"plan"`
	Enabled bool   `json:"enabled"` // the schedule is on
	Agent   string `json:"agent"`   // as in Orders
	Restic  string `json:"restic"`
	Free    int64  `json:"free"` // bytes on the volume of the NAS
	Full    string `json:"full"` // why the NAS takes no backup now, for the person
	Busy    bool   `json:"busy"` // the NAS works on the old versions
	Seen    int    `json:"seen"` // seconds since the last call of the service, -1: never
	Good    bool   `json:"good"` // there is a backup already
}

type Plan struct {
	What    string   `json:"what"` // all: whole computer, paths: only Paths
	Paths   []string `json:"paths"`
	Exclude []string `json:"exclude"`
	Limit   int      `json:"limit"` // KiB/s, 0: none
	// Drives are the drives of Windows that come along with the one of the system.
	Drives []string `json:"drives,omitempty"`
}
