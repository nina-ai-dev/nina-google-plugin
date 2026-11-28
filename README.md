# nina-google-plugin

Nina's **Google Services plugin**: her agenda on the person's calendar and tasks, the person's photos and YouTube.
It is one Google integration, and the person chooses its services. Gmail is not included. The OAuth app is Nina's
own, and it runs in the person's own project (Google's personal mode). The architecture: nina-live
`docs/design/plugins.md`.

- `plugin.yaml` is the manifest.
- `domains/agenda` was moved here with its history from nina-narratives `devices/`, which now links it
  (`devices/agenda -> ../../nina-google-plugin/domains/agenda`). Check this repo out beside nina-narratives.
- `binding/` is its Go part. It registers itself as google-services, and the deployment's binary links it (Nina
  with Home Assistant's `cmd/nina`, the tablet's `mobile/`). It brings:
  - her Google integration in her guided setup (the services she may use, Google's personal-mode project, the
    sign-in, the YouTube key);
  - her Google backends: her agenda, the read tools' lists and calendars, her silent context's lines, the albums
    and the Picker, YouTube.

  `google/` holds Google's APIs; `youtube/`, `cmd/nina-google-auth` and `cmd/nina-photos` are here too.
- `domains/images.golden` holds its image, built in its composition with the pinned metisc.
- CI: `certify.yml` checks the image, then the catalog's whole certification with this version of the plugin in
  it; `go.yml` runs the binding's tests.
