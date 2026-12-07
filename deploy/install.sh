#!/usr/bin/env bash
set -euo pipefail

ROLE="agent"
MODE="container"
BIN_DIR="/usr/local/bin"
SYSTEMD_DIR="/etc/systemd/system"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

usage() {
  cat <<EOF
Usage: $0 [--role hub|agent|proxy] [--mode container|binary] [--bin-dir /usr/local/bin]

Installs PierWard components or systemd units on Linux hosts.
Options:
  --role   hub | agent | proxy   (default: agent)
  --mode   container | binary    (default: container for agent, binary for proxy/hub)
  --bin-dir PATH                 Binary install path (default: /usr/local/bin)
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --role)
      ROLE="${2:-}"
      shift 2
      ;;
    --mode)
      MODE="${2:-}"
      shift 2
      ;;
    --bin-dir)
      BIN_DIR="${2:-}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

case "$ROLE" in
  hub|agent|proxy) ;;
  *)
    echo "Invalid --role '$ROLE' (expected hub, agent, or proxy)" >&2
    exit 1
    ;;
esac

if [[ "$ROLE" == "agent" && "$MODE" == "container" ]]; then
  echo "[pierward] Recommended primary Agent installation is containerized (Variante A Self-Update):"
  cat <<'EOF'
docker run -d \
  --name pierward-agent \
  --restart unless-stopped \
  --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v pierward_agent_data:/data \
  -v /opt/pierward/stacks:/opt/pierward/stacks \
  -v /proc:/host/proc:ro \
  -e PIERWARD_HUB_URL="wss://<HUB_HOST>/api/v1/agent/ws" \
  -e PIERWARD_AGENT_ID="<AGENT_ID>" \
  -e PIERWARD_ENROLL_TOKEN="<ENROLL_TOKEN>" \
  ghcr.io/wareskop/pierward-agent:latest
EOF
  exit 0
fi

BIN_NAME="pierward-${ROLE}"
SRC_BIN="${ROOT_DIR}/bin/${BIN_NAME}"
if [[ ! -x "$SRC_BIN" ]]; then
  echo "Expected compiled binary at $SRC_BIN (build first with 'make build')." >&2
  exit 1
fi

install -d -m 0755 "$BIN_DIR" "/etc/pierward" "/var/lib/pierward/${ROLE}"
install -m 0755 "$SRC_BIN" "${BIN_DIR}/${BIN_NAME}"

UNIT_SRC="${SCRIPT_DIR}/systemd/${BIN_NAME}.service"
UNIT_DST="${SYSTEMD_DIR}/${BIN_NAME}.service"
if [[ -f "$UNIT_SRC" ]]; then
  install -m 0644 "$UNIT_SRC" "$UNIT_DST"
  echo "[pierward] Installed ${BIN_DIR}/${BIN_NAME} and ${UNIT_DST}"
  echo "[pierward] Configure /etc/pierward/${ROLE}.env and enable via: systemctl daemon-reload && systemctl enable --now ${BIN_NAME}"
fi
