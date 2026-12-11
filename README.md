# webapps-shell

[![Checks](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml)
[![Installers](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/matapao/webapps-shell/badge)](https://scorecard.dev/viewer/?uri=github.com/matapao/webapps-shell)

WebApps runs web apps on your own computer, in your browser, and lets them work with your Claude Code or Codex.
Anything an app sends out waits for your OK first, unless a rule of yours allows it. Its chat is your own Claude Code
or Codex, as you have set it up.

## Install

Download the installer for your system from the [latest release](https://github.com/matapao/webapps-shell/releases/latest)
and open **WebApps**:

- **macOS**: the `.pkg`
- **Windows**: the `-setup.exe` (x64 or arm64)
- **Linux**: the `.run` (amd64 or arm64), with `sh webapps-shell-*.run`

On macOS it goes in Applications (your password is asked once); on Windows and Linux it is installed for you alone.
The first time it opens, you can give it a name of your own.

## Use

```sh
webapps-shell open                  # open it (-app <id>: that app)
webapps-shell install ./some-app    # add an app
webapps-shell runtimes              # which agents are installed and signed in
```

### Remote devices

Another device can use an app from anywhere, in its browser: turn the app on in **Settings → Remote devices**, add
the device with its one-time code (a QR), and approve it there with the code the device then shows (so the device
approved is the one in front of you). The device's TLS ends here, on this computer; a public
gateway passes its bytes over a NATS hub without reading them, and nothing is kept on the way. The switch there (and the
icon in the top bar) shows whether the computer is at the hub; off, nothing listens for other devices at all.

```sh
webapps-shell remote join -hub tls://HUB:4222 -ca hub-ca.pem -creds this-shell.creds -name NAME=APP  # the app's name
webapps-shell gateway -hub tls://HUB:4222 -ca hub-ca.pem -creds gateway.creds -route NAME=HOST       # the public gateway
```

With `-ca`, the hub's own CA is the only one trusted for its TLS. `gateway/webapps-gateway.service` runs the gateway
on a Linux machine beside its hub.

A shell can also serve the public, as a web server does: `-home NAME` is a page of its public apps' icons, and
`-public NAME=APP` an app anyone may open (its own files and its rooms, nothing of the person's).

## Make an app

Click **Make an app** on the home and give it a name. The app fills the window, with a chat with your Claude Code or
Codex on its right; the agent works in the app's own folder, and the app reloads as it finishes. Every change is kept as
a version: **Changes** shows what changed in its files, and **History** goes back to any version. **Make a copy** gives
you your own copy of any app, its history and all, to change as you like; **Lock** keeps an app as it is. An app opened
from the home is changed from its corner menu.

An app is always on your computer. Its corner menu's **Storage** also keeps it in a folder you choose: a disk, or a
folder Google Drive, iCloud Drive, OneDrive, Dropbox or Jottacloud keeps in step, found by name. After each change the
app is kept there again, its files, its document and its folders, and **Bring back** puts it back as it was any time
it was kept. The folder holds plain files, each stored once by its content's SHA-256 under
`WebApps/<app>/files/`, and one JSON list per time kept under `WebApps/<app>/kept/`; nothing there is changed after
it is written, so a folder synced between computers never holds half of anything.

Or ask for one in the chat, or in the Claude Code or Codex you already use once WebApps is added to it:

```sh
claude mcp add --transport http webapps http://127.0.0.1:8099/mcp
codex mcp add webapps --url http://127.0.0.1:8099/mcp
```

The agent reads what an app can use with the `app_api` tool, writes the app's folder and installs it with `install_app`.

An app is a folder of static files with an `app.json` (`id`, `name`, `version`, `icon`; optionally `graph`, its tools,
`https`, the addresses its page may reach, and `sandboxed`, its folders of content it hosts but doesn't trust, served
sandboxed for its own pages to frame). Its page gets an origin and a token of its own, and this API:

- `/shell/apps/<id>/state`: its JSON document
- `/shell/turns`: tasks run by the person's agent, with the app's tools
- `/shell/folders/<app>/<folder>`: its files
- `/shell/connections`: its services, whose keys and sign-in the shell keeps
- `/boxes`: its calls waiting for the person
- `/.webapps/rooms`: a WebSocket (subprotocol `webapps.rooms.v1`) to its rooms, where its pages meet live, here, on
  other devices and on a public name: members in roles the app names, a leader, messages to everyone, the leader or
  one member, each member's state, and joining by invite, link, QR or short code. Every message is a
  [CloudEvent](https://cloudevents.io) in its JSON format; binary messages are `[channel][to][flags][bytes]`, flags 1
  for a droppable one, which a reader already behind doesn't get. Its client:
  `import { connect } from "/.webapps/rooms.js"`.

## Build

```sh
go build .
go test ./...
npm ci && npm run build             # the page
installers/build.sh                 # the installers (APP=./some-app: an app's own)
```

## Security

Report a vulnerability privately with GitHub's
[Report a vulnerability](https://github.com/matapao/webapps-shell/security/advisories/new).

## License

[MIT](LICENSE)
