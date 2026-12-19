# WebApps

Run web apps on your computer, open them together and share selected apps with a phone or tablet.
WebApps keeps each app’s files, data and history on the computer. Claude Code and Codex are optional.

## Install and open

Download WebApps from [webapps.sh](https://webapps.sh/).

| System | Installation |
| --- | --- |
| macOS | Open [WebApps.dmg](https://webapps.sh/WebApps.dmg), drag WebApps into Applications and eject the disk image. One download covers Apple silicon and Intel. |
| Linux | Choose your processor and run `sh WebApps-linux-amd64.run` or `sh WebApps-linux-arm64.run`. |
| Windows | Use a private invitation. Choose x64 or ARM64 and run the downloaded installer. |

The Mac app is signed and notarized. The Linux and Windows installers are unsigned.

Open **WebApps** and give the computer a name. WebApps opens in its own window when possible.
Otherwise, it opens at a local address in your default browser.

The window uses a separate profile in an installed Chrome, Edge, Chromium, Brave or Vivaldi.
To open a regular tab, run `webapps-shell open -browser`. Closing the window leaves the service running.

A browser verified as running under your computer account gets owner access. Use separate accounts
on a shared computer. If a browser shows a code, open **Settings → Pair a browser** in an existing
WebApps window and enter the code within five minutes. Only enter a code from your own browser.

To update, finish active tasks and replace the Mac app or rerun the installer. Keep the WebApps data
folder. Browser storage stays with the profile that created it.

## Use the home screen

- **Add an app** lists the apps webapps.sh offers. You can also paste an install link or drop a `.webapp` file.
  Check the source and network access before installing. Choose **Keep both** to preserve an existing
  app when the new one comes from another source. Replacing it clears its data, history and grants.
- **Side by side** opens two to four apps. **Save together** keeps the layout as one tile.
  **Back** follows the current history. **All apps** returns home. On small screens, tap the edge handle.
- **Creator** edits HTML, CSS and JavaScript. Save to preview and restore earlier versions in **History**.
  Use **Edit** to copy, lock or share an app. **Delete app** permanently removes its data and history.
- **Assistant** can arrange the screen. In a split, choose one pane to use that app’s registered
  actions. Review each action before it runs. Creator has a separate conversation for editing files.
- **New WebView** opens a temporary document without scripts, network access or tools.
  **Save view** keeps it on this computer. **Convert to app** creates an editable copy.
- **Activity** shows work in progress, questions and requests for approval.

A new WebApps starts with your apps and **Add an app** only. Turn on Creator, Claude Code or Codex under
**Settings → Creator and AI**. WebApps installs neither agent. **Assistant** needs one of them installed,
signed in and turned on. **New WebView** comes with Creator. Requests that wait for approval always show.

## Decide what an app may reach

Each installation has its own browser origin and token. In **Settings**, grant connectors to individual
apps. A graph describes the tools an app can use and the services behind them.

| Path | What to review |
| --- | --- |
| Connector or graph tool | The outbox holds the request for approval unless a rule covers it. The inbox checks the reply and holds it when review is needed. |
| Page network access | Review the method and host before saving or installing. Calls to an approved URL bypass the outbox. |
| External chat over MCP | Choose which apps the chat can edit. Permission to create apps is separate. The editing tools expose code and history. Changed code runs with the app’s existing access. |

An app’s rules apply only to its own tools. The owner controls access to shared connectors.
Sharing a connector separates requests and approvals by installation. The service still sees the
same account. Use separate accounts to keep records apart at that service.
Enter keys in **Settings**. Keep the local data folder and backups private. They contain credentials.
Only install code you trust. Browser restrictions leave some ways to send data, including navigation
and WebRTC. Local agents retain their operating system permissions. WebApps provides no OS sandbox.

## Connect another device

In **Settings → Other devices**, choose a connection. Both start off.

- **Direct** uses Wi-Fi, a hotspot or a private VPN. Choose **Download certificate** and compare the full
  SHA-256 fingerprint on both screens before trusting it. Never bypass a certificate warning.
  Older HTTP installations need direct access switched off and back on, then fresh pairing over HTTPS.
- **Through the WebApps hub** works away from home. A sealed connection ends TLS on your computer.
  In experimental `-wrap` mode, the browser encrypts content for your computer. Older configurations
  that end device TLS at the gateway let the gateway and hub read the traffic.

The page host in Frankfurt (EU) serves the connection page and its browser software. The relay
in Amsterdam (EU) routes by destination hostname. The relay software does not store message content.

For standard AI chat connections, the gateway decrypts the stream in memory and encrypts it again
before forwarding it through the hub. It does not parse the messages. The chat provider’s retention
policy applies.

Choose **Add device**, select the apps, scan the QR code and verify the number shown on the device.
Approve it on the computer. Change its access or choose **Forget** there at any time.
**Share read-only** gives a guest one saved WebView. Each device keeps its own layouts.
Saving a layout grants no app access.

On a public display, scan the steering QR and compare the six digits before choosing **Allow**.
The phone controls the display. **Disconnect phones** ends steering.

## Build an app

An app is a folder with `index.html`, its local assets and an `app.json` manifest.

```json
{"id":"counter","name":"Counter","version":"1.0.0"}
```

Use a lowercase ID with letters, digits and dashes. Reserve `shell` for WebApps.
Bundle the assets the page needs offline. Add `graph` for tools and `https` for exact network grants.
A maker lock (`"editable": false`) allows only newer versions from the original source.
Read the app token from the URL fragment and send `Authorization: Bearer <token>` only to the
app’s own origin. The [app API](internal/shell/apptools.go) describes the available operations.

| Need | Interface |
| --- | --- |
| Persist a document | `/shell/apps/<id>/state`. Save with the current ETag and handle conflicts. |
| Work with files | `/shell/folders/<app>/<folder>` |
| Use a declared GET or POST address | `/shell/apps/<id>/https/<name>` |
| Offer an existing control to Assistant | [registerActions](ui/actions.ts) on the local app page |
| Delegate a task and follow it | `/shell/work` and `/shell/turns`. WebApps selects the runtime. |
| Separate connector sessions | `/shell/apps/<id>/resources` and [named resources](ui/resources.ts) |
| Share live state | [Rooms](ui/rooms.ts) via `/.webapps/rooms.js`. Sealed rooms require a link with the key in its fragment. |

Use **Edit → Share** to export a `.webapp` ZIP with the manifest at its root.
A site can publish a [catalogue](internal/shell/catalogue.go) at `/.well-known/webapps.json`.
Include each package’s SHA-256. Users can paste the site address into **Add an app**.

## Run from source

Use the Go version in [go.mod](go.mod) and Node.js 26 or later. Build the page first so Go embeds it.
Create a `counter` folder with the manifest above and an `index.html`. Run it with a temporary profile.

```sh
npm ci --ignore-scripts && npm run build
work=$(mktemp -d)
go build -o "$work/webapps-shell" .
"$work/webapps-shell" install -data "$work/data" ./counter
"$work/webapps-shell" serve -data "$work/data" -addr 127.0.0.1:4721
```

Stop with Ctrl+C. The install command trusts its input and needs a stopped profile.
See [AGENTS.md](AGENTS.md) for checks, repository layout and installer builds.

## Operate a hub

[Indre](https://github.com/matapao/indre) carries streams through NATS. The [deployment tools](deploy/)
generate a **new** hub identity offline. Use a fresh output directory and keep the account seed offline.
Never regenerate an existing identity to renew a certificate. Give each service only its own credentials.
Limit each shell to its own NATS subjects. Verify CAA restrictions before enabling sealed names.

`-wrap` uses one pinned gateway for encrypted device traffic and standard MCP over HTTPS. It needs
a gateway client certificate and a dedicated scoped signer. Keep legacy enrollment separate.
The browser checks worker digests and trusts the [page host](cmd/pagehost/) for the initial page.
Run `deploy/pages/build.sh` with the reviewed `sw-*.js` files from supported releases. Deploy only
the printed directory, before distributing new shells. Keep the new worker file beside that directory.

Only the public enrollment configuration belongs in an installer. Keep private downloads out of the
public list and download directory. Verify file hashes and publish `remote/installers.json` last.
To offer apps to add, put each package in the download directory as `<id>.webapp`, then list it with its
SHA-256 in `remote/webapps.json`. Its `package` is `/<id>.webapp`.

[Report a vulnerability privately](https://github.com/matapao/webapps-shell/security/advisories/new) · [MIT license](LICENSE)
