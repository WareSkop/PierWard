package hub

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"pierward/internal/updater"
)

const defaultProxyReleaseRepo = "https://github.com/WareSkop/PierWard"

func normalizeInstallArch(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "amd64", "x86_64":
		return "amd64", nil
	case "arm64", "aarch64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported linux proxy architecture %q (supported: amd64, arm64)", raw)
	}
}

func hubHTTPBaseFromRequest(publicURL string, r *http.Request) string {
	wsURL := buildAgentWSURL(publicURL, r)
	if u, err := url.Parse(wsURL); err == nil {
		if isPlaceholderHubHost(u.Hostname()) && r != nil && strings.TrimSpace(r.Host) != "" {
			wsURL = buildAgentWSURL("", r)
		}
	}
	base := strings.TrimSuffix(wsURL, "/api/v1/agent/ws")
	switch {
	case strings.HasPrefix(base, "wss://"):
		return "https://" + strings.TrimPrefix(base, "wss://")
	case strings.HasPrefix(base, "ws://"):
		return "http://" + strings.TrimPrefix(base, "ws://")
	default:
		return base
	}
}

func (s *Server) resolveProxyRelease(ctx context.Context) (updater.GitHubRelease, error) {
	var cfg SystemUpdateConfigRecord
	if s.store != nil {
		if loaded, err := s.store.GetSystemUpdateConfig(ctx); err == nil {
			cfg = loaded
		}
	}
	if rel := parseCachedRelease(cfg); rel != nil && len(rel.Assets) > 0 {
		return *rel, nil
	}

	repo := strings.TrimSpace(cfg.GitHubRepo)
	if repo == "" {
		repo = strings.TrimSpace(s.cfg.DefaultReleaseRepo)
	}
	if repo == "" {
		repo = defaultProxyReleaseRepo
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rel, err := s.releaseClient().FetchLatestRelease(fetchCtx, repo)
	if err != nil {
		return updater.GitHubRelease{}, fmt.Errorf("fetch release metadata from %s: %w", repo, err)
	}
	return rel, nil
}

func (s *Server) handleDownloadProxyBinary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET or HEAD required", nil)
		return
	}
	arch, err := normalizeInstallArch(r.URL.Query().Get("arch"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ARCH", err.Error(), nil)
		return
	}
	assetName := fmt.Sprintf("pierward-proxy-linux-%s", arch)

	rel, err := s.resolveProxyRelease(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "RELEASE_UNAVAILABLE", err.Error(), nil)
		return
	}
	localPath, shaHex, err := s.ensureReleaseAssetCached(r.Context(), rel, assetName)
	if err != nil {
		writeError(w, http.StatusBadGateway, "ASSET_NOT_AVAILABLE", err.Error(), nil)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	if shaHex != "" {
		w.Header().Set("X-Checksum-SHA256", shaHex)
	}
	if rel.TagName != "" {
		w.Header().Set("X-PierWard-Version", rel.TagName)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, assetName))
	http.ServeFile(w, r, localPath)
}

func bashSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (s *Server) handleInstallProxyScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET or HEAD required", nil)
		return
	}
	hubHTTPBase := hubHTTPBaseFromRequest(s.cfg.PublicHubURL, r)
	hubWSBase := strings.Replace(strings.Replace(hubHTTPBase, "https://", "wss://", 1), "http://", "ws://", 1)
	defaultHubHostPort := ""
	defaultHubTLS := "n"
	if u, err := url.Parse(hubHTTPBase); err == nil {
		defaultHubHostPort = u.Host
		if strings.EqualFold(u.Scheme, "https") {
			defaultHubTLS = "y"
		}
	}
	if defaultHubHostPort == "" {
		defaultHubHostPort = "127.0.0.1:8090"
	}

	script := renderLinuxProxyInstallScript(hubHTTPBase, hubWSBase+"/api/v1/proxy/ws", defaultHubHostPort, defaultHubTLS)
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(script))
}

