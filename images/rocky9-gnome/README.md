# Rocky Linux 9 GNOME image

The build and gateway hosts must expose x86-64-v2 or newer. The [guest
recipe](../rocky/customize.sh) installs GNOME on Wayland, Firefox, Go and Podman
with SELinux enabled.

Follow the [host setup and verification guide](../README.md), then run these
commands from the repository root.

```bash
make image-check IMAGE=rocky9-gnome
make image IMAGE=rocky9-gnome
make image-test IMAGE=rocky9-gnome
```

Upload `dist/images/rocky9-gnome/rocky9-gnome-v0.0.0.qcow2` under
**Admin → Base Images**. The [gateway provisions each VM](../README.md#connect-through-the-gateway)
with its own login.

## Check the first resize

Rocky 9's GDM 40.1 can reopen the login screen on the first display change.
It retains a graphics event listener after a startup timeout on the gateway's
non-VGA VirtIO GPU. The [upstream GDM fix](https://github.com/GNOME/gdm/commit/97c12fa6e446815899470a3c8cffb33c014f2e3d)
is present in Rocky 10. On Rocky 9, `devbox-gdm-display.service` sends one DRM
change event while the greeter is active to clear the pending listener.

To check the workaround, sign in without resizing the login window. Open
Terminal, run `echo $$`, then resize the RDP window. The desktop should stay
visible and `echo $$` should print the same shell process ID. To check the
startup service, run `sudo journalctl -b -u devbox-gdm-display.service`.
