#!/usr/bin/env bash
# check-docs-goflags.sh — reject a GOFLAGS that selects build tags (#1239).
#
# `go env GOFLAGS` is the effective value Go will use: it includes a setting
# persisted with `go env -w`, and a non-empty environment GOFLAGS overrides it.
# The tokens are split with Go cmd/internal/quoted.Split's rules (only a quote
# at the start of a token is special; there is no backslash unescaping), then
# each complete token is checked for the build -tags flag. Looking for a
# substring would miss --tags=/quoted forms and could match another flag's
# value.
set -euo pipefail

if ! effective_goflags="$(go env GOFLAGS 2>&1)"; then
  echo "ERROR: could not query effective GOFLAGS with 'go env GOFLAGS': $effective_goflags" >&2
  exit 1
fi

if GOFLAGS_FOR_CHECK="$effective_goflags" awk '
function is_tags(t) {
  return t == "-tags" || t == "--tags" ||
    index(t, "-tags=") == 1 || index(t, "--tags=") == 1
}
BEGIN {
  s = ENVIRON["GOFLAGS_FOR_CHECK"]
  found = 0
  parse_error = 0
  while (length(s) > 0) {
    c = substr(s, 1, 1)
    while (c == " " || c == "\t" || c == "\n" || c == "\r") {
      s = substr(s, 2)
      c = substr(s, 1, 1)
    }
    if (length(s) == 0) {
      break
    }

    first = substr(s, 1, 1)
    if (first == "\"" || first == sprintf("%c", 39)) {
      s = substr(s, 2)
      close_at = index(s, first)
      if (close_at == 0) {
        parse_error = 1
        break
      }
      token = substr(s, 1, close_at - 1)
      s = substr(s, close_at + 1)
    } else {
      i = 1
      while (i <= length(s)) {
        c = substr(s, i, 1)
        if (c == " " || c == "\t" || c == "\n" || c == "\r") {
          break
        }
        i++
      }
      token = substr(s, 1, i - 1)
      s = substr(s, i)
    }

    if (is_tags(token)) {
      found = 1
      break
    }
  }
  if (parse_error) {
    exit 2
  }
  if (found) {
    exit 0
  }
  exit 1
}
'; then
  echo "ERROR: GOFLAGS carries -tags; docs targets require the untagged full plugin registry (unset GOFLAGS or remove -tags)" >&2
  exit 1
else
  rc=$?
  if [ "$rc" -ne 1 ]; then
    echo "ERROR: could not parse effective GOFLAGS; docs targets require the untagged full plugin registry (unset GOFLAGS or remove -tags)" >&2
    exit 1
  fi
fi