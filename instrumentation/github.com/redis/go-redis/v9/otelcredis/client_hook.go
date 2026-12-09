// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v9

import (
	redis "github.com/redis/go-redis/v9"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/redis/go-redis/v9/otelcredis"
	instrumentationKey  = "REDIS"
)

// redisClientEnabler controls whether client instrumentation is enabled
type redisClientEnabler struct{}

func (g redisClientEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var redisEnabler = redisClientEnabler{}

// Ring and ClusterClient use redis.NewClient by default to create their node
// clients (unless overridden via RingOptions.NewClient or ClusterOptions.NewClient),
// so this hook instruments them too.
func afterNewRedisClientV9(ictx hook.HookContext, client *redis.Client) {
	if client == nil {
		return
	}
	opts := client.Options()
	client.AddHook(newOtelRedisHook(opts.Addr, opts.Network))
}

func afterNewFailOverRedisClientV9(call hook.HookContext, client *redis.Client) {
	if client == nil {
		return
	}
	// The hook cannot determine which pooled connection a command uses.
	client.AddHook(newOtelRedisHook("", ""))
}

func afterNewSentinelClientV9(call hook.HookContext, client *redis.SentinelClient) {
	if client == nil {
		return
	}
	var addr, network string
	if call != nil {
		if opt, ok := call.GetParam(0).(*redis.Options); ok && opt != nil {
			addr, network = opt.Addr, opt.Network
		}
	}
	client.AddHook(newOtelRedisHook(addr, network))
}

func afterClientConnV9(call hook.HookContext, conn *redis.Conn) {
	if conn == nil {
		return
	}
	var addr, network string
	if call != nil {
		if parent, ok := call.GetParam(0).(*redis.Client); ok && parent != nil {
			opts := parent.Options()
			addr, network = opts.Addr, opts.Network
		}
	}
	conn.AddHook(newOtelRedisHook(addr, network))
}

func afterClientWithTimeoutV9(ctx hook.HookContext, client *redis.Client) {
	afterNewRedisClientV9(ctx, client)
}
