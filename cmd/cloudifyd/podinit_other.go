//go:build !linux

package main

import (
	"fmt"
	"os"
)

func podInit([]string) { fmt.Fprintln(os.Stderr, "pod-init is Linux-only"); os.Exit(1) }
