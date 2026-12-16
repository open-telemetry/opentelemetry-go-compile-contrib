// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const exitUsage = 2

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("testselector", flag.ContinueOnError)
	fs.SetOutput(stderr)

	root := fs.String("root", ".", "Repository root directory")
	base := fs.String("base", "", "Base commit or ref for git diff")
	head := fs.String("head", "HEAD", "Head commit or ref for git diff")
	filesFlag := fs.String("files", "", "Comma- or newline-separated changed files (overrides git diff)")
	forceAll := fs.Bool("force-all", false, "Force run_all=true for all suites")
	githubOutput := fs.String("github-output", "", "Path to GITHUB_OUTPUT file")

	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	sel, err := NewSelector(*root)
	if err != nil {
		logf(stderr, "testselector error: %v\n", err)
		return 1
	}

	changed, useForceAll, code := resolveChangedFiles(cliFlags{
		root:     *root,
		base:     *base,
		head:     *head,
		files:    *filesFlag,
		forceAll: *forceAll,
	}, stderr)
	if code != 0 {
		return code
	}

	res := sel.Select(Options{
		ForceAll:     useForceAll,
		ChangedFiles: changed,
	})

	outText := formatOutputs(res)
	if *githubOutput != "" {
		if err = writeGitHubOutput(*githubOutput, outText); err != nil {
			logf(stderr, "%v\n", err)
			return 1
		}
	}

	logf(stdout, "%s", outText)
	printSelectionReasons(stderr, res.Reasons)
	return 0
}

type cliFlags struct {
	root     string
	base     string
	head     string
	files    string
	forceAll bool
}

func resolveChangedFiles(cfg cliFlags, stderr io.Writer) ([]string, bool, int) {
	if cfg.forceAll {
		return nil, true, 0
	}
	switch {
	case cfg.files != "":
		return splitFileList(cfg.files), false, 0
	case cfg.base != "":
		changed, err := gitChangedFiles(context.Background(), cfg.root, cfg.base, cfg.head)
		if err != nil {
			logf(stderr, "testselector git diff failed (%v); falling back to run_all=true\n", err)
			return nil, true, 0
		}
		return changed, false, 0
	default:
		logf(stderr, "testselector error: specify -force-all, -base, or -files\n")
		return nil, false, exitUsage
	}
}

func writeGitHubOutput(path, content string) error {
	f, openErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if openErr != nil {
		return fmt.Errorf("open github-output %s: %w", path, openErr)
	}
	_, writeErr := io.WriteString(f, content)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("write github-output: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close github-output: %w", closeErr)
	}
	return nil
}

func printSelectionReasons(stderr io.Writer, reasons []string) {
	if len(reasons) == 0 {
		logf(stderr, "No relevant test files changed.\n")
		return
	}
	logf(stderr, "Selection reasons:\n")
	for _, r := range reasons {
		logf(stderr, "  - %s\n", r)
	}
}

func logf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func formatOutputs(res Result) string {
	var buf []byte
	appendKV := func(k, v string) {
		buf = fmt.Appendf(buf, "%s=%s\n", k, v)
	}
	appendKV("run_all", strconv.FormatBool(res.RunAll))
	appendKV("integration_run_all", strconv.FormatBool(res.IntegrationRunAll))
	appendKV("integration_run", res.IntegrationRun)
	appendKV("e2e_run_all", strconv.FormatBool(res.E2ERunAll))
	appendKV("e2e_run", res.E2ERun)
	appendKV("latestlibbuild_run_all", strconv.FormatBool(res.LatestLibBuildRunAll))
	appendKV("latestlibbuild_run", res.LatestLibBuildRun)
	appendKV("matched_apps", strings.Join(res.MatchedApps, " "))
	return string(buf)
}

func splitFileList(raw string) []string {
	var files []string
	for part := range strings.FieldsFuncSeq(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	}) {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files
}

func gitChangedFiles(ctx context.Context, root, base, head string) ([]string, error) {
	diffBase := base
	mergeCmd := exec.CommandContext(ctx, "git", "-C", root, "merge-base", base, head)
	if out, err := mergeCmd.Output(); err == nil {
		if mb := strings.TrimSpace(string(out)); mb != "" {
			diffBase = mb
		}
	}

	diffCmd := exec.CommandContext(
		ctx, "git", "-C", root, "-c", "core.quotepath=false",
		"diff", "-z", "--name-only", diffBase, head,
	)
	var stderr bytes.Buffer
	diffCmd.Stderr = &stderr
	out, err := diffCmd.Output()
	if err != nil {
		return nil, fmt.Errorf(
			"git diff %s..%s: %w (%s)", diffBase, head, err, strings.TrimSpace(stderr.String()),
		)
	}

	var files []string
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if s := string(entry); s != "" {
			files = append(files, s)
		}
	}
	return files, nil
}
