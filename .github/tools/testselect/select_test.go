// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func testRepo(t *testing.T) string {
	t.Helper()
	return writeRepo(t, map[string]string{
		"instrumentation/net/http/otelchttp/go.mod":          "module x\n",
		"instrumentation/net/http/otelchttp/server/go.mod":   "module x\n",
		"instrumentation/net/http/otelchttp/server/hook.go":  "package server\n",
		"instrumentation/database/sql/otelcsql/go.mod":       "module x\n",
		"instrumentation/database/sql/otelcsql/sql.go":       "package otelcsql\n",
		"instrumentation/github.com/redis/otelcredis/go.mod": "module x\n",
		"test/apps/httpserver/go.mod": `module x
replace (
	a => ../../../instrumentation/net/http/otelchttp
	b => ../../../instrumentation/net/http/otelchttp/server
)
`,
		"test/apps/dbclient/go.mod":               "module x\nreplace a => ../../../instrumentation/database/sql/otelcsql\n",
		"test/apps/redisclient/go.mod":            "module x\nreplace a => ../../../instrumentation/github.com/redis/otelcredis\n",
		"test/apps/notanapp/README.md":            "",
		"test/integration/helpers_test.go":        "package test\nfunc helper() {}\n",
		"test/integration/http_server_test.go":    "package test\nfunc TestHTTPServer() { build(\"httpserver\") }\n",
		"test/integration/db_client_test.go":      "package test\nfunc TestDBClient() { build(\"dbclient\") }\nfunc TestDBClientTx() { build(\"dbclient\") }\n",
		"test/integration/redis_client_test.go":   "package test\nfunc TestRedis() { build(\"redisclient\") }\n",
		"test/integration/init_test.go":           "package test\nfunc TestDBInit() { build(\"dbclient\") }\nfunc TestRedisInit() { build(\"redisclient\") }\n",
		"test/integration/table_test.go":          "package test\nvar apps = []string{\"redisclient\"}\nfunc TestTable() {}\nfunc TestTableOther() {}\n",
		"test/e2e/http_test.go":                   "package test\nfunc TestE2EHTTP() { build(\"httpserver\") }\n",
		"test/latestlibbuild/latestlib_test.go":   "package latestlibbuild\n",
		"instrumentation/net/http/otelchttp/x.go": "package otelchttp\n",
	})
}

func TestSelectTests(t *testing.T) {
	root := testRepo(t)
	tests := []struct {
		name    string
		changed []string
		want    Selection
	}{
		{
			name:    "nested module selects only its dependents",
			changed: []string{"instrumentation/database/sql/otelcsql/sql.go"},
			want: Selection{
				Integration:    "^(TestDBClient|TestDBClientTx|TestDBInit)$",
				LatestLibBuild: "^TestLatestLibBuild$/^(dbclient)$",
			},
		},
		{
			name:    "server module selects integration and e2e",
			changed: []string{"instrumentation/net/http/otelchttp/server/hook.go"},
			want: Selection{
				Integration:    "^(TestHTTPServer)$",
				E2E:            "^(TestE2EHTTP)$",
				LatestLibBuild: "^TestLatestLibBuild$/^(httpserver)$",
			},
		},
		{
			name:    "app change selects that app",
			changed: []string{"test/apps/redisclient/main.go"},
			want: Selection{
				Integration:    "^(TestRedis|TestRedisInit|TestTable|TestTableOther)$",
				LatestLibBuild: "^TestLatestLibBuild$/^(redisclient)$",
			},
		},
		{
			name:    "changed test file selects its tests only",
			changed: []string{"test/integration/redis_client_test.go"},
			want:    Selection{Integration: "^(TestRedis)$"},
		},
		{
			name:    "changed helper selects the full suite",
			changed: []string{"test/integration/helpers_test.go", "test/apps/dbclient/main.go"},
			want: Selection{
				Integration:    ".",
				LatestLibBuild: "^TestLatestLibBuild$/^(dbclient)$",
			},
		},
		{
			name:    "latestlibbuild change selects the full latestlibbuild suite",
			changed: []string{"test/latestlibbuild/latestlib_test.go"},
			want:    Selection{LatestLibBuild: "."},
		},
		{
			name:    "deleted test file selects nothing",
			changed: []string{"test/integration/gone_test.go"},
			want:    Selection{},
		},
		{
			name:    "unrelated change selects nothing",
			changed: []string{"README.md", "docs/guide.md"},
			want:    Selection{},
		},
		{
			name:    "shared change runs everything",
			changed: []string{"README.md", "pkg/runtime/runtime.go"},
			want:    Selection{RunAll: true, Integration: ".", E2E: ".", LatestLibBuild: "."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectTests(root, tt.changed)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
