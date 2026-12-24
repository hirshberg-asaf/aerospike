// Command recsvc is the Aerospike recommendation prototype CLI.
package main

import (
	"fmt"
	"os"
)

// gitCommit is injected at build time with -ldflags.
var gitCommit = "unknown"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "check":
		err = runCheck(os.Args[2:])
	case "demo":
		err = runDemo(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	case "inspect":
		err = runInspect(os.Args[2:])
	case "stats":
		err = runStats(os.Args[2:])
	case "load":
		err = runLoad(os.Args[2:])
	case "bench":
		err = runBench(os.Args[2:])
	case "version":
		fmt.Println(gitCommit)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: recsvc {check|demo|load|bench|verify|inspect|stats|version} [flags]")
}
