#!/usr/bin/env bash
set -euo pipefail

fail() { echo "::error::$1" >&2; exit 1; }

check_window() {
  local jst
  jst=$(TZ=Asia/Tokyo date +%u%H%M)
  if (( jst >= 51730 && jst < 60100 )) &&
    [[ "${CUTOVER_WINDOW_CANDIDATE:-}" != "$GITHUB_SHA@$IMAGE_DIGEST" ]]; then
    fail "Deploys are closed from Friday 17:30 to Saturday 01:00 JST for this candidate."
  fi
}

check_candidate() {
  local head
  head=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/heads/main" --jq '.object.sha')
  [[ "$head" == "$GITHUB_SHA" ]] || fail "A newer main commit superseded this candidate."
  check_window
}

machines() {
  # The unfiltered Fly response contains app configuration. Keep it out of public logs.
  flyctl machine list --app "$FLY_APP" --json 2>/dev/null |
    jq -ces 'if length == 1 and (.[0] | type == "array" and length <= 1)
             then .[0] | map({id, state, digest: .image_ref.digest})
             else error("expected at most one Machine") end'
}

: "${FLY_APP:?Missing production FLY_APP}" "${FLY_API_TOKEN:?Missing production FLY_API_TOKEN}"
[[ "${IMAGE_DIGEST:-}" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "No verified release digest."
[[ "$(git rev-parse HEAD)" == "$GITHUB_SHA" ]] || fail "Checkout does not match the release."
repository=$(printf '%s' "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')
source_image="docker://ghcr.io/$repository@$IMAGE_DIGEST"
fly_repo="registry.fly.io/$FLY_APP"

check_candidate
before=$(machines) || fail "Cannot confirm the target Machine count."
stopped_id=$(jq -er '
  if length == 0 or .[0].state == "started" then ""
  elif .[0].state == "stopped" then .[0].id | strings | select(length > 0)
  else error("Machine is transitioning") end' <<< "$before")

printf '%s' "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin >/dev/null
revision=$(skopeo inspect --no-tags --format '{{index .Labels "org.opencontainers.image.revision"}}' "$source_image")
[[ "$revision" == "$GITHUB_SHA" ]] || fail "The image revision differs from the approved commit."
flyctl auth docker >/dev/null 2>&1 || fail "Fly registry login failed."
skopeo copy --preserve-digests "$source_image" "docker://$fly_repo:$GITHUB_SHA" >/dev/null 2>&1 ||
  fail "Could not copy the verified manifest to the Fly registry."

check_candidate
flyctl deploy --config fly.toml --app "$FLY_APP" --image "$fly_repo@$IMAGE_DIGEST" \
  --ha=false --strategy immediate --yes >/dev/null 2>&1 || fail "Fly deploy failed. Inspect the app privately."

deadline=$((SECONDS + 90))
while (( SECONDS < deadline )); do
  current=$(machines) || fail "Cannot verify the deployed Machine."
  state=$(jq -r --arg digest "$IMAGE_DIGEST" '
    .[] | select(.digest == $digest) | .state' <<< "$current")
  if [[ "$state" == started ]]; then
    echo "Verified one started Machine running $IMAGE_DIGEST."
    exit 0
  fi
  # Fly can preserve a previously stopped Machine. Start just that Machine once.
  if [[ "$state" == stopped && -n "$stopped_id" && "$(jq -r '.[0].id' <<< "$current")" == "$stopped_id" ]]; then
    check_window
    flyctl machine start "$stopped_id" --app "$FLY_APP" >/dev/null 2>&1 || fail "Machine start failed."
    stopped_id=""
  fi
  sleep 3
done
fail "The verified digest did not reach started state within 90 seconds."
