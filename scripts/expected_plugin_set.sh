#!/usr/bin/env bash
# Shared build-tag semantics for the Makefile and the image workflows (#1239).
#
# Modes:
#   expected_plugin_set.sh [--expected] PLUGIN_TAGS
#       Print the JSON {compiled_in, unavailable} set `rosocp plugins` must
#       report for PLUGIN_TAGS.
#   expected_plugin_set.sh --make-tags PLUGINS
#       Translate the Makefile's registry-name list (cluster-quota,vm) into
#       the corresponding build tags. Empty PLUGINS means the full build.
#   expected_plugin_set.sh --normalize-tags PLUGIN_TAGS
#       Validate raw build tags and print them space-separated.
#
# The plugin universe is read from scripts/plugin-imports, which validates the
# real import files; this script never carries a second plugin catalog.

set -euo pipefail
set -f

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
PLUGINS_DIR="$ROOT/internal/plugins"

fail() {
    printf 'expected_plugin_set.sh: %s\n' "$*" >&2
    exit 2
}

sort_words() {
    local sorted
    sorted="$(printf '%s' "${1:-}" | tr ' ' '\n' | sed '/^$/d' | sort -u | tr '\n' ' ')"
    printf '%s' "${sorted% }"
}

contains_word() {
    case " ${1:-} " in
        *" $2 "*) return 0 ;;
        *) return 1 ;;
    esac
}

# load_inventory validates the real import files, then classifies each one as
# unconditional (part of every minimal build) or conditional (enabled by its
# ros_plugin_<name> tag).
load_inventory() {
    local inventory
    if ! inventory="$(cd "$ROOT" && go run ./scripts/plugin-imports 2>&1)"; then
        printf '%s\n' "$inventory" >&2
        exit 1
    fi

    ALL_NAMES=""
    BASE_NAMES=""
    CONDITIONAL_NAMES=""
    local filename name build_line stem want_tag
    while IFS=$'\t' read -r filename name _; do
        [ -n "${filename:-}" ] || continue
        ALL_NAMES="$ALL_NAMES $name"
        build_line="$(grep -m1 '^//go:build' "$PLUGINS_DIR/$filename" || true)"
        if [ -z "$build_line" ]; then
            BASE_NAMES="$BASE_NAMES $name"
            continue
        fi
        stem="${filename#import_}"
        stem="${stem%.go}"
        want_tag="ros_plugin_$stem"
        case "$build_line" in
            *"!ros_plugins_minimal"*"$want_tag"*|*"$want_tag"*"!ros_plugins_minimal"*)
                CONDITIONAL_NAMES="$CONDITIONAL_NAMES $name"
                ;;
            *)
                fail "$filename has unsupported build constraint $build_line; expected '$want_tag || !ros_plugins_minimal'"
                ;;
        esac
    done <<EOF
$inventory
EOF

    ALL_NAMES="$(sort_words "$ALL_NAMES")"
    BASE_NAMES="$(sort_words "$BASE_NAMES")"
    CONDITIONAL_NAMES="$(sort_words "$CONDITIONAL_NAMES")"
    [ -n "$ALL_NAMES" ] || fail "plugin-imports returned an empty catalog"
    [ -n "$BASE_NAMES" ] || fail "no unconditional plugin import files found"
}

VALID_TAGS=""
SELECTED_NAMES=""
TAGS_SEEN=""
HAS_MINIMAL=false

tag_to_name() {
    local tag="$1" name underscored
    for name in $ALL_NAMES; do
        underscored="ros_plugin_$(printf '%s' "$name" | tr '-' '_')"
        if [ "$tag" = "$underscored" ]; then
            printf '%s' "$name"
            return 0
        fi
    done
    return 1
}

parse_tags() {
    local raw="$1" tag name
    HAS_MINIMAL=false
    SELECTED_NAMES=""
    TAGS_SEEN=""
    for tag in $(printf '%s' "$raw" | tr ',' ' '); do
        [ -n "$tag" ] || continue
        if ! contains_word "$TAGS_SEEN" "$tag"; then
            TAGS_SEEN="${TAGS_SEEN:+$TAGS_SEEN }$tag"
        fi
        if [ "$tag" = "ros_plugins_minimal" ]; then
            HAS_MINIMAL=true
            continue
        fi
        if name="$(tag_to_name "$tag")"; then
            SELECTED_NAMES="$SELECTED_NAMES $name"
            continue
        fi
        fail "unknown build tag \"$tag\" in PLUGIN_TAGS; valid tags: ros_plugins_minimal${VALID_TAGS:+ $VALID_TAGS}"
    done
}

