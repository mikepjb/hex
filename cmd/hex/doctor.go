package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"hex/internal/verify"
)

// runDoctor is the preflight for verification: it probes every check Hex would
// run in this directory and says which have no tool behind them, so the gap is
// the user's to fix instead of a quiet Skipped note in a passing report.
//
// It exits non-zero when anything is missing. That is the whole point of the
// verb — `hex verify` fails open on purpose (a false diagnostic would make the
// model edit working code), so the environment is reported somewhere the model
// is not reading.
func runDoctor(args []string) int {
	fs := flag.NewFlagSet("hex doctor", flag.ContinueOnError)
	work_dir := fs.String("C", "", "directory to probe (default: the current one)")
	as_json := fs.Bool("json", false, "print the probe as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := *work_dir
	if dir == "" {
		// The checks a project pins are read from the config, but the tools are
		// looked up per directory, so the probe has to be pointed at the repo
		// the user is standing in.
		found, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "hex doctor: %v\n", err)
			return 1
		}
		dir = found
	}
	report := verify.Preflight(dir, verify.DefaultOptions(dir).Adapters)
	if *as_json {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "hex doctor: %v\n", err)
			return 1
		}
	} else {
		fmt.Println(report.FormatText())
	}
	if !report.Complete() {
		return 1
	}
	return 0
}
