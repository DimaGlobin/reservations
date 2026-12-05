#!/bin/sh
set -eu
URL="${READY_URL:-${BASE_URL:-http://app:8000}/readyz}"
TIMEOUT="${READY_TIMEOUT:-120}"

start=$(date +%s)
until wget -q -O /dev/null "$URL"; do
  if [ $(( $(date +%s) - start )) -ge "$TIMEOUT" ]; then
    echo "readyz: no 200 from $URL after ${TIMEOUT}s, aborting"
    exit 1
  fi
  echo "readyz: waiting for $URL ..."
  sleep 2
done

echo "readyz: 200 OK, starting k6 (profile=${PROFILE:-baseline})"
exec k6 run "$@"
