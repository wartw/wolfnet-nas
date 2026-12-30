package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Windows keeps a shadow copy until somebody deletes it, also when the service
// was killed or the computer lost power. So each one is written down, and the
// next start or the removal of the program deletes it. Nobody else's are touched.

var shadowMu sync.Mutex

func shadowFile() string { return filepath.Join(stateDir, "shadows") }

var reShadow = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)

// The caller holds the lock.
func readShadows() []string {
	b, _ := os.ReadFile(shadowFile())
	return slices.DeleteFunc(strings.Fields(string(b)), func(s string) bool { return !reShadow.MatchString(s) })
}

func writeShadows(l []string) {
	if len(l) == 0 {
		os.Remove(shadowFile())
		return
	}
	put(shadowFile(), []byte(strings.Join(l, "\n")+"\n"), 0o600)
}

func noteShadow(id string) {
	shadowMu.Lock()
	defer shadowMu.Unlock()
	writeShadows(append(readShadows(), id))
}

// dropShadow deletes one. One that is gone already is fine.
func dropShadow(id string, limit time.Duration) error {
	if !reShadow.MatchString(id) {
		return nil
	}
	ctx, stop := context.WithTimeout(context.Background(), limit)
	defer stop()
	if _, err := power(ctx, `Get-CimInstance Win32_ShadowCopy | Where-Object ID -eq '`+id+`' | Remove-CimInstance`); err != nil {
		return err
	}
	shadowMu.Lock()
	defer shadowMu.Unlock()
	writeShadows(slices.DeleteFunc(readShadows(), func(s string) bool { return s == id }))
	return nil
}

// dropShadows deletes what a backup that was cut off left behind.
func dropShadows(limit time.Duration) error {
	shadowMu.Lock()
	l := readShadows()
	shadowMu.Unlock()
	for _, id := range l {
		if err := dropShadow(id, limit); err != nil {
			return err
		}
	}
	return nil
}
