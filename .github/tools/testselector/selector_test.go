// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type selectionExpectation struct {
	name               string
	opts               Options
	wantRunAll         bool
	wantIntAll         bool
	wantIntContains    []string
	wantIntExcludes    []string
	wantIntEmpty       bool
	wantE2EAll         bool
	wantE2EContains    []string
	wantE2EEmpty       bool
	wantLatestAll      bool
	wantLatestContains []string
	wantLatestEmpty    bool
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	if _, statErr := os.Stat(filepath.Join(root, "instrumentation")); statErr != nil {
		t.Fatalf("expected repo root at %s: %v", root, statErr)
	}
	return root
}

func TestRealRepoGraphInvariants(t *testing.T) {
	sel, err := NewSelector(repoRoot(t))
	if err != nil {
		t.Fatalf("NewSelector: %v", err)
	}

	if len(sel.Graph.InstModules) < 30 {
		t.Fatalf("expected >=30 instrumentation modules, got %d", len(sel.Graph.InstModules))
	}
	if len(sel.Graph.Apps) < 40 {
		t.Fatalf("expected >=40 test apps, got %d", len(sel.Graph.Apps))
	}
	if len(sel.IntegrationMap.AllTests) < 35 {
		t.Fatalf("expected >=35 integration tests, got %d", len(sel.IntegrationMap.AllTests))
	}
	if len(sel.E2EMap.AllTests) < 10 {
		t.Fatalf("expected >=10 e2e tests, got %d", len(sel.E2EMap.AllTests))
	}

	for modPath, apps := range sel.Graph.AppDepsByMod {
		if len(apps) == 0 {
			t.Errorf("module %q has 0 dependent test apps", modPath)
		}
	}
	for appName := range sel.Graph.Apps {
		if len(sel.IntegrationMap.AppToTests[appName]) == 0 &&
			len(sel.E2EMap.AppToTests[appName]) == 0 {
			t.Errorf("app %q did not resolve to any integration or e2e test", appName)
		}
	}
}

func TestRealRepoSelectionCases(t *testing.T) {
	sel, err := NewSelector(repoRoot(t))
	if err != nil {
		t.Fatalf("NewSelector: %v", err)
	}

	for _, tc := range realRepoCases() {
		t.Run(tc.name, func(t *testing.T) {
			assertSelectionExpectation(t, sel.Select(tc.opts), tc)
		})
	}
}

