# Ubuntu 26.04 LTS GNOME image

This is the default recipe. The [guest recipe](../ubuntu/customize.sh) installs
GNOME on Wayland, GNOME Web, Go, Docker, Buildx and Compose with AppArmor
enabled.

Follow the [host setup and verification guide](../README.md), then run these
commands from the repository root.

```bash
make image-check IMAGE=ubuntu26.04-gnome
make image IMAGE=ubuntu26.04-gnome
make image-test IMAGE=ubuntu26.04-gnome
```

Upload `dist/images/ubuntu26.04-gnome/ubuntu26.04-gnome-v0.0.0.qcow2` under
**Admin → Base Images**. The [gateway provisions each VM](../README.md#connect-through-the-gateway)
with its own login.
