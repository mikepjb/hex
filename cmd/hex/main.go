package main

import (
	"context"
	"fmt"
	"os"

	"hex/internal/verify"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Println("hex: TUI entrypoint stub (Step 5)")
		return 0
	}
	switch args[0] {
	case "serve":
		fmt.Println("hex serve: daemon server stub (Step 4)")
		return 0
	case "__verify":
		return runVerify()
	default:
		fmt.Fprintf(os.Stderr, "hex: unknown command %q\n", args[0])
		return 2
	}
}

func runVerify() int {
	work_dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex verify: %v\n", err)
		return 1
	}
	report, err := verify.Verify(context.Background(), verify.DefaultOptions(work_dir))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex verify: %v\n", err)
		return 1
	}
	for _, diagnostic := range report.Diagnostics {
		fmt.Println(diagnostic.Format())
	}
	if report.HasErrors() {
		return 1
	}
	return 0
}
