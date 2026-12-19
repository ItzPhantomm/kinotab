#!/usr/bin/env bash
set -euo pipefail

# KinoTab universal installer (Termux / Android ARM64 / Linux / macOS)
REPO="${KINOTAB_REPO:-ItzPhantomm/kinotab}"
VERSION="${KINOTAB_VERSION:-latest}"
INSTALL_DIR="${KINOTAB_INSTALL_DIR:-$HOME/.local/bin}"

detect_platform() {
  local os arch
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  arch="$(uname -m)"

  if [[ -n "${TERMUX_VERSION:-}" ]] || [[ -d "/data/data/com.termux/files/usr" && "$os" == "linux" ]]; then
    if [[ ! -f /etc/os-release ]]; then
      os="android"
    fi
  fi

  case "$arch" in
    aarch64|arm64) arch="arm64" ;;
    x86_64|amd64)  arch="amd64" ;;
    *) echo "Unsupported architecture: $arch" >&2; exit 1 ;;
  esac

  case "$os" in
    linux|darwin|android) ;;
    *) echo "Unsupported OS: $os" >&2; exit 1 ;;
  esac

  echo "${os}-${arch}"
}

main() {
  local plat bin_name base_url tmp_dir
  plat="$(detect_platform)"
  bin_name="kinotab-${plat}"
  if [[ "$VERSION" == "latest" ]]; then
    base_url="https://github.com/${REPO}/releases/latest/download"
  else
    base_url="https://github.com/${REPO}/releases/download/${VERSION}"
  fi

  tmp_dir="$(mktemp -d)"
  trap 'rm -rf "$tmp_dir"' EXIT

  echo "Downloading ${bin_name} from ${base_url}..."
  curl -fsSL "${base_url}/${bin_name}" -o "${tmp_dir}/${bin_name}"
  curl -fsSL "${base_url}/SHA256SUMS.txt" -o "${tmp_dir}/SHA256SUMS.txt"

  (
    cd "$tmp_dir"
    grep " ${bin_name}$" SHA256SUMS.txt | sha256sum -c -
  )

  mkdir -p "$INSTALL_DIR"
  install -m 0755 "${tmp_dir}/${bin_name}" "${INSTALL_DIR}/kinotab"
  echo "Installed KinoTab to ${INSTALL_DIR}/kinotab"
  echo "Next: run 'kinotab doctor'"
}

main "$@"
