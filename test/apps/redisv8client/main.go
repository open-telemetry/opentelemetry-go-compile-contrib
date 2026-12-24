// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal go-redis v8 client for integration testing.
// This client is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"time"

	"github.com/go-redis/redis/v8"
)

var (
	addr  = flag.String("addr", "localhost:6379", "The Redis server address")
	mode  = flag.String("mode", "client", "Which client to use: client, sentinel, failover, ring or cluster")
	addr2 = flag.String("addr2", "", "In ring mode, a shard address to add with SetAddrs")
)

func main() {
	flag.Parse()

	ctx := context.Background()

	switch *mode {
	case "client":
		runClient(ctx)
	case "sentinel":
		runSentinel(ctx)
	case "failover":
		runFailover(ctx)
	case "ring":
		runRing(ctx)
	case "cluster":
		runCluster(ctx)
	default:
		log.Fatalf("unknown mode %q", *mode)
	}
}

func runClient(ctx context.Context) {
	rdb := redis.NewClient(&redis.Options{
		Addr: *addr,
	})
	defer rdb.Close()

	if err := rdb.Set(ctx, "testkey", "testvalue", 0).Err(); err != nil {
		log.Print("failed to set key: ", err)
		return
	}

	val, err := rdb.WithTimeout(time.Minute).Get(ctx, "testkey").Result()
	if err != nil {
		log.Print("failed to get key: ", err)
		return
	}

	conn := rdb.Conn(ctx)
	defer func() { _ = conn.Close() }()
	connVal, err := conn.Get(ctx, "connkey").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		log.Print("failed to get key via Conn: ", err)
		return
	}

	if delErr := rdb.WithTimeout(time.Minute).Del(ctx, "testkey").Err(); delErr != nil {
		log.Print("failed to del key: ", delErr)
		return
	}
	slog.Info("GET", "key", "testkey", "value", val)
	slog.Info("CONN GET", "key", "connkey", "value", connVal)
}

func runSentinel(ctx context.Context) {
	client := redis.NewSentinelClient(&redis.Options{Addr: *addr})
	defer client.Close()
	if err := client.Ping(ctx).Err(); err != nil {
		log.Fatalf("failed to ping sentinel: %v", err)
	}
}

func runFailover(ctx context.Context) {
	client := redis.NewFailoverClient(&redis.FailoverOptions{MasterName: "mymaster", SentinelAddrs: []string{*addr}})
	defer client.Close()
	before, err := client.Get(ctx, "before").Result()
	if err != nil {
		log.Fatalf("failed to get before failover: %v", err)
	}
	pipe := client.Pipeline()
	pipe.Ping(ctx)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Fatalf("failed to execute pipeline: %v", err)
	}
	conn := client.Conn(ctx)
	if err := conn.Ping(ctx).Err(); err != nil {
		log.Fatalf("failed to ping via Conn: %v", err)
	}
	_ = conn.Close()
	control := redis.NewClient(&redis.Options{Addr: *addr})
	defer control.Close()
	if err := control.Do(ctx, "switch").Err(); err != nil {
		log.Fatalf("failed to switch master: %v", err)
	}
	after, err := client.Get(ctx, "after").Result()
	if err != nil {
		log.Fatalf("failed to get after failover: %v", err)
	}
	slog.Info("FAILOVER", "before", before, "after", after)
}

func runRing(ctx context.Context) {
	addrs := map[string]string{"shard0": *addr}
	if *addr2 != "" {
		addrs["shard1"] = *addr2
	}
	ring := redis.NewRing(&redis.RingOptions{
		Addrs:              addrs,
		HeartbeatFrequency: time.Hour,
	})
	defer ring.Close()

	pingShards(ctx, ring)
	slog.Info("RING PING")
}

func pingShards(ctx context.Context, ring *redis.Ring) {
	err := ring.ForEachShard(ctx, func(ctx context.Context, shard *redis.Client) error {
		return shard.Ping(ctx).Err()
	})
	if err != nil {
		log.Fatalf("failed to ping ring shards: %v", err)
	}
}

func runCluster(ctx context.Context) {
	cluster := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs: []string{*addr},
	})
	defer cluster.Close()

	err := cluster.Get(ctx, "clusterkey").Err()
	if err != nil && !errors.Is(err, redis.Nil) {
		log.Fatalf("failed to get key via cluster: %v", err)
	}
	slog.Info("CLUSTER GET", "key", "clusterkey")
}
