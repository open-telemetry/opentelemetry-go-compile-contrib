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
// checks, and its code-scanning rule covers CodeQL and zizmor. LatestLibBuild
// is included so the selective filter from #127 is exercised on the queue.
var mergeGroupWorkflows = []string{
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
}

func readWorkflow(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "workflows", name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(data)
}