func renderLinuxProxyInstallScript(defaultHubHTTP, defaultHubWS, defaultHubHostPort, defaultHubTLS string) string {
	return fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail

# PierWard Linux Proxy-Agent Interactive Installer & Upgrader
# Downloaded from Hub: %s

DEFAULT_HUB_HTTP=%s
DEFAULT_HUB_WS=%s
DEFAULT_HUB_HOST_PORT=%s
DEFAULT_HUB_TLS=%s

BIN_DIR="/opt/pierward/bin"
BIN_PATH="${BIN_DIR}/pierward-proxy"
LEGACY_BIN_PATH="/usr/local/bin/pierward-proxy"
ENV_FILE="/etc/pierward/proxy.env"
SERVICE_FILE="/etc/systemd/system/pierward-proxy.service"
SERVICE_USER="pierward"

if [[ "${EUID}" -ne 0 ]]; then
  echo "[error] Please run this installer as root (e.g. curl -fsSL ${DEFAULT_HUB_HTTP}/api/v1/install/proxy.sh | sudo bash)" >&2
  exit 1
fi

if ! command -v systemctl >/dev/null 2>&1; then
  echo "[error] systemd (systemctl) is required for this Linux installer." >&2
  exit 1
fi

if ! command -v curl >/dev/null 2>&1; then
  echo "[error] curl is required to download pierward-proxy from the Hub." >&2
  exit 1
fi

UNAME_M="$(uname -m)"
case "${UNAME_M}" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "[error] Unsupported CPU architecture: ${UNAME_M} (supported: x86_64/amd64, aarch64/arm64)" >&2
    exit 1
    ;;
esac

TTY_IN="/dev/tty"
HAS_TTY=0
if [[ -r "${TTY_IN}" && -w "${TTY_IN}" ]]; then
  HAS_TTY=1
fi

prompt_input() {
  local label="$1"
  local def="$2"
  local val=""
  if [[ "${HAS_TTY}" -eq 1 ]]; then
    if [[ -n "${def}" ]]; then
      printf "%%s [%%s]: " "${label}" "${def}" >"${TTY_IN}"
    else
      printf "%%s: " "${label}" >"${TTY_IN}"
    fi
    IFS= read -r val <"${TTY_IN}" || true
  fi
  if [[ -z "${val}" ]]; then
    val="${def}"
  fi
  printf '%%s' "${val}"
}

prompt_secret() {
  local label="$1"
  local val=""
  if [[ "${HAS_TTY}" -eq 1 ]]; then
    printf "%%s: " "${label}" >"${TTY_IN}"
    IFS= read -r -s val <"${TTY_IN}" || true
    printf "\n" >"${TTY_IN}"
  fi
  printf '%%s' "${val}"
}

prompt_yes_no() {
  local label="$1"
  local def="$2" # y or n
  local hint="[y/N]"
  if [[ "${def}" == "y" ]]; then
    hint="[Y/n]"
  fi
  local ans=""
  if [[ "${HAS_TTY}" -eq 1 ]]; then
    printf "%%s %%s: " "${label}" "${hint}" >"${TTY_IN}"
    IFS= read -r ans <"${TTY_IN}" || true
  fi
  ans="$(echo "${ans}" | tr '[:upper:]' '[:lower:]' | xargs)"
  if [[ -z "${ans}" ]]; then
    ans="${def}"
  fi
  if [[ "${ans}" == "y" || "${ans}" == "yes" || "${ans}" == "j" || "${ans}" == "ja" ]]; then
    return 0
  fi
  return 1
}

ensure_service_user() {
  if ! id -u "${SERVICE_USER}" >/dev/null 2>&1; then
    useradd --system --no-create-home --shell /usr/sbin/nologin "${SERVICE_USER}" 2>/dev/null \
      || useradd --system --no-create-home --shell /bin/false "${SERVICE_USER}"
  fi
}

download_proxy_binary() {
  local hub_http="$1"
  local url="${hub_http%%/}/api/v1/install/proxy-binary?arch=${ARCH}"
  local tmp_bin="/tmp/pierward-proxy.$$"
  local hdr_file="/tmp/pierward-proxy-hdr.$$"
  trap 'rm -f "${tmp_bin}" "${hdr_file}"' RETURN

  echo ""
  echo "[pierward] Downloading pierward-proxy (linux/${ARCH}) from ${url} ..."
  curl -fsSL -D "${hdr_file}" -o "${tmp_bin}" "${url}"

  local expected_sha=""
  expected_sha="$(awk 'tolower($1)=="x-checksum-sha256:" {gsub(/\r/,"",$2); print tolower($2)}' "${hdr_file}" | tail -n1)"
  if [[ -n "${expected_sha}" ]] && command -v sha256sum >/dev/null 2>&1; then
    local actual_sha=""
    actual_sha="$(sha256sum "${tmp_bin}" | awk '{print tolower($1)}')"
    if [[ "${actual_sha}" != "${expected_sha}" ]]; then
      echo "[error] SHA-256 checksum mismatch! expected=${expected_sha} actual=${actual_sha}" >&2
      exit 1
    fi
    echo "[pierward] Verified SHA-256 checksum (${actual_sha:0:12}...)"
  fi

  local ver=""
  ver="$(awk 'tolower($1)=="x-pierward-version:" {gsub(/\r/,"",$2); print $2}' "${hdr_file}" | tail -n1)"
  ensure_service_user
  local bin_dir
  bin_dir="$(dirname "${BIN_PATH}")"
  install -d -m 0755 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${bin_dir}"
  chmod 0755 "${tmp_bin}"
  if systemctl is-active --quiet pierward-proxy 2>/dev/null; then
    systemctl stop pierward-proxy
  fi
  mv -f "${tmp_bin}" "${BIN_PATH}"
  chown "${SERVICE_USER}:${SERVICE_USER}" "${BIN_PATH}"
  if [[ "${BIN_PATH}" == "${BIN_DIR}/pierward-proxy" ]]; then
    ln -sfn "${BIN_PATH}" "${LEGACY_BIN_PATH}"
  fi
  echo "[pierward] Installed ${BIN_PATH}${ver:+ (${ver})}"
}

echo "============================================================"
echo "  PierWard Linux Proxy-Agent Installer (linux/${ARCH})"
echo "============================================================"

# Capture explicit caller environment overrides BEFORE sourcing existing proxy.env
CALLER_HUB_URL="${PIERWARD_HUB_URL:-}"
CALLER_PROXY_ID="${PIERWARD_PROXY_ID:-}"
CALLER_PROXY_NAME="${PIERWARD_PROXY_NAME:-}"
CALLER_TOKEN="${PIERWARD_TOKEN:-${PIERWARD_ENROLL_TOKEN:-}}"
CALLER_LISTEN="${PIERWARD_LISTEN:-}"

# Load existing configuration if present
EXISTING_INSTALL=0
EXISTING_HUB_URL=""
EXISTING_PROXY_ID=""
EXISTING_PROXY_NAME=""
EXISTING_LISTEN=""
EXISTING_DATA_DIR="/var/lib/pierward/proxy"
EXISTING_LOG_LEVEL="info"
EXISTING_TLS_CERT=""
EXISTING_TLS_KEY=""
EXISTING_TOKEN=""

if [[ -f "${ENV_FILE}" || -x "${BIN_PATH}" || -x "${LEGACY_BIN_PATH}" || -f "${SERVICE_FILE}" ]]; then
  EXISTING_INSTALL=1
  if [[ -f "${SERVICE_FILE}" ]]; then
    SVC_BIN="$(awk -F= '/^ExecStart=/{print $2; exit}' "${SERVICE_FILE}" | awk '{print $1}')"
    if [[ -n "${SVC_BIN}" && "${SVC_BIN}" == /* ]]; then
      EXISTING_SVC_BIN="${SVC_BIN}"
    fi
  fi
  if [[ -f "${ENV_FILE}" ]]; then
    # shellcheck disable=SC1090
    set -a
    source "${ENV_FILE}" || true
    set +a
    EXISTING_HUB_URL="${PIERWARD_HUB_URL:-}"
    EXISTING_PROXY_ID="${PIERWARD_PROXY_ID:-}"
    EXISTING_PROXY_NAME="${PIERWARD_PROXY_NAME:-}"
    EXISTING_LISTEN="${PIERWARD_LISTEN:-}"
    EXISTING_DATA_DIR="${PIERWARD_DATA_DIR:-/var/lib/pierward/proxy}"
    EXISTING_LOG_LEVEL="${PIERWARD_LOG_LEVEL:-info}"
    EXISTING_TLS_CERT="${PIERWARD_TLS_CERT:-}"
    EXISTING_TLS_KEY="${PIERWARD_TLS_KEY:-}"
    EXISTING_TOKEN="${PIERWARD_TOKEN:-${PIERWARD_ENROLL_TOKEN:-}}"
  fi
fi

if [[ "${EXISTING_INSTALL}" -eq 1 ]]; then
  echo ""
  echo "[pierward] Existing PierWard Proxy installation detected."
  UPGRADE_DEF="y"
  if [[ -n "${CALLER_TOKEN}" ]]; then
    echo "[pierward] A new enrollment token was supplied — choose 'n' to reconfigure with the new token and select network interface."
    UPGRADE_DEF="n"
  fi
  if prompt_yes_no "Upgrade binary only and keep current configuration?" "${UPGRADE_DEF}"; then
    if [[ -n "${EXISTING_SVC_BIN:-}" && "${EXISTING_SVC_BIN}" != "${BIN_PATH}" ]]; then
      if [[ "${EXISTING_SVC_BIN}" == "${LEGACY_BIN_PATH}" || "${EXISTING_SVC_BIN}" == "/usr/bin/pierward-proxy" || "${EXISTING_SVC_BIN}" == "/bin/pierward-proxy" ]]; then
        echo "[pierward] Migrating binary path from ${EXISTING_SVC_BIN} to ${BIN_PATH} (writable by ${SERVICE_USER} for self-updates)..."
        if [[ -f "${SERVICE_FILE}" ]]; then
          sed -i "s|^ExecStart=${EXISTING_SVC_BIN}|ExecStart=${BIN_PATH}|" "${SERVICE_FILE}"
        fi
      else
        BIN_PATH="${EXISTING_SVC_BIN}"
      fi
    fi
    UPGRADE_HUB_HTTP="${DEFAULT_HUB_HTTP}"
    download_proxy_binary "${UPGRADE_HUB_HTTP}"
    systemctl daemon-reload
    systemctl enable --now pierward-proxy
    sleep 1
    systemctl --no-pager status pierward-proxy | head -n 15 || true
    echo ""
    echo "[pierward] Proxy upgrade complete."
    exit 0
  fi
fi

# 1. Upstream Hub connection
echo ""
echo "--- 1. Upstream Hub Connection ---"
PREFILL_HUB_ADDR="${DEFAULT_HUB_HOST_PORT}"
PREFILL_HUB_TLS="${DEFAULT_HUB_TLS}"
if [[ -n "${CALLER_HUB_URL}" ]]; then
  PREFILL_HUB_ADDR="${CALLER_HUB_URL}"
elif [[ -n "${EXISTING_HUB_URL}" ]]; then
  PREFILL_HUB_ADDR="${EXISTING_HUB_URL}"
fi

RAW_HUB="$(prompt_input "Hub IP:Port or URL (e.g. 192.168.1.44:8090)" "${PREFILL_HUB_ADDR}")"
RAW_HUB="$(echo "${RAW_HUB}" | xargs)"

HUB_WS_URL=""
HUB_HTTP_URL="${DEFAULT_HUB_HTTP}"
if [[ "${RAW_HUB}" =~ ^wss?:// ]]; then
  HUB_WS_URL="${RAW_HUB%%/}"
  if [[ "${HUB_WS_URL}" != */api/v1/proxy/ws ]]; then
    HUB_WS_URL="${HUB_WS_URL}/api/v1/proxy/ws"
  fi
  HUB_HTTP_URL="${HUB_WS_URL%%/api/v1/proxy/ws}"
  HUB_HTTP_URL="${HUB_HTTP_URL/#wss:\/\//https://}"
  HUB_HTTP_URL="${HUB_HTTP_URL/#ws:\/\//http://}"
elif [[ "${RAW_HUB}" =~ ^https?:// ]]; then
  HUB_HTTP_URL="${RAW_HUB%%/}"
  HUB_WS_URL="${HUB_HTTP_URL/#https:\/\//wss://}"
  HUB_WS_URL="${HUB_WS_URL/#http:\/\//ws://}"
  if [[ "${HUB_WS_URL}" != */api/v1/proxy/ws ]]; then
    HUB_WS_URL="${HUB_WS_URL}/api/v1/proxy/ws"
  fi
else
  # Host or Host:Port without scheme -> ask TLS (default: No = ws://)
  USE_HUB_TLS="n"
  if [[ "${PREFILL_HUB_TLS}" == "y" ]]; then
    USE_HUB_TLS="y"
  fi
  if prompt_yes_no "Use TLS (wss://) for Hub connection?" "${USE_HUB_TLS}"; then
    HUB_SCHEME="wss"
    HTTP_SCHEME="https"
    DEF_PORT="443"
  else
    HUB_SCHEME="ws"
    HTTP_SCHEME="http"
    DEF_PORT="8090"
  fi
  if [[ "${RAW_HUB}" != *:* ]]; then
    RAW_HUB="${RAW_HUB}:${DEF_PORT}"
  fi
  HUB_WS_URL="${HUB_SCHEME}://${RAW_HUB}/api/v1/proxy/ws"
  HUB_HTTP_URL="${HTTP_SCHEME}://${RAW_HUB}"
fi
echo "  -> Hub WebSocket URL: ${HUB_WS_URL}"

# 2. Identity & Enrollment Token
echo ""
echo "--- 2. Proxy Identity & Authentication ---"
DEF_NAME="${CALLER_PROXY_NAME:-${EXISTING_PROXY_NAME:-$(hostname)}}"
PROXY_NAME="$(prompt_input "Proxy Name" "${DEF_NAME}")"
DEF_ID="${CALLER_PROXY_ID:-${EXISTING_PROXY_ID:-}}"
PROXY_ID="$(prompt_input "Proxy ID (optional, leave empty for auto)" "${DEF_ID}")"

PROXY_TOKEN="${CALLER_TOKEN:-${EXISTING_TOKEN:-}}"
if [[ -n "${CALLER_TOKEN}" ]]; then
  echo "  -> Enrollment token provided via command environment."
elif [[ -n "${EXISTING_TOKEN}" ]]; then
  NEW_TOK="$(prompt_secret "Enrollment Token (leave empty to keep existing token)")"
  if [[ -n "${NEW_TOK}" ]]; then
    PROXY_TOKEN="${NEW_TOK}"
  fi
else
  while [[ -z "${PROXY_TOKEN}" ]]; do
    PROXY_TOKEN="$(prompt_secret "Enrollment Token (from Hub -> Proxies -> Add Proxy)")"
    if [[ -z "${PROXY_TOKEN}" && "${HAS_TTY}" -eq 0 ]]; then
      echo "[error] PIERWARD_TOKEN is required in non-interactive mode." >&2
      exit 1
    fi
  done
fi

# 3. Agent-facing Network Interface (Dual-NIC selection)
echo ""
echo "--- 3. Downstream Agent Network (Listen Interface) ---"
mapfile -t IFACE_LIST < <(
  ip -o -4 addr show up scope global 2>/dev/null \
    | awk '{gsub(/\/.*/, "", $4); print $2 " " $4}' \
    | grep -Ev '^(docker|br-|veth|virbr|cni|flannel|cali|podman|kube|lo)' || true
)

LISTEN_IP=""
LISTEN_PORT="8443"
if [[ -n "${EXISTING_LISTEN}" ]]; then
  if [[ "${EXISTING_LISTEN}" == *:* ]]; then
    LISTEN_IP="${EXISTING_LISTEN%%:*}"
    LISTEN_PORT="${EXISTING_LISTEN##*:}"
  fi
fi
if [[ -n "${CALLER_LISTEN}" ]]; then
  if [[ "${CALLER_LISTEN}" == *:* ]]; then
    LISTEN_IP="${CALLER_LISTEN%%:*}"
    LISTEN_PORT="${CALLER_LISTEN##*:}"
  fi
fi

if [[ "${#IFACE_LIST[@]}" -gt 0 && "${HAS_TTY}" -eq 1 ]]; then
  echo "Detected network interfaces on this host:"
  IDX=1
  for entry in "${IFACE_LIST[@]}"; do
    IF_NAME="${entry%% *}"
    IF_IP="${entry#* }"
    echo "  ${IDX}) ${IF_NAME} - ${IF_IP}"
    IDX=$((IDX + 1))
  done
  echo "  ${IDX}) 0.0.0.0 (listen on all interfaces)"
  CHOICE_DEF="${IDX}"
  if [[ -n "${LISTEN_IP}" ]]; then
    i=1
    for entry in "${IFACE_LIST[@]}"; do
      if [[ "${entry#* }" == "${LISTEN_IP}" ]]; then
        CHOICE_DEF="${i}"
        break
      fi
      i=$((i + 1))
    done
  fi
  SEL="$(prompt_input "Select network interface for downstream Agents (number or custom IP)" "${CHOICE_DEF}")"
  if [[ "${SEL}" =~ ^[0-9]+$ ]]; then
    if [[ "${SEL}" -ge 1 && "${SEL}" -le "${#IFACE_LIST[@]}" ]]; then
      PICK="${IFACE_LIST[$((SEL - 1))]}"
      LISTEN_IP="${PICK#* }"
    else
      LISTEN_IP=""
    fi
  else
    LISTEN_IP="${SEL}"
    if [[ "${LISTEN_IP}" == "0.0.0.0" ]]; then
      LISTEN_IP=""
    fi
  fi
fi

LISTEN_PORT="$(prompt_input "Downstream Agent Listen Port" "${LISTEN_PORT:-8443}")"
if [[ -n "${LISTEN_IP}" ]]; then
  LISTEN_ADDR="${LISTEN_IP}:${LISTEN_PORT}"
else
  LISTEN_ADDR=":${LISTEN_PORT}"
fi
echo "  -> Proxy Listen Address: ${LISTEN_ADDR}"

# 4. Downstream TLS (default: No)
echo ""
echo "--- 4. Downstream Agent TLS (optional) ---"
TLS_CERT=""
TLS_KEY=""
DEF_DS_TLS="n"
if [[ -n "${EXISTING_TLS_CERT}" && -n "${EXISTING_TLS_KEY}" ]]; then
  DEF_DS_TLS="y"
fi
if prompt_yes_no "Enable TLS (wss://) for downstream Agents?" "${DEF_DS_TLS}"; then
  TLS_CERT="$(prompt_input "Path to TLS Certificate (.crt/.pem)" "${EXISTING_TLS_CERT}")"
  TLS_KEY="$(prompt_input "Path to TLS Private Key (.key/.pem)" "${EXISTING_TLS_KEY}")"
fi

# 5. Storage & Logging
DATA_DIR="$(prompt_input "Data Directory" "${EXISTING_DATA_DIR}")"
LOG_LEVEL="$(prompt_input "Log Level (debug/info/warn/error)" "${EXISTING_LOG_LEVEL}")"

echo ""
echo "============================================================"
echo "  Installation Summary"
echo "============================================================"
echo "  Hub URL:      ${HUB_WS_URL}"
echo "  Proxy Name:   ${PROXY_NAME}"
echo "  Proxy ID:     ${PROXY_ID:-<auto>}"
echo "  Listen Addr:  ${LISTEN_ADDR}"
echo "  Agent TLS:    $(if [[ -n "${TLS_CERT}" ]]; then echo "Enabled (${TLS_CERT})"; else echo "Disabled (ws://)"; fi)"
echo "  Data Dir:     ${DATA_DIR}"
echo "============================================================"
if ! prompt_yes_no "Proceed with installation?" "y"; then
  echo "[pierward] Installation canceled."
  exit 0
fi

# Download & install binary from Hub
download_proxy_binary "${HUB_HTTP_URL}"

# Ensure system user and directories
ensure_service_user
install -d -m 0750 -o root -g "${SERVICE_USER}" /etc/pierward
install -d -m 0750 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${DATA_DIR}"
chown -R "${SERVICE_USER}:${SERVICE_USER}" "${DATA_DIR}"

# Clear stale proxy-state.json when enrolling with a new token so old credentials cannot override it
if [[ -n "${CALLER_TOKEN}" || -n "${NEW_TOK:-}" ]]; then
  rm -f "${DATA_DIR}/proxy-state.json"
fi

# Write environment file (0640 root:pierward)
cat > "${ENV_FILE}" <<EOF
PIERWARD_HUB_URL=${HUB_WS_URL}
PIERWARD_PROXY_NAME=${PROXY_NAME}
PIERWARD_PROXY_ID=${PROXY_ID}
PIERWARD_TOKEN=${PROXY_TOKEN}
PIERWARD_LISTEN=${LISTEN_ADDR}
PIERWARD_DATA_DIR=${DATA_DIR}
PIERWARD_LOG_LEVEL=${LOG_LEVEL}
PIERWARD_TLS_CERT=${TLS_CERT}
PIERWARD_TLS_KEY=${TLS_KEY}
EOF
chown root:"${SERVICE_USER}" "${ENV_FILE}"
chmod 0640 "${ENV_FILE}"

# Write systemd service unit
cat > "${SERVICE_FILE}" <<EOF
[Unit]
Description=PierWard Proxy-/Relay-Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
WorkingDirectory=${DATA_DIR}
EnvironmentFile=${ENV_FILE}
ExecStart=${BIN_PATH}
Restart=always
RestartSec=5s
LimitNOFILE=65536
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
EOF

# Open firewall port if ufw is active
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi "Status: active"; then
  ufw allow "${LISTEN_PORT}/tcp" comment "PierWard Proxy downstream agents" >/dev/null 2>&1 || true
fi

systemctl daemon-reload
systemctl enable --now pierward-proxy
sleep 2

echo ""
if systemctl is-active --quiet pierward-proxy; then
  echo "[pierward] pierward-proxy is running!"
else
  echo "[warn] pierward-proxy did not stay active. Recent logs:" >&2
  journalctl -u pierward-proxy -n 20 --no-pager >&2 || true
  exit 1
fi
echo "[pierward] Config:  ${ENV_FILE}"
echo "[pierward] Logs:    ${DATA_DIR}/proxy.log  (or: journalctl -u pierward-proxy -f)"
`, defaultHubHTTP, bashSingleQuote(defaultHubHTTP), bashSingleQuote(defaultHubWS), bashSingleQuote(defaultHubHostPort), bashSingleQuote(defaultHubTLS))
}

// extractExplicitListenIP returns the bound IP from a listen_addr like "10.0.0.1:8443"
// when it is a specific non-wildcard, non-loopback address.
func extractExplicitListenIP(listenAddr string) string {
	la := strings.TrimSpace(listenAddr)
	if la == "" || strings.HasPrefix(la, ":") {
		return ""
	}
	host, _, err := net.SplitHostPort(la)
	if err != nil {
		return ""
	}
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" || isLoopbackHost(host) {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return ""
	}
	return host
}
