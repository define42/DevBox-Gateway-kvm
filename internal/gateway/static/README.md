# Gateway interface assets

`theme.css` and `dashboard.css` come from
[DevBox Gateway](https://github.com/define42/DevBox-Gateway/tree/e4fbf205adb7663167190f1082c41ff81681d3d8/internal/webassets).
The login and dashboard templates use the same layout and component classes,
with DevBox-Gateway-kvm's authenticated forms and supported VM actions.
The upstream MIT license is in `LICENSE-DevBox-Gateway`.

The versioned directories under `vendor` contain files from the official npm
packages [Bootstrap 5.3.9](https://www.npmjs.com/package/bootstrap/v/5.3.9)
(`dist/css/bootstrap.min.css`) and
[Bootstrap Icons 1.13.2](https://www.npmjs.com/package/bootstrap-icons/v/1.13.2)
(`font/bootstrap-icons.min.css` and both fonts from `font/fonts/`). Each
directory includes the package's MIT license.

The gateway serves all styles, scripts and icon fonts locally without a CDN
or frontend build step. `devbox-kvm.css` contains the layout and accessibility
adaptations for the native dashboard.
