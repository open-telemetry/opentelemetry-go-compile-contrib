// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncMetadataFile(t *testing.T) {
	dir := t.TempDir()
	metaPath := filepath.Join(dir, "metadata.yaml")
	initial := `# weaver-group: span.otelc.test
name: instrumentation-test
display_name: Test Instrumentation
description: Test description
target_module: example.com/test
instrumentation_type: wrapper
installation:
  methods:
    - automatic
    - import
`
	if err := os.WriteFile(metaPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	ids, err := parseWeaverGroups(initial)
	if err != nil {
		t.Fatalf("parseWeaverGroups: %v", err)
	}
	if len(ids) != 1 || ids[0] != "span.otelc.test" {
		t.Fatalf("unexpected parsed groups: %v", ids)
	}

	blocks := []telemetryBlock{
		{
			When: "default",
			Spans: []telemetrySpan{
				{
					Kind: "client",
					Attributes: []telemetryAttribute{
						{Name: "http.request.method", Type: "string", Examples: []any{"GET", "POST"}},
					},
				},
			},
		},
	}

	if syncErr := syncMetadataFile(metaPath, []byte(initial), blocks); syncErr != nil {
		t.Fatalf("syncMetadataFile add: %v", syncErr)
	}

	withTelemetry, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read after add: %v", err)
	}
	if !strings.HasPrefix(string(withTelemetry), initial+generatedMarker+"\n") {
		t.Fatalf("expected preserved prefix and marker, got:\n%s", string(withTelemetry))
	}

	// Re-syncing with identical telemetry should leave the file byte-for-byte unchanged.
	if syncErr := syncMetadataFile(metaPath, withTelemetry, blocks); syncErr != nil {
		t.Fatalf("syncMetadataFile idempotent: %v", syncErr)
	}
	afterIdempotent, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read after idempotent sync: %v", err)
	}
	if string(afterIdempotent) != string(withTelemetry) {
		t.Fatalf(
			"expected byte-for-byte unchanged content after idempotent sync:\ngot:\n%s\nwant:\n%s",
			string(afterIdempotent),
			string(withTelemetry),
		)
	}

	// Re-syncing with modified telemetry should replace the old generated block
	// while keeping the hand-authored prefix intact.
	updatedBlocks := []telemetryBlock{
		{
			When: "default",
			Spans: []telemetrySpan{
				{
					Kind: "server",
					Attributes: []telemetryAttribute{
						{Name: "rpc.method", Type: "string"},
					},
				},
			},
		},
	}
	if syncErr := syncMetadataFile(metaPath, afterIdempotent, updatedBlocks); syncErr != nil {
		t.Fatalf("syncMetadataFile update: %v", syncErr)
	}
	afterUpdate, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read after update: %v", err)
	}
	if !strings.HasPrefix(string(afterUpdate), initial+generatedMarker+"\n") {
		t.Fatalf("expected preserved prefix and marker after update, got:\n%s", string(afterUpdate))
	}
	if strings.Contains(string(afterUpdate), "http.request.method") ||
		!strings.Contains(string(afterUpdate), "rpc.method") {
		t.Fatalf("expected updated generated block without stale attributes, got:\n%s", string(afterUpdate))
	}

	// Stripping telemetry when blocks is nil should restore the exact initial content.
	if syncErr := syncMetadataFile(metaPath, afterUpdate, nil); syncErr != nil {
		t.Fatalf("syncMetadataFile remove: %v", syncErr)
	}
	got, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read after remove: %v", err)
	}
	if string(got) != initial {
		t.Fatalf("expected original content after removal:\ngot:\n%s\nwant:\n%s", string(got), initial)
	}
}