func realRepoCases() []selectionExpectation {
	return []selectionExpectation{
		{
			name: "docs only ignored",
			opts: Options{ChangedFiles: []string{
				"README.md",
				"docs/foo.md",
				"instrumentation/net/http/otelchttp/README.md",
			}},
			wantIntEmpty: true, wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name: "unrelated workflow and versionmatrix ignored",
			opts: Options{ChangedFiles: []string{
				".github/workflows/lint-markdown.yaml",
				"test/versionmatrix/versionmatrix_test.go",
				"test/latestlibrun/run_test.go",
			}},
			wantIntEmpty: true, wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name:       "global pkg change triggers run_all",
			opts:       Options{ChangedFiles: []string{"pkg/runtime/runtime.go"}},
			wantRunAll: true, wantIntAll: true, wantE2EAll: true, wantLatestAll: true,
		},
		{
			name:       "testutil change triggers run_all",
			opts:       Options{ChangedFiles: []string{"test/testutil/fixture.go"}},
			wantRunAll: true, wantIntAll: true, wantE2EAll: true, wantLatestAll: true,
		},
		{
			name:       "test shared change triggers run_all",
			opts:       Options{ChangedFiles: []string{"test/shared/testdb/db.go"}},
			wantRunAll: true, wantIntAll: true, wantE2EAll: true, wantLatestAll: true,
		},
		{
			name:       "testselector change triggers run_all",
			opts:       Options{ChangedFiles: []string{".github/tools/testselector/selector.go"}},
			wantRunAll: true, wantIntAll: true, wantE2EAll: true, wantLatestAll: true,
		},
		{
			name:       "force-all triggers run_all",
			opts:       Options{ForceAll: true, ChangedFiles: []string{"README.md"}},
			wantRunAll: true, wantIntAll: true, wantE2EAll: true, wantLatestAll: true,
		},
		{
			name:         "integration helpers only hits integration",
			opts:         Options{ChangedFiles: []string{"test/integration/helpers_test.go"}},
			wantIntAll:   true,
			wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name:         "integration root non-Go fixture triggers integration run_all",
			opts:         Options{ChangedFiles: []string{"test/integration/fixture.json"}},
			wantIntAll:   true,
			wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name:         "integration nested testdata file triggers integration run_all",
			opts:         Options{ChangedFiles: []string{"test/integration/testdata/sub/payload.json"}},
			wantIntAll:   true,
			wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name:         "deleted integration helper triggers integration run_all",
			opts:         Options{ChangedFiles: []string{"test/integration/deleted_helper_test.go"}},
			wantIntAll:   true,
			wantE2EEmpty: true, wantLatestEmpty: true,
		},
		{
			name:         "e2e file only hits e2e",
			opts:         Options{ChangedFiles: []string{"test/e2e/kafka_test.go"}},
			wantE2EAll:   true,
			wantIntEmpty: true, wantLatestEmpty: true,
		},
		{
			name:         "e2e nested testdata triggers e2e run_all",
			opts:         Options{ChangedFiles: []string{"test/e2e/testdata/fixture.json"}},
			wantE2EAll:   true,
			wantIntEmpty: true, wantLatestEmpty: true,
		},
		{
			name:          "latestlibbuild workflow only hits latestlibbuild",
			opts:          Options{ChangedFiles: []string{".github/workflows/test-latestlibbuild.yaml"}},
			wantLatestAll: true,
			wantIntEmpty:  true, wantE2EEmpty: true,
		},
		{
			name: "redis instrumentation scoped selectively",
			opts: Options{
				ChangedFiles: []string{"instrumentation/github.com/redis/go-redis/v9/otelcredis/hook.go"},
			},
			wantIntContains:    []string{"TestRedisClient", "TestRedisClientUsedDuringInit"},
			wantIntExcludes:    []string{"TestKafkaClient", "TestOpenAIClient"},
			wantE2EContains:    []string{"TestRedis"},
			wantLatestContains: []string{"redisclient", "redisinit"},
		},
		{
			name: "kafka internal package resolves to otelckafka and both integration + e2e",
			opts: Options{
				ChangedFiles: []string{
					"instrumentation/github.com/segmentio/kafka-go/otelckafka/internal/codec.go",
				},
			},
			wantIntContains: []string{
				"TestKafkaClient",
				"TestGRPCServerKafkaClient",
				"TestHTTPServerKafkaClient",
			},
			wantIntExcludes: []string{"TestRedisClient", "TestAmqpClient"},
			wantE2EContains: []string{
				"TestKafka",
				"TestGRPCServerKafkaClient",
				"TestHTTPServerKafkaClient",
			},
			wantLatestContains: []string{
				"kafkaconsumer",
				"kafkaproducer",
				"grpcserverkafkaclient",
				"httpserverkafkaclient",
			},
		},
		{
			name: "openai internal streaming sub-module fans out to v1 v2 v3 and e2e",
			opts: Options{
				ChangedFiles: []string{
					"instrumentation/github.com/openai/openai-go/internal/streaming/stream.go",
				},
			},
			wantIntContains: []string{"TestOpenAIClient", "TestOpenAIClientV2", "TestOpenAIClientV3"},
			wantIntExcludes: []string{"TestKafkaClient", "TestRedisClient"},
			wantE2EContains: []string{
				"TestHTTPServerOpenAIClient",
				"TestHTTPServerOpenAIClientStreaming",
			},
			wantLatestContains: []string{
				"openaiclient",
				"openaiclientv2",
				"openaiclientv3",
				"httpserveropenaiclient",
			},
		},
		{
			name: "otelchttp client does not trigger unrelated kafka or redis tests",
			opts: Options{
				ChangedFiles: []string{"instrumentation/net/http/otelchttp/client/client.go"},
			},
			wantIntContains: []string{
				"TestHTTPClient",
				"TestHTTPClientWithOtelhttpTransport",
				"TestGinServerHTTPClient",
			},
			wantIntExcludes:    []string{"TestRedisClient", "TestAmqpClient", "TestDBClient"},
			wantE2EContains:    []string{"TestHttp", "TestHTTPServerOpenAIClient"},
			wantLatestContains: []string{"httpclient", "httpclientcontrib", "ginserverhttpclient"},
		},
		{
			name:               "nested app early package change maps to parent app",
			opts:               Options{ChangedFiles: []string{"test/apps/awsinit/early/init.go"}},
			wantIntContains:    []string{"TestAWSConfigLoadedDuringInit"},
			wantIntExcludes:    []string{"TestAWSClient", "TestRedisClient"},
			wantE2EEmpty:       true,
			wantLatestContains: []string{"awsinit"},
		},
		{
			name:               "root_filtering helper-backed app maps correctly",
			opts:               Options{ChangedFiles: []string{"test/apps/httpserverdbclient/main.go"}},
			wantIntContains:    []string{"TestHTTPServerDBClient", "TestRootFiltering"},
			wantIntExcludes:    []string{"TestRedisClient"},
			wantE2EContains:    []string{"TestHTTPServerDBClient"},
			wantLatestContains: []string{"httpserverdbclient"},
		},
	}
}

