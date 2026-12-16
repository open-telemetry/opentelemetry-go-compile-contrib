// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// SuiteMapping holds the mapping from test app names to top-level Go test names
// discovered in a test suite package (e.g. test/integration or test/e2e).
type SuiteMapping struct {
	AppToTests map[string][]string
	AllTests   []string
}

type astNodeInfo struct {
	apps    map[string]struct{}
	calls   []string
	varRefs []string
}

type suiteAST struct {
	funcs     map[string]*astNodeInfo
	pkgVars   map[string]*astNodeInfo
	testNames []string
}

// ScanSuiteTests parses all .go files in suiteDir and maps each app name in
// knownApps to the sorted list of Test* functions that reference it directly
// or transitively through package-level helpers, constants, or variables.
func ScanSuiteTests(suiteDir string, knownApps map[string]struct{}) (*SuiteMapping, error) {
	parsed, err := collectSuiteAST(suiteDir, knownApps)
	if err != nil {
		return nil, err
	}

	parsed.testNames = mergeUniqueStrings(nil, parsed.testNames)
	appSets := make(map[string]map[string]struct{})

	for _, testName := range parsed.testNames {
		for app := range parsed.resolveTestApps(testName) {
			if appSets[app] == nil {
				appSets[app] = make(map[string]struct{})
			}
			appSets[app][testName] = struct{}{}
		}
	}

	appToTests := make(map[string][]string, len(appSets))
	for app, tSet := range appSets {
		appToTests[app] = mapKeysSorted(tSet)
	}

	return &SuiteMapping{
		AppToTests: appToTests,
		AllTests:   parsed.testNames,
	}, nil
}

func collectSuiteAST(suiteDir string, knownApps map[string]struct{}) (*suiteAST, error) {
	entries, err := os.ReadDir(suiteDir)
	if err != nil {
		return nil, fmt.Errorf("read suite dir %s: %w", suiteDir, err)
	}

	out := &suiteAST{
		funcs:   make(map[string]*astNodeInfo),
		pkgVars: make(map[string]*astNodeInfo),
	}
	fset := token.NewFileSet()

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		filePath := filepath.Join(suiteDir, entry.Name())
		fileAST, parseErr := parser.ParseFile(fset, filePath, nil, 0)
		if parseErr != nil {
			return nil, fmt.Errorf("parse %s: %w", filePath, parseErr)
		}
		out.indexFileDecls(fileAST, knownApps)
	}
	return out, nil
}

func (s *suiteAST) indexFileDecls(fileAST *ast.File, knownApps map[string]struct{}) {
	for _, decl := range fileAST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			s.indexFuncDecl(d, knownApps)
		case *ast.GenDecl:
			s.indexGenDecl(d, knownApps)
		}
	}
}

func (s *suiteAST) indexFuncDecl(d *ast.FuncDecl, knownApps map[string]struct{}) {
	if d.Recv != nil || d.Body == nil || d.Name == nil {
		return
	}
	name := d.Name.Name
	s.funcs[name] = collectNodeInfo(d.Body, knownApps)
	if isGoTestFunc(name) {
		s.testNames = append(s.testNames, name)
	}
}

func (s *suiteAST) indexGenDecl(d *ast.GenDecl, knownApps map[string]struct{}) {
	if d.Tok != token.CONST && d.Tok != token.VAR {
		return
	}
	for _, spec := range d.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		s.indexValueSpec(vs, knownApps)
	}
}

func (s *suiteAST) indexValueSpec(vs *ast.ValueSpec, knownApps map[string]struct{}) {
	for idx, ident := range vs.Names {
		if ident == nil || ident.Name == "_" {
			continue
		}
		var expr ast.Node
		switch {
		case idx < len(vs.Values):
			expr = vs.Values[idx]
		case len(vs.Values) == 1:
			expr = vs.Values[0]
		}
		s.pkgVars[ident.Name] = collectNodeInfo(expr, knownApps)
	}
}