func TestSyncMetadataFileRejectsUnmarkedTelemetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{
			name: "populated telemetry",
			content: `name: instrumentation-test
telemetry:
  - when: default
`,
		},
		{
			name: "bare null telemetry",
			content: `name: instrumentation-test
telemetry:
`,
		},
		{
			name: "telemetry above existing marker",
			content: `name: instrumentation-test
telemetry:
  - when: default
` + generatedMarker + `
telemetry:
  - when: default
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			metaPath := filepath.Join(dir, "metadata.yaml")
			if err := os.WriteFile(metaPath, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write unmarked: %v", err)
			}

			err := syncMetadataFile(metaPath, []byte(tc.content), []telemetryBlock{{When: "default"}})
			if err == nil || !strings.Contains(err.Error(), "hand-written telemetry:") {
				t.Fatalf("expected hand-written telemetry error, got: %v", err)
			}
		})
	}
}

func TestRun(t *testing.T) {
	telemetryJSON := `[
  {
    "id": "span.otelc.test",
    "type": "span",
    "span_kind": "client",
    "attributes": [
      {"name": "test.attr", "type": "string"},
      {"name": "test.list", "type": "string[]", "examples": ["a", "b"]},
      {"name": "test.any", "type": "any"}
    ]
  },
  {
    "id": "metric.otelc.test.duration",
    "type": "metric",
    "metric_name": "test.duration",
    "instrument": "histogram",
    "unit": "s",
    "attributes": [{"name": "test.attr", "type": "string"}]
  }
]`

	setup := func(t *testing.T, files map[string]string) (string, string) {
		t.Helper()
		root := t.TempDir()
		telPath := filepath.Join(root, "telemetry.json")
		if err := os.WriteFile(telPath, []byte(telemetryJSON), 0o600); err != nil {
			t.Fatalf("write telemetry.json: %v", err)
		}
		for rel, content := range files {
			full := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
				t.Fatalf("mkdir %s: %v", rel, err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatalf("write %s: %v", rel, err)
			}
		}
		return root, telPath
	}

	t.Run("success", func(t *testing.T) {
		root, telPath := setup(t, map[string]string{
			"instrumentation/a/metadata.yaml": "# weaver-group: span.otelc.test\n# weaver-group: metric.otelc.test.duration\nname: a\n",
			"instrumentation/b/metadata.yaml": "# weaver-group: span.otelc.test\nname: b\n",
			"instrumentation/c/metadata.yaml": "name: c\n",
		})
		if err := run([]string{"-telemetry", telPath, "-root", root}); err != nil {
			t.Fatalf("run failed: %v", err)
		}
		gotA, err := os.ReadFile(filepath.Join(root, "instrumentation/a/metadata.yaml"))
		if err != nil {
			t.Fatalf("read a/metadata.yaml: %v", err)
		}
		aStr := string(gotA)
		for _, want := range []string{"kind: client", "metrics:", "name: test.duration", "type: histogram", "unit: s", "name: test.attr", "type: string[]"} {
			if !strings.Contains(aStr, want) {
				t.Fatalf("expected %q in a/metadata.yaml, got:\n%s", want, aStr)
			}
		}
		gotB, err := os.ReadFile(filepath.Join(root, "instrumentation/b/metadata.yaml"))
		if err != nil {
			t.Fatalf("read b/metadata.yaml: %v", err)
		}
		if !strings.Contains(string(gotB), "kind: client") {
			t.Fatalf("expected shared span in b/metadata.yaml, got:\n%s", string(gotB))
		}
	})

	for _, tc := range []struct {
		name    string
		files   map[string]string
		wantErr string
	}{
		{
			name: "unknown weaver-group",
			files: map[string]string{
				"instrumentation/a/metadata.yaml": "# weaver-group: span.otelc.missing\nname: a\n",
			},
			wantErr: "unknown Weaver group",
		},
		{
			name: "duplicate weaver-group",
			files: map[string]string{
				"instrumentation/a/metadata.yaml": "# weaver-group: span.otelc.test\n# weaver-group: span.otelc.test\nname: a\n",
			},
			wantErr: "duplicate Weaver group",
		},
		{
			name: "unmapped weaver group",
			files: map[string]string{
				"instrumentation/a/metadata.yaml": "# weaver-group: span.otelc.test\nname: a\n",
			},
			wantErr: "unmapped Weaver groups: metric.otelc.test.duration",
		},
		{
			name: "empty weaver-group directive",
			files: map[string]string{
				"instrumentation/a/metadata.yaml": "# weaver-group:\nname: a\n",
			},
			wantErr: "empty # weaver-group: directive",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, telPath := setup(t, tc.files)
			err := run([]string{"-telemetry", telPath, "-root", root})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

func TestLoadTelemetryRejectsUnsupportedTypes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "unsupported attribute type",
			content: `[
  {
    "id": "span.otelc.test",
    "type": "span",
    "span_kind": "client",
    "attributes": [{"name": "test.bad", "type": "unknown"}]
  }
]`,
			wantErr: `attribute "test.bad" has unsupported type "unknown"`,
		},
		{
			name: "unsupported group type",
			content: `[
  {
    "id": "event.otelc.test",
    "type": "event"
  }
]`,
			wantErr: `group "event.otelc.test" has unsupported type "event"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			telPath := filepath.Join(t.TempDir(), "telemetry.json")
			if err := os.WriteFile(telPath, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write telemetry.json: %v", err)
			}

			_, err := loadTelemetry(telPath)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}
