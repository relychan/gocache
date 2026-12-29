#!/bin/sh
# Starts servers for integration tests in one container:
# - $PORT: standalone with the password "secret"
# - $PORT+1..$PORT+3 and $PORT+6..$PORT+8: cluster of 3 primaries and 3 replicas
# - $PORT+4: primary monitored by the sentinel at $PORT+5 with the name "primary"
# Usage: start-servers.sh <redis|valkey> <port>
set -eu

NAME="$1"
PORT="$2"
cd /tmp

"$NAME-server" --port "$PORT" --requirepass secret --save "" --daemonize yes

if [ "$NAME" = valkey ]; then
  # Valkey supports numbered databases in the cluster mode, but only one is enabled by default.
  CLUSTER_ARGS="--cluster-databases 16"
else
  # Redis 8.12 refuses to start if the cluster bus does not use TLS, unless this is disabled.
  # It is safe here because bus ports are not published. Older versions do not support this option.
  CLUSTER_ARGS="--cluster-bus-port-protected-mode no"
fi

# Nodes that are stopped by failover tests restart after a delay, which is longer than
# the time that clients need to switch to the new primary.
run_cluster_node() {
  while true; do
    # shellcheck disable=SC2086
    "$NAME-server" --port "$1" $CLUSTER_ARGS --cluster-enabled yes --cluster-config-file "nodes-$1.conf" \
      --cluster-node-timeout 1000 --cluster-announce-ip 127.0.0.1 --protected-mode no --save "" \
      --repl-diskless-sync-delay 0 --loglevel warning || true
    sleep 15
  done
}

CLUSTER_NODES=""
for i in 1 2 3 6 7 8; do
  run_cluster_node $((PORT + i)) &
  CLUSTER_NODES="$CLUSTER_NODES 127.0.0.1:$((PORT + i))"
done

"$NAME-server" --port $((PORT + 4)) --protected-mode no --save "" --daemonize yes
printf 'port %s\nprotected-mode no\nsentinel monitor primary 127.0.0.1 %s 1\n' $((PORT + 5)) $((PORT + 4)) > sentinel.conf
"$NAME-server" sentinel.conf --sentinel --daemonize yes

for i in 0 1 2 3 4 5 6 7 8; do
  until "$NAME-cli" -p $((PORT + i)) ping > /dev/null 2>&1; do sleep 0.2; done
done

# shellcheck disable=SC2086
"$NAME-cli" --cluster create $CLUSTER_NODES --cluster-replicas 1 --cluster-yes
until "$NAME-cli" -p $((PORT + 1)) cluster info | grep -q cluster_state:ok; do sleep 0.2; done

# A replica can not take over before its first synchronization.
for i in 6 7 8; do
  until "$NAME-cli" -p $((PORT + i)) info replication | grep -q master_link_status:up; do sleep 0.2; done
done

touch /tmp/ready
exec sleep infinity
