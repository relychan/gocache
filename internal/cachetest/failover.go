package cachetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/relychan/gocache"
)

const (
	failoverKeys    = 300
	failoverTimeout = 40 * time.Second
)

var errClusterNotReady = errors.New("cluster is not ready")

// clusterNode is a line of the CLUSTER NODES command.
type clusterNode struct {
	id       string
	address  string
	flags    string
	masterID string
	linked   bool
}

func (n clusterNode) isPrimary() bool { return strings.Contains(n.flags, "master") }
func (n clusterNode) isHealthy() bool { return n.linked && !strings.Contains(n.flags, "fail") }

// RunClusterFailover crashes a primary of a real cluster that has 3 primaries and 3 replicas,
// and verifies that the cache recovers without losing values.
func RunClusterFailover(
	t *testing.T,
	address string,
	newCache func(t *testing.T, keyPrefix string) gocache.Cache[string],
) {
	t.Helper()

	ctx := context.Background()

	waitForCluster(t, address)

	cache := newCache(t, "failover-"+strconv.FormatInt(time.Now().UnixNano(), 36))

	for i := range failoverKeys {
		assertResult(t, "Set", true)(cache.Set(ctx, strconv.Itoa(i), strconv.Itoa(i)))
	}

	// Replication is asynchronous. The replica must have all values before the crash.
	waitForCluster(t, address)

	victim := crashPrimary(t, address)
	crashedAt := time.Now()

	// The crashed node must rejoin, so the cluster is ready for the next test.
	defer waitForCluster(t, address)

	failures := waitForValues(t, cache)
	t.Logf(
		"%s crashed: recovered after %s with %d failed calls",
		victim.address,
		time.Since(crashedAt),
		failures,
	)

	if failures == 0 {
		t.Error("expected failed calls after the crash, the test did not interrupt the cluster")
	}

	assertPromoted(t, address, victim)

	// The crashed node is still down, but writes and Clear must work.
	for i := range failoverKeys {
		assertResult(t, "Replace", false)(cache.Set(ctx, strconv.Itoa(i), "new"))
	}

	assertHit(t, cache, "0", "new")

	err := cache.Clear(ctx)
	if err != nil {
		t.Fatalf("Clear() after the failover: %s", err)
	}

	for i := range failoverKeys {
		assertMiss(t, cache, strconv.Itoa(i))
	}
}

// waitForValues reads all keys until every read succeeds, and returns the number of failed reads.
// An outage must be reported as an error, never as a miss or a wrong value.
func waitForValues(t *testing.T, cache gocache.Cache[string]) int {
	t.Helper()

	failures := 0

	for start := time.Now(); time.Since(start) < failoverTimeout; time.Sleep(20 * time.Millisecond) {
		failed := false

		for i := range failoverKeys {
			key := strconv.Itoa(i)

			value, err := cache.Get(context.Background(), key)
			if errors.Is(err, gocache.ErrCacheMiss) || (err == nil && value != key) {
				t.Fatalf("Get(%q) during the failover: got (%q, %v)", key, value, err)
			}

			if err != nil {
				failures++
				failed = true

				break
			}
		}

		// The first passes may finish before the crash is noticed.
		if !failed && (failures > 0 || time.Since(start) > 10*time.Second) {
			return failures
		}
	}

	t.Fatalf("cache did not recover within %s", failoverTimeout)

	return failures
}

func crashPrimary(t *testing.T, address string) clusterNode {
	t.Helper()

	nodes, err := clusterNodes(address)
	if err != nil {
		t.Fatal(err)
	}

	// Keep the node of the seed address, which is used to inspect the cluster.
	index := slices.IndexFunc(nodes, func(node clusterNode) bool {
		return node.isPrimary() && node.address != address
	})
	if index < 0 {
		t.Fatal("no primary to crash")
	}

	client := newAdminClient(nodes[index].address)
	defer func() { _ = client.Close() }()

	// The connection is closed without a reply if the command succeeds.
	err = client.Do(context.Background(), "shutdown", "nosave", "now", "force").Err()
	if _, ok := errors.AsType[redis.Error](err); ok {
		t.Fatalf("failed to stop %s: %s", nodes[index].address, err)
	}

	return nodes[index]
}

