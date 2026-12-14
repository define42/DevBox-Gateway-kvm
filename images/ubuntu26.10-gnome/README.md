# Ubuntu 26.10 GNOME image

This recipe tracks the Ubuntu 26.10 release stream. The [guest
recipe](../ubuntu/customize.sh) installs GNOME on Wayland, GNOME Web, Go,
Docker, Buildx and Compose with AppArmor enabled.

Follow the [host setup and verification guide](../README.md), then run these
commands from the repository root.

```bash
make image-check IMAGE=ubuntu26.10-gnome
make image IMAGE=ubuntu26.10-gnome
make image-test IMAGE=ubuntu26.10-gnome
```

Upload `dist/images/ubuntu26.10-gnome/ubuntu26.10-gnome-v0.0.0.qcow2` under
**Admin → Base Images**. The [gateway provisions each VM](../README.md#connect-through-the-gateway)
with its own login.
