# webapps-shell

[![Checks](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml)
[![Installers](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/matapao/webapps-shell/badge)](https://scorecard.dev/viewer/?uri=github.com/matapao/webapps-shell)

WebApps runs web apps on your own computer, in your browser, and lets them work with your Claude Code or Codex.
Calls through a connector wait for your OK unless a rule allows them. An app's web page can also make its own
network requests. Install apps only from sources you trust. The assistant uses your own Claude
Code or Codex, as you have set it up: it makes and changes apps, and arranges them, as you ask.

## What it offers

**For you:**

- **Apps**, each on an origin of its own: open alone, side by side, or saved together as one tile on the home. Each
  tile shows how its app is doing: a count of what waits for your OK, a ring while its agent works, a dot when it
  finished since you last opened it, a red mark when it went wrong.
- **Making apps** with your own agent: it changes an app as you ask, every change a version you can go back to; copy an
  app, lock it, or keep it in a folder of your choosing too.
- **Adding apps** from webapps.sh, from any site that offers them, or from a `.webapp` file someone shared.
- **Connectors**: the services your apps and your agent use as tools, in one list, with the apps that may use each on
  your behalf; add one by its address, describe one to the Assistant, or add one your Claude Code or Codex reaches.
- **Your OK** on what leaves: every call to a service waits in the **outbox** until you let it go, and what comes back
  waits in the **inbox** when WebApps finds something in it to ask you about. Your rules let a tool through for good.
- **The Assistant** on the home, your Claude Code or Codex, which arranges apps and makes them for you. It never uses
  an app: an app that wants an assistant has one of its own.
- **AI chats**: Claude's or ChatGPT's chat in a browser makes and changes the apps you let it, through the hub. It never
  uses an app or reads its data.
- **Other devices**: any browser reaches the apps you choose, directly on this network or through the hub.
- **Public names**: apps anyone may open, and install in their own WebApps.

**For an app to build on:** its document, its folders, tasks run by your agent with the app's tools, the services
it connects (whose keys and sign-in WebApps keeps), its calls waiting for you to show on its own cards, and rooms where
its pages meet live, on this computer and on other devices. Its tools are nodes of the **graph**: each tool and the
service behind it (a web API or an MCP server), which your agent and the app's tasks call through the outbox and inbox,
and which can lead to more tools as they are used. An app uses what it needs of these (see [An app](#an-app)).

## Install

Download the installer for your system from the [latest release](https://github.com/matapao/webapps-shell/releases/latest)
and open **WebApps**:

- **macOS**: the `.pkg`
- **Windows**: the `-setup.exe` (x64 or arm64)
- **Linux**: the `.run` (amd64 or arm64), with `sh webapps-shell-*.run`

On macOS it goes in Applications (your password is asked once); on Windows and Linux it is installed for you alone.
The first time it opens, you can give it a name of your own.

### Updating an existing installation

- Open WebApps again from its launcher. The address it opens works once and expires after a minute.
  Older logs may contain an owner token. Keep them private. If they were shared, replace the owner token
  while WebApps is stopped and reopen your apps. Reconnect affected clients and devices.
- A saved approval needs a known caller, tool and service. WebApps asks again for older rules that lack
  this information. Start a new turn for sessions created before WebApps tracked their app and folder.
- If an older Windows or Linux installation has no record of which bundled files belong to WebApps,
  the installer may stop. Back up that installation before moving its old program files aside.
  Keep the separate WebApps data folder.
- If a lock record is missing, WebApps refuses to run the app. Check the files against a trusted copy
  before unlocking and relocking an app you locked yourself. A maker lock requires the original source.

## Use

```sh
webapps-shell open                  # open it (-app <id>: that app; a .webapp file or a link: offered to install)
webapps-shell install ./some-app    # add an app: its folder, a .webapp file or an address
webapps-shell runtimes              # which agents are installed and signed in
```

### Other devices

Another device can use your apps in its browser. In **Settings → Other devices**, choose **Add device**, then whether it
may open every app (also those added later) or only the ones you pick, and whether it may also make and change them.
Give it the one-time code (a QR), and approve it there with the code the device then shows, so the device approved is
the one in front of you. You can change what a device may do, or forget it, at any time.

The device gets the same home as this computer, with the apps it may open, alone or **Side by side**. Its tiles of
apps saved together are its own, as its screen suits: it doesn't show this computer's, and this computer doesn't show
its. One you let change apps also has **Edit**, to take those apps back to a version, lock them and copy them. On a
device, WebApps' own home starts nothing: it has no Assistant and makes no app with one. An app's page there does what
its maker made it do, as on this computer, its tasks included: what it reaches waits for your OK the same way.
A device never has the devices or the settings: those stay on this computer. A device reaches the computer one of two
ways, each with its own switch:

- **Directly**, with nothing else set up: a device on the same Wi-Fi or hotspot as this computer, or on a VPN you run
  yourself (Tailscale or any other), opens its home at this computer's address. The home and each app have a port of
  their own. It is plain HTTP, as no certificate names a home network's address: use it on networks you trust (a VPN
  encrypts it on its own). The computer answers only devices on such networks, and only by its own addresses or a
  `.local` name.
- **Through the hub**, from anywhere. Turning it on joins the hub by itself the first time, when the shell knows one
  (`serve -enroll FILE`, which an installer can set): the computer makes a key of its own and gets a random name at the
  hub, which may take only what is sent to that name; only the key's public half is sent. The home and each app get a
  random name under the gateway's zone, which says nothing of the app, the computer or you. The gateway ends the
  device's TLS with the zone's one certificate and passes what it sent over a NATS hub to this computer, encrypted
  between each of them, so the gateway and the hub have it as it is: run them, or use ones you trust. They read none
  of it, add nothing and log nothing, and nothing is kept on the way.

Both ways are off until you turn them on. A device paired one way reaches the computer that way alone. The icon in the
top bar shows whether devices can reach the computer now.

```sh
webapps-shell remote join -hub tls://HUB:4222 -ca hub-ca.pem -creds this-shell.creds -zone ZONE    # random names under ZONE
webapps-shell gateway -hub tls://HUB:4222 -ca hub-ca.pem -creds gateway.creds \
  -zone ZONE -cert zone.pem -key zone-key.pem                                                   # the public gateway
webapps-shell enroll-service -hub tls://HUB:4222 -ca hub-ca.pem -creds enroll.creds \
  -signer account.nk                                                                            # credentials for new shells
```

`-enroll FILE` on `serve` is a JSON file, `{"hub", "zone", "creds", "ca"}`: its `creds` may ask the enrollment
service (`webapps.enroll`) and nothing else. The service signs each new shell's credentials with the account's key
(or a signing key, with `-account`) and keeps nothing of an ask.

The zone's certificate is one for `*.ZONE`, renewed by an ACME client of the gateway's operator; the gateway reads it
again as it changes. With `-ca`, the hub's own CA is the only one trusted for its TLS. `gateway/webapps-gateway.service`
runs the gateway on a Linux machine beside its hub.

A shell can also serve the public, as a web server does: `-home NAME` is a page of its public apps' icons, and
`-public NAME=APP` an app anyone may open (its own files and its rooms, nothing of the person's), and anyone with
WebApps may install (its catalogue, at both names). These names are fixed:
the gateway routes each with `-route NAME=HOST` and passes its TLS unread, to end at the shell with a certificate of its
own.

## Make an app

Click **Edit** on the home, then **Make an app**, and give it a name. The app fills the window, with a chat with your
Claude Code or Codex on its right; the agent works in the app's own folder, and the app reloads as it finishes. Every
change is kept as a version: **Changes** shows what changed in its files, and **History** goes back to any version.
**Make a copy** gives you your own copy of any app, its history and all, to change as you like; **Lock** keeps an app
as it is. In **Edit**, click any app to change it the same way.

A locked app runs only as it was locked: WebApps keeps the SHA-256 of each of its files, and once one is changed, taken
away or added outside WebApps, it no longer runs it and says so on the home. An app's maker can keep it as it is for
everyone (`"editable": false` in its `app.json`): it is installed locked, it can't be unlocked, copied or changed, and
only what comes after it where it came from updates it. Outside WebApps its files are a web page like any other.

An app is always on your computer. In **Edit**, its **Storage** also keeps it in a folder you choose: a local folder or
disk, or a cloud folder a provider keeps in step, which WebApps finds for you. After each change the
app is kept there again, its files, its document and its folders, and **Bring back** puts it back as it was any time
it was kept. The folder holds plain files, each stored once by its content's SHA-256 under
`WebApps/<app>/files/`, and one JSON list per time kept under `WebApps/<app>/kept/`; nothing there is changed after
it is written, so a folder synced between computers never holds half of anything.

Or ask the **Assistant** on the home for one. To add WebApps to a local MCP client, use
`http://127.0.0.1:8099/mcp` with bearer authentication. On first start the shell creates
`mcp-tokens` in its data folder. Configure one line as the client's private bearer token using its secret settings.
Use a different randomly generated token of at least 32 characters per client, one per line.
Deleting a line revokes that credential. Existing HTTP clients need this setting after updating.
These clients can install apps and use local management tools. Give access only to trusted clients.
Keep the separate `token` file private. Use `webapps-shell open` to open the home.

The agent reads what an app can use with the `app_api` tool, writes the app's folder and installs it with `install_app`.
WebApps asks one thing of an app: its folder holds all of it, so any framework or library it uses is copied or built
into the folder, and the app works offline.

## Add an app

In **Edit**, **Add an app** shows the apps webapps.sh offers, and takes a site's address, a link to an app, or a
`.webapp` file, picked or dropped on the home. Nothing is installed before you say so: it shows the app, where it came
from and what its page reaches without asking, and you install it, or keep it beside an app of yours with the same id.
WebApps remembers where each app came from, and **Add an app** says when there is a newer version there; the version you
had stays among its versions. WebApps reads a site's apps, their icons and packages itself: your browser asks the site
nothing.

An app put in place of one from elsewhere (another site, or a file) starts over, after you confirm it: the one it
replaces is removed with its data, folders, versions and lock, its connectors and their keys, the apps you let it use or
let use it, its rules in the outbox and inbox, and the devices you gave it to. What it left waiting for your OK is
refused, and stays yours alone. Your agent installing a folder of yours in place of one from elsewhere does the same. A
copy kept in a folder of your choosing is yours, and stays. Keep both to keep the one you have. A maker-locked update must have a higher numeric version
from its recorded source. Packages may contain at most 10,000 entries and 512 MiB of expanded data.
A download is limited to 128 MiB, and a pending offer expires after 15 minutes.

- A `.webapp` file is the zip of an app's folder, its `app.json` at the root. An app's **Share**, in **Edit**, saves one
  to send to someone who has WebApps.
- A site offers apps with a catalogue at `/.well-known/webapps.json`:
  `{"name", "apps": [{"id", "name", "version", "description", "icon", "package", "sha256"}]}`, each `package` the address
  of its `.webapp` (or one relative to the catalogue's), `icon` a picture's the same way (SVG, PNG, JPEG, GIF, WebP or
  AVIF, at most 1 MiB), and `sha256` the package's SHA-256, which WebApps checks. Any page
  of the site leads to it. A shell serving public apps offers them so, as webapps.sh does.
- A site's install button is a link: `webapps://install?from=<the catalogue's or the package's address>&id=<the app>`.
  The installers make WebApps open such links, and `.webapp` files opened from your downloads, on that app.
- `webapps-shell install` takes the same, with nothing to confirm: a folder, a `.webapp` file or an address (`-id` names
  one app of a catalogue). It replaces an app from elsewhere only with what comes after it there; anything else is for
  **Add an app**. An app shipped with WebApps doesn't replace one from elsewhere either.

## Connectors

**Settings** lists every connector: yours, and each app's own. Each says where it came from, whether it is on, how many
tools it has, and which apps may use it on your behalf; a press on an app's name lets it or takes that back. **What each
app uses** shows, for every app, the connectors it uses, the services its graph brings and the addresses its page
reaches without asking. Under **AI chats**, you choose for each chat the apps it may change (their files and versions,
never their data) and whether it may make new ones.

- **Add a connector** takes an MCP server's address, and its key if it asks for one.
- **In your agents** shows the MCP servers your Claude Code and Codex reach, read from their settings without starting
  any. One at an address is added with a click: WebApps copies its address and key itself. One your agent starts as a
  program, or one that connects the older SSE way, only your agent reaches. Your claude.ai connectors sign in through
  claude.ai, so only Claude Code reaches those.
- **The Assistant** adds one you describe: an MCP server, or a web API and its calls. It is added off, and you turn it
  on and give its key or sign in here; keys are never asked for in the chat.

An app uses its own connections, and the ones you let it use. What it sends with one it doesn't own waits for your OK on
that app's own cards, as the app shows them: its own rules are for its own tools alone. Its own connections find their
tools on its word. The home's Assistant never shows or decides an app's calls; an app's tile counts what waits there.
Changing a connector's destination or credentials clears sharing. Review access again in Settings.

## Arrange apps

An app opens alone, filling the window, and your browser's Back button returns to the home. Everything else is done on
the home. **Side by side** picks two to four apps and a layout: **Open** shows them, and **Save together** keeps them as
one tile on the home, with a name. In **Edit**, a tile's **Remove** takes it away again.

The **Assistant** does the same when you ask it: it shows apps alone or together, saves them together or removes them,
renames the computer, shows the code to add a device that opens apps, and shows the tour. It does only what the home
itself offers. It never approves or forgets a device, lets one change apps, switches how devices reach the computer, or
touches sign-ins and keys: those are yours alone. On a device it renames nothing and adds no device either.

## An app

An app is a folder of static files with an `app.json` (`id`, `name`, `version`, `icon`; optionally `graph`, its tools,
`https`, the addresses its page may reach, and `sandboxed`, its folders of content it hosts but doesn't trust, served
sandboxed for its own pages to frame). Its page gets an origin and a token of its own, and this API:

- `/shell/apps/<id>/state`: its JSON document
- `/shell/turns`: tasks run by the person's agent, with the app's tools
- `/shell/folders/<app>/<folder>`: its files
- `/shell/connections`: its services, whose keys and sign-in the shell keeps, and the connectors you let it use
- `/boxes`: its calls waiting for the person
- `/.webapps/rooms`: a WebSocket (subprotocol `webapps.rooms.v1`) to its rooms, where its pages meet live, here, on
  other devices and on a public name: members in roles the app names, a leader, messages to everyone, the leader or
  one member, each member's state, and joining by invite, link, QR or short code. Every message is a
  [CloudEvent](https://cloudevents.io) in its JSON format; binary messages are `[channel][to][flags][bytes]`, flags 1
  for a droppable one, which a reader already behind doesn't get. Its client:
  `import { connect } from "/.webapps/rooms.js"`.

An app uses what it needs of these, and none is required. One thing an app can't leave out: whatever reaches a
service, through its `graph` or its connections, by its page or by an agent's turn, passes the outbox and, as its answer
comes back, the inbox, and waits there for your OK unless a rule of yours lets it through. `/boxes` is how an app shows
those calls on its own cards and decides them there with you. The `https` addresses of its `app.json` are its page's own
plumbing (a licence, its feedback). WebApps shows the service hosts before installation. These addresses
can be reached without asking. This list covers requests through WebApps. A web page can also contact
other sites directly through the browser.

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
