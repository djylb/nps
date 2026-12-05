#!/usr/bin/env bash
# Downloads geoip.dat and geosite.dat of the latest Loyalsoldier/v2ray-rules-dat
# release and origin-asn.csv of the latest sapics/ip-location-db release (as
# asn.csv) into CONF_DIR, checks each against its SHA-256 digest published
# with the release and records the release of each in <file>.version.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONF_DIR="${CONF_DIR:-$ROOT_DIR/conf}"
GEO_REPO="${GEO_REPO:-Loyalsoldier/v2ray-rules-dat}"
ASN_REPO="${ASN_REPO:-sapics/ip-location-db}"

log() {
  printf '==> %s\n' "$*"
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

fetch() {
  curl -fsSL --retry 5 --retry-delay 2 --retry-all-errors --connect-timeout 20 "$@"
}

# asset_digest prints the hex SHA-256 the release JSON on stdin gives asset $1.
asset_digest() {
  awk -v want="$1" '
    /"name": *"/ { n = $0; sub(/.*"name": *"/, "", n); sub(/".*/, "", n) }
    /"digest": *"sha256:/ && n == want { d = $0; sub(/.*"sha256:/, "", d); sub(/".*/, "", d); print d; exit }
  '
}

# install_file downloads $1 to CONF_DIR/$2, checks it against the hex SHA-256
# $3 and records the release $4.
install_file() {
  local url="$1" name="$2" want="$3" tag="$4" tmp got
  tmp="$CONF_DIR/$name.download"
  log "Downloading $name"
  fetch -o "$tmp" "$url"
  got="$(sha256_of "$tmp")"
  if [[ -z "$want" || "$got" != "$want" ]]; then
    rm -f "$tmp"
    printf '%s: checksum mismatch: got %s, want %s\n' "$name" "$got" "$want" >&2
    exit 1
  fi
  mv "$tmp" "$CONF_DIR/$name"
  printf '%s\n' "$tag" > "$CONF_DIR/$name.version"
}

main() {
  mkdir -p "$CONF_DIR"
  local auth=()
  if [[ -n "${GITHUB_TOKEN:-}" ]]; then
    auth=(-H "Authorization: Bearer $GITHUB_TOKEN")
  fi
  local tag
  tag="$(fetch ${auth[@]+"${auth[@]}"} "https://api.github.com/repos/$GEO_REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
  if [[ -z "$tag" ]]; then
    printf 'Cannot determine the latest release of %s\n' "$GEO_REPO" >&2
    exit 1
  fi
  log "Geodata release $tag"

  local name base
  for name in geoip.dat geosite.dat; do
    base="https://github.com/$GEO_REPO/releases/download/$tag/$name"
    install_file "$base" "$name" "$(fetch "$base.sha256sum" | awk '{print $1}')" "$tag"
  done

  # The ASN release publishes no sha256sum files; its digest is in the API.
  local release asn_tag
  release="$(fetch ${auth[@]+"${auth[@]}"} "https://api.github.com/repos/$ASN_REPO/releases/latest")"
  asn_tag="$(printf '%s' "$release" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
  if [[ -z "$asn_tag" ]]; then
    printf 'Cannot determine the latest release of %s\n' "$ASN_REPO" >&2
    exit 1
  fi
  log "ASN release $asn_tag"
  # A release that keeps one tag ("latest") is versioned by when it was
  # fetched, in the form of the geoip release tags, so versions compare.
  local asn_version="$asn_tag"
  if [[ "$asn_tag" == latest ]]; then
    asn_version="$(date -u +%Y%m%d%H%M)"
  fi
  install_file "https://github.com/$ASN_REPO/releases/download/$asn_tag/origin-asn.csv" asn.csv \
    "$(printf '%s' "$release" | asset_digest origin-asn.csv)" "$asn_version"
}

main "$@"
