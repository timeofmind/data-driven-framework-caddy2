#!/bin/bash
# The five nodes of the counters app, on this machine: ports 19101-19105 (HTTP)
# and 19201-19205 (between nodes), one SQLite database, everything under
# $WORK (default ./work, which git ignores).
#
#   nodes.sh build   build the handler (this checkout; GOWORK is honoured, to
#                    build against a framework checkout) and the load generator
#   nodes.sh fresh   stop, wipe the data, start five nodes, sign one account up
#   nodes.sh start   start the nodes (or those named: nodes.sh start "2 3")
#   nodes.sh stop    stop them
#   nodes.sh load    run the load (arguments go to it: -rounds 50 ...)
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
WORK=${WORK:-$HERE/work}
mkdir -p "$WORK"
case "${1:-}" in
build)
	(cd "$ROOT" && go build -o "$WORK/caddy" ./cmd/caddy) || exit 1
	(cd "$HERE/load" && GOWORK=off go build -o "$WORK/loadgen" .) || exit 1
	;;
stop)
	for i in 1 2 3 4 5; do
		[ -f "$WORK/n$i.pid" ] && kill "$(cat "$WORK/n$i.pid")" 2>/dev/null
		rm -f "$WORK/n$i.pid"
	done
	sleep 1
	;;
fresh)
	"$0" stop
	rm -rf "$WORK/data" "$WORK/logs" "$WORK/home" "$WORK/jar"
	[ -f "$WORK/token.key" ] || head -c 32 /dev/urandom | base64 > "$WORK/token.key"
	if [ ! -f "$WORK/certs/ca.crt" ]; then
		(cd "$ROOT" && go run github.com/timeofmind/data-driven-framework-go/cmd/ddframework cluster-certs \
			--dir "$WORK/certs" --node n1,n2,n3,n4,n5 --host 127.0.0.1) || exit 1
	fi
	"$0" start || exit 1
	# One account, signed up on the first node; its session is good on all five.
	T=$(curl -s -c "$WORK/jar" -b "$WORK/jar" http://127.0.0.1:19101/signup | grep -o 'name="_csrf" value="[^"]*"' | cut -d'"' -f4)
	curl -s -o /dev/null -w "signed up: %{http_code}\n" -c "$WORK/jar" -b "$WORK/jar" \
		--data-urlencode "_csrf=$T" --data-urlencode "email=load@example.com" \
		--data-urlencode "password_hash=load-test-password" --data-urlencode "password_confirm=load-test-password" \
		--data-urlencode "name=Load" http://127.0.0.1:19101/signup
	;;
start)
	mkdir -p "$WORK/data" "$WORK/logs" "$WORK/home"
	up() {
		for _ in $(seq 100); do curl -fs -o /dev/null "http://127.0.0.1:1910$1/api/v1/me" && return 0; sleep 0.2; done
		return 1
	}
	ok=0
	first=1
	for i in ${2:-1 2 3 4 5}; do
		mkdir -p "$WORK/data/n$i"
		FIVE_WORK=$WORK FIVE_APP=$HERE/app FIVE_DB=$WORK/data/five.sqlite FIVE_NODE=n$i FIVE_PORT=1910$i FIVE_LINK=1920$i \
			HOME=$WORK/home XDG_DATA_HOME=$WORK/home XDG_CONFIG_HOME=$WORK/home \
			setsid "$WORK/caddy" run --adapter caddyfile --config "$HERE/Caddyfile" >> "$WORK/logs/n$i.log" 2>&1 &
		echo $! > "$WORK/n$i.pid"
		# The first makes the tables of a new database before the rest open it:
		# SQLite takes one writer, and five making them at once do not all get in.
		if [ $first = 1 ]; then up "$i"; first=0; fi
	done
	for i in ${2:-1 2 3 4 5}; do
		if up "$i"; then echo "n$i up"; else echo "n$i DOWN (see $WORK/logs/n$i.log)"; ok=1; fi
	done
	exit $ok
	;;
load)
	shift
	"$WORK/loadgen" -jar "$WORK/jar" -log "$WORK/ops.jsonl" "$@"
	;;
*)
	sed -n 2,12p "$0"
	exit 2
	;;
esac
