#!/usr/bin/env bash
# Called only by the publishing job after all selected KVM tests succeed.
set -euo pipefail

version=${1:?missing image version}
shift
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $# -gt 0 ]] || exit 2
# Each run can build new bytes from updated distribution mirrors, even when
# the requested version is unchanged. Never overwrite another run's files.
tag="gnome-images-v$version-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
notes="$RUNNER_TEMP/gnome-images.md"
assets=()
{
    printf 'Built and boot-tested on KVM from [commit %s](https://github.com/%s/commit/%s).\n\n' \
        "${GITHUB_SHA:0:12}" "$GITHUB_REPOSITORY" "$GITHUB_SHA"
    cat <<'NOTES'
Download a desktop's complete `.qcow2.zst` and upload it under **Admin → Base Images**.
The gateway decompresses it during upload. For split downloads, join all
numbered parts in order into a single `.qcow2.zst` before uploading.

To verify a download locally, save the archive or all its parts and the matching
`.qcow2.sha256` in an empty directory. Run the commands below for your desktop.
The checksum covers the uncompressed `.qcow2`, which you can also upload.
The manifest records the build source.
NOTES
} > "$notes"

for image in "$@"; do
    [[ $image =~ ^[a-z0-9.]+-gnome$ ]] || exit 2
    disk="$image-v$version.qcow2"
    base="$RUNNER_TEMP/gnome-images/$image/$disk"
    jq -e --arg image "$image" --arg version "$version" --arg sha "$GITHUB_SHA" '
        .image == $image and .version == $version and .git_commit == $sha and
        .architecture == "amd64" and .format == "qcow2"
    ' "$base.manifest.json" >/dev/null
    # Match the checksum and filename without materializing another 4 GiB disk.
    digest=$(zstd -dc -- "$base.zst" | sha256sum | cut -d' ' -f1)
    if [[ $(cat "$base.sha256") != "$digest  $disk" ]]; then
        echo "Checksum or filename mismatch for $disk" >&2
        exit 1
    fi
    assets+=("$base.sha256" "$base.manifest.json")
    {
        printf '\n### %s\n\n' "$image"
        # GitHub requires each release asset to be smaller than 2 GiB.
        if (( $(stat -c %s "$base.zst") >= 2147483648 )); then
            split --bytes=1900M --numeric-suffixes=1 --suffix-length=2 "$base.zst" "$base.zst.part-"
            assets+=("$base.zst.part-"*)
            echo 'Download all numbered parts for this desktop.'
            printf '\n```bash\ncat %s.zst.part-* | zstd -d > %s\n' "$disk" "$disk"
        else
            assets+=("$base.zst")
            printf '```bash\nzstd -d %s.zst\n' "$disk"
        fi
        printf 'sha256sum --check %s.sha256\n```\n' "$disk"
    } >> "$notes"
done

# gh stages the supplied assets on a draft before publishing. Keep the
# repository's Latest link pointing to the regular DEB/RPM package release.
url=$(gh release create "$tag" --repo "$GITHUB_REPOSITORY" --target "$GITHUB_SHA" \
    --title "GNOME desktop images v$version (run $GITHUB_RUN_ID.$GITHUB_RUN_ATTEMPT)" \
    --notes-file "$notes" --latest=false "${assets[@]}")
printf '[Download the GNOME desktop images](%s)\n' "$url" | tee -a "$GITHUB_STEP_SUMMARY"
