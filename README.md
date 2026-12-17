# webapps-shell

[![Checks](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml)
[![Installers](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/matapao/webapps-shell/badge)](https://scorecard.dev/viewer/?uri=github.com/matapao/webapps-shell)

WebApps runs local apps in a browser or its own desktop window. Claude Code and Codex are optional.
Calls through a connector wait for the person's OK unless a rule allows them. An installed app's page can use its
approved HTTPS addresses without asking each time. Install apps and accept changes only from sources you trust.
Creator makes and changes apps. The Assistant can arrange open apps and use their registered actions.

## What it offers

- **Apps**, each on an origin of its own: open alone, side by side, or saved together as one tile on the home. Each
  tile shows how its app is doing: a count of what waits for an OK, a ring while its agent works, a dot when it
  finished since the app was last opened, a red mark when it went wrong.
- **Creator** edits an app by hand or through a conversation. Preview a change, go back a version, copy
  a project, lock it or keep it in a chosen folder.
- **Adding apps** from any site that offers them, or from a shared `.webapp` file.
- **Connectors**: the services apps and agents use as tools, in one list, with the apps that may use each; one is added
  by its address, by describing it to the Assistant, or from those Claude Code or Codex already reaches.
- **An OK on what leaves**: every call to a service waits in the **outbox** until it is let go, and what comes back
  waits in the **inbox** when WebApps finds something in it to ask about. Rules let a tool through for good.
- **Assistant** opens on the right. At home it can arrange a workspace. Inside an app, its button appears
  only when the app offers actions. In a split, select a pane first. Its conversation and actions belong to
  that app alone. **Activity** brings together current work and requests for approval.
- **AI chats**: Claude's or ChatGPT's chat in a browser makes and changes the apps it is allowed, through the hub. It
  never uses an app or reads its data.
- **Other devices**: any browser reaches the chosen apps, directly on this network or through the hub.
- **Public names**: apps anyone may open in a browser.

**What an app builds on:** its document, its folders, tasks run by the person's agent with the app's tools, the
services it connects (whose keys and sign-in WebApps keeps), its calls waiting for an OK, shown on its own cards, and
rooms where its pages meet live, on this computer and on other devices. Its tools are nodes of the **graph**: each tool
and the service behind it (a web API or an MCP server), which agents and the app's tasks call through the outbox and
inbox, and which can lead to more tools as they are used. An app uses what it needs of these (see [An app](#an-app)).

## Install

Get WebApps for Mac or Linux from [webapps.sh](https://webapps.sh/). Windows downloads are available by private invitation.

- On **macOS**, choose [Browser](https://webapps.sh/WebApps.dmg) to use an installed browser or
  [Desktop](https://webapps.sh/WebApps-Desktop.dmg) for a bundled browser engine. Open the disk image and drag
  **WebApps** onto **Applications**. Eject the image and open WebApps. Both editions support Apple silicon and Intel.
- On **Linux**, download the `.run` for your processor and run `sh WebApps-linux-amd64.run` or `sh WebApps-linux-arm64.run`.
- On **Windows**, open the private invitation and choose **Browser** or **Desktop**, then **x64** or **ARM64** for your processor. Run the downloaded `-setup.exe`.

The public macOS downloads use Developer ID signing and Apple notarization. The Windows and Linux
installers are unsigned. System policy may block them.

The first time WebApps opens, it asks for a name for the computer. A Mac installer that comes with an app
uses a `.pkg` to add it to the same WebApps installation.

### Opening WebApps

Open the WebApps icon to start the local service. Browser looks for a system installation of
Chrome, Edge, Chromium, Brave or Vivaldi (Edge first on Windows). It opens a dedicated window
with a separate browser profile. File and link imports, or a missing compatible browser, use
the default browser. Desktop includes Electron.

To use a regular tab, run `webapps-shell open -browser`. To use another browser on this computer,
open `http://127.0.0.1:8099/` or `http://localhost:8099/` while WebApps is running.
WebApps checks the account that owns the local connection. A process running under that account
can open the home with full access. Use a separate OS account for anyone who should not have access.

If the account cannot be verified, the browser shows an eight-digit code. In an existing WebApps window,
open **Settings → Pair a browser** and enter the code within five minutes. Only use a code from your
own browser. Pairing lasts up to 90 days on that profile. **Forget paired browsers** cancels pending
codes and stops future sign-ins using saved pairings. Open tabs keep their current session.

### Updating an existing installation

- On Windows, finish any active tasks and run the latest setup for your processor over the existing installation.
  Starting with 0.1.4, WebApps runs Claude Code and Codex tasks without opening a terminal window.
- On Mac, replace the existing app in Finder. If you renamed it, give it the name WebApps again before dragging
  in the update. If it is inside a WebApps folder, move the app to Applications first. Keep one copy.
  Your apps and data stay in `~/Library/Application Support/webapps-shell`.
- Open WebApps again from its launcher. A WebApps still running steps down for the program that replaced it, or
  for the apps an installer brought, and the new one starts in its place; while a turn works, the update waits
  for the next start. An older WebApps still running can't be asked to step down: restart the computer, then open
  WebApps again. On macOS the launcher says why when WebApps can't open.
- The address the launcher opens works once and expires after a minute.
  Older logs may contain an owner token. Keep them private. If they were shared, replace the owner token
  while WebApps is stopped and reopen the apps. Reconnect affected clients and devices.
- A saved approval needs a known caller, tool and service. WebApps asks again for older rules that lack
  this information. Start a new turn for sessions created before WebApps tracked their app and folder.
- After updating, open the home from the launcher. Each profile has its own browser session. Older tabs'
  unlabelled chats and pending replies stay in those tabs. Older approvals for shared connectors need a new OK.
- If an older Windows or Linux installation has no record of which bundled files belong to WebApps,
  the installer may stop. Back up that installation before moving its old program files aside.
  Keep the separate WebApps data folder.
- If a lock record is missing, WebApps refuses to run the app. Check the files against a trusted copy
  before unlocking and relocking an app locked on this computer. A maker lock requires the original source.

## Use

```sh
webapps-shell open                  # open it (-app <id>: that app; a .webapp file or a link: offered to install)
webapps-shell install ./some-app    # add an app: its folder, a .webapp file or an address
webapps-shell runtimes              # which agents are installed and signed in
```

### Other devices

Another device can use this computer's apps in its browser. In **Settings → Other devices**, **Add device** asks
whether it may open every app (also those added later) or only chosen ones, and whether it may also make and change
them. The device gets a one-time code (a QR), and is approved here with the code it then shows, so the device approved
is the one in front of the person. What a device may do can be changed, or the device forgotten, at any time.

The device gets the same home as this computer, with the apps it may open, alone or **Side by side**. Its tiles of
apps saved together are its own, as its screen suits: it doesn't show this computer's, and this computer doesn't show
its. A device allowed to change apps also has **Edit**, to take those apps back to a version, lock them and copy them.
On a device, WebApps' own home starts nothing: it has no Assistant and makes no app with one. An app's page there does
what its maker made it do, as on this computer, its tasks included: what it reaches waits for an OK the same way. A
device never has the devices or the settings: those stay on this computer. A device reaches the computer one of two
ways, each with its own switch:

- **Directly** over Wi-Fi, a hotspot or a private VPN. The home and each app use separate ports on this
  computer. Turning this on sets up HTTPS with TLS 1.3, even without internet access. In **Add device**,
  choose **Download certificate**. Transfer only that public file to the device and compare its full SHA-256
  fingerprint with the one shown on this computer. If they match, install and trust the certificate on the
  device, then scan the direct QR code. Never bypass a certificate warning. Trust matters on the computer
  too, since other HTTPS services at the same address can receive cookies across ports.
  The direct certificate authority is separate from the relay's. It covers one `.local` name and the current
  private or shared network addresses. If the addresses change, switch direct access off and on. Check the
  new fingerprint, remove the old certificate and trust the new one. At a new address, pair again.
  Older profiles with direct HTTP already on stay on HTTP until you turn it off. Turning it back on retires
  the old direct pairings. Pair those devices again over HTTPS.
- **Through the hub**, from anywhere. In **Settings → Other devices**, turn on **Through the WebApps hub**.
  On a configured installation this computer creates a key and sends its public half to request a random name
  the first time. Turn the switch off to disconnect. Turning it on again keeps the same identity. The hub
  switch does not approve devices or change direct access. Use **Add device** to choose what to share.
  With a sealed relay, each device's TLS connection ends on this computer. Follow the certificate steps on
  the pairing screen. For other hubs the gateway and hub can read relayed traffic. The switch describes
  the configured mode before it connects.

Both ways are off until turned on. A device paired one way reaches the computer that way alone. The icon in the top
bar shows whether devices can reach the computer now.

```sh
webapps-shell remote join -hub tls://HUB:4222 -ca hub-ca.pem -creds this-shell.creds -zone ZONE    # random names under ZONE
webapps-shell gateway -hub tls://HUB:4222 -ca hub-ca.pem -creds gateway.creds \
  -zone ZONE -cert zone.pem -key zone-key.pem                                                   # the public gateway
webapps-shell enroll-service -hub tls://HUB:4222 -ca hub-ca.pem -creds enroll.creds \
  -signer account.nk                                                                            # credentials for new shells
```

For custom builds, set `ENROLL_FILE` to the absolute path of the operator's public `installer/enroll.json`
outside the checkout before running `installers/build.sh`. The installer packages a validated enrollment-only
credential and hub settings. Anyone with the installer can recover that public credential. Keep signing keys
and gateway credentials separate. No hub connection starts on a new installation until the switch is turned on.

`-enroll FILE` on `serve` overrides the installer configuration with a JSON file, `{"hub", "zone", "creds", "ca"}`: its `creds` may ask the enrollment
service (`webapps.enroll`) and nothing else. The service signs each new shell's credentials with the account's key
(or a signing key, with `-account`) and keeps nothing of an ask.

The zone's certificate is one for `*.ZONE`, renewed by an ACME client of the gateway's operator; the gateway reads it
again as it changes. With `-ca`, the hub's own CA is the only one trusted for its TLS. `gateway/webapps-gateway.service`
runs the gateway on a Linux machine beside its hub.

For the shell's own certificates, add `-own -pair PAIR_NAME` to `remote join` and `-pair PAIR_NAME` to the
gateway. The gateway's public certificate must cover the pairing page. The device opens that page first, so
use a gateway you trust for pairing. Check the certificate fingerprint on the device against the one beside
the QR code on this computer before installing the root. Each shell makes its own root for names under
`HOST.ZONE`. Switching to this mode requires pairing devices that use the hub again. Direct pairings stay in place.

AI chats need a connector with a publicly trusted certificate. To run their gateway separately, use
`-control -connector-zone DOMAIN` on both that gateway and `remote join`. Give it separate hub credentials
for the control channel. This gateway ends the public TLS and can read the requests. It then opens a second
TLS connection through the hub, checking the shell's key against the connector name. The enrollment file
also accepts `own`, `pair`, `control` and `connZone`.

A shell can also serve the public. `-home NAME` shows its public apps' icons and `-public NAME=APP` shares an
app's own files and rooms. The gateway can pass TLS through to the shell with `-route NAME=HOST` or end TLS
itself with `-edge NAME=HOST`. A public name belongs to the installation selected when joining. An unrelated app
put in its place is published only after another `remote join`.

## Make an app

Open **Creator** on the private home to start a project or open one for editing. **Make an app** starts
a project directly. Its first version has an empty page. Open **Files** to write HTML, CSS and JavaScript,
or describe the first screen in **Conversation**. The preview appears after a save. In a narrow pane,
switch between the panel and **Preview**.

The local file editor checks the installed version before saving. If something else changed the app,
copy any edits you want to keep before reloading. Files over 8 MiB and binary files need an external editor.
Creator and its WebApps editing tools share the same version, lock and network review checks. The project's
WebApps tools cover the open project and the API reference. Native runtime tools keep their own permissions.

To keep playing while building, choose **Side by side**, a game and **Creator**. Opening or closing
a project leaves the game running. In a standalone or fullscreen window, the navigation menu can add
Creator beside an open app. The project chooser is available only on the owner's home.

**Changes** shows file edits. **History** can restore earlier versions with the current network
settings. **Make a copy** includes version history. **Lock** protects the current version.
**Edit** also opens an existing app in the editor.

A locked app runs only as it was locked: WebApps keeps the SHA-256 of each of its files, and once one is changed, taken
away or added outside WebApps, it no longer runs it and says so on the home. An app's maker can keep it as it is for
everyone (`"editable": false` in its `app.json`): it is installed locked, it can't be unlocked, copied or changed, and
only what comes after it where it came from updates it. Outside WebApps its files are a web page like any other.

An app is always on this computer. In **Edit**, its **Storage** also keeps it in a chosen folder: a local folder or
disk, or a cloud folder a provider keeps in step, which WebApps finds by itself. After each change the app is kept
there again, its files, its document and its folders, and **Bring back** puts it back as it was any time it was kept.
The folder holds plain files, each stored once by its content's SHA-256 under `WebApps/<app>/files/`, and one JSON
list per time kept under `WebApps/<app>/kept/`. That folder lies outside the WebApps data folder. Each profile keeps
its own recovery points and checks stored files before reusing them. **Bring back** is available once the app has
finished its work. A backup from another installation, or one made before WebApps recorded its origin, opens
with **Restore as a copy**. WebApps shows the services the saved app can reach before asking for confirmation.
The copy has its own files, data and history. The installed app and its permissions stay as they were.

Ask the **Assistant** on the home to make an app. It uses `deploy_app` to save the app's files on this computer.
WebApps adds its tile to the home and confirms the save after checking the installed version.
To change an existing app, the Assistant reads it first with `read_app`. In **Edit**, it can change only the open
app through these tools. Codex runs here with ChatGPT Pages and Sites disabled for the turn.

**Assistant** opens on the right of the home. It shares conversation controls with **Creator**.
Each project and the Assistant keep separate conversations. Choose Claude Code or Codex. With both signed in,
turn on **Both** and choose the coordinator by name. The other agent receives the new request in a fresh
session, can ask a question and gives advice first. The coordinator checks the advice, makes changes and
answers. Each coordinator has its own session. Switching keeps the visible conversation in this tab.

The timeline shows replies, work in progress and any active subagents the runtime reports. Open a step
for details. WebApps filters sensitive fields and flags display limits. Answering a question gives no
permission to run a command. **Allow once** covers one Claude Code request. Codex can use the WebApps
tools supplied for its turn. Each runtime's own permissions still apply to its built-in tools.

To add WebApps to a local MCP client, use
`http://127.0.0.1:8099/mcp` with bearer authentication. On first start the shell creates
`mcp-tokens` in its data folder. Configure one line as the client's private bearer token using its secret settings.
Use a different randomly generated token of at least 32 characters per client, one per line.
Deleting a line revokes that credential. Existing HTTP clients need this setting after updating.
These clients can install apps and use local management tools. Give access only to trusted clients.
Keep the separate `token` file private. Use `webapps-shell open` to open the home.

Only the private installation accepts edits. Pair a phone with that installation in Settings
and select which apps it can open. For a live preview, save your work and use the eye icon to turn on **Live preview**
on each private home before opening the app. Each visible tab checks for published changes about
every four seconds. A change reloads only that app. The setting starts off in every new tab.
A server restart can also prompt a reload.

A standalone MCP client can read what an app can use with `app_api`, write the app's folder and install it with `install_app`.
WebApps asks one thing of an app: its folder holds all of it, so any framework or library it uses is copied or built
into the folder, and the app works offline.

## Add an app

**Add an app** at the bottom of the home screen shows the shell's catalogue, when it has one (`serve -catalogue`), and takes
a site's address, a link to an app, or a `.webapp` file, picked or dropped on the home. Nothing is installed without
the person's word: it shows the app, where it came from and what its page reaches without asking, and installs it, or
keeps it beside an app with the same id. WebApps remembers where each app came from, and **Add an app** says when there
is a newer version there; the version installed before stays among its versions. WebApps reads a site's apps, their
icons and packages itself: the browser asks the site nothing.

An app put in place of one from elsewhere (another site, or a file) starts over, once confirmed: the one it replaces is
removed with its data, folders, versions and lock, its connectors and their keys, the apps it was let use or that were
let use it, its rules in the outbox and inbox, and the devices it was given to. What it left waiting for an OK is
refused, and stays the person's alone. Its old browser address, sessions and app-specific AI chat permissions end too.
An agent installing a local folder in place of one from elsewhere does the same.
A copy kept in a chosen folder stays. Keeping both keeps the one installed. Maker-locked apps need a numeric
version. Only a higher version from the recorded source can update one. Packages may contain at most 10,000 entries
and 512 MiB of expanded data.
A download is limited to 128 MiB, and a pending offer expires after 15 minutes.

- A `.webapp` file is the zip of an app's folder, its `app.json` at the root. An app's **Share**, in **Edit**, saves one
  to send to someone who has WebApps.
- A site offers apps with a catalogue at `/.well-known/webapps.json`:
  `{"name", "apps": [{"id", "name", "version", "description", "icon", "package", "sha256"}]}`, each `package` the address
  of its `.webapp` (or one relative to the catalogue's), `icon` a picture's the same way (SVG, PNG, JPEG, GIF, WebP or
  AVIF, at most 1 MiB), and `sha256` the package's SHA-256, which WebApps checks. Any page of the site leads to it.
- A site's install button is a link: `webapps://install?from=<the catalogue's or the package's address>&id=<the app>`.
  The installers make WebApps open such links, and `.webapp` files opened from the downloads, on that app.
- `webapps-shell install` takes the same, with nothing to confirm: a folder, a `.webapp` file or an address (`-id` names
  one app of a catalogue). It is for a data folder no running WebApps serves. Where `serve` runs with `-graph FILE`,
  `install` takes the same `-graph FILE` to check for conflicts. A second file with the same app id goes through
  **Add an app**, which shows what it replaces. WebApps also asks for review when it has no record of where the
  installed app came from. Bundled updates apply at startup to apps recorded as bundled. An app kept from before
  WebApps recorded where apps come from starts over as a newer bundled app with the same id: its document, folders
  and history go, and from then on it updates as bundled.

## Connectors

**Settings** lists every connector: the person's own, and each app's own. Each says where it came from, whether it is
on, how many tools it has, and which apps may use it; a press on an app's name lets it or takes that back. **What each
app uses** shows, for every app, the connectors it uses, the services its graph brings and the addresses its page
reaches without asking. **AI chats** sets, for each chat, the apps it may change (their files and versions, never their
data) and whether it may make new ones.

Under **AI chats**, choose **Connect a chat** and add the address as a connector in the chat's settings.
Enter the one-time code on the WebApps sign-in page opened by the chat. Keep the code out of the conversation.
It expires after five minutes. Once signed in, choose what the chat may change. A chat that cannot sign in
can still connect by address and ask for approval in WebApps.

- **Add a connector** takes an MCP server's address, and its key if it asks for one.
- **In the agents** shows the MCP servers Claude Code and Codex reach, read from their settings without starting any.
  One at an address is added with a click: WebApps copies its address and key itself. One an agent starts as a
  program, or one that connects the older SSE way, only that agent reaches. claude.ai connectors sign in through
  claude.ai, so only Claude Code reaches those.
- **The Assistant** adds one described to it: an MCP server, or a web API and its calls. It is added off, and is
  turned on, given its key or signed in here; keys are never asked for in the chat.

An app uses its own connections, and the ones it is let use. What it sends with one it doesn't own waits for an OK on
that app's own cards, as the app shows them: its own rules are for its own tools alone. Its own connections find their
tools on its word. The owner also sees pending calls in **Activity** on the right. Each card identifies
the app and the direction of the call. The person decides there or in the app. Opening a conversation
grants no approval authority. Changing a connector's destination or credentials clears sharing.
Review access again in Settings.

Sharing gives each installed app its own approval scope and HTTP connection pool or MCP session.
Taking access back cancels its pending calls and
stops waiting for any reply. A service may already have acted on a request it received. Apps using the same
connector still use the same account at that service. Give them separate connectors and accounts when their
records there must stay separate.

Keep the WebApps data folder and backups private. WebApps stores connector keys in the local profile and
relies on the computer's file permissions and disk encryption. Agents run under the signed-in user's account.
The shell limits the MCP services it offers an app. An agent's built-in tools retain their own permissions.
For people who need separate access to files or programs, use separate operating system accounts.

## Arrange apps

**Back** follows the window's history, including pages inside an app. **All apps** returns directly to
the overview. Desktop and installed WebApps windows show both controls above the panes. On narrow
screens, tap the left handle to see them or swipe right on the handle to go back. Exit native fullscreen
first if the app is using it. A regular browser tab uses the browser's own navigation.
From the overview, **Side by side** picks two to four apps and a layout: **Open** shows them, and **Save together** keeps them as
one tile on the home, with a name. In **Edit**, a tile's **Remove** takes it away again.

The home **Assistant** can arrange the current window and save or reopen app layouts. Open another
window for an independent layout. In a split, choose one pane to work with its registered actions.
Each app keeps its own conversation. Creator works on app files separately. Only the person can
approve devices, change their access or manage sign-ins.

### WebViews

Choose **New WebView** or ask the home Assistant for a checklist or report. A WebView contains text
and collapsible sections. It runs in a sandbox without scripts, network access or app tools. A temporary
view belongs to this tab until closed or reloaded. **Save view** keeps the document on this computer.
**Convert to app** creates a separate editable offline app. WebViews can sit beside apps in a split.
Save the document separately or convert it to an app to include it in a saved app layout.

**Share read-only** pairs a guest device over HTTPS to one saved document. The guest cannot open an
app or the rest of the home. Forget the device or delete the document to end access. This cannot recall
copies already seen or saved. A saved layout grants no app access. Live collaboration uses each app's
own rooms and permissions.

## Steer a public screen

On a computer or tablet, open the public home in a browser and scan its QR code with a phone.
Compare the six digits on both screens. Choose **Allow** on the display only for a phone you
recognise. A QR code works once for up to two minutes. The approval expires after one minute.
Each phone has its own sealed room. Before approval it gets only the comparison number.

Up to eight phones can open public apps and follow the display. With apps side by side,
choose which one to control on the phone. **Home** brings the display back to WebApps.
Use the QR icon and **Disconnect phones** to stop steering. Each app manages any controller
links it has already shared. Phones and installed windows omit the display's QR, chat and code links.

On a shared tablet, tap the middle of the divider between two apps to switch direction
or turn one pane toward the opposite edge. The fullscreen button on the overview uses the
browser's fullscreen mode where available. Tap the edge handle to get back to the overview.

A public app can offer a controller from its own directory. Read the exact HTTPS origin from the
`WebApps-Home` header on a response for one of the app's files. Use it as the target origin for
`parent.postMessage({type: "webapps.controller", url}, home)`. Put the invitation in the fragment of
an absolute controller URL and omit the query. Send an empty URL to withdraw the controller.
WebApps checks the active frame and its origin. It passes the link through a separate sealed room.
The phone loads the controller on the app's origin. The app handles its controls and their lifetime.

## An app

An app is a folder of static files with an `app.json` (`id`, `name`, `version`, `icon`; optionally `graph`, its tools,
`https`, the addresses its page may reach, and `sandboxed`, its folders of content it hosts but doesn't trust, served
sandboxed for its own pages to frame). Its page gets an origin and a token of its own, and this API:

- `/shell/apps/<id>/state`: its JSON document
- `/shell/work` for optional tasks, with WebApps selecting an available runtime
- `/shell/turns` to follow, answer or stop that app's work. Older apps can still start turns directly
- `/shell/folders/<app>/<folder>`: its files
- `/shell/connections`: its services, whose keys and sign-in the shell keeps, and the connectors it is let use
- `/shell/apps/<id>/resources` for optional, named instances of its connectors and page addresses
- `/boxes`: its calls waiting for the person
- `/.webapps/rooms`: a WebSocket (subprotocol `webapps.rooms.v1`) to its rooms, where its pages meet live, here, on
  other devices and on a public name: members in roles the app names, a leader, messages to everyone, the leader or
  one member, each member's state, and joining by invite, link, QR or short code. Every message is a
  [CloudEvent](https://cloudevents.io) in its JSON format; binary messages are `[channel][to][flags][bytes]`, flags 1
  for a droppable one, which a reader already behind doesn't get. Its client:
  `import { connect } from "/.webapps/rooms.js"`.

On HTTPS, `await rooms.open({ sealed: true })` encrypts messages, member state and binary data with
AES-256-GCM. Membership and routing information remain visible. The key travels in the link's fragment.
Draw a sealed link's QR code on the page. A typed code cannot carry the key. Sealing fails if unavailable.
`rooms.buffered` includes data waiting for encryption. At most 2,048 messages or 16 MiB can wait there.
When full, `sendBytes` returns false and `send` and `state` throw a room error with code `unavailable`.
Other rooms keep their existing behavior. Older browsers can load `/.webapps/rooms.legacy.js` as a classic
script and call `window.webappsRooms.connect()`.

Calls through an app's graph and connectors pass through the outbox and inbox. The app can use `/boxes`
to show calls waiting for a decision.

### Actions in the right panel

Build a working control first. Register the same data operation once the app is ready. A page can
offer up to 64 actions with up to 12 named string fields each. Each handler checks its own permissions
and inputs, including when a task can change. Return only the data the person needs for the operation.

~~~js
import { registerActions } from "/.webapps/actions.js"

const stop = registerActions([{
  name: "add_note",
  description: "Add a note to the open project.",
  fields: ["text"],
  run: ({ text }) => saveNote(text)
}])
~~~

Use the returned function to retire the registration. The shell accepts registrations from the
current local app frame on its own origin. It ties the message port to the installation and build.
Opening a different app, editing an app or replacing it cannot transfer that port. Public players,
paired devices and remote chats receive no action port.

Choose an app in the right panel. **Actions** opens a form that works without a signed-in runtime.
A conversation there uses a fresh working directory and only the selected app's registered WebApps
tools. The person reviews each proposal, including reads. A returned value goes to that conversation.
Follow-ups can include the last six complete exchanges with the same runtime in this open app.
Closing the app clears that context. The owner's recent activity remains available separately.
Never expose passwords, approvals, arbitrary code execution, raw storage or a general-purpose service call.
WebApps disables Claude Code's built-in tools for these requests and disables shell, browser, image,
web search and delegation tools in Codex. The CLI still enforces its own file permissions. Some Codex
models include a file patch tool. WebApps provides no operating system sandbox.

An app that delegates work can check availability with GET /shell/work. POST /shell/work accepts a
description, optional context, task label, destination, folder, resources, actions and routing information.
The shell derives the app from its authenticated origin. A resumed thread must belong to the same
installation and folder. Existing service permissions, the outbox and the inbox apply. The shell
lists routes in **Activity** without adding other apps' documents to a conversation. An app that
only needs local forms has no reason to send a work request.

An app can describe a graph for one work request in `route`. Its `entry` names a node in `nodes`.
The entry's `exports` list the actions, resources and other nodes the task can call. A node with
`answer: true` takes a question with its own context and only its own exported tools. WebApps gives
it an empty temporary directory and the same reduced set of native tools as an action conversation.
The CLI still controls its own OS permissions. A positive `mostAsks` limits how many questions can
start in this request, including failed attempts. The app can send a different graph with its next task.

### Network access for installed apps

On the private home and paired devices, a browser content security policy limits page requests and sockets
to the app's own origin. Keep scripts, styles and other assets in the app. For a licence check or feedback,
declare an exact HTTPS URL and method in `app.json` and use `/shell/apps/<id>/https/<name>`. A grant covers
that method and URL. The page can send data there without another prompt or a trip through the outbox.

WebApps shows methods and hosts before installation. Review changes to these addresses in **Files**
or a local conversation before the new version runs. The review omits
paths and queries. WebApps checks the full proposal again before saving. Never put credentials in
`app.json`. Remote chats and edits made outside WebApps cannot grant access. After an upgrade, reinstall from a trusted source if WebApps cannot verify the
existing network settings against the saved version.

Review code changes carefully. A changed page can still use existing grants. The browser policy does
not cover every channel, including top-level navigation and WebRTC, or restrict native commands.
The public player has separate rules and serves only files and rooms.

### Separate channels within an app

Existing turns get a private default channel for each connector. When two workflows need independent
sessions with the same service, the app's page can allocate two instances. Use its usual app token and origin.

1. Choose a callable tool the app already has. For a registered connector, use a tool's `graphName` from
   `GET /shell/connections?app=<id>`. For a tool in `app.json` use the name a turn calls.
2. `POST /shell/apps/<id>/resources` with `{"kind":"connector","name":"work","target":"books_find"}`.
   A successful response includes a fresh `id`. Repeat with another name for a second channel.
3. In the turn's `tools` array, bind the returned IDs to different tool names. For example, a page can build
   the array with the two responses `work` and `personal`.

```js
const tools = [
  { name: "books_find", instance: work.id, as: "work_find", mode: "ask" },
  { name: "books_find", instance: personal.id, as: "personal_find", mode: "ask" }
]
```

Other tools of the same connector can use the same ID. Use the alias in graph exports. A nested agent
can fetch the rest of a large reply only if it has that live instance in the same turn. Keep approval
cards keyed by item ID and show the instance name by matching `item.instance` against the list below.
Send the item's `instance` and the displayed request or reply `digest` with the person's decision.
Any standing approval made for that instance ends with it. An app cannot grant itself a standing
approval for someone else's connector.

For a page address, send `{"kind":"https","name":"uploads","target":"feedback","method":"POST"}`
to the same endpoint. Pass `X-WebApps-Instance: <id>` to `/shell/apps/<id>/https/feedback`.
The shell consumes this header and checks the exact method and declared address. Without the header each
request gets a fresh connection pool. An invalid instance always fails the request. Each installation
can have 64 page requests in flight across its declared addresses, including requests without an instance.
Additional requests get HTTP 429 until capacity becomes available.

`GET /shell/apps/<id>/resources` lists live instances in `resources`. App pages on different devices share
that installation's list. Names are unique within a kind, start with an ASCII letter or digit and allow
letters, digits, dots, dashes and underscores up to 64 characters. Each installation can have 64 named
instances at once. `DELETE /shell/apps/<id>/resources/<instance>` releases one and cancels outstanding
calls. A revoked grant, replaced connector or app, or shell restart also ends the affected instances.
Recreating a name generates a new ID. No credentials belong in these requests.

Separate channels still use the account configured on the connector. Use separate accounts for separate
service data. For live messaging, create separate rooms for different groups of members. The channel
byte in a binary message only labels traffic within a room. Use separate folders for independent agent
work and sessions. The app's document is shared across its pages and uses revisions to coordinate saves.

### Named resources on this computer

A page on an installed app's local origin can import `/.webapps/resources.js`.
The app gives its resources local names. The shell takes the installation
identity from the origin and checks its token.

```js
import { resources } from "/.webapps/resources.js";

const table = resources(token, {
  saved: { kind: "document" },
  files: { kind: "folder", folder: "saves" },
  live: { kind: "room" },
  input: { kind: "subject", name: "game.3.p2.input" },
  lookup: { kind: "service", tool: "lookup" },
});
const saved = await table.open("saved");
const response = await saved.read();
if (!response.ok) throw new Error("Could not open the document");
const current = await response.json();
// Save changes with saved.write(next, response.headers.get("ETag")) before closing.
table.close();
```

Names are local to the table. Two names for the document still reach the same document. Check for HTTP
412 on a write if another page saved first. Closing the table aborts pending requests and closes its sockets.

Subject bindings share a socket using `indre.wires.v1`. Wildcards listen inside one installation. A cross-app
subscription needs an explicit export and the person's approval for that exact resource and both installations.
There is no approval screen yet. Wildcards and imports are read-only.

Graph and service mounts offer `turn(runtime, prompt)`. Add `instance: work.id` to a mount to select a live
connector instance as above. Without it the turn uses the default channel. Tool calls still pass through the
outbox and inbox. Page code cannot invoke a tool directly. Room mounts use `webapps.rooms.v1`.

## Build

Use the Go version in `go.mod` and Node.js 26 or later. Build the browser clients first so Go embeds the
current files. The browser tests use temporary local profiles.

```sh
npm ci --ignore-scripts && npm run build && npm test
go build .
go test ./...
installers/build.sh                 # the installers (APP=./some-app: an app's own)
EDITION=desktop installers/build.sh macos windows
```

Browser opens WebApps in a dedicated window when a supported Chromium browser is present.
Other installations use the default browser. Explicitly choose a normal browser tab with
`webapps-shell open -browser`. Desktop includes Electron and opens WebApps
in its own window. Both editions use the same Go service, installed apps and shell data. Each browser
keeps its own local storage. Closing a window leaves the service running. Use **File → Open in Browser**
to open the same installation in the system browser.

Desktop builds a universal `WebApps-Desktop.dmg` and separate Windows x64 and ARM64 setups.
Install one edition at a time. The build verifies Electron against `installers/desktop/SHA256SUMS`
before extracting it. For offline builds, point `ELECTRON_CACHE` at a directory containing those ZIP files.

`go.mod` pins the Indre dependency. To develop both projects side by side, run `go work init . ../indre`
in this directory and keep the workspace local. Run `GOWORK=off go test ./...` to check the pinned version.

## Security

Report a vulnerability privately with GitHub's
[Report a vulnerability](https://github.com/matapao/webapps-shell/security/advisories/new).

## License

[MIT](LICENSE)
