#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
# This is trusted repository code, never a shell interpretation of .env.
. "$root/scripts/egress-common.sh"
egress_prepare "$root"
# Non-interactive upgrades must preserve the deployment's OIDC overlay.
if test "${1:-}" = --auto-oidc; then
    egress_auto_oidc=true
    shift
fi
egress_compose "$@"
