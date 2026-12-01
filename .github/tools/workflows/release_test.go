// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package workflows_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type concurrencyConfig struct {
	Group            string `yaml:"group"`
	CancelInProgress *bool  `yaml:"cancel-in-progress"`
}

type workflowDoc struct {
	Permissions yaml.Node            `yaml:"permissions"`
	Jobs        map[string]jobConfig `yaml:"jobs"`
}

type jobConfig struct {
	If          string             `yaml:"if"`
	Concurrency *concurrencyConfig `yaml:"concurrency"`
	Permissions map[string]string  `yaml:"permissions"`
	Steps       []stepConfig       `yaml:"steps"`
}

type stepConfig struct {
	ID   string            `yaml:"id"`
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

func loadWorkflow(t *testing.T, name string) workflowDoc {
	t.Helper()
	path := filepath.Join("..", "..", "workflows", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var doc workflowDoc
	if unmarshalErr := yaml.Unmarshal(data, &doc); unmarshalErr != nil {
		t.Fatalf("parsing %s: %v", path, unmarshalErr)
	}
	return doc
}

func findReleaseStep(t *testing.T, nameOrID string) stepConfig {
	t.Helper()
	doc := loadWorkflow(t, "release.yml")
	job, ok := doc.Jobs["release"]
	if !ok {
		t.Fatal("release.yml: missing job release")
	}
	for _, step := range job.Steps {
		if step.Name == nameOrID || step.ID == nameOrID {
			return step
		}
	}
	t.Fatalf("release.yml: missing step %q in job release", nameOrID)
	return stepConfig{}
}

func TestReleaseWorkflowExists(t *testing.T) {
	doc := loadWorkflow(t, "release.yml")
	if doc.Permissions.Kind != yaml.MappingNode || len(doc.Permissions.Content) != 0 {
		t.Fatal("release.yml: must declare empty top-level permissions: {}")
	}
	job, ok := doc.Jobs["release"]
	if !ok {
		t.Fatal("release.yml: missing job release")
	}
	if !strings.Contains(job.If, "github.event.pull_request.head.repo.full_name == github.repository") {
		t.Errorf("release.yml: job release if=%q must guard against fork PRs with head.repo.full_name == github.repository", job.If)
	}
	if !strings.Contains(job.If, "startsWith(github.event.pull_request.head.ref, 'release/v')") {
		t.Errorf("release.yml: job release if=%q must require release/v branch prefix", job.If)
	}
	if !strings.Contains(job.If, "!endsWith(github.event.pull_request.head.ref, '.x')") {
		t.Errorf("release.yml: job release if=%q must exclude maintenance .x branches", job.If)
	}
	if len(job.Permissions) != 1 || job.Permissions["contents"] != "write" {
		t.Errorf("release.yml: job release permissions = %v, want only contents: write", job.Permissions)
	}
	if job.Concurrency == nil || job.Concurrency.Group == "" {
		t.Fatal("release.yml: job release must define concurrency group")
	}
	if job.Concurrency.CancelInProgress == nil || *job.Concurrency.CancelInProgress {
		t.Fatalf("release.yml: concurrency cancel-in-progress = %v, want false", job.Concurrency.CancelInProgress)
	}
	for _, step := range job.Steps {
		if step.ID == "app-token" || strings.Contains(step.Uses, "create-github-app-token") {
			t.Fatalf("release.yml: must use github.token instead of GitHub App token (found step %q)", step.Name)
		}
	}
	_ = findReleaseStep(t, "plan")
	verifyStep := findReleaseStep(t, "Verify release branch and notes")
	if !strings.Contains(verifyStep.Run, `if [ "${RELEASE_TAG}" != "${branch_version}" ]`) {
		t.Error("Verify release branch and notes must fail when release_tag does not match branch version")
	}
	if !strings.Contains(verifyStep.Run, ".github/release-notes.md") {
		t.Error("Verify release branch and notes must check .github/release-notes.md before tagging")
	}
}

func TestReleaseCheckoutDoesNotPersistCredentials(t *testing.T) {
	step := findReleaseStep(t, "Checkout merge commit")
	if !strings.HasPrefix(step.Uses, "actions/checkout@") {
		t.Fatalf("step uses %q, want actions/checkout", step.Uses)
	}
	if got, ok := step.With["persist-credentials"].(bool); !ok || got {
		t.Fatalf("Checkout persist-credentials = %v (present=%v), want false", step.With["persist-credentials"], ok)
	}
	if got, ok := step.With["token"]; ok && got != "" {
		t.Fatalf("Checkout token = %q, want default github.token (unset)", got)
	}
}

func TestReleaseTagPushUsesExplicitTokenAndServerURL(t *testing.T) {
	planStep := findReleaseStep(t, "Plan tags from versions.yaml")
	if !strings.Contains(planStep.Run, `git ls-remote --tags "${remote_url}"`) {
		t.Error("Plan tags must pass authenticated remote_url to git ls-remote")
	}
	if !strings.Contains(planStep.Run, "${GITHUB_TOKEN}") {
		t.Error("Plan tags must authenticate with ${GITHUB_TOKEN}")
	}

	step := findReleaseStep(t, "Create and push tags")
	if !strings.Contains(step.Run, "x-access-token:") {
		t.Error("Create and push tags must authenticate using x-access-token URL")
	}
	if !strings.Contains(step.Run, "${GITHUB_SERVER_URL#https://}") {
		t.Error("Create and push tags must derive host from GITHUB_SERVER_URL")
	}
	if !strings.Contains(step.Run, "${GITHUB_TOKEN}") {
		t.Error("Create and push tags must authenticate with ${GITHUB_TOKEN}")
	}
	if strings.Contains(step.Run, "APP_TOKEN") {
		t.Error("Create and push tags must not reference APP_TOKEN")
	}
	if !strings.Contains(step.Run, "git push --atomic") {
		t.Error("Create and push tags must push tags atomically with --atomic")
	}
	if !strings.Contains(step.Run, "refs/tags/${tag}") {
		t.Error("Create and push tags must use full refs/tags/<tag> refspecs")
	}
}

func TestReleaseCreatesDraftRelease(t *testing.T) {
	step := findReleaseStep(t, "Create GitHub release")
	if got := step.Env["GH_TOKEN"]; got != "${{ github.token }}" {
		t.Errorf("Create GitHub release GH_TOKEN = %q, want ${{ github.token }}", got)
	}
	if !strings.Contains(step.Run, `gh release view "${RELEASE_TAG}"`) {
		t.Error("Create GitHub release must check gh release view before creating")
	}
	if !strings.Contains(step.Run, "--draft") {
		t.Error("Create GitHub release must create a draft release")
	}
}

func TestReleasePRRunsCompatibilityMatrixSuites(t *testing.T) {
	suites := map[string]string{
		"test-latestlibrun.yaml":  "test-latestlibrun",
		"test-versionmatrix.yaml": "test-versionmatrix",
	}
	for file, jobID := range suites {
		t.Run(file, func(t *testing.T) {
			doc := loadWorkflow(t, file)
			job, ok := doc.Jobs[jobID]
			if !ok {
				t.Fatalf("%s: missing job %s", file, jobID)
			}
			if !strings.Contains(job.If, "startsWith(github.head_ref, 'release/')") ||
				!strings.Contains(job.If, "!endsWith(github.head_ref, '.x')") {
				t.Errorf("%s: job %s if=%q must gate PR runs on release/* excluding *.x", file, jobID, job.If)
			}
			notify, ok := doc.Jobs["notify-on-failure"]
			if !ok {
				t.Fatalf("%s: missing notify-on-failure job", file)
			}
			if !strings.Contains(notify.If, "github.event_name == 'schedule'") {
				t.Errorf("%s: notify-on-failure if=%q must be limited to scheduled runs", file, notify.If)
			}
		})
	}
}
