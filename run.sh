#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

arm=${1:-}
shift || true
case "$arm" in
  heap17)   service=pg17-oriole image=orioledb/orioledb:latest-pg17 port=55432 am=heap ;;
  oriole17) service=pg17-oriole image=orioledb/orioledb:latest-pg17 port=55432 am=orioledb ;;
  heap19)   service=pg19        image=postgres:19                   port=55433 am=heap ;;
  *) echo "usage: $0 heap17|oriole17|heap19 [queuebench flags]" >&2; exit 2 ;;
esac

trap 'docker compose down --volumes >/dev/null 2>&1' EXIT
docker compose down --volumes >/dev/null 2>&1
docker compose up --detach --wait "$service"

mkdir -p results
run="results/$arm-$(date -u +%Y%m%dT%H%M%SZ)"
{
  docker compose exec -T "$service" psql -U postgres -Atc 'SELECT version()'
  docker image inspect --format '{{join .RepoDigests " "}}' "$image"
  echo "flags: -am $am $*"
} > "$run.txt"

go run . -dsn "postgres://postgres:bench@localhost:$port/postgres" -am "$am" -out "$run.csv" "$@"