type suiteAssertion struct {
	suite     string
	gotRun    string
	gotAll    bool
	wantAll   bool
	wantEmpty bool
	contains  []string
	excludes  []string
}

func assertSelectionExpectation(t *testing.T, res Result, tc selectionExpectation) {
	t.Helper()
	if res.RunAll != tc.wantRunAll {
		t.Errorf("RunAll = %v, want %v (reasons: %v)", res.RunAll, tc.wantRunAll, res.Reasons)
	}
	assertSuiteRegex(t, suiteAssertion{
		suite:     "integration",
		gotRun:    res.IntegrationRun,
		gotAll:    res.IntegrationRunAll,
		wantAll:   tc.wantIntAll,
		wantEmpty: tc.wantIntEmpty,
		contains:  tc.wantIntContains,
		excludes:  tc.wantIntExcludes,
	})
	assertSuiteRegex(t, suiteAssertion{
		suite:     "e2e",
		gotRun:    res.E2ERun,
		gotAll:    res.E2ERunAll,
		wantAll:   tc.wantE2EAll,
		wantEmpty: tc.wantE2EEmpty,
		contains:  tc.wantE2EContains,
	})
	assertSuiteRegex(t, suiteAssertion{
		suite:     "latestlibbuild",
		gotRun:    res.LatestLibBuildRun,
		gotAll:    res.LatestLibBuildRunAll,
		wantAll:   tc.wantLatestAll,
		wantEmpty: tc.wantLatestEmpty,
		contains:  tc.wantLatestContains,
	})
}

func assertSuiteRegex(t *testing.T, a suiteAssertion) {
	t.Helper()
	if a.gotAll != a.wantAll {
		t.Errorf("%s run_all = %v, want %v", a.suite, a.gotAll, a.wantAll)
	}
	if a.wantEmpty && a.gotRun != "" {
		t.Errorf("%s run = %q, want empty", a.suite, a.gotRun)
	}
	if a.wantAll && a.gotRun != "." {
		t.Errorf("%s run = %q, want \".\"", a.suite, a.gotRun)
	}
	for _, sub := range a.contains {
		if !strings.Contains(a.gotRun, sub) {
			t.Errorf("%s run %q missing %q", a.suite, a.gotRun, sub)
		}
	}
	for _, sub := range a.excludes {
		if strings.Contains(a.gotRun, sub) {
			t.Errorf("%s run %q unexpectedly contained %q", a.suite, a.gotRun, sub)
		}
	}
}

func TestSyntheticModuleGraphAndFallbacks(t *testing.T) {
	dir := t.TempDir()
	setupSyntheticRepo(t, dir)

	sel, err := NewSelector(dir)
	if err != nil {
		t.Fatalf("NewSelector: %v", err)
	}

	assertSyntheticSubmoduleAndFallbacks(t, sel)
	assertGitCLISelection(t, dir)
}

func writeSyntheticFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func setupSyntheticRepo(t *testing.T, dir string) {
	t.Helper()
	writeSyntheticFile(t, dir, "instrumentation/a/foo/go.mod",
		"module go.opentelemetry.io/otelc-contrib/instrumentation/a/foo\n")
	writeSyntheticFile(t, dir, "instrumentation/a/foo/foo.go", "package foo\n")
	writeSyntheticFile(t, dir, "instrumentation/a/foo/sub/go.mod",
		"module go.opentelemetry.io/otelc-contrib/instrumentation/a/foo/sub\n")
	writeSyntheticFile(t, dir, "instrumentation/a/foo/sub/sub.go",
		"package sub\nimport _ \"go.opentelemetry.io/otelc-contrib/instrumentation/a/foo\"\n")
	writeSyntheticFile(t, dir, "instrumentation/a/foo/sub/internal/helper.go", "package internal\n")

	writeSyntheticFile(t, dir, "test/apps/app1/go.mod",
		"module example.com/app1\nrequire go.opentelemetry.io/otelc-contrib/instrumentation/a/foo v0.0.0\n")
	writeSyntheticFile(t, dir, "test/apps/app1/main.go", "package main\n")
	writeSyntheticFile(t, dir, "test/apps/app2/go.mod", "module example.com/app2\n")
	writeSyntheticFile(t, dir, "test/apps/app2/otel.instrumentation.go",
		"package tools\nimport _ \"go.opentelemetry.io/otelc-contrib/instrumentation/a/foo/sub\"\n")

	writeSyntheticFile(t, dir, "test/integration/apps_test.go", `package test
import "testing"

const constApp2 = "app2"

func startApp1(t *testing.T) { _ = "app1" }

func TestAppOne(t *testing.T) { startApp1(t) }
func TestAppTwo(t *testing.T) { _ = constApp2 }
`)
	writeSyntheticFile(t, dir, "test/e2e/apps_test.go", `package test
import "testing"
func TestE2EAppTwo(t *testing.T) { _ = "app2" }
`)
}

func assertSyntheticSubmoduleAndFallbacks(t *testing.T, sel *Selector) {
	t.Helper()
	resSub := sel.Select(Options{ChangedFiles: []string{"instrumentation/a/foo/sub/internal/helper.go"}})
	if !reflect.DeepEqual(resSub.MatchedApps, []string{"app2"}) {
		t.Fatalf("sub edit matched apps = %v, want [app2]", resSub.MatchedApps)
	}
	if resSub.IntegrationRun != "^(TestAppTwo)$" {
		t.Errorf("IntegrationRun = %q, want ^(TestAppTwo)$", resSub.IntegrationRun)
	}
	if resSub.E2ERun != "^(TestE2EAppTwo)$" {
		t.Errorf("E2ERun = %q, want ^(TestE2EAppTwo)$", resSub.E2ERun)
	}
	if resSub.LatestLibBuildRun != "^TestLatestLibBuild$/^(app2)$" {
		t.Errorf("LatestLibBuildRun = %q", resSub.LatestLibBuildRun)
	}

	resParent := sel.Select(Options{ChangedFiles: []string{"instrumentation/a/foo/foo.go"}})
	if !reflect.DeepEqual(resParent.MatchedApps, []string{"app1", "app2"}) {
		t.Fatalf("parent edit matched apps = %v, want [app1 app2]", resParent.MatchedApps)
	}
	if resParent.IntegrationRun != "^(TestAppOne|TestAppTwo)$" {
		t.Errorf("IntegrationRun = %q, want ^(TestAppOne|TestAppTwo)$", resParent.IntegrationRun)
	}

	resDeletedMod := sel.Select(Options{ChangedFiles: []string{"instrumentation/removed/mod.go"}})
	if !resDeletedMod.RunAll || resDeletedMod.IntegrationRun != "." ||
		resDeletedMod.E2ERun != "." || resDeletedMod.LatestLibBuildRun != "." {
		t.Errorf("deleted module did not trigger full run_all fallback: %+v", resDeletedMod)
	}

	resDeletedApp := sel.Select(Options{ChangedFiles: []string{"test/apps/deletedapp/main.go"}})
	if !resDeletedApp.RunAll {
		t.Errorf("deleted app did not trigger run_all fallback: %+v", resDeletedApp)
	}
}

