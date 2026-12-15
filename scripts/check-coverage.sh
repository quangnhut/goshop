#!/usr/bin/env bash
# Fails when the service layer (internal/*/service.go) is covered less than MIN percent.
# usage: check-coverage.sh PROFILE MIN
set -euo pipefail
awk -v min="$2" '
  $1 ~ /internal\/[a-z]+\/service\.go:/ { total += $2; if ($3 > 0) covered += $2 }
  END {
    if (!total) { print "no service-layer code in the profile"; exit 1 }
    pct = 100 * covered / total
    printf "service layer coverage: %.1f%% (minimum %d%%)\n", pct, min
    exit pct < min
  }' "$1"
