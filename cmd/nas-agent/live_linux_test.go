package main

import (
	"net"
	"os"
	"os/exec"
	"strings"
)

func listen(a string) (net.Listener, error) { return net.Listen("tcp", a) }
func stopForTest() error                    { return exec.Command("systemctl", "stop", "nas-agent").Run() }
func resticRuns() bool                      { return exec.Command("pgrep", "-f", stateDir+"/restic").Run() == nil }
func traces() []string {
	return []string{program, program + "-old", program + "-new", unitFile, confDir, stateDir}
}
func (l *live) updated() {}
func (l *live) system() {
	l.t.Log("---- a command that anybody can change is not run")
	f := confDir + "/before"
	os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755)
	os.Chmod(f, 0o777)
	l.has(l.do(false, program, "test"), "只能由 root")
	os.Remove(f)
	l.t.Log("---- without the rights")
	o, _ := exec.Command("setpriv", "--reuid=65534", "--clear-groups", program, "test").CombinedOutput()
	if !strings.Contains(string(o), "sudo") {
		l.t.Errorf("%s", o)
	}
}

var breakages = []breakage{
	{"the service does not start with the computer", func() error { return exec.Command("systemctl", "disable", "nas-agent").Run() }, false, "[已修好] 備份服務", false},
	{"the unit is gone", func() error { return os.Remove(unitFile) }, false, "[已修好] 備份服務", false},
	{"the unit is masked", func() error {
		os.Remove(unitFile)
		return exec.Command("systemctl", "mask", "--now", "nas-agent").Run()
	}, false, "[已修好] 備份服務", false},
}
