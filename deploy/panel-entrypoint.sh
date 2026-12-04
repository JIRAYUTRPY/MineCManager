#!/bin/sh
set -eu
mkdir -p /data
chown mcm:mcm /data
chmod 700 /data
# Shared with the cloudflared service (same uid), which reads the tunnel token.
if [ -d /tunnel ]; then chown mcm:mcm /tunnel && chmod 700 /tunnel; fi
su-exec mcm /usr/local/bin/mcm-panel init
exec su-exec mcm /usr/local/bin/mcm-panel
