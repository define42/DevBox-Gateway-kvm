#!/usr/bin/env bash
set -euo pipefail

publisher="$(dirname -- "${BASH_SOURCE[0]}")/image-release.sh"
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
export RUNNER_TEMP="$temp" GITHUB_STEP_SUMMARY="$temp/summary"
export GITHUB_RUN_ID=12345 GITHUB_RUN_ATTEMPT=1 GITHUB_REPOSITORY=example/devbox
export GITHUB_SHA=0123456789abcdef0123456789abcdef01234567
unset GH_TOKEN GITHUB_TOKEN

# Exercise the real validation and command construction without contacting GitHub.
cat > "$temp/gh" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ $1 == release && $2 == view ]]; then
    echo 'release not found' >&2
    exit 1
fi
printf '%s\n' "$@" >> "$RUNNER_TEMP/calls"
[[ $1 == release && $2 == create ]] || exit 1
printf 'https://github.com/%s/releases/tag/%s\n' "$GITHUB_REPOSITORY" "$3"
STUB
chmod +x "$temp/gh"
export PATH="$temp:$PATH"

fixture() (
    local name=$1 disk="$1-v1.2.3.qcow2"
    mkdir -p "$temp/gnome-images/$name"
    cd "$temp/gnome-images/$name"
    printf 'test disk for %s\n' "$name" > "$disk"
    sha256sum "$disk" > "$disk.sha256"
    zstd -q --force --rm "$disk"
    cat > "$disk.manifest.json" <<JSON
{"image":"$name","version":"1.2.3","git_commit":"$GITHUB_SHA","architecture":"amd64","format":"qcow2"}
JSON
)

reject() {
    if bash "$publisher" "$@" > "$temp/log" 2>&1 || [[ -e $temp/calls ]]; then
        printf 'Unexpected release attempt for %s\n' "$*" >&2
        exit 1
    fi
}

images=(ubuntu26.10-gnome rocky9-gnome)
fixture "${images[0]}"
reject 1.2.3 "${images[@]}" # Missing second artifact must block the whole release.
fixture "${images[1]}"
reject 1.2 "${images[@]}"
disk="$temp/gnome-images/rocky9-gnome/rocky9-gnome-v1.2.3.qcow2"
sed -i "s/$GITHUB_SHA/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/" "$disk.manifest.json"
reject 1.2.3 "${images[@]}"
fixture "${images[1]}"
sed -i 's/rocky9/rocky10/' "$disk.sha256"
reject 1.2.3 "${images[@]}"
fixture "${images[1]}"
printf 'wrong bytes\n' | zstd -q > "$disk.zst"
reject 1.2.3 "${images[@]}"
fixture "${images[1]}"

bash "$publisher" 1.2.3 "${images[@]}"
grep -q '^gnome-images-v' "$temp/calls"
grep -Fxq -- '--latest=false' "$temp/calls"
grep -Fx -A1 -- '--target' "$temp/calls" | grep -Fxq "$GITHUB_SHA"
for name in "${images[@]}"; do
    for suffix in zst sha256 manifest.json; do
        grep -Fq "$name-v1.2.3.qcow2.$suffix" "$temp/calls"
    done
done

# Force the asset size boundary without writing a 2 GiB test fixture.
cat > "$temp/stat" <<'STUB'
#!/usr/bin/env bash
echo 2147483648
STUB
chmod +x "$temp/stat"
export GITHUB_RUN_ATTEMPT=2
: > "$temp/calls"
bash "$publisher" 1.2.3 rocky9-gnome
grep -Fxq "$disk.zst.part-01" "$temp/calls"
if grep -Fxq "$disk.zst" "$temp/calls"; then
    echo 'Oversize image was uploaded unsplit' >&2
    exit 1
fi
cmp "$disk.zst" "$disk.zst.part-01"
echo 'Image release tests passed'
