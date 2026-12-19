#!/usr/bin/env bash
# Prints the webhooks of an ontology with the external maintenance system https://mro.internal replaced by a local
# mock that needs no sign-in: local-webhooks.sh <ontology directory> <base URL of the mock>
set -euo pipefail
sed -E -e "s#https://mro\.internal#$2#" -e 's#^( *auth:).*#\1 { type: none }#' "$1/webhooks.yaml"
