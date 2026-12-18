// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package workflows_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Workflows that must run on merge_group. The main ruleset requires the Done
// checks, and its code-scanning rule covers CodeQL and zizmor. Check
// Consistency is included because it will be added to that ruleset.
// LatestLibBuild is included so the selective filter from #127 is exercised
// on the queue.
var mergeGroupWorkflows = []string{
	"check-consistency.yaml",
	"check-license-headers.yaml",
	"codeql.yml",
	"lint-golang.yaml",
	"test-e2e.yaml",
	"test-integration.yaml",
	"test-latestlibbuild.yaml",
	"test-unit.yaml",
	"zizmor.yml",
}

func TestMergeGroupTrigger(t *testing.T) {
	for _, name := range mergeGroupWorkflows {
		t.Run(name, func(t *testing.T) {
			body := readWorkflow(t, name)
			if !strings.Contains(body, "\n  merge_group:\n") {
				t.Fatalf("%s does not trigger on merge_group", name)
			}
		})
	}
}

func TestMergeGroupSelectiveDiff(t *testing.T) {
	for _, name := range []string{
		"test-e2e.yaml",
		"test-integration.yaml",
		"test-latestlibbuild.yaml",
	} {
		t.Run(name, func(t *testing.T) {
			body := readWorkflow(t, name)
			for _, want := range []string{
				"github.event.merge_group.base_sha",
				"github.event.merge_group.head_sha",
				`-head "$HEAD_SHA"`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("%s missing %q", name, want)
				}
			}
		})
	}

	lint := readWorkflow(t, "lint-golang.yaml")
	if !strings.Contains(lint, "github.event.merge_group.base_sha") {
		t.Fatal("lint-golang.yaml does not lint new issues from merge_group.base_sha")
	}

	// A numeric 0 is falsy in Actions expressions, so `&& 0 || 1` always yields 1.
	const quotedDepth = "github.event_name == 'merge_group' && '0' || '1'"
	for _, name := range []string{
		"check-consistency.yaml",
		"check-license-headers.yaml",
		"lint-golang.yaml",
		"test-unit.yaml",
	} {
		if !strings.Contains(readWorkflow(t, name), quotedDepth) {
			t.Errorf("%s fetch-depth does not quote 0 and 1", name)
		}
	}
}

func readWorkflow(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "workflows", name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(data)
}
