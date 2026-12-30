// A stand-in for restic: it takes a backup in and never ends.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

func main() {
	if !slices.Contains(os.Args, "backup") {
		fmt.Println("restic for the test")
		return
	}
	b := make([]byte, 1<<16)
	for {
		if _, err := os.Stdin.Read(b); err == io.EOF {
			time.Sleep(time.Second)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
