// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

type failingHistogramMeter struct {
	noop.Meter
	err error
}

func (m failingHistogramMeter) Float64Histogram(
	string,
	...metric.Float64HistogramOption,
) (metric.Float64Histogram, error) {
	return nil, m.err
}

type customDBError struct{}

func (customDBError) Error() string { return "query failed" }

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	return rm
}

func findHistogramMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Histogram[float64] {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				assert.Equal(t, "s", m.Unit)
				hist, ok := m.Data.(metricdata.Histogram[float64])
				require.True(t, ok, "expected Histogram[float64] for %s", name)
				return hist
			}
		}
	}
	t.Fatalf("metric %s not found", name)
	return metricdata.Histogram[float64]{}
}

func metricAttrMap(set attribute.Set) map[string]any {
	out := make(map[string]any, set.Len())
	iter := set.Iter()
	for iter.Next() {
		kv := iter.Attribute()
		out[string(kv.Key)] = kv.Value.AsInterface()
	}
	return out
}

func TestNewClientMetrics_HistogramConfigAndRecording(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	metrics := NewClientMetrics(mp.Meter("test"))
	req := DatabaseSqlRequest{
		OpType:     "SELECT",
		Sql:        "SELECT * FROM users WHERE secret = 'hunter2'",
		Endpoint:   "127.0.0.1:3306",
		DriverName: "mysql",
		Dsn:        "user:password@tcp(127.0.0.1:3306)/testdb",
		DbName:     "testdb",
	}

	metrics.RecordOperationDuration(context.Background(), 0.025, req, nil)

	rm := collectMetrics(t, reader)
	hist := findHistogramMetric(t, rm, "db.client.operation.duration")
	require.Len(t, hist.DataPoints, 1)

	dp := hist.DataPoints[0]
	assert.Equal(t, uint64(1), dp.Count)
	assert.InDelta(t, 0.025, dp.Sum, 1e-9)
	assert.Equal(t, []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}, dp.Bounds)

	gotAttrs := metricAttrMap(dp.Attributes)
	expectedAttrs := map[string]any{
		string(otelsemconv.DBSystemNameKey):    "mysql",
		string(otelsemconv.DBOperationNameKey): "SELECT",
		string(otelsemconv.DBNamespaceKey):     "testdb",
		string(otelsemconv.ServerAddressKey):   "127.0.0.1",
		string(otelsemconv.ServerPortKey):      int64(3306),
	}
	assert.Equal(t, expectedAttrs, gotAttrs)
	assert.NotContains(t, gotAttrs, string(otelsemconv.DBQueryTextKey))
	assert.NotContains(t, gotAttrs, string(otelsemconv.ErrorTypeKey))
}

func TestClientMetrics_ErrorPathSetsErrorType(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	metrics := NewClientMetrics(mp.Meter("test"))
	req := DatabaseSqlRequest{
		OpType:     "INSERT",
		Sql:        "INSERT INTO users (name) VALUES (?)",
		Endpoint:   "10.0.0.1:5432",
		DriverName: "postgres",
		DbName:     "appdb",
	}

	metrics.RecordOperationDuration(context.Background(), 0.12, req, errors.New("connection refused"))
	metrics.RecordOperationDuration(context.Background(), 0.004, req, customDBError{})

	rm := collectMetrics(t, reader)
	hist := findHistogramMetric(t, rm, "db.client.operation.duration")
	require.Len(t, hist.DataPoints, 2)

	seenErrorTypes := make([]any, 0, len(hist.DataPoints))
	for _, dp := range hist.DataPoints {
		assert.Equal(t, uint64(1), dp.Count)
		assert.Positive(t, dp.Sum)
		attrs := metricAttrMap(dp.Attributes)
		seenErrorTypes = append(seenErrorTypes, attrs[string(otelsemconv.ErrorTypeKey)])
		assert.NotContains(t, attrs, string(otelsemconv.DBQueryTextKey))
	}
	assert.ElementsMatch(t, []any{
		"*errors.errorString",
		"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/semconv.customDBError",
	}, seenErrorTypes)
}

