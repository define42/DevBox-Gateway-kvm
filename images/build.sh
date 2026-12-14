#!/usr/bin/env bash
# Build, or boot a throwaway overlay on, the same versioned desktop image.
set -euo pipefail
umask 077
family=$1
release=$2
source_id=$3
shift 3
case "$family" in
    ubuntu|rocky) ;;
    *) echo "Unsupported distribution: $family" >&2; exit 2 ;;
esac
[[ $release =~ ^[0-9]+([.][0-9]+)?$ ]] || exit 2
cd -- "$(dirname -- "$0")/.."
recipe="$PWD/images/$family"
runner="$PWD/images/run-vm.sh"
name="$family$release-gnome"
version=${IMAGE_VERSION:-0.0.0}
action=${1:-image}
case $action in
    image|image-test|image-check) ;;
    *) echo "Usage: $0 [image|image-test|image-check]" >&2; exit 2 ;;
esac
if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Expected IMAGE_VERSION=MAJOR.MINOR.PATCH" >&2
    exit 2
fi
for script in "images/$name/build.sh" images/build.sh "$runner" "$recipe/customize.sh" images/smoke-test.sh; do
    bash -n "$script"
done
for file in OVMF_CODE_4M.fd OVMF_VARS_4M.fd; do
    test -s "internal/gateway/firmware/$file"
done
if [[ $action == image-check ]]; then
    echo "Checked $name recipe and firmware."
    exit 0
fi

if [[ $(uname -sm) != 'Linux x86_64' || ! -r /dev/kvm || ! -w /dev/kvm ]]; then
    echo "The image builder requires Linux x86-64 and read/write access to /dev/kvm." >&2
    exit 1
fi
tools=(qemu-img qemu-system-x86_64 xorriso timeout sha256sum flock)
if [[ $action == image ]]; then
    tools+=(curl git gpgv python3)
    if [[ $family == rocky ]]; then tools+=(gpg); fi
else
    tools+=(openssl)
fi
for tool in "${tools[@]}"; do
    command -v "$tool" >/dev/null || { echo "Missing command: $tool" >&2; exit 1; }
done
cache="$PWD/.cache/images/$name"
out="$PWD/dist/images/$name"
image="$name-v$version.qcow2"
mkdir -p "$cache" "$out"
exec 9>"$cache/build.lock"
flock 9
work=$(mktemp -d "$cache/work.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ $action == image-test ]]; then
    cd "$out"
    # Check the selected file even if another version's sidecar was copied here.
    expected=$(cat "$image.sha256")
    actual=$(sha256sum "$image")
    if [[ $expected != "$actual" ]]; then
        echo "Checksum or filename mismatch for $image" >&2
        exit 1
    fi
    echo "$image: OK"
    qemu-img check -f qcow2 "$image"
    qemu-img create -q -f qcow2 -F qcow2 -b "$out/$image" "$work/disk.qcow2"
    "$runner" "$work" test "$family" "$release"
    exit 0
fi

git rev-parse --verify HEAD >/dev/null
download() {
    curl --fail --silent --show-error --location --proto '=https' --retry 4 \
        --output "$work/$1" "${2:-$base/$1}"
}
case $family in
    ubuntu)
        base="https://cloud-images.ubuntu.com/releases/$source_id/release"
        source_image="ubuntu-$release-server-cloudimg-amd64.img"
        keyring=/usr/share/keyrings/ubuntu-cloudimage-keyring.gpg
        if [[ ! -r $keyring ]]; then
            echo "Missing $keyring (install ubuntu-keyring)." >&2
            exit 1
        fi
        download SHA256SUMS
        download SHA256SUMS.gpg
        gpgv --keyring "$keyring" "$work/SHA256SUMS.gpg" "$work/SHA256SUMS"
        digest=$(awk -v file="$source_image" '$2 == "*" file || $2 == file { print $1 }' "$work/SHA256SUMS")
        ;;
    rocky)
        mirror=https://download.rockylinux.org/pub/rocky
        base="$mirror/$release/images/x86_64"
        source_image="Rocky-$release-GenericCloud.latest.x86_64.qcow2"
        # Pin the official release key before trusting the detached signature.
        download key.asc "$mirror/RPM-GPG-KEY-Rocky-$release"
        (cd "$work" && echo "$source_id  key.asc" | sha256sum --check)
        gpg --batch --dearmor --output "$work/key.gpg" "$work/key.asc"
        sums="$source_image.CHECKSUM"
        download "$sums"
        download "$sums.asc"
        gpgv --keyring "$work/key.gpg" "$work/$sums.asc" "$work/$sums"
        digest=$(awk -v file="$source_image" '$1=="SHA256" && $2=="(" file ")" && $3=="=" { print $4 }' "$work/$sums")
        ;;
esac
[[ $digest =~ ^[0-9a-f]{64}$ ]] || { echo "Missing or ambiguous source checksum." >&2; exit 1; }
if [[ ! -f $cache/$digest.img ]] || ! echo "$digest  $cache/$digest.img" | sha256sum --check --status; then
    download "$source_image"
    (cd "$work" && echo "$digest  $source_image" | sha256sum --check)
    mv "$work/$source_image" "$cache/$digest.img"
fi

# Start from a full private copy so discards actually release guest blocks.
qemu-img convert -f qcow2 -O qcow2 "$cache/$digest.img" "$work/disk.qcow2"
qemu-img resize "$work/disk.qcow2" 16G
"$runner" "$work" build "$family" "$release"
# BASE_IMAGE expects an uncompressed, standalone QCOW2. Compact away free space.
qemu-img convert -f qcow2 -O qcow2 "$work/disk.qcow2" "$work/$image"
qemu-img check -f qcow2 "$work/$image"
(cd "$work" && sha256sum "$image" > "$image.sha256")
python3 - "$name" "$version" "$base/$source_image" "$digest" > "$work/$image.manifest.json" <<'PY'
import datetime, json, subprocess, sys
name, version, url, sha = sys.argv[1:]
def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()
print(json.dumps(dict(image=name, version=version, architecture="amd64", format="qcow2",
    source_url=url, source_sha256=sha, git_commit=git("rev-parse", "HEAD"),
    git_dirty=bool(git("status", "--porcelain")),
    built_at=datetime.datetime.now(datetime.timezone.utc).isoformat()), indent=2))
PY
mv "$work/$image" "$work/$image.sha256" "$work/$image.manifest.json" "$out/"
echo "Built $out/$image"
