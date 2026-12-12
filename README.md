# webapps-shell

[![Checks](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml)
[![Installers](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/matapao/webapps-shell/badge)](https://scorecard.dev/viewer/?uri=github.com/matapao/webapps-shell)

WebApps runs web apps on your own computer, in your browser, and lets them work with your Claude Code or Codex.
Anything an app sends out waits for your OK first, unless a rule of yours allows it. Its assistant is your own Claude
Code or Codex, as you have set it up: it makes and changes apps, and arranges them, as you ask.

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

### Other devices

Another device can use your apps in its browser. In **Settings → Other devices**, choose **Add device**, then whether it
may open every app (also those added later) or only the ones you pick, and whether it may also make and change them.
Give it the one-time code (a QR), and approve it there with the code the device then shows, so the device approved is
the one in front of you. You can change what a device may do, or forget it, at any time.

The device gets the same home as this computer, with the apps it may open, alone or **Side by side**. Its tiles of
apps saved together are its own, as its screen suits: it doesn't show this computer's, and this computer doesn't show
its. One you let make and change apps also has **Edit** and the
**Assistant**, which is your own Claude Code or Codex on this computer, so leave that off for a device others use. A
device never has the devices or the settings: those stay on this computer. A device reaches the computer one of two
ways, each with its own switch:

- **Directly**, with nothing else set up: a device on the same Wi-Fi or hotspot as this computer, or on a VPN you run
  yourself (Tailscale or any other), opens its home at this computer's address. The home and each app have a port of
  their own. It is plain HTTP, as no certificate names a home network's address: use it on networks you trust (a VPN
  encrypts it on its own). The computer answers only devices on such networks, and only by its own addresses or a
  `.local` name.
- **Through the hub**, from anywhere, once the computer has joined one. The home and each app get a random name under
  the gateway's zone, which says nothing of the app, the computer or you. The gateway ends the device's TLS with the
  zone's one certificate and passes what it sent over a NATS hub to this computer, encrypted on the way. It reads none
  of it, adds nothing and logs nothing, and nothing is kept on the way.

A device paired one way reaches the computer that way alone. The icon in the top bar shows whether devices can reach
the computer now.

```sh
webapps-shell remote join -hub tls://HUB:4222 -ca hub-ca.pem -creds this-shell.creds -zone ZONE    # random names under ZONE
webapps-shell gateway -hub tls://HUB:4222 -ca hub-ca.pem -creds gateway.creds \
  -zone ZONE -cert zone.pem -key zone-key.pem                                                   # the public gateway
```

The zone's certificate is one for `*.ZONE`, renewed by an ACME client of the gateway's operator; the gateway reads it
again as it changes. With `-ca`, the hub's own CA is the only one trusted for its TLS. `gateway/webapps-gateway.service`
runs the gateway on a Linux machine beside its hub.

A shell can also serve the public, as a web server does: `-home NAME` is a page of its public apps' icons, and
`-public NAME=APP` an app anyone may open (its own files and its rooms, nothing of the person's). These names are fixed:
the gateway routes each with `-route NAME=HOST` and passes its TLS unread, to end at the shell with a certificate of its
own.

## Make an app

Click **Edit** on the home, then **Make an app**, and give it a name. The app fills the window, with a chat with your
Claude Code or Codex on its right; the agent works in the app's own folder, and the app reloads as it finishes. Every
change is kept as a version: **Changes** shows what changed in its files, and **History** goes back to any version.
**Make a copy** gives you your own copy of any app, its history and all, to change as you like; **Lock** keeps an app
as it is. In **Edit**, click any app to change it the same way.

An app is always on your computer. In **Edit**, its **Storage** also keeps it in a folder you choose: a disk, or a
folder Google Drive, iCloud Drive, OneDrive, Dropbox or Jottacloud keeps in step, found by name. After each change the
app is kept there again, its files, its document and its folders, and **Bring back** puts it back as it was any time
it was kept. The folder holds plain files, each stored once by its content's SHA-256 under
`WebApps/<app>/files/`, and one JSON list per time kept under `WebApps/<app>/kept/`; nothing there is changed after
it is written, so a folder synced between computers never holds half of anything.

Or ask the **Assistant** on the home for one, or the Claude Code or Codex you already use once WebApps is added to it:

```sh
claude mcp add --transport http webapps http://127.0.0.1:8099/mcp
codex mcp add webapps --url http://127.0.0.1:8099/mcp
```

The agent reads what an app can use with the `app_api` tool, writes the app's folder and installs it with `install_app`.
WebApps asks one thing of an app: its folder holds all of it, so any framework or library it uses is copied or built
into the folder, and the app works offline.

## Arrange apps

An app opens alone, filling the window, and your browser's Back button returns to the home. Everything else is done on
the home. **Side by side** picks two to four apps and a layout: **Open** shows them, and **Save together** keeps them as
one tile on the home, with a name. In **Edit**, a tile's **Remove** takes it away again.

The **Assistant** does the same when you ask it: it shows apps alone or together, saves them together or removes them,
renames the computer, shows the code to add a device that opens apps, and shows the tour. It does only what the home
itself offers. It never approves or forgets a device, lets one change apps, switches how devices reach the computer, or
touches sign-ins and keys: those are yours alone. On a device it renames nothing and adds no device either.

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
