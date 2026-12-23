#!/usr/bin/env sh

set -e

SCRIPT_DIR="$(dirname "$(readlink -f "$0")")"
PODMAN=$(command -v "podman" 2> /dev/null || command -v "docker")

set -x

${PODMAN} run \
	--pull=always \
	--rm \
	--network=host \
	--volume "${SCRIPT_DIR}/glance.yml:/app/config/glance.yml:ro,z" \
	"glanceapp/glance:latest"
