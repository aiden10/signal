#!/usr/bin/env bash
set -euo pipefail

APP_DIR="${APP_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
IMAGE_NAME="${SANDBOX_IMAGE_NAME:-signal-agent-sandbox:latest}"
CONTAINER_NAME="${SANDBOX_CONTAINER_NAME:-signal-agent-sandbox}"
VOLUME_NAME="${SANDBOX_VOLUME_NAME:-signal-agent-workspace}"
SANDBOX_MEMORY="${SANDBOX_MEMORY:-1g}"
SANDBOX_CPUS="${SANDBOX_CPUS:-1.0}"
SANDBOX_PIDS_LIMIT="${SANDBOX_PIDS_LIMIT:-256}"
SANDBOX_TMPFS_SIZE="${SANDBOX_TMPFS_SIZE:-256m}"

DOCKER_CMD=(docker)
if ! docker info >/dev/null 2>&1; then
  if sudo -n docker info >/dev/null 2>&1; then
    DOCKER_CMD=(sudo -n docker)
  else
    echo "Error: Docker is not accessible by $(whoami). Add $(whoami) to the docker group or allow passwordless sudo for docker." >&2
    exit 1
  fi
fi

redact_secrets() {
  sed -E \
    -e 's/AIza[0-9A-Za-z_-]{10,}/[REDACTED_KEY]/g' \
    -e 's/sk-[A-Za-z0-9_-]{10,}/[REDACTED_KEY]/g' \
    -e 's/(Bearer )[A-Za-z0-9._~+\/-]+/\1[REDACTED_TOKEN]/g' \
    -e 's/([A-Za-z0-9_]*(KEY|TOKEN|SECRET|PASSWORD)[A-Za-z0-9_]*=)[^[:space:]]+/\1[REDACTED]/gI' \
    -e 's/("?(api[_-]?key|token|secret|password)"?[[:space:]]*[:=][[:space:]]*"?)[^"[:space:],}]+/\1[REDACTED]/gI' \
    -e 's/\+[0-9]{7,15}/[REDACTED_PHONE]/g'
}

dump_container_diagnostics() {
  echo "--- Sandbox container diagnostics ---" >&2
  "${DOCKER_CMD[@]}" container inspect --format \
    'status={{.State.Status}} running={{.State.Running}} restarting={{.State.Restarting}} exit={{.State.ExitCode}} oom={{.State.OOMKilled}} error={{.State.Error}}' \
    "${CONTAINER_NAME}" 2>/dev/null | redact_secrets >&2 || true
  echo "--- Sandbox container logs ---" >&2
  "${DOCKER_CMD[@]}" logs --tail 30 "${CONTAINER_NAME}" 2>&1 | redact_secrets >&2 || true
}

echo "Building sandbox image ${IMAGE_NAME}..."
"${DOCKER_CMD[@]}" build -t "${IMAGE_NAME}" -f "${APP_DIR}/Dockerfile.sandbox" "${APP_DIR}"

"${DOCKER_CMD[@]}" volume inspect "${VOLUME_NAME}" >/dev/null 2>&1 \
  || "${DOCKER_CMD[@]}" volume create "${VOLUME_NAME}" >/dev/null

DESIRED_IMAGE_ID="$("${DOCKER_CMD[@]}" image inspect --format '{{.Id}}' "${IMAGE_NAME}")"
DESIRED_SPEC="${DESIRED_IMAGE_ID}|mem=${SANDBOX_MEMORY}|cpu=${SANDBOX_CPUS}|pids=${SANDBOX_PIDS_LIMIT}|tmpfs=${SANDBOX_TMPFS_SIZE}"

CURRENT_SPEC=""
CONTAINER_STATUS=""
if "${DOCKER_CMD[@]}" container inspect "${CONTAINER_NAME}" >/dev/null 2>&1; then
  CURRENT_SPEC="$("${DOCKER_CMD[@]}" container inspect --format '{{index .Config.Labels "signal.sandbox.spec"}}' "${CONTAINER_NAME}" 2>/dev/null || true)"
  CONTAINER_STATUS="$("${DOCKER_CMD[@]}" container inspect --format '{{.State.Status}}' "${CONTAINER_NAME}" 2>/dev/null || true)"
  if [ "${CONTAINER_STATUS}" = "restarting" ] || [ "${CONTAINER_STATUS}" = "exited" ]; then
    echo "Previous sandbox container state (${CONTAINER_STATUS}):"
    dump_container_diagnostics || true
  fi
fi

if [ "${CURRENT_SPEC}" != "${DESIRED_SPEC}" ] || [ "${CONTAINER_STATUS}" = "restarting" ]; then
  echo "Creating/updating sandbox container ${CONTAINER_NAME}..."
  "${DOCKER_CMD[@]}" rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
  "${DOCKER_CMD[@]}" run -d \
    --name "${CONTAINER_NAME}" \
    --hostname "agent-sandbox" \
    --restart unless-stopped \
    --memory "${SANDBOX_MEMORY}" \
    --memory-swap "${SANDBOX_MEMORY}" \
    --cpus "${SANDBOX_CPUS}" \
    --pids-limit "${SANDBOX_PIDS_LIMIT}" \
    --cap-drop ALL \
    --tmpfs "/tmp:rw,nosuid,nodev,size=${SANDBOX_TMPFS_SIZE}" \
    --log-opt max-size=10m \
    --log-opt max-file=2 \
    --label "signal.sandbox.spec=${DESIRED_SPEC}" \
    -v "${VOLUME_NAME}:/workspace" \
    "${IMAGE_NAME}" >/dev/null
elif [ "${CONTAINER_STATUS}" != "running" ]; then
  echo "Starting existing sandbox container ${CONTAINER_NAME}..."
  "${DOCKER_CMD[@]}" start "${CONTAINER_NAME}" >/dev/null
else
  echo "Sandbox container ${CONTAINER_NAME} is already up to date and running."
fi

# Wait briefly for the container to stabilize and verify it is genuinely running (not restarting)
READY="false"
for _ in 1 2 3 4 5; do
  STATUS="$("${DOCKER_CMD[@]}" container inspect --format '{{.State.Status}}' "${CONTAINER_NAME}" 2>/dev/null || true)"
  if [ "${STATUS}" = "running" ] && "${DOCKER_CMD[@]}" exec "${CONTAINER_NAME}" true 2>/dev/null; then
    READY="true"
    break
  fi
  sleep 1
done

if [ "${READY}" != "true" ]; then
  echo "Error: Sandbox container ${CONTAINER_NAME} failed to stay running." >&2
  dump_container_diagnostics
  exit 1
fi

if ! "${DOCKER_CMD[@]}" exec "${CONTAINER_NAME}" test -w /workspace; then
  echo "Fixing /workspace permissions for agent user..."
  "${DOCKER_CMD[@]}" exec -u 0 "${CONTAINER_NAME}" chown -R agent:agent /workspace
fi

printf '[%s] [sandbox] ready (memory=%s, cpus=%s, pids=%s)\n' \
  "$(date -u '+%Y-%m-%d %H:%M:%S UTC')" "${SANDBOX_MEMORY}" "${SANDBOX_CPUS}" "${SANDBOX_PIDS_LIMIT}" \
  | "${DOCKER_CMD[@]}" exec -i "${CONTAINER_NAME}" sh -c 'cat >> /proc/1/fd/1 2>/dev/null || true'

echo "Sandbox container ${CONTAINER_NAME} is ready (memory=${SANDBOX_MEMORY}, cpus=${SANDBOX_CPUS}, pids=${SANDBOX_PIDS_LIMIT})."
