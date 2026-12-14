#!/usr/bin/env bash
# Build, or boot a throwaway overlay on, the same versioned desktop image.
set -euo pipefail
umask 077
recipe=$(cd -- "$(dirname -- "$0")" && pwd)
cd "$recipe/../.."
name=ubuntu26.04-gnome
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
for script in build.sh run-vm.sh customize.sh smoke-test.sh; do
    bash -n "$recipe/$script"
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
    sha256sum --check "$image.sha256"
    qemu-img check -f qcow2 "$image"
    qemu-img create -q -f qcow2 -F qcow2 -b "$out/$image" "$work/disk.qcow2"
    "$recipe/run-vm.sh" "$work" test
    exit 0
fi

git rev-parse --verify HEAD >/dev/null
base=https://cloud-images.ubuntu.com/releases/resolute/release
source_image=ubuntu-26.04-server-cloudimg-amd64.img
keyring=/usr/share/keyrings/ubuntu-cloudimage-keyring.gpg
if [[ ! -r $keyring ]]; then
    echo "Missing $keyring (install ubuntu-keyring)." >&2
    exit 1
fi
download() {
    curl --fail --silent --show-error --location --proto '=https' --retry 4 \
        --output "$work/$1" "$base/$1"
}
download SHA256SUMS
download SHA256SUMS.gpg
gpgv --keyring "$keyring" "$work/SHA256SUMS.gpg" "$work/SHA256SUMS"
digest=$(awk -v file="$source_image" '$2 == "*" file || $2 == file { print $1 }' "$work/SHA256SUMS")
[[ $digest =~ ^[0-9a-f]{64}$ ]] || { echo "Missing or ambiguous source checksum." >&2; exit 1; }
if [[ ! -f $cache/$digest.img ]] || ! echo "$digest  $cache/$digest.img" | sha256sum --check --status; then
    download "$source_image"
    (cd "$work" && echo "$digest  $source_image" | sha256sum --check)
    mv "$work/$source_image" "$cache/$digest.img"
fi

# Start from a full private copy so discards actually release guest blocks.
qemu-img convert -f qcow2 -O qcow2 "$cache/$digest.img" "$work/disk.qcow2"
qemu-img resize "$work/disk.qcow2" 16G
"$recipe/run-vm.sh" "$work" build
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
