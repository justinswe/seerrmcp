#!/usr/bin/env bash
# Prints the commit that image tags are stamped with.
set -euo pipefail

sha="$(git rev-parse HEAD)"
printf 'STABLE_COMMIT_SHA %s\n' "${sha}"
