#!/bin/sh
# Dev only: rebuild and restart the Panel whenever the mounted source changes.
# A failed build keeps the previous Panel running. Never use in production.
set -eu
mkdir -p /data /opt/mcm/tmp
export GOTMPDIR=/opt/mcm/tmp  # /tmp is a small tmpfs
chown mcm:mcm /data
chmod 700 /data
if [ -d /tunnel ]; then chown mcm:mcm /tunnel && chmod 700 /tunnel; fi  # shared with cloudflared
pid=''
stamp() {
  find /src/cmd /src/internal /src/go.mod /src/go.sum -type f \
    \( -name '*.go' -o -name '*.html' -o -name '*.js' -o -name '*.css' -o -name '*.py' -o -name 'go.mod' -o -name 'go.sum' \) \
    ! -name '*_test.go' -exec stat -c '%n %Y %s' {} + | sort | md5sum
}
stop() { if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then kill "$pid"; wait "$pid" || true; fi; pid=''; }
trap 'stop; exit 0' TERM INT
build() {
  echo "[dev] building Panel…"
  start=$(date +%s)
  # Agent bundle the Panel ships to Fleet VMs (MCM_AGENT_BUNDLE); a locally built bridge jar joins it.
  mkdir -p /opt/mcm/agent
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-X main.version=dev-$(date +%Y%m%d%H%M)" -o /opt/mcm/agent/mcm-vm-agent-linux-$arch ./cmd/vm-agent || echo "[dev] vm-agent $arch build failed"
  done
  rm -f /opt/mcm/agent/mcm-agent-linux-*
  jar=$(ls /src/paper-bridge/target/mcm-paper-bridge-*.jar 2>/dev/null | head -n 1)
  if [ -n "$jar" ]; then cp "$jar" /opt/mcm/agent/MineCManagerBridge.jar; else rm -f /opt/mcm/agent/MineCManagerBridge.jar; fi
  if go build -o /opt/mcm/mcm-panel.new ./cmd/panel; then
    stop
    mv /opt/mcm/mcm-panel.new /opt/mcm/mcm-panel
    su-exec mcm /opt/mcm/mcm-panel init
    su-exec mcm /opt/mcm/mcm-panel &
    pid=$!
    echo "[dev] Panel restarted in $(($(date +%s) - start))s (pid $pid)"
  else
    echo "[dev] build failed; previous Panel keeps running"
  fi
}
last=$(stamp)
build
while :; do
  sleep 1 &
  wait $!
  now=$(stamp)
  if [ "$now" != "$last" ]; then last=$now; build; fi
  if [ -n "$pid" ] && ! kill -0 "$pid" 2>/dev/null; then echo "[dev] Panel exited; waiting for a source change"; pid=''; fi
done
