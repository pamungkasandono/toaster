package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "usage: send-telemetry <serve|emit> [flags]")
	os.Exit(2)
}
