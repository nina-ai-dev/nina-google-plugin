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
- `gmod/` is the plugin as Nina loads it: a WASM module in her own process, on her contract (nina-live
  `wasmplug/ABI.md`), built from `cmd/nina-google-module` with TinyGo (`nina-google.wasm`, about 250 KB; the
  release workflow builds it). Its tools are the ones the old process had (`cmd/nina-google`, kept as source), with
  the same answers: her tasks' `google_*` tools, and her own `nina_agenda_*`, `nina_mail_*`, `nina_videos_*` and
  `nina_photos_*` (the skills it provides). Nina carries its frameworks: Google's MCP servers through her MCP client
  (the `mcp` facility; Gmail in the stateless form), its sign-in file (`google-token.json`, `data_get`), a picked photo
  relayed into her album without passing through the module (`http_relay`), her local time and zone (`clock`). Every
  five minutes it tells her world the next two days, the open tasks and the unread mail.
- `domains/images.golden` holds its image, built in its composition with the pinned metisc.
- CI: `certify.yml` checks the image, then the catalog's whole certification with this version of the plugin in
  it; `go.yml` runs the binding's tests.
