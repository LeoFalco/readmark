#!/usr/bin/env bash
# Starts the Postgres used by the integration tests (or reuses it when it already runs) and prints
# the variable to export:
#
#   eval "$(scripts/test-db.sh)"
set -euo pipefail

name=readmark-test-db
port=55432
image=postgres:17-alpine

if [ "$(docker inspect -f '{{.State.Running}}' "$name" 2>/dev/null || true)" != "true" ]; then
	if docker inspect "$name" >/dev/null 2>&1; then
		docker start "$name" >/dev/null
	else
		docker run -d --name "$name" \
			-e POSTGRES_PASSWORD=postgres \
			-e POSTGRES_DB=readmark_test \
			-p "$port:5432" \
			"$image" >/dev/null
	fi
fi

for _ in $(seq 1 60); do
	# pg_isready answers during the init script too, so check with a real query on the TCP socket.
	if docker exec "$name" psql -h 127.0.0.1 -U postgres -d readmark_test -tAc 'SELECT 1' >/dev/null 2>&1; then
		echo "export READMARK_TEST_DATABASE_URL=postgres://postgres:postgres@localhost:$port/readmark_test?sslmode=disable"
		exit 0
	fi
	sleep 1
done

echo "Postgres in container $name did not become ready" >&2
exit 1
