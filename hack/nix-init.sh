#!/usr/bin/env bash

set -euo pipefail

readonly agent_root="${AGENTZ_NIX_ROOT:-/mnt/nix}"
readonly agent_store_root="${agent_root}/nix"
readonly agent_profile_link="${agent_root}/profile"
readonly link_root='/tmp/nix-link'
readonly runtime_store='/runtime-nix-store'
readonly mode="${1:-}"

link_runtime_store() {
    local dest
    local path

    mkdir -p "$runtime_store"

    # The agent only mounts the exact closure copied into its PVC.
    # We expose that closure under /nix/store by linking those paths
    # into the emptyDir store prepared by the init containers.
    shopt -s nullglob
    for path in "$agent_store_root"/store/*; do
        dest="$runtime_store/$(basename "$path")"

        # nix-store-init may have already copied this exact store path from
        # the image. Nix store basenames are content-addressed, so an
        # existing entry with the same basename is already the correct
        # runtime path and should not be replaced.
        if [[ -e "$dest" || -L "$dest" ]]; then
            continue
        fi

        ln -s "$path" "$dest"
    done
    shopt -u nullglob
}

stage_runtime() {
    local profile_target

    mkdir -p "$link_root"
    if [[ ! -d "$agent_store_root/store" ]]; then
        echo "agent store is not prepared"
        exit 1
    fi
    if [[ ! -L "$agent_profile_link" ]]; then
        echo "agent profile link is not prepared"
        exit 1
    fi

    profile_target="$(readlink "$agent_profile_link")"
    if [[ -z "$profile_target" ]]; then
        echo "agent profile link target is empty"
        exit 1
    fi

    ln -sfn "$agent_store_root/store" "$link_root/store"
    ln -sfn "$profile_target" "$link_root/profile"
    link_runtime_store
}

main() {
    case "$mode" in
        stage-runtime)
            stage_runtime
            ;;
        *)
            echo "unknown mode: $mode"
            exit 1
            ;;
    esac
}

main
