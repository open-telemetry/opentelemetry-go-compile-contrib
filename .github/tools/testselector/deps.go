// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	repoModulePrefix = "go.opentelemetry.io/otelc-contrib/"
	instrModulePrefx = repoModulePrefix + "instrumentation/"
	goModMinFields   = 2
	kwRequire        = "require"
	kwReplace        = "replace"
)

// ModuleInfo describes a Go module under instrumentation/.
type ModuleInfo struct {
	RelDir   string
	ModPath  string
	Requires []string
}

// AppInfo describes a test application under test/apps/<app>.
type AppInfo struct {
	Name     string
	RelDir   string
	Requires []string
}

// Graph models dependencies from instrumentation modules to test apps.
type Graph struct {
	InstModules  map[string]*ModuleInfo // keyed by module path
	ModByDir     map[string]string      // rel dir -> module path
	Apps         map[string]*AppInfo    // keyed by app name
	AppDepsByMod map[string][]string    // instrumentation modPath -> sorted transitive app names
}

// LoadGraph scans instrumentation/**/go.mod and test/apps/*/ to build the
// transitive instrumentation -> test app dependency graph rooted at root.
func LoadGraph(root string) (*Graph, error) {
	g := &Graph{
		InstModules:  make(map[string]*ModuleInfo),
		ModByDir:     make(map[string]string),
		Apps:         make(map[string]*AppInfo),
		AppDepsByMod: make(map[string][]string),
	}

	if err := scanInstrumentationModules(root, g); err != nil {
		return nil, err
	}

	knownModsDesc := sortedModulePathsDesc(g.InstModules)

	if err := populateModuleGoImports(root, g, knownModsDesc); err != nil {
		return nil, err
	}

	if err := scanTestApps(root, g, knownModsDesc); err != nil {
		return nil, err
	}

	computeTransitiveAppDeps(g, knownModsDesc)
	return g, nil
}

func scanInstrumentationModules(root string, g *Graph) error {
	instrRoot := filepath.Join(root, "instrumentation")
	err := filepath.WalkDir(instrRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "go.mod" {
			return nil
		}
		relDir, relErr := filepath.Rel(root, filepath.Dir(p))
		if relErr != nil {
			return relErr
		}
		relDir = filepath.ToSlash(relDir)
		modPath, deps, parseErr := parseGoMod(p)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", relDir, parseErr)
		}
		if modPath == "" {
			return fmt.Errorf("missing module directive in %s/go.mod", relDir)
		}
		g.InstModules[modPath] = &ModuleInfo{
			RelDir:   relDir,
			ModPath:  modPath,
			Requires: deps,
		}
		g.ModByDir[relDir] = modPath
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan instrumentation modules: %w", err)
	}
	return nil
}

