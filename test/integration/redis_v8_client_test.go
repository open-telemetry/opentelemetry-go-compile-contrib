// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestRedisV8Client(t *testing.T) {
	t.Parallel()

	testutil.Build(t, "", "redisv8client", "go", "build", "-a")

	assertRedisV8ClientSpans(t)
	assertRedisV8SentinelSpans(t)
	assertRedisV8FailoverSpans(t)
	assertRedisV8RingSpans(t)
	assertRedisV8ClusterSpans(t)
}

func assertRedisV8ClientSpans(t *testing.T) {
	t.Helper()

	f := testutil.NewTestFixture(t)
	srv := StartRedisServer(t)

	output := f.Run("redisv8client", "-addr="+srv.Addr())
	require.Contains(t, output, "testvalue")

	var setSpans, getSpans, delSpans []ptrace.Span
	for _, span := range testutil.AllSpans(f.Traces()) {
		if !testutil.IsClient(span) {
			continue
		}
		switch testutil.Attrs(span)["db.operation.name"] {
		case "set":
			setSpans = append(setSpans, span)
		case "get":
			getSpans = append(getSpans, span)
		case "del":
			delSpans = append(delSpans, span)
		}
	}

	require.Len(t, setSpans, 1, "expected exactly one SET span")
	testutil.RequireRedisClientSemconv(t, setSpans[0], "set", srv.Addr(), "set testkey ?")

	require.Len(t, getSpans, 2, "client GET and Conn GET should each produce one span")
	for _, query := range []string{"get testkey", "get connkey"} {
		var matched []ptrace.Span
		for _, span := range getSpans {
			if testutil.HasAttribute("db.query.text", query)(span) {
				matched = append(matched, span)
			}
		}
		require.Len(t, matched, 1, "expected one span for %s", query)
		testutil.RequireRedisClientSemconv(t, matched[0], "get", srv.Addr(), query)
	}

	require.Len(t, delSpans, 1, "expected exactly one DEL span")
	testutil.RequireRedisClientSemconv(t, delSpans[0], "del", srv.Addr(), "del testkey")
}

func assertRedisV8SentinelSpans(t *testing.T) {
	t.Helper()

	f := testutil.NewTestFixture(t)
	srv := StartRedisServer(t)
	f.Run("redisv8client", "-mode=sentinel", "-addr="+srv.Addr())

	var pingSpans []ptrace.Span
	for _, span := range testutil.AllSpans(f.Traces()) {
		if testutil.IsClient(span) && testutil.HasAttribute("db.operation.name", "ping")(span) {
			pingSpans = append(pingSpans, span)
		}
	}
	require.Len(t, pingSpans, 1)
	testutil.RequireRedisClientSemconv(t, pingSpans[0], "ping", srv.Addr(), "ping")
}

func assertRedisV8FailoverSpans(t *testing.T) {
	t.Helper()

	f := testutil.NewTestFixture(t)
	first := StartRedisServer(t)
	second := StartRedisServer(t)
	sentinel := StartRedisServer(t)
	require.NoError(t, first.Set("before", "first"))
	require.NoError(t, second.Set("after", "second"))
	firstHost, firstPort, err := net.SplitHostPort(first.Addr())
	require.NoError(t, err)
	secondHost, secondPort, err := net.SplitHostPort(second.Addr())
	require.NoError(t, err)
	var switched atomic.Bool
	require.NoError(t, sentinel.Server().Register("SENTINEL", func(peer *server.Peer, _ string, args []string) {
		if len(args) == 0 {
			peer.WriteError("ERR missing subcommand")
			return
		}
		switch strings.ToLower(args[0]) {
		case "get-master-addr-by-name":
			host, port := firstHost, firstPort
			if switched.Load() {
				host, port = secondHost, secondPort
			}
			peer.WriteLen(2)
			peer.WriteBulk(host)
			peer.WriteBulk(port)
		case "sentinels":
			peer.WriteLen(0)
		default:
			peer.WriteError("ERR unknown sentinel subcommand")
		}
	}))
	require.NoError(t, sentinel.Server().Register("SWITCH", func(peer *server.Peer, _ string, _ []string) {
		switched.Store(true)
		first.Close()
		peer.WriteOK()
	}))

	output := f.Run("redisv8client", "-mode=failover", "-addr="+sentinel.Addr())
	require.Contains(t, output, "first")
	require.Contains(t, output, "second")

	for _, query := range []string{"get before", "get after", "ping", "pipeline ping/"} {
		var matches []ptrace.Span
		for _, span := range testutil.AllSpans(f.Traces()) {
			if testutil.IsClient(span) && testutil.HasAttribute("db.query.text", query)(span) {
				matches = append(matches, span)
			}
		}
		require.Len(t, matches, 1, "expected one span for %s", query)
		attrs := testutil.Attrs(matches[0])
		require.NotContains(t, attrs, "server.address")
		require.NotContains(t, attrs, "server.port")
	}
}

func assertRedisV8RingSpans(t *testing.T) {
	t.Helper()

	f := testutil.NewTestFixture(t)
	shard0 := StartRedisServer(t)
	shard1 := StartRedisServer(t)

	f.Run("redisv8client", "-mode=ring", "-addr="+shard0.Addr(), "-addr2="+shard1.Addr())

	for _, srv := range []*miniredis.Miniredis{shard0, shard1} {
		_, port, err := net.SplitHostPort(srv.Addr())
		require.NoError(t, err)
		wantPort, err := strconv.Atoi(port)
		require.NoError(t, err)

		var shardPingSpans []ptrace.Span
		for _, s := range testutil.AllSpans(f.Traces()) {
			if testutil.IsClient(s) &&
				testutil.HasAttribute("db.operation.name", "ping")(s) &&
				testutil.HasAttribute("server.port", int64(wantPort))(s) {
				shardPingSpans = append(shardPingSpans, s)
			}
		}
		require.Len(t, shardPingSpans, 1, "expected exactly one ping span for shard at port %d", wantPort)
		testutil.RequireRedisClientSemconv(t, shardPingSpans[0], "ping", srv.Addr(), "ping")
	}
}

func assertRedisV8ClusterSpans(t *testing.T) {
	t.Helper()

	f := testutil.NewTestFixture(t)
	srv := StartRedisServer(t)

	f.Run("redisv8client", "-mode=cluster", "-addr="+srv.Addr())

	var getSpans []ptrace.Span
	for _, s := range testutil.AllSpans(f.Traces()) {
		if testutil.IsClient(s) && testutil.HasAttribute("db.operation.name", "get")(s) {
			getSpans = append(getSpans, s)
		}
	}
	require.Len(t, getSpans, 1, "expected exactly one span for cluster command")
	testutil.RequireRedisClientSemconv(t, getSpans[0], "get", srv.Addr(), "get clusterkey")
}
