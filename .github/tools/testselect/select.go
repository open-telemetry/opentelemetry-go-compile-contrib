// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	runEverything = "."
	appsDir       = "test/apps"
	latestLibTest = "TestLatestLibBuild"
)

// Selection holds a -run filter per suite. An empty filter means no test runs.
type Selection struct {
	RunAll         bool
	Integration    string
	E2E            string
	LatestLibBuild string
}

// suite collects the tests to run for one test directory.
type suite struct {
	dir   string
	all   bool
	tests map[string]bool
}

func newSuite(dir string) *suite {
	return &suite{dir: dir, tests: map[string]bool{}}
}

func fullSelection() Selection {
	return Selection{RunAll: true, Integration: runEverything, E2E: runEverything, LatestLibBuild: runEverything}
}

func selectTests(root string, changed []string) (Selection, error) {
	if slices.ContainsFunc(changed, isShared) {
		return fullSelection(), nil
	}

	appDeps, err := loadAppDeps(root)
	if err != nil {
		return Selection{}, err
	}

	integration, e2e := newSuite("test/integration"), newSuite("test/e2e")
	latestLibAll := false
	apps := map[string]bool{}

	for _, file := range changed {
		switch {
		case strings.HasPrefix(file, appsDir+"/"):
			app, _, _ := strings.Cut(strings.TrimPrefix(file, appsDir+"/"), "/")
			apps[app] = true
		case strings.HasPrefix(file, "instrumentation/"):
			module := moduleDir(root, file)
			for app, deps := range appDeps {
				if deps[module] {
					apps[app] = true
				}
			}
		case strings.HasPrefix(file, "test/latestlibbuild/"):
			latestLibAll = true
		default:
			for _, s := range []*suite{integration, e2e} {
				if strings.HasPrefix(file, s.dir+"/") {
					if addErr := s.addChangedFile(root, file); addErr != nil {
						return Selection{}, addErr
					}
				}
			}
		}
	}

	for _, s := range []*suite{integration, e2e} {
		if addErr := s.addApps(root, apps); addErr != nil {
			return Selection{}, addErr
		}
	}

	sel := Selection{Integration: integration.filter(), E2E: e2e.filter()}
	switch {
	case latestLibAll:
		sel.LatestLibBuild = runEverything
	case len(apps) > 0:
		sel.LatestLibBuild = "^" + latestLibTest + "$/" + anchored(apps)
	}
	return sel, nil
}

// isShared reports whether a change to file can affect every test.
func isShared(file string) bool {
	sharedFiles := []string{
		"go.mod", "go.sum", "test/go.mod", "test/go.sum", "Makefile",
		".github/workflows/test-integration.yaml",
		".github/workflows/test-e2e.yaml",
		".github/workflows/test-latestlibbuild.yaml",
	}
	sharedPrefixes := []string{"pkg/", "test/testutil/", "test/shared/", ".tools/", ".github/tools/testselect/"}
	return slices.Contains(sharedFiles, file) ||
		slices.ContainsFunc(sharedPrefixes, func(p string) bool { return strings.HasPrefix(file, p) })
}

// moduleDir returns the nearest directory of file that holds a go.mod. A
// deleted module falls back to the parent directory of the file.
func moduleDir(root, file string) string {
	for dir := path.Dir(file); dir != "instrumentation" && dir != "."; dir = path.Dir(dir) {
		if _, err := os.Stat(filepath.Join(root, dir, "go.mod")); err == nil {
			return dir
		}
	}
	return path.Dir(file)
}

// loadAppDeps maps each app under test/apps to the local modules it replaces.
// An app must replace every local module it builds against, including the
// indirect ones, so the replace directives give its full local dependency set.
func loadAppDeps(root string) (map[string]map[string]bool, error) {
	entries, err := os.ReadDir(filepath.Join(root, appsDir))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", appsDir, err)
	}
	appDeps := map[string]map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(root, appsDir, e.Name(), "go.mod"))
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return nil, fmt.Errorf("reading go.mod of %s: %w", e.Name(), readErr)
		}
		appDeps[e.Name()] = localReplaces(path.Join(appsDir, e.Name()), string(data))
	}
	return appDeps, nil
}

// localReplaces returns the repository-relative targets of the replace
// directives in a go.mod that point to a local path.
func localReplaces(appDir, goMod string) map[string]bool {
	deps := map[string]bool{}
	for line := range strings.SplitSeq(goMod, "\n") {
		_, target, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		fields := strings.Fields(target)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], ".") {
			continue
		}
		deps[path.Join(appDir, fields[0])] = true
	}
	return deps
}

// addChangedFile selects the tests that a changed test file declares. Any
// other change under the suite, such as a helper, a fixture, a testdata file or
// a deleted file, selects the full suite.
func (s *suite) addChangedFile(root, file string) error {
	if path.Dir(file) != s.dir || !strings.HasSuffix(file, "_test.go") {
		s.all = true
		return nil
	}
	tf, err := parseTestFile(filepath.Join(root, file))
	if errors.Is(err, os.ErrNotExist) {
		s.all = true
		return nil
	}
	if err != nil {
		return err
	}
	if len(tf.tests) == 0 {
		s.all = true
	}
	for name := range tf.tests {
		s.tests[name] = true
	}
	return nil
}

// addApps selects each test that names one of apps. When a file names one of
// apps outside its tests, for example in a package-level table, every test in
// that file is selected.
func (s *suite) addApps(root string, apps map[string]bool) error {
	if s.all || len(apps) == 0 {
		return nil
	}
	files, err := filepath.Glob(filepath.Join(root, s.dir, "*_test.go"))
	if err != nil {
		return err
	}
	namesApp := func(l string) bool { return apps[l] }
	for _, file := range files {
		tf, parseErr := parseTestFile(file)
		if parseErr != nil {
			return parseErr
		}
		fileMatch := slices.ContainsFunc(tf.outside, namesApp)
		for name, literals := range tf.tests {
			if fileMatch || slices.ContainsFunc(literals, namesApp) {
				s.tests[name] = true
			}
		}
	}
	return nil
}

func (s *suite) filter() string {
	if s.all {
		return runEverything
	}
	if len(s.tests) == 0 {
		return ""
	}
	return anchored(s.tests)
}

// testFile holds the string literals of each top-level Test function and the
// string literals outside of them.
type testFile struct {
	tests   map[string][]string
	outside []string
}

func parseTestFile(file string) (testFile, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return testFile{}, err
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		return testFile{}, fmt.Errorf("parsing %s: %w", file, err)
	}
	tf := testFile{tests: map[string][]string{}}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
			tf.tests[fn.Name.Name] = stringLiterals(fn)
			continue
		}
		tf.outside = append(tf.outside, stringLiterals(decl)...)
	}
	return tf, nil
}

func stringLiterals(node ast.Node) []string {
	var literals []string
	ast.Inspect(node, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if v, err := strconv.Unquote(lit.Value); err == nil {
				literals = append(literals, v)
			}
		}
		return true
	})
	return literals
}

// anchored builds a -run pattern that matches exactly the given names.
func anchored(names map[string]bool) string {
	quoted := make([]string, 0, len(names))
	for name := range names {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	slices.Sort(quoted)
	return "^(" + strings.Join(quoted, "|") + ")$"
}