func sortedModulePathsDesc(mods map[string]*ModuleInfo) []string {
	out := make([]string, 0, len(mods))
	for modPath := range mods {
		out = append(out, modPath)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func populateModuleGoImports(root string, g *Graph, knownModsDesc []string) error {
	for _, mod := range g.InstModules {
		impDeps, err := collectGoImports(importScanConfig{
			root:          root,
			absDir:        filepath.Join(root, filepath.FromSlash(mod.RelDir)),
			ownerRelDir:   mod.RelDir,
			childModDirs:  g.ModByDir,
			knownModsDesc: knownModsDesc,
			includeTests:  false,
		})
		if err != nil {
			return fmt.Errorf("scan imports for %s: %w", mod.RelDir, err)
		}
		mod.Requires = mergeUniqueStrings(mod.Requires, impDeps)
	}
	return nil
}

func scanTestApps(root string, g *Graph, knownModsDesc []string) error {
	appsRoot := filepath.Join(root, "test", "apps")
	entries, err := os.ReadDir(appsRoot)
	if err != nil {
		return fmt.Errorf("read test/apps: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		appInfo, appErr := loadTestAppInfo(root, appsRoot, entry.Name(), knownModsDesc)
		if appErr != nil {
			return appErr
		}
		g.Apps[appInfo.Name] = appInfo
	}
	return nil
}

func loadTestAppInfo(root, appsRoot, appName string, knownModsDesc []string) (*AppInfo, error) {
	appRelDir := path.Join("test/apps", appName)
	appAbsDir := filepath.Join(appsRoot, appName)

	var deps []string
	goModPath := filepath.Join(appAbsDir, "go.mod")
	if _, statErr := os.Stat(goModPath); statErr == nil {
		_, modDeps, modErr := parseGoMod(goModPath)
		if modErr != nil {
			return nil, fmt.Errorf("parse %s/go.mod: %w", appRelDir, modErr)
		}
		deps = mergeUniqueStrings(deps, modDeps)
	}

	impDeps, impErr := collectGoImports(importScanConfig{
		root:          root,
		absDir:        appAbsDir,
		ownerRelDir:   appRelDir,
		knownModsDesc: knownModsDesc,
		includeTests:  true,
	})
	if impErr != nil {
		return nil, fmt.Errorf("scan imports for %s: %w", appRelDir, impErr)
	}
	deps = mergeUniqueStrings(deps, impDeps)

	return &AppInfo{
		Name:     appName,
		RelDir:   appRelDir,
		Requires: normalizeInstrDeps(deps, knownModsDesc),
	}, nil
}

func normalizeInstrDeps(deps, knownModsDesc []string) []string {
	normalized := make([]string, 0, len(deps))
	for _, dep := range deps {
		if m := longestModuleMatch(dep, knownModsDesc); m != "" {
			normalized = append(normalized, m)
		} else if strings.HasPrefix(dep, instrModulePrefx) {
			normalized = append(normalized, dep)
		}
	}
	return mergeUniqueStrings(nil, normalized)
}

func computeTransitiveAppDeps(g *Graph, knownModsDesc []string) {
	reverseMods := make(map[string][]string)
	for modPath, mod := range g.InstModules {
		for _, req := range mod.Requires {
			target := longestModuleMatch(req, knownModsDesc)
			if target != "" && target != modPath {
				reverseMods[target] = append(reverseMods[target], modPath)
			}
		}
	}

	directApps := make(map[string][]string)
	for appName, app := range g.Apps {
		for _, req := range app.Requires {
			directApps[req] = append(directApps[req], appName)
		}
	}

	for modPath := range g.InstModules {
		affectedMods := reachableModules(modPath, reverseMods)
		appSet := make(map[string]struct{})
		for _, m := range affectedMods {
			for _, appName := range directApps[m] {
				appSet[appName] = struct{}{}
			}
		}
		g.AppDepsByMod[modPath] = mapKeysSorted(appSet)
	}
}

func reachableModules(start string, reverseEdges map[string][]string) []string {
	visited := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range reverseEdges[cur] {
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
	}
	out := make([]string, 0, len(visited))
	for m := range visited {
		out = append(out, m)
	}
	return out
}

// ResolveInstModule finds the nearest owning module under instrumentation/ for a
// repository-relative path (including deleted files under an existing module dir).
func (g *Graph) ResolveInstModule(relPath string) (string, bool) {
	dir := path.Clean(filepath.ToSlash(relPath))
	if info, ok := g.ModByDir[dir]; ok {
		return info, true
	}
	for {
		dir = path.Dir(dir)
		if dir == "." || dir == "/" || dir == "instrumentation" {
			return "", false
		}
		if modPath, ok := g.ModByDir[dir]; ok {
			return modPath, true
		}
	}
}

type importScanConfig struct {
	root          string
	absDir        string
	ownerRelDir   string
	childModDirs  map[string]string
	knownModsDesc []string
	includeTests  bool
}

func collectGoImports(cfg importScanConfig) ([]string, error) {
	seen := make(map[string]struct{})
	fset := token.NewFileSet()

	err := filepath.WalkDir(cfg.absDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return checkChildModuleSkip(cfg.root, p, cfg.ownerRelDir, cfg.childModDirs)
		}
		if !shouldScanGoFile(d.Name(), cfg.includeTests) {
			return nil
		}
		return collectFileImports(fset, p, cfg.knownModsDesc, seen)
	})
	if err != nil {
		return nil, err
	}
	return mapKeysSorted(seen), nil
}

func checkChildModuleSkip(
	root, dirPath, ownerRelDir string,
	childModDirs map[string]string,
) error {
	if childModDirs == nil {
		return nil
	}
	rel, err := filepath.Rel(root, dirPath)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash != ownerRelDir {
		if _, isChild := childModDirs[relSlash]; isChild {
			return filepath.SkipDir
		}
	}
	return nil
}

func shouldScanGoFile(name string, includeTests bool) bool {
	if !strings.HasSuffix(name, ".go") {
		return false
	}
	return includeTests || !strings.HasSuffix(name, "_test.go")
}

func collectFileImports(
	fset *token.FileSet,
	filePath string,
	knownModsDesc []string,
	seen map[string]struct{},
) error {
	fileAST, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
	if err != nil {
		return fmt.Errorf("parse imports in %s: %w", filePath, err)
	}
	for _, imp := range fileAST.Imports {
		impPath, unqErr := strconv.Unquote(imp.Path.Value)
		if unqErr != nil {
			continue
		}
		if m := longestModuleMatch(impPath, knownModsDesc); m != "" {
			seen[m] = struct{}{}
		}
	}
	return nil
}

func longestModuleMatch(pkgOrMod string, knownModsDesc []string) string {
	for _, mod := range knownModsDesc {
		if pkgOrMod == mod || strings.HasPrefix(pkgOrMod, mod+"/") {
			return mod
		}
	}
	return ""
}

type goModState struct {
	blockKind string
	modPath   string
}

func parseGoMod(filePath string) (string, []string, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", nil, err
	}

	var st goModState
	depSet := make(map[string]struct{})

	for rawLine := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(stripGoModComment(rawLine))
		if line == "" {
			continue
		}
		st = processGoModLine(line, st, depSet)
	}

	return st.modPath, mapKeysSorted(depSet), nil
}

