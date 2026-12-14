# Rocky Linux 10 GNOME image

The build and gateway hosts must expose x86-64-v3 or newer. The [guest
recipe](../rocky/customize.sh) installs GNOME on Wayland, Firefox, Go and Podman
with SELinux enabled.

Follow the [host setup and verification guide](../README.md), then run these
commands from the repository root.

```bash
make image-check IMAGE=rocky10-gnome
make image IMAGE=rocky10-gnome
make image-test IMAGE=rocky10-gnome
```

Upload `dist/images/rocky10-gnome/rocky10-gnome-v0.0.0.qcow2` under
**Admin → Base Images**. The [gateway provisions each VM](../README.md#connect-through-the-gateway)
with its own login.
