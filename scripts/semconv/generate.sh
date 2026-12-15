#!/usr/bin/env bash

# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0
#
# Run OTel Weaver `registry generate` against `schemas/otelc-contrib/` for the
# requested template target (`go` or `metadata`).
#
# weaver exits non-zero when the registry has diagnostics, even after it has
# written the output. The registry always reports the expected otelc/upstream
# DuplicateMetricName mirrors, so, like lint-schema.sh, we capture the JSON
# diagnostics and fail only on what survives `lint-schema-filter.jq`.
#
# Usage:
#   generate.sh <oci-bin> <weaver-image> <registry-host-path> <templates-host-path> go <output-host-path>
#   generate.sh <oci-bin> <weaver-image> <registry-host-path> <templates-host-path> metadata <root-dir> <gen-metadata-bin>

set -euo pipefail

if [ "$#" -lt 6 ] || [ "$#" -gt 7 ]; then
  echo "usage: $(basename "$0") <oci-bin> <weaver-image> <registry-host-path> <templates-host-path> <go|metadata> <output-or-root> [gen-metadata-bin]" >&2
  exit 2
fi

OCI_BIN="$1"
WEAVER_IMAGE="$2"
REGISTRY_PATH="$3"
TEMPLATES_PATH="$4"
TARGET="$5"
DEST_PATH="$6"
GEN_METADATA_BIN="${7:-}"
FILTER="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lint-schema-filter.jq"

stderr=$(mktemp)
tmpout=""
cleanup() {
  rm -f "$stderr"
  if [ -n "$tmpout" ]; then
    rm -rf "$tmpout"
  fi
}
trap cleanup EXIT

case "$TARGET" in
  go)
    if [ "$#" -ne 6 ]; then
      echo "usage: $(basename "$0") <oci-bin> <weaver-image> <registry-host-path> <templates-host-path> go <output-host-path>" >&2
      exit 2
    fi
    mkdir -p "$DEST_PATH"
    OUTPUT_PATH="$DEST_PATH"
    ;;
  metadata)
    if [ "$#" -ne 7 ] || [ -z "$GEN_METADATA_BIN" ]; then
      echo "usage: $(basename "$0") <oci-bin> <weaver-image> <registry-host-path> <templates-host-path> metadata <root-dir> <gen-metadata-bin>" >&2
      exit 2
    fi
    tmpout=$(mktemp -d)
    OUTPUT_PATH="$tmpout"
    ;;
  *)
    echo "unknown target: $TARGET (expected 'go' or 'metadata')" >&2
    exit 2
    ;;
esac

oci_args=(
  run --rm
  -v "${REGISTRY_PATH}:/otelc-registry:ro"
  -v "${TEMPLATES_PATH}:/otelc-templates:ro"
  -v "${OUTPUT_PATH}:/otelc-output"
  -w /otelc-registry
)
if "$OCI_BIN" --version 2>/dev/null | grep -qi podman; then
  oci_args+=(--security-opt label=disable --userns=keep-id)
else
  oci_args+=(-u "$(id -u):$(id -g)")
fi

rc=0
out=$($OCI_BIN "${oci_args[@]}" \
  "$WEAVER_IMAGE" registry generate \
    --registry /otelc-registry \
    --templates /otelc-templates \
    --skip-policies \
    --future \
    --diagnostic-format json \
    --diagnostic-stdout \
    "$TARGET" /otelc-output 2>"$stderr") || rc=$?

if [ "$rc" -ne 0 ] && ! printf '%s' "$out" | jq -e 'type == "array"' >/dev/null 2>&1; then
  echo "weaver registry generate ($TARGET) failed to run (exit $rc):" >&2
  cat "$stderr" >&2
  printf '%s\n' "$out" >&2
  exit 1
fi

remaining=$(printf '%s' "${out:-[]}" | jq -f "$FILTER")
if [ "$remaining" != "[]" ]; then
  echo "weaver registry generate ($TARGET) produced diagnostics:" >&2
  printf '%s\n' "$remaining" >&2
  exit 1
fi

case "$TARGET" in
  go)
    gofmt -w "$OUTPUT_PATH"
    echo "generated $OUTPUT_PATH"
    ;;
  metadata)
    "$GEN_METADATA_BIN" -telemetry "$OUTPUT_PATH/telemetry.json" -root "$DEST_PATH"
    echo "updated instrumentation/**/metadata.yaml"
    ;;
esac
