// nas-agent backs this computer up to a Wolfnet NAS.
//
//	nas-agent install CODE   sets it up as a service (the NAS shows the code)
//	nas-agent status         says how it is going
//	nas-agent backup         asks the NAS for a backup now
//	nas-agent uninstall      removes it; the backups on the NAS stay
//	nas-agent run            what the service runs
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"nasos/internal/link"
)

var version = "0.7.3"

const usage = "usage: nas-agent install CODE | status | backup | uninstall"

func main() {
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "", "setup", "remove":
		if window(cmd) {
			return
		}
		err = errors.New(usage)
	case "install":
		if len(os.Args) != 3 {
			err = fmt.Errorf("usage: nas-agent install CODE")
		} else {
			err = install(os.Args[2])
		}
	case "run":
		err = service()
	case "probe":
		err = probe()
	case "status":
		err = status()
	case "backup":
		err = askNow()
	case "uninstall":
		err = uninstall()
	case "version":
		fmt.Println(version)
	default:
		err = errors.New(usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nas-agent:", err)
		if t := trouble(err); t != "" {
			fmt.Fprintln(os.Stderr, t)
		}
		os.Exit(1)
	}
}

// memory is what the agent has to know after a restart.
type memory struct {
	Last *link.Run `json:"last"` // a backup is made once, whatever its end
	Ask  bool      `json:"ask"`
}

func codeFile() string   { return filepath.Join(confDir, "code") }
func memoryFile() string { return filepath.Join(stateDir, "state.json") }
func askFile() string    { return filepath.Join(stateDir, "ask") }

func readCode() (link.Code, error) {
	b, err := os.ReadFile(codeFile())
	if err != nil {
		return link.Code{}, fmt.Errorf("not installed: %w", err)
	}
	return link.Parse(string(b))
}

func readMemory() (m memory) {
	if b, err := os.ReadFile(memoryFile()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (m memory) save() error {
	b, _ := json.Marshal(m)
	return put(memoryFile(), b, 0o600)
}

// put writes a file whole or not at all.
func put(f string, b []byte, mode os.FileMode) error {
	t := f + ".new"
	os.Remove(t)
	o, err := os.OpenFile(t, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = o.Write(b)
	if err == nil {
		err = o.Sync()
	}
	if e := o.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(t, f)
	}
	return err
}

func install(code string) error {
	c, err := link.Parse(code)
	if err != nil {
		return err
	}
	for _, d := range []string{confDir, stateDir} {
		if err := privateDir(d); err != nil {
			return err
		}
	}
	// Say so now if the NAS can't be reached, not in a log nobody reads.
	n := &nas{code: c}
	if _, err := n.call(link.Report{Version: version, OS: goos, Arch: goarch, Name: hostname(), IP: n.myIP()}); err != nil {
		if trouble(err) != "" {
			return err
		}
		return fmt.Errorf("the NAS does not answer: %w", err)
	}
	if err := put(codeFile(), []byte(c.String()+"\n"), 0o600); err != nil {
		return err
	}
	os.Remove(memoryFile()) // of an earlier code
	if err := installService(); err != nil {
		return err
	}
	fmt.Println("OK. This computer is now connected to the NAS.")
	return nil
}

func probe() error {
	c, err := readCode()
	if err != nil {
		return err
	}
	_, err = (&nas{code: c}).ping()
	return err
}

func status() error {
	c, err := readCode()
	if err != nil {
		return err
	}
	n := &nas{code: c}
	a, err := n.ping()
	if t := trouble(err); t != "" {
		fmt.Println("NAS: refused:", err)
		fmt.Println(t)
	} else if err != nil {
		fmt.Println("NAS: no answer:", err)
	} else {
		fmt.Println("NAS: connected,", a)
	}
	if l := readMemory().Last; l != nil {
		fmt.Println("Last backup:", l.State, l.Message)
	} else {
		fmt.Println("Last backup: none")
	}
	return nil
}

// askNow leaves a note for the service, which runs with more rights.
func askNow() error {
	c, err := readCode()
	if err != nil {
		return err
	}
	if err := put(askFile(), nil, 0o600); err != nil {
		return err
	}
	// A NAS that is off gets it later, but with a bad key nothing would happen.
	if _, err := (&nas{code: c}).ping(); badKey(err) {
		os.Remove(askFile())
		return err
	}
	fmt.Println("The backup starts within a minute.")
	return nil
}