func assertPromoted(t *testing.T, address string, victim clusterNode) {
	t.Helper()

	nodes, err := clusterNodes(address)
	if err != nil {
		t.Fatal(err)
	}

	primaries := 0

	for _, node := range nodes {
		if !node.isPrimary() || !node.isHealthy() {
			continue
		}

		primaries++
	}

	// Otherwise, the client may have waited for the node instead of switching to the new primary.
	if !slices.ContainsFunc(nodes, func(node clusterNode) bool {
		return node.id == victim.id && !node.isHealthy()
	}) {
		t.Errorf("%s restarted before the cache recovered", victim.address)
	}

	if primaries != 3 {
		t.Errorf("healthy primaries: got %d, want 3", primaries)
	}
}

// waitForCluster waits until all nodes are healthy and replicas have the same number of keys as their primaries.
func waitForCluster(t *testing.T, address string) {
	t.Helper()

	var err error

	for start := time.Now(); time.Since(start) < failoverTimeout; time.Sleep(100 * time.Millisecond) {
		err = checkCluster(address)
		if err == nil {
			return
		}
	}

	t.Fatal(err)
}

func checkCluster(address string) error {
	nodes, err := clusterNodes(address)
	if err != nil {
		return err
	}

	sizes := map[string]int64{}
	replicas := 0

	for _, node := range nodes {
		if !node.isHealthy() {
			return fmt.Errorf("%w: %s is %s", errClusterNotReady, node.address, node.flags)
		}

		size, err := checkNode(node)
		if err != nil {
			return err
		}

		sizes[node.id] = size
	}

	for _, node := range nodes {
		if node.isPrimary() {
			continue
		}

		replicas++

		if sizes[node.id] != sizes[node.masterID] {
			return fmt.Errorf("%w: %s is not in sync", errClusterNotReady, node.address)
		}
	}

	if len(nodes) != 6 || replicas != 3 {
		return fmt.Errorf("%w: %d nodes, %d replicas", errClusterNotReady, len(nodes), replicas)
	}

	return nil
}

// checkNode returns the number of keys. It returns an error if a replica is not connected to its primary,
// because the replica can not take over in that state.
func checkNode(node clusterNode) (int64, error) {
	ctx := context.Background()

	client := newAdminClient(node.address)
	defer func() { _ = client.Close() }()

	if !node.isPrimary() {
		info, err := client.Info(ctx, "replication").Result()
		if err != nil {
			return 0, err
		}

		if !strings.Contains(info, "master_link_status:up") {
			return 0, fmt.Errorf("%w: %s is not replicating", errClusterNotReady, node.address)
		}
	}

	return client.DBSize(ctx).Result()
}

func clusterNodes(address string) ([]clusterNode, error) {
	client := newAdminClient(address)
	defer func() { _ = client.Close() }()

	output, err := client.ClusterNodes(context.Background()).Result()
	if err != nil {
		return nil, err
	}

	var nodes []clusterNode

	for line := range strings.Lines(output) {
		// <id> <ip:port@cport,hostname> <flags> <master> <ping-sent> <pong-recv> <config-epoch> <link-state> <slot>...
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}

		nodeAddress, _, _ := strings.Cut(fields[1], "@")

		nodes = append(nodes, clusterNode{
			id:       fields[0],
			address:  nodeAddress,
			flags:    fields[2],
			masterID: fields[3],
			linked:   fields[7] == "connected",
		})
	}

	return nodes, nil
}

func newAdminClient(address string) *redis.Client {
	return redis.NewClient(&redis.Options{Addr: address, MaxRetries: -1})
}
