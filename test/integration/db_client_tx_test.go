// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

// TestDBClientTxFinished checks the spans of Commit and Rollback calls on a
// transaction that is already finished. Rollback is then a no-op: it creates no
// span after a successful Commit or Rollback, and when database/sql finished
// the transaction itself, its span does not report an error. A second Commit is
// a mistake in the application and keeps its error.
//
// It does not run in parallel, so that it never builds dbclienttx at the same
// time as TestDBClientTxParent.
func TestDBClientTxFinished(t *testing.T) {
	testutil.Build(t, "", "dbclienttx", "go", "build", "-a", "-trimpath")

	testCases := []struct {
		end        string
		wantSpans  []string
		wantErrors []string
	}{
		{end: "commit-deferred-rollback", wantSpans: []string{"START", "COMMIT"}},
		{end: "rollback-twice", wantSpans: []string{"START", "ROLLBACK"}},
		{end: "commit-twice", wantSpans: []string{"START", "COMMIT", "COMMIT"}, wantErrors: []string{"COMMIT"}},
		{end: "cancel-rollback", wantSpans: []string{"START", "ROLLBACK"}},
		{
			end:        "cancel-commit-rollback",
			wantSpans:  []string{"START", "COMMIT", "ROLLBACK"},
			wantErrors: []string{"COMMIT"},
		},
	}

	for _, tc := range testCases {
		for _, begin := range []string{"db", "conn"} {
			t.Run(tc.end+"/"+begin, func(t *testing.T) {
				f := testutil.NewTestFixture(t)
				f.Run("dbclienttx", "-begin="+begin, "-end="+tc.end)

				f.RequireTraceCount(1)
				exported := testutil.AllSpans(f.Traces())
				spans := make([]string, 0, len(exported))
				var failed []string
				for _, span := range exported {
					op, _ := testutil.Attrs(span)["db.operation.name"].(string)
					spans = append(spans, op)
					if span.Status().Code() == ptrace.StatusCodeError {
						failed = append(failed, op)
					}
				}
				require.ElementsMatch(t, tc.wantSpans, spans)
				require.ElementsMatch(t, tc.wantErrors, failed)
			})
		}
	}
}

// TestDBClientTxParent checks where commit and rollback spans land when the
// SDK trace instrumentation propagates spans through goroutine-local storage.
// With no parent they are children of the begin span; otherwise they are its
// siblings under the parent, whether that parent was passed in the BeginTx
// context or only active in goroutine-local storage.
func TestDBClientTxParent(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "dbclienttx", "go", "build", "-a", "-trimpath")

	for _, parent := range []string{"none", "explicit", "implicit", "implicit-ended"} {
		for _, begin := range []string{"db", "conn"} {
			for _, end := range []string{"commit", "rollback"} {
				t.Run(parent+"/"+begin+"/"+end, func(t *testing.T) {
					f := testutil.NewTestFixture(t)
					f.Run("dbclienttx", "-parent="+parent, "-begin="+begin, "-end="+end)

					f.RequireTraceCount(1)
					beginSpan := testutil.RequireSpan(t, f.Traces(),
						testutil.IsClient,
						testutil.HasAttribute("db.operation.name", "START"),
					)
					endSpan := testutil.RequireSpan(t, f.Traces(),
						testutil.IsClient,
						testutil.HasAttribute("db.operation.name", strings.ToUpper(end)),
					)
					require.Equal(t, beginSpan.TraceID(), endSpan.TraceID(),
						"%s span must share the transaction's trace", end)

					if parent == "none" {
						f.RequireSpansPerTrace(2)
						require.True(t, beginSpan.ParentSpanID().IsEmpty(), "begin span must be the trace root")
						require.Equal(t, beginSpan.SpanID(), endSpan.ParentSpanID(),
							"%s span parent must be the begin span", end)
						return
					}

					f.RequireSpansPerTrace(3)
					parentSpan := testutil.RequireSpan(t, f.Traces(), testutil.HasName("tx-parent"))
					require.True(t, parentSpan.ParentSpanID().IsEmpty(), "tx-parent must be the trace root")
					require.Equal(
						t,
						parentSpan.TraceID(),
						beginSpan.TraceID(),
						"begin span must be in tx-parent's trace",
					)
					require.Equal(
						t,
						parentSpan.SpanID(),
						beginSpan.ParentSpanID(),
						"begin span parent must be tx-parent",
					)
					require.Equal(t, parentSpan.SpanID(), endSpan.ParentSpanID(),
						"%s span parent must be tx-parent", end)
				})
			}
		}
	}
}
