#!/usr/bin/env bash
set -euo pipefail

BIN="${1:-dist/hyperidm-linux-amd64}"
EXPECTED_VERSION="${2:-}"

if [[ ! -x "$BIN" ]]; then
  echo "Binary not found or not executable: $BIN" >&2
  exit 1
fi

PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
DATA_DIR="$(mktemp -d "${TMPDIR:-/tmp}/hyperidm-smoke-XXXXXX")"
BASE_URL="http://127.0.0.1:${PORT}"
PID=""

cleanup() {
  if [[ -n "$PID" ]] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT

"$BIN" --headless --port "$PORT" --data-dir "$DATA_DIR" &
PID=$!

HEALTH=""
for _ in $(seq 1 60); do
  if ! kill -0 "$PID" 2>/dev/null; then
    echo "HyperIDM exited prematurely" >&2
    wait "$PID" || exit $?
    exit 1
  fi
  if HEALTH="$(curl -fsS --max-time 2 "${BASE_URL}/api/health" 2>/dev/null)"; then
    break
  fi
  sleep 0.25
done

if [[ -z "$HEALTH" ]]; then
  echo "Timed out waiting for ${BASE_URL}/api/health" >&2
  exit 1
fi

echo "$HEALTH" | jq -e '.ok == true and .app == "HyperIDM"' >/dev/null
VERSION="$(echo "$HEALTH" | jq -r '.version')"
if [[ -n "$EXPECTED_VERSION" && "$VERSION" != "$EXPECTED_VERSION" ]]; then
  echo "Health version mismatch: got '${VERSION}', want '${EXPECTED_VERSION}'" >&2
  exit 1
fi

UI_HTML="$(curl -fsS --max-time 5 "${BASE_URL}/")"
grep -q "HyperIDM" <<<"$UI_HTML"

STATE="$(curl -fsS --max-time 5 "${BASE_URL}/api/state")"
echo "$STATE" | jq -e '.settings.closeToTray == true and .settings.autoCheckUpdates == true and (.queues | length) >= 2' >/dev/null

UPDATES="$(curl -fsS --max-time 5 "${BASE_URL}/api/updates")"
echo "$UPDATES" | jq -e '.currentVersion != ""' >/dev/null

PL_RESP="$(curl -fsS --max-time 10 -X POST -H "Content-Type: application/json" \
  -d '{"playlistTitle":"Smoke Test Playlist","formatId":"height:720","createSubdir":true,"prefixIndex":true,"startQueue":false,"items":[{"index":1,"url":"https://www.youtube.com/watch?v=smoke1","title":"Smoke One","durationSec":30},{"index":2,"url":"https://www.youtube.com/watch?v=smoke2","title":"Smoke Two","durationSec":45}]}' \
  "${BASE_URL}/api/downloads/playlist")"
echo "$PL_RESP" | jq -e '.count == 2' >/dev/null

for id in $(echo "$PL_RESP" | jq -r '.added[].id'); do
  curl -fsS --max-time 5 -X DELETE "${BASE_URL}/api/downloads/${id}?deleteFile=true" >/dev/null
done

curl -fsS --max-time 5 -X POST -H "Content-Type: application/json" -d '{}' "${BASE_URL}/api/app/shutdown" >/dev/null

# Wait up to 10s for graceful shutdown
EXIT_OK=0
for _ in $(seq 1 40); do
  if ! kill -0 "$PID" 2>/dev/null; then
    wait "$PID"
    RC=$?
    if [[ "$RC" -ne 0 ]]; then
      echo "HyperIDM exited with non-zero code $RC" >&2
      exit 1
    fi
    EXIT_OK=1
    break
  fi
  sleep 0.25
done
if [[ "$EXIT_OK" -ne 1 ]]; then
  echo "HyperIDM did not exit cleanly within 10s after /api/app/shutdown" >&2
  exit 1
fi
PID=""

if [[ ! -s "${DATA_DIR}/state.json" ]]; then
  echo "Expected persisted state.json at ${DATA_DIR}/state.json" >&2
  exit 1
fi

echo "Linux headless smoke test PASSED (version=${VERSION}, port=${PORT})"