func (s *suiteAST) resolveTestApps(testName string) map[string]struct{} {
	resolver := &suiteResolver{
		ast:          s,
		visitedFuncs: make(map[string]bool),
		visitedVars:  make(map[string]bool),
		matchedApps:  make(map[string]struct{}),
	}
	resolver.visitFunc(testName)
	return resolver.matchedApps
}

type suiteResolver struct {
	ast          *suiteAST
	visitedFuncs map[string]bool
	visitedVars  map[string]bool
	matchedApps  map[string]struct{}
}

func (r *suiteResolver) visitFunc(fnName string) {
	if r.visitedFuncs[fnName] {
		return
	}
	r.visitedFuncs[fnName] = true
	info, ok := r.ast.funcs[fnName]
	if !ok {
		return
	}
	r.recordApps(info)
	for _, callee := range info.calls {
		r.visitFunc(callee)
	}
	r.visitRefs(info.varRefs, fnName)
}

func (r *suiteResolver) visitVar(varName string) {
	if r.visitedVars[varName] {
		return
	}
	r.visitedVars[varName] = true
	info, ok := r.ast.pkgVars[varName]
	if !ok {
		return
	}
	r.recordApps(info)
	for _, callee := range info.calls {
		r.visitFunc(callee)
	}
	r.visitRefs(info.varRefs, "")
}

func (r *suiteResolver) recordApps(info *astNodeInfo) {
	for app := range info.apps {
		r.matchedApps[app] = struct{}{}
	}
}

func (r *suiteResolver) visitRefs(refs []string, selfFunc string) {
	for _, ref := range refs {
		if _, isVar := r.ast.pkgVars[ref]; isVar {
			r.visitVar(ref)
		}
		if ref != selfFunc {
			if _, isFunc := r.ast.funcs[ref]; isFunc {
				r.visitFunc(ref)
			}
		}
	}
}

func collectNodeInfo(node ast.Node, knownApps map[string]struct{}) *astNodeInfo {
	info := &astNodeInfo{apps: make(map[string]struct{})}
	if node == nil {
		return info
	}
	callSet := make(map[string]struct{})
	refSet := make(map[string]struct{})

	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if val, err := strconv.Unquote(x.Value); err == nil {
					if _, ok := knownApps[val]; ok {
						info.apps[val] = struct{}{}
					}
				}
			}
		case *ast.CallExpr:
			if ident, ok := x.Fun.(*ast.Ident); ok {
				callSet[ident.Name] = struct{}{}
			}
		case *ast.Ident:
			refSet[x.Name] = struct{}{}
		}
		return true
	})

	info.calls = mapKeysSorted(callSet)
	info.varRefs = mapKeysSorted(refSet)
	return info
}

func isGoTestFunc(name string) bool {
	if !strings.HasPrefix(name, "Test") {
		return false
	}
	if len(name) == len("Test") {
		return true
	}
	next := name[len("Test")]
	return next < 'a' || next > 'z'
}

// FormatTestRunRegex formats a slice of test names as an anchored Go -run/-list
// regular expression `^(TestA|TestB)$`, or `""` when empty.
func FormatTestRunRegex(tests []string) string {
	uniq := mergeUniqueStrings(nil, tests)
	if len(uniq) == 0 {
		return ""
	}
	return "^(" + joinEscapedRegex(uniq) + ")$"
}

// FormatSubtestRunRegex formats a parent/subtest Go -run regular expression
// `^TestParent$/^(sub1|sub2)$`, or `""` when subtests is empty.
func FormatSubtestRunRegex(parent string, subtests []string) string {
	uniq := mergeUniqueStrings(nil, subtests)
	if len(uniq) == 0 {
		return ""
	}
	return "^" + regexp.QuoteMeta(parent) + "$/^(" + joinEscapedRegex(uniq) + ")$"
}

func joinEscapedRegex(items []string) string {
	escaped := make([]string, len(items))
	for i, name := range items {
		escaped[i] = regexp.QuoteMeta(name)
	}
	sort.Strings(escaped)
	return strings.Join(escaped, "|")
}
