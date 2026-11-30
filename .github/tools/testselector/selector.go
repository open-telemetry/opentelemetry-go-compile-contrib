// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

const appPathSplitLimit = 2

// Options controls test selection for a set of changed files.
type Options struct {
	ForceAll     bool
	ChangedFiles []string
}

// Result holds the selected test filters and full-run flags for integration,
// E2E, and latestlibbuild CI workflows.
type Result struct {
	RunAll               bool
	IntegrationRunAll    bool
	IntegrationRun       string
	E2ERunAll            bool
	E2ERun               string
	LatestLibBuildRunAll bool
	LatestLibBuildRun    string
	MatchedApps          []string
	Reasons              []string
}

// Selector computes affected suites and test regex filters from a repo root.
type Selector struct {
	Graph          *Graph
	IntegrationMap *SuiteMapping
	E2EMap         *SuiteMapping
}

// NewSelector loads the instrumentation/app dependency graph and AST test mappings.
func NewSelector(root string) (*Selector, error) {
	graph, err := LoadGraph(root)
	if err != nil {
		return nil, err
	}
	knownApps := make(map[string]struct{}, len(graph.Apps))
	for app := range graph.Apps {
		knownApps[app] = struct{}{}
	}

	integrationMap, err := ScanSuiteTests(filepath.Join(root, "test", "integration"), knownApps)
	if err != nil {
		return nil, fmt.Errorf("scan integration tests: %w", err)
	}
	e2eMap, err := ScanSuiteTests(filepath.Join(root, "test", "e2e"), knownApps)
	if err != nil {
		return nil, fmt.Errorf("scan e2e tests: %w", err)
	}

	return &Selector{
		Graph:          graph,
		IntegrationMap: integrationMap,
		E2EMap:         e2eMap,
	}, nil
}

// Select evaluates opts.ChangedFiles against the dependency graph and suite AST maps.
func (s *Selector) Select(opts Options) Result {
	state := &selectionState{
		appSet:    make(map[string]struct{}),
		reasonSet: make(map[string]struct{}),
	}

	if opts.ForceAll {
		state.result.RunAll = true
		state.reasonSet["forced full run (push or release PR)"] = struct{}{}
	}

	for _, raw := range opts.ChangedFiles {
		s.classifyChangedPath(raw, state)
	}

	return s.finalizeSelection(state)
}

type selectionState struct {
	result    Result
	appSet    map[string]struct{}
	reasonSet map[string]struct{}
}

func (s *Selector) classifyChangedPath(raw string, st *selectionState) {
	p := normalizeRelPath(raw)
	if p == "" || shouldIgnorePath(p) {
		return
	}
	if isGlobalRunAllPath(p) {
		st.result.RunAll = true
		st.reasonSet["global core change: "+p] = struct{}{}
		return
	}

	switch {
	case p == ".github/workflows/test-integration.yaml" || strings.HasPrefix(p, "test/integration/"):
		st.result.IntegrationRunAll = true
		st.reasonSet["integration suite change: "+p] = struct{}{}
	case p == ".github/workflows/test-e2e.yaml" || strings.HasPrefix(p, "test/e2e/"):
		st.result.E2ERunAll = true
		st.reasonSet["e2e suite change: "+p] = struct{}{}
	case p == ".github/workflows/test-latestlibbuild.yaml" || strings.HasPrefix(p, "test/latestlibbuild/"):
		st.result.LatestLibBuildRunAll = true
		st.reasonSet["latestlibbuild suite change: "+p] = struct{}{}
	case strings.HasPrefix(p, "test/apps/"):
		s.recordAppChange(p, st)
	case strings.HasPrefix(p, "instrumentation/"):
		s.recordInstrumentationChange(p, st)
	case strings.HasPrefix(p, "test/versionmatrix/") || strings.HasPrefix(p, "test/latestlibrun/"):
		return
	case strings.HasPrefix(p, "test/"):
		st.result.RunAll = true
		st.reasonSet["shared test directory change: "+p] = struct{}{}
	}
}

func (s *Selector) recordAppChange(p string, st *selectionState) {
	appName, ok := extractAppName(p)
	if !ok {
		st.result.RunAll = true
		st.reasonSet["shared test/apps change: "+p] = struct{}{}
		return
	}
	if _, exists := s.Graph.Apps[appName]; !exists {
		st.result.RunAll = true
		st.reasonSet["removed or unknown test app: "+appName] = struct{}{}
		return
	}
	st.appSet[appName] = struct{}{}
	st.reasonSet["test app change: "+appName] = struct{}{}
}

func (s *Selector) recordInstrumentationChange(p string, st *selectionState) {
	modPath, ok := s.Graph.ResolveInstModule(p)
	if !ok {
		st.result.RunAll = true
		st.reasonSet["unowned or removed instrumentation path: "+p] = struct{}{}
		return
	}
	deps := s.Graph.AppDepsByMod[modPath]
	for _, app := range deps {
		st.appSet[app] = struct{}{}
	}
	st.reasonSet[fmt.Sprintf("instrumentation module %s -> apps %v", modPath, deps)] = struct{}{}
}

func (s *Selector) finalizeSelection(st *selectionState) Result {
	res := st.result
	res.MatchedApps = mapKeysSorted(st.appSet)
	res.Reasons = mapKeysSorted(st.reasonSet)

	if res.RunAll {
		res.IntegrationRunAll = true
		res.E2ERunAll = true
		res.LatestLibBuildRunAll = true
	}

	res.IntegrationRun = selectSuiteRun(res.IntegrationRunAll, res.MatchedApps, s.IntegrationMap)
	res.E2ERun = selectSuiteRun(res.E2ERunAll, res.MatchedApps, s.E2EMap)
	if res.LatestLibBuildRunAll {
		res.LatestLibBuildRun = "."
	} else if len(res.MatchedApps) > 0 {
		res.LatestLibBuildRun = FormatSubtestRunRegex("TestLatestLibBuild", res.MatchedApps)
	}
	return res
}

func selectSuiteRun(runAll bool, matchedApps []string, suite *SuiteMapping) string {
	if runAll {
		return "."
	}
	var tests []string
	for _, app := range matchedApps {
		tests = append(tests, suite.AppToTests[app]...)
	}
	return FormatTestRunRegex(tests)
}

func normalizeRelPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	return strings.TrimPrefix(p, "./")
}

func shouldIgnorePath(p string) bool {
	if strings.HasSuffix(strings.ToLower(p), ".md") || strings.HasPrefix(p, "docs/") {
		return true
	}
	switch p {
	case "LICENSE", ".gitignore", ".editorconfig", "doc.go":
		return true
	}
	return false
}

func isGlobalRunAllPath(p string) bool {
	switch p {
	case "go.mod", "go.sum", "test/go.mod", "test/go.sum", "Makefile", "versions.yaml":
		return true
	}
	globalPrefixes := []string{
		"pkg/",
		"test/testutil/",
		"test/shared/",
		".tools/",
		".github/tools/testselector/",
	}
	for _, prefix := range globalPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func extractAppName(p string) (string, bool) {
	rest := strings.TrimPrefix(p, "test/apps/")
	if rest == "" || rest == p {
		return "", false
	}
	parts := strings.SplitN(rest, "/", appPathSplitLimit)
	if len(parts) < appPathSplitLimit || parts[0] == "" {
		return "", false
	}
	return parts[0], true
}