func processGoModLine(
	line string,
	st goModState,
	depSet map[string]struct{},
) goModState {
	if st.blockKind != "" {
		if line == ")" {
			return goModState{modPath: st.modPath}
		}
		if dep := parseGoModBlockEntry(st.blockKind, line); dep != "" {
			depSet[dep] = struct{}{}
		}
		return st
	}

	fields := strings.Fields(line)
	if len(fields) == 0 {
		return goModState{modPath: st.modPath}
	}

	switch fields[0] {
	case "module":
		if len(fields) >= goModMinFields {
			return goModState{modPath: unquoteGoModToken(fields[1])}
		}
	case kwRequire, kwReplace:
		if len(fields) >= goModMinFields && fields[1] == "(" {
			return goModState{blockKind: fields[0], modPath: st.modPath}
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
		if dep := parseGoModBlockEntry(fields[0], rest); dep != "" {
			depSet[dep] = struct{}{}
		}
	}
	return goModState{modPath: st.modPath}
}

func parseGoModBlockEntry(kind, line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	switch kind {
	case kwRequire, kwReplace:
		cand := unquoteGoModToken(fields[0])
		if strings.HasPrefix(cand, instrModulePrefx) {
			return cand
		}
	}
	return ""
}

func stripGoModComment(line string) string {
	inQuotes := false
	escaped := false
	for i := range len(line) {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes && c == '/' && i+1 < len(line) && line[i+1] == '/' {
			return line[:i]
		}
	}
	return line
}

func unquoteGoModToken(tok string) string {
	if strings.HasPrefix(tok, `"`) && strings.HasSuffix(tok, `"`) {
		if u, err := strconv.Unquote(tok); err == nil {
			return u
		}
	}
	return tok
}

func mergeUniqueStrings(base, extra []string) []string {
	set := make(map[string]struct{}, len(base)+len(extra))
	for _, s := range base {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	for _, s := range extra {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	return mapKeysSorted(set)
}

func mapKeysSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
