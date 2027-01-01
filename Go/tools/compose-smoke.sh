#!/usr/bin/env bash
# Isolated test deployment. The external port is selected by Docker.
set -euo pipefail
cd "$(dirname "$0")/.."
project="gggateway-test-$(openssl rand -hex 6)"
work=$(mktemp -d)
unset GG_DATA_DIR GG_BIND GG_PORT GG_IMAGE GG_VERSION GG_MANAGED
GG_ADMIN_KEY=$(openssl rand -hex 24)
export GG_ADMIN_KEY GG_ADMIN_KEY_FILE=""
cat > "$work/ports.yaml" <<'YAML'
services:
  gggateway:
    ports: !override
      - "127.0.0.1::18080"
YAML
compose=(docker compose --env-file /dev/null -p "$project")
started=false
cleanup() {
  if "$started"; then
    "${compose[@]}" down -v || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
check_image() {
  local name=$1 digest=$2 image manifest
  image=$(jq -er --arg name "$name" '.services[$name].image' <<<"$config")
  if ! manifest=$(docker buildx imagetools inspect "$image" --format '{{json .Manifest}}'); then
    echo "::error::Cannot access $image anonymously. On first release set both GHCR packages to Public, then re-run failed jobs."
    return 1
  fi
  if ! jq -e --arg digest "$digest" '
    .digest == $digest and
    ([.manifests[].platform | select(.os=="linux") | .architecture] |
      index("amd64") != null and index("arm64") != null)
  ' <<<"$manifest" >/dev/null; then
    echo "::error::$image does not match the published digest or lacks linux/amd64 or linux/arm64."
    return 1
  fi
}
case "${1:-}" in
  --published)
    unset DOCKER_AUTH_CONFIG
    export DOCKER_CONFIG="$work/docker"
    mkdir "$DOCKER_CONFIG"
    python3 tools/release.py --deployment-only --repo "$GITHUB_REPOSITORY" --out "$work"
    compose+=(-f "$work/compose.yaml" -f "$work/ports.yaml")
    config=$("${compose[@]}" config --format json)
    check_image gggateway "${GATEWAY_DIGEST:?}"
    check_image renderer "${RENDERER_DIGEST:?}"
    "${compose[@]}" pull
    flags=(--no-build --pull never)
    ;;
  "")
    compose+=(-f compose.yaml -f compose.build.yaml -f "$work/ports.yaml")
    flags=(--build)
    ;;
  *) exit 2 ;;
esac
started=true
"${compose[@]}" up -d "${flags[@]}"
check_deployment() {
  local port
  port=$("${compose[@]}" port gggateway 18080 | sed 's/.*://')
  printf 'Testing published loopback port %s\n' "$port"
  python3 tools/smoke.py --container-port "$port" --version "$(python3 tools/release.py --version)"
}
check_deployment
"${compose[@]}" restart
check_deployment