func TestDBClientOperationMetricAttrs(t *testing.T) {
	tests := []struct {
		name string
		req  DatabaseSqlRequest
		err  error
		want map[string]any
	}{
		{
			name: "ping on postgres",
			req: DatabaseSqlRequest{
				OpType:     "PING",
				Sql:        "ping",
				Endpoint:   "localhost:5432",
				DriverName: "postgres",
				DbName:     "reporting",
			},
			want: map[string]any{
				string(otelsemconv.DBSystemNameKey):    "postgresql",
				string(otelsemconv.DBOperationNameKey): "PING",
				string(otelsemconv.DBNamespaceKey):     "reporting",
				string(otelsemconv.ServerAddressKey):   "localhost",
				string(otelsemconv.ServerPortKey):      int64(5432),
			},
		},
		{
			name: "sqlite query omits server address and port",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "",
				DriverName: "sqlite3",
				DbName:     "local.db",
			},
			want: map[string]any{
				string(otelsemconv.DBSystemNameKey):    "sqlite",
				string(otelsemconv.DBOperationNameKey): "SELECT",
				string(otelsemconv.DBNamespaceKey):     "local.db",
			},
		},
		{
			name: "unix socket omits server port",
			req: DatabaseSqlRequest{
				OpType:     "COMMIT",
				Sql:        "COMMIT",
				Endpoint:   "unix:///tmp/mysql.sock",
				DriverName: "mysql",
				DbName:     "shop",
			},
			want: map[string]any{
				string(otelsemconv.DBSystemNameKey):    "mysql",
				string(otelsemconv.DBOperationNameKey): "COMMIT",
				string(otelsemconv.DBNamespaceKey):     "shop",
				string(otelsemconv.ServerAddressKey):   "/tmp/mysql.sock",
			},
		},
		{
			name: "empty operation and namespace omitted",
			req: DatabaseSqlRequest{
				OpType:     "",
				Sql:        "-- comment only",
				Endpoint:   UnknownServerAddress,
				DriverName: "sqlserver",
				DbName:     "",
			},
			want: map[string]any{
				string(otelsemconv.DBSystemNameKey):  "microsoft.sql_server",
				string(otelsemconv.ServerAddressKey): "unknown",
			},
		},
		{
			name: "error includes error.type",
			req: DatabaseSqlRequest{
				OpType:     "ROLLBACK",
				Sql:        "ROLLBACK",
				Endpoint:   "db.internal:3306",
				DriverName: "mysql",
				DbName:     "shop",
			},
			err: errors.New("tx aborted"),
			want: map[string]any{
				string(otelsemconv.DBSystemNameKey):    "mysql",
				string(otelsemconv.DBOperationNameKey): "ROLLBACK",
				string(otelsemconv.DBNamespaceKey):     "shop",
				string(otelsemconv.ServerAddressKey):   "db.internal",
				string(otelsemconv.ServerPortKey):      int64(3306),
				string(otelsemconv.ErrorTypeKey):       "*errors.errorString",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := DBClientOperationMetricAttrs(tt.req, tt.err)
			got := make(map[string]any, len(attrs))
			for _, attr := range attrs {
				got[string(attr.Key)] = attr.Value.AsInterface()
			}
			assert.Equal(t, tt.want, got)
			assert.NotContains(t, got, string(otelsemconv.DBQueryTextKey))
		})
	}
}

func TestClientMetrics_NilAndZeroSafety(t *testing.T) {
	req := DatabaseSqlRequest{
		OpType:     "SELECT",
		DriverName: "mysql",
		DbName:     "testdb",
	}

	assert.NotPanics(t, func() {
		var zero ClientMetrics
		zero.RecordOperationDuration(context.Background(), 0.01, req, nil)

		nilMeter := NewClientMetrics(nil)
		nilMeter.RecordOperationDuration(context.Background(), 0.01, req, nil)
	})

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	metrics := NewClientMetrics(mp.Meter("test"))
	var nilCtx context.Context
	assert.NotPanics(t, func() {
		metrics.RecordOperationDuration(nilCtx, 0.015, req, nil)
	})

	rm := collectMetrics(t, reader)
	hist := findHistogramMetric(t, rm, "db.client.operation.duration")
	require.Len(t, hist.DataPoints, 1)
	assert.Equal(t, uint64(1), hist.DataPoints[0].Count)
}

func TestNewClientMetrics_HistogramCreationError(t *testing.T) {
	prev := otel.GetErrorHandler()
	var handled []error
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		handled = append(handled, err)
	}))
	t.Cleanup(func() { otel.SetErrorHandler(prev) })

	wantErr := errors.New("histogram init failed")
	metrics := NewClientMetrics(failingHistogramMeter{err: wantErr})
	assert.Nil(t, metrics.operationDuration.Inst())
	require.Len(t, handled, 1)
	require.ErrorIs(t, handled[0], wantErr)
	assert.NotPanics(t, func() {
		metrics.RecordOperationDuration(context.Background(), 0.01, DatabaseSqlRequest{DriverName: "mysql"}, nil)
	})
}