json_array() {
    local words="$1" item first=1
    printf '['
    for item in $words; do
        if [ "$first" -eq 0 ]; then
            printf ','
        fi
        first=0
        printf '"%s"' "$item"
    done
    printf ']'
}

expected_set() {
    local raw="$1" compiled unavailable name
    parse_tags "$raw"

    if [ -z "$raw" ]; then
        compiled="$ALL_NAMES"
    elif [ "$HAS_MINIMAL" = true ]; then
        compiled="$(sort_words "$BASE_NAMES $SELECTED_NAMES")"
    else
        # Every conditional import file has `|| !ros_plugins_minimal`: a
        # per-plugin tag without the base leaves the whole default catalog in
        # the build. This is the design-point-6 footgun, asserted.
        compiled="$ALL_NAMES"
    fi

    unavailable=""
    for name in $ALL_NAMES; do
        if ! contains_word "$compiled" "$name"; then
            unavailable="$unavailable $name"
        fi
    done
    unavailable="$(sort_words "$unavailable")"

    printf '{"compiled_in":%s,"unavailable":%s}\n' \
        "$(json_array "$compiled")" "$(json_array "$unavailable")"
}

# Go treats a final _test/_<GOOS>/_<GOARCH> token specially in filenames. The
# Makefile path must reject the same names the scaffolder rejects so
# `PLUGINS=foo-linux` cannot silently produce a GOOS-only import file.
GO_SPECIAL_SUFFIXES="test linux amd64"
load_go_special_suffixes() {
    local goos goarch
    while IFS='/' read -r goos goarch; do
        [ -n "${goos:-}" ] && GO_SPECIAL_SUFFIXES="$GO_SPECIAL_SUFFIXES $goos"
        [ -n "${goarch:-}" ] && GO_SPECIAL_SUFFIXES="$GO_SPECIAL_SUFFIXES $goarch"
    done <<EOF
$(go tool dist list 2>/dev/null || true)
EOF
}

is_go_special_suffix() {
    contains_word "$GO_SPECIAL_SUFFIXES" "$1"
}

make_tags() {
    local raw="$1" name normalized suffix found candidate candidate_us tag selected_tags
    [ -n "$(printf '%s' "$raw" | tr -d '[:space:],')" ] || return 0
    load_go_special_suffixes

    selected_tags=""
    for name in $(printf '%s' "$raw" | tr ',' ' '); do
        [ -n "$name" ] || continue
        normalized="$(printf '%s' "$name" | tr '-' '_')"
        suffix="${normalized##*_}"
        if is_go_special_suffix "$suffix"; then
            fail "PLUGINS entry \"$name\" would generate a Go-special _$suffix filename suffix (test/GOOS/GOARCH); choose a different name"
        fi

        found=""
        for candidate in $ALL_NAMES; do
            candidate_us="$(printf '%s' "$candidate" | tr '-' '_')"
            if [ "$candidate_us" = "$normalized" ]; then
                found="$candidate"
                break
            fi
        done
        [ -n "$found" ] || fail "unknown plugin \"$name\" in PLUGINS; known plugins: $ALL_NAMES"
        # Emit tags for the requested names mechanically, in request order,
        # including the unconditional container/namespace imports. Those tags
        # are harmless no-ops for their always-present files; preserving them
        # keeps PLUGINS=<name> a direct name→tag normalization.
        tag="ros_plugin_$(printf '%s' "$found" | tr '-' '_')"
        if ! contains_word "$selected_tags" "$tag"; then
            selected_tags="${selected_tags:+$selected_tags }$tag"
        fi
    done

    printf 'ros_plugins_minimal'
    for tag in $selected_tags; do
        printf ' %s' "$tag"
    done
    printf '\n'
}

mode="--expected"
if [ "$#" -gt 0 ]; then
    case "$1" in
        --expected|--make-tags|--normalize-tags)
            mode="$1"
            shift
            ;;
        --help|-h)
            sed -n '2,16p' "${BASH_SOURCE[0]}"
            exit 0
            ;;
    esac
fi
[ "$#" -le 1 ] || fail "expected at most one argument, got $#"
raw="${1:-}"

load_inventory
for name in $ALL_NAMES; do
    VALID_TAGS="$VALID_TAGS ros_plugin_$(printf '%s' "$name" | tr '-' '_')"
done

case "$mode" in
    --expected)
        expected_set "$raw"
        ;;
    --normalize-tags)
        parse_tags "$raw"
        printf '%s\n' "$TAGS_SEEN"
        ;;
    --make-tags)
        make_tags "$raw"
        ;;
esac