func assertGitCLISelection(t *testing.T, dir string) {
	t.Helper()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, cmdErr := cmd.CombinedOutput()
		if cmdErr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, cmdErr, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("init")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	gitRun("add", ".")
	gitRun("commit", "-m", "init")
	baseSHA := gitRun("rev-parse", "HEAD")

	writeSyntheticFile(t, dir, "instrumentation/a/foo/sub/internal/helper.go", "package internal\nvar X = 1\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "edit sub internal")

	ghOut := filepath.Join(dir, "gh_output.txt")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-root", dir, "-base", baseSHA, "-head", "HEAD", "-github-output", ghOut}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CLI exit = %d, stderr:\n%s", code, stderr.String())
	}
	data, err := os.ReadFile(ghOut)
	if err != nil {
		t.Fatalf("read gh_output: %v", err)
	}
	got := string(data)
	for _, want := range []string{
		"run_all=false\n",
		"integration_run_all=false\n",
		"integration_run=^(TestAppTwo)$\n",
		"e2e_run_all=false\n",
		"e2e_run=^(TestE2EAppTwo)$\n",
		"latestlibbuild_run_all=false\n",
		"latestlibbuild_run=^TestLatestLibBuild$/^(app2)$\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("gh_output missing %q\ngot:\n%s", want, got)
		}
	}

	assertGitSuiteFixtureAndDeleteSelection(t, dir, gitRun)
}

func assertGitSuiteFixtureAndDeleteSelection(
	t *testing.T,
	dir string,
	gitRun func(args ...string) string,
) {
	t.Helper()
	writeSyntheticFile(t, dir, "test/integration/temp_helper_test.go", "package test\nfunc helperMarker() {}\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "add temporary integration helper")
	suiteBase := gitRun("rev-parse", "HEAD")

	gitRun("rm", "test/integration/temp_helper_test.go")
	writeSyntheticFile(t, dir, "test/integration/fixture.json", `{"ok":true}`)
	writeSyntheticFile(t, dir, "test/integration/testdata/nested/case.json", `{"case":1}`)
	gitRun("add", ".")
	gitRun("commit", "-m", "delete helper and touch suite fixtures")

	ghOut := filepath.Join(dir, "gh_output_suite.txt")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-root", dir, "-base", suiteBase, "-head", "HEAD", "-github-output", ghOut}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("CLI exit = %d, stderr:\n%s", code, stderr.String())
	}
	data, err := os.ReadFile(ghOut)
	if err != nil {
		t.Fatalf("read gh_output_suite: %v", err)
	}
	got := string(data)
	for _, want := range []string{
		"run_all=false\n",
		"integration_run_all=true\n",
		"integration_run=.\n",
		"e2e_run_all=false\n",
		"e2e_run=\n",
		"latestlibbuild_run_all=false\n",
		"latestlibbuild_run=\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("suite gh_output missing %q\ngot:\n%s", want, got)
		}
	}
}

// TestGitChangedFilesUsesThreeDotRange locks the diff merge_group needs:
// base_sha...head_sha, not the two-dot range. Two commits that diverged from
// the same parent must report only the head side. A two-dot diff would also
// report the base side as deleted.
func TestGitChangedFilesUsesThreeDotRange(t *testing.T) {
	dir := t.TempDir()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("init", "-b", "main")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	writeSyntheticFile(t, dir, "base.txt", "base\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "base")

	gitRun("checkout", "-b", "left")
	writeSyntheticFile(t, dir, "left.txt", "left\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "left")
	left := gitRun("rev-parse", "HEAD")

	gitRun("checkout", "main")
	gitRun("checkout", "-b", "right")
	writeSyntheticFile(t, dir, "right.txt", "right\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "right")
	right := gitRun("rev-parse", "HEAD")

	files, err := gitChangedFiles(t.Context(), dir, left, right)
	if err != nil {
		t.Fatalf("gitChangedFiles: %v", err)
	}
	if !reflect.DeepEqual(files, []string{"right.txt"}) {
		t.Fatalf("changed files = %#v, want [right.txt]", files)
	}
}
