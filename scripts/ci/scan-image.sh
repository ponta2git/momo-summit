#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
  release)  options=(--ignore-unfixed --input "${2:?candidate archive required}") ;;
  deployed) options=(--image-src remote "${2:?deployed digest required}") ;;
  *) echo "Usage: scan-image.sh release ARCHIVE | deployed IMAGE@DIGEST" >&2; exit 2 ;;
esac

report=$(mktemp)
trap 'rm -f "$report"' EXIT
trivy image --scanners vuln --severity HIGH,CRITICAL \
  --list-all-pkgs --format json --output "$report" "${options[@]}"

# A zero-finding report is meaningful only if Trivy recognized both package sets.
jq -e '
  any(.Results[]?; .Class == "os-pkgs" and (.Packages | length) > 0) and
  any(.Results[]?; .Type == "gobinary" and (.Target | ltrimstr("/")) == "momo-summit"
      and any(.Packages[]?; .Name == "stdlib"))
' "$report" >/dev/null || { echo "Missing OS or momo-summit Go package inventory" >&2; exit 1; }

trivy convert --format table --scanners vuln --severity HIGH,CRITICAL --exit-code 1 "$report"
