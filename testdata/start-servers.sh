#!/bin/sh
# Starts servers for integration tests in one container:
# - $PORT: standalone with the password "secret"
# - $PORT+1..$PORT+3: cluster of 3 primaries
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

for i in 1 2 3; do
  port=$((PORT + i))
  # shellcheck disable=SC2086
  "$NAME-server" --port "$port" $CLUSTER_ARGS --cluster-enabled yes --cluster-config-file "nodes-$port.conf" \
    --cluster-announce-ip 127.0.0.1 --protected-mode no --save "" --daemonize yes
done

"$NAME-server" --port $((PORT + 4)) --protected-mode no --save "" --daemonize yes
printf 'port %s\nprotected-mode no\nsentinel monitor primary 127.0.0.1 %s 1\n' $((PORT + 5)) $((PORT + 4)) > sentinel.conf
"$NAME-server" sentinel.conf --sentinel --daemonize yes

for i in 0 1 2 3 4 5; do
  until "$NAME-cli" -p $((PORT + i)) ping > /dev/null 2>&1; do sleep 0.2; done
done

"$NAME-cli" --cluster create "127.0.0.1:$((PORT + 1))" "127.0.0.1:$((PORT + 2))" "127.0.0.1:$((PORT + 3))" --cluster-yes
until "$NAME-cli" -p $((PORT + 1)) cluster info | grep -q cluster_state:ok; do sleep 0.2; done

touch /tmp/ready
exec sleep infinity
