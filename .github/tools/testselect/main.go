// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// This tool reads the files changed by a pull request or push and prints the
// -run filters for the integration, E2E and latestlibbuild suites, so CI only
// runs the tests whose apps use the changed instrumentation modules.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		logger.Error("testselect failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	var root, eventName, headRef string
	flags := flag.NewFlagSet("testselect", flag.ContinueOnError)
	flags.StringVar(&root, "root", ".", "Path to the repository root")
	flags.StringVar(&eventName, "event-name", "", "GitHub event name; events other than pull_request run everything")
	flags.StringVar(&headRef, "head-ref", "", "Pull request head branch; release PRs run everything")
	if err := flags.Parse(args); err != nil {
		return err
	}

	sel := fullSelection()
	if !isFullRun(eventName, headRef) {
		changed, err := readLines(stdin)
		if err != nil {
			return fmt.Errorf("reading changed files: %w", err)
		}
		if sel, err = selectTests(root, changed); err != nil {
			return err
		}
	}

	_, err := fmt.Fprintf(stdout,
		"run_all=%t\nintegration_test_run=%s\ne2e_test_run=%s\nlatestlibbuild_test_run=%s\n",
		sel.RunAll, sel.Integration, sel.E2E, sel.LatestLibBuild)
	return err
}

// isFullRun reports whether every test must run: on pushes, and on release
// PRs (release/* branches, excluding *.x).
func isFullRun(eventName, headRef string) bool {
	if eventName != "" && eventName != "pull_request" {
		return true
	}
	return strings.HasPrefix(headRef, "release/") && !strings.HasSuffix(headRef, ".x")
}

func readLines(r io.Reader) ([]string, error) {
	var lines []string
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	return lines, scanner.Err()
}
