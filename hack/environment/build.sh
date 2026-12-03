# Builds the environment image for AGENTZ_PACKAGES, the sorted admitted package
# list, and pushes it to AGENTZ_IMAGE. AGENTZ_DEFAULT_PACKAGES are layered
# below OpenCode so every environment shares them. Registry credentials come
# from REGISTRY_AUTH_FILE or, for ECR, the credential helper.

log=$(mktemp)
exec 3>&2 2> >(tee "$log" >&3)
tee_pid=$!

report() {
    local status=$?
    exec 2>&3
    wait "$tee_pid"
    ((status)) || return 0
    local message
    message=$(grep -m1 -oE '(error: |level=fatal msg=)\S.*' "$log" | sed -E 's/^(error: |level=fatal msg=)//') ||
        message=$(tail -n1 "$log")
    echo "$message" 2>/dev/null >/dev/termination-log || true
}
trap report EXIT

image=$(nix build --no-link --print-out-paths --print-build-logs \
    --option substituters "$AGENTZ_NIX_CACHE_ENDPOINT" \
    --file "$environment" \
    --argstr packages "$AGENTZ_PACKAGES" \
    --argstr defaultPackages "$AGENTZ_DEFAULT_PACKAGES")
skopeo --insecure-policy copy "nix:$image" "docker://$AGENTZ_IMAGE"
