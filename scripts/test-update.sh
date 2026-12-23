#!/usr/bin/env bash
# End-to-end test of the one-click update: installs a real panel with install.sh, then updates it
# from a mock GitHub. Changes the machine (service, /usr/local/bin, /var/lib), so it only runs in CI.
#   sudo env CI=true "PATH=$PATH" ./scripts/test-update.sh systemd|container
# SPDX-License-Identifier: AGPL-3.0-or-later
set -euo pipefail
MODE=${1:-systemd}
[ "${CI:-}" = true ] || { echo "only for CI (set CI=true on a throwaway machine)"; exit 1; }
cd "$(dirname "$0")/.."
T=$(mktemp -d)
ARCH=$(go env GOARCH)
BIN=ollamadeck-linux-$ARCH
API=http://127.0.0.1:9090/panel/api

build() { CGO_ENABLED=0 go build -ldflags "-X main.Version=$1" -o "$T/od-$1" .; }
# the container run starts from the former commercial edition, which has to move to the plain version
OLD=1.0.0
[ "$MODE" = container ] && OLD=1.0.0-commercial
build $OLD
build 1.0.1
release() { # release TAG FILE
  mkdir -p "$T/rel/$1"; cp "$2" "$T/rel/$1/$BIN"; (cd "$T/rel/$1" && sha256sum "$BIN" > SHA256SUMS)
}
release v1.0.1 "$T/od-1.0.1"
printf '#!/bin/sh\n[ "$1" = version ] && { echo 1.0.2; exit; }\necho "broken build"; exit 1\n' > "$T/broken"
release v1.0.2 "$T/broken"
release v1.0.3 "$T/od-1.0.1"; echo x >> "$T/rel/v1.0.3/$BIN"   # checksum mismatch

cat > "$T/mock.py" <<'PY'
import http.server, json, sys
root, name = sys.argv[1], sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path.startswith('/repos/'):
            tag = open(root + '/tag').read().strip()
            files = [{"name": n, "state": "uploaded"} for n in ("SHA256SUMS", name)]
            body = json.dumps([{"tag_name": tag, "assets": files, "body": ""}]).encode()
        else:
            body = open(root + '/rel/' + self.path.split('/releases/download/')[-1], 'rb').read()
        self.send_response(200); self.send_header('Content-Length', str(len(body))); self.end_headers()
        self.wfile.write(body)
http.server.ThreadingHTTPServer(('127.0.0.1', 7999), H).serve_forever()
PY
python3 "$T/mock.py" "$T" "$BIN" & MOCK=$!
trap 'kill $MOCK; rm -rf "$T"' EXIT

mkdir "$T/pkg"; cp "$T/od-$OLD" "$T/pkg/$BIN"; cp scripts/install.sh "$T/pkg/"
ARGS=(--skip-ollama --skip-cloudflared --no-quick-tunnel --bind 127.0.0.1)
[ "$MODE" = container ] && ARGS+=(--container)
bash "$T/pkg/install.sh" "${ARGS[@]}"
# re-run on a machine that remembers its former edition, with the old command
echo OLLAMADECK_CHANNEL=commercial >> /etc/ollamadeck/ollamadeck.env
bash "$T/pkg/install.sh" "${ARGS[@]}" --channel commercial
if grep -q OLLAMADECK_CHANNEL /etc/ollamadeck/ollamadeck.env; then echo "old channel setting left behind"; exit 1; fi
printf 'OLLAMADECK_UPDATE_API=http://127.0.0.1:7999\nOLLAMADECK_UPDATE_DL=http://127.0.0.1:7999\n' >> /etc/ollamadeck/ollamadeck.env
if [ "$MODE" = container ]; then
  kill "$(cat /var/lib/ollamadeck/ollamadeck.pid)"; while pgrep -f '^/usr/local/bin/ollamadeck serve' >/dev/null; do sleep 0.3; done
  rm -f /var/lib/ollamadeck/ollamadeck.pid; /usr/local/bin/ollamadeck-start
else
  systemctl restart ollamadeck
fi

call() { curl -s -m 10 -b "$T/jar" -c "$T/jar" -H 'X-OllamaDeck: 1' -H 'Content-Type: application/json' "$@"; }
for _ in $(seq 40); do call "$API/setup/status" >/dev/null && break; sleep 0.5; done
call -X POST "$API/setup" -d "{\"code\":\"$(cat /var/lib/ollamadeck/setup-code)\",\"username\":\"admin\",\"password\":\"password1\"}"
call -X POST "$API/auth/login" -d '{"username":"admin","password":"password1"}'

expect() { # expect TAG STATE VERSION: update to TAG, then check how it ended and what is running
  echo; echo "==> $1: expect $2, running $3"
  echo "$1" > "$T/tag"
  call -X POST "$API/update/check" -d '{}' >/dev/null
  call -X POST "$API/update/apply" -d "{\"tag\":\"$1\"}" > "$T/apply"
  local got=""
  for _ in $(seq 90); do
    sleep 1
    # the login session must survive the restart, or this stays empty
    got=$(call "$API/update" | python3 -c 'import json,sys
d=json.load(sys.stdin); s=d["status"]; print(s["state"], s["to"], d["version"])' 2>/dev/null || true)
    case "$got" in ""|running*) ;; *) break ;; esac
  done
  if [ "$got" != "$2 ${1#v} $3" ]; then
    echo "got: $got"; cat "$T/apply" /var/lib/ollamadeck-update/status.json; journalctl -u ollamadeck -u ollamadeck-update -n 60 --no-pager || true; exit 1
  fi
  [ "$(/usr/local/bin/ollamadeck version)" = "$3" ]
  [ ! -e /usr/local/bin/ollamadeck.update ]
  echo "ok"
}
expect v1.0.3 failed $OLD        # bad checksum: nothing is touched
expect v1.0.2 rolled_back $OLD   # does not start: the old version comes back
expect v1.0.1 success 1.0.1
bash "$T/pkg/install.sh" --uninstall --purge $([ "$MODE" = container ] && echo --container) >/dev/null
[ ! -e /var/lib/ollamadeck-update ] && [ ! -e /usr/local/bin/ollamadeck.prev ]
echo "all passed ($MODE)"
