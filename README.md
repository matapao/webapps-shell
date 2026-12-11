# webapps-shell

[![Checks](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/checks.yml)
[![Installers](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml/badge.svg)](https://github.com/matapao/webapps-shell/actions/workflows/installers.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/matapao/webapps-shell/badge)](https://scorecard.dev/viewer/?uri=github.com/matapao/webapps-shell)

Web apps for the person at this computer, as icons in their browser, with a chat with their own agent (Claude Code or
Codex) and what happened. An app is a folder of static files: the shell serves it, keeps its document and its folders,
runs its tasks as turns of the person's agent, and makes its connectors' calls. Every call that leaves the computer
waits for the person twice, before it is sent and before its answer reaches the agent, unless a rule of theirs lets it
through.

One Go program whose one dependency is the official MCP Go SDK, its page (TypeScript, no libraries) built in, for
macOS, Windows and Linux.

## Install

Download the installer for your system from the [latest release](https://github.com/matapao/webapps-shell/releases/latest),
run it, then open **WebApps** from your apps: it starts the shell and opens it in your browser, with your apps' icons.

- **macOS** (`.pkg`): installs `WebApps.app` in `~/Applications`, for you alone.
- **Windows** (`-setup.exe`, x64 or arm64): installs per user in `%LocalAppData%\Programs\WebApps`, with a Start menu
  entry; no administrator. Silent: `/VERYSILENT /SUPPRESSMSGBOXES`.
- **Linux** (`.run`, amd64 or arm64): `sh webapps-shell-*.run` installs in `~/.local/opt/webapps-shell`, with
  `~/.local/bin/webapps-shell` and a menu entry; `--yes` asks nothing, `--uninstall` removes it.

An app may have installers of its own (`APP=<its folder> installers/build.sh`): each installs WebApps, or updates the
WebApps already there, with the app in it, which WebApps adds to the apps it has as it starts; the person opens WebApps,
then the app. Its settings give it a name of your own, which its icon in your apps (macOS), the Start menu (Windows)
or the applications menu (Linux) takes; an update finds it by what never changes, whatever it is called. Nothing starts
at login, and uninstalling keeps your data. The installers aren't signed yet, so Gatekeeper and
SmartScreen warn on the first run. Windows and Linux installers carry GitHub's build provenance
(`gh attestation verify FILE --repo matapao/webapps-shell`).

## Use

```sh
webapps-shell open                  # start it if it isn't running, and open it (-app <id>: that app)
webapps-shell install ./some-app    # a folder with its app.json
webapps-shell serve                 # in the foreground: -addr (127.0.0.1:8099), -data, -graph, -stdio
webapps-shell runtimes              # which agents are installed and signed in
```

The shell listens on 127.0.0.1 only and prints its address with a token, which only the person's browser is given. It finds
Claude Code and Codex on the PATH of the person's own shell (asked once as it starts, for an icon's start gets the
system's folders alone), then where their installers put them.

## The page

The browser does what it can. The page's home is the apps' icons, with only the chat and the settings in its top right
corner. Each icon is a link: a click opens the app in the tab, filling it with nothing of the shell around it, and the
browser's Back returns to the icons; Cmd or Ctrl and click (or the middle button, or the browser's own menu) opens it in
a new tab or window, which takes the token from the tab it came from. Pointing at the top right corner of an app shows
its few links (the icons, the chat). With split screen turned on in the settings, that corner can put another app or the
chat beside it, side by side, stacked, in a grid, or one large beside a column, with 1px lines between them that drag.
Every view is an address of its own (`#app=<id>`, `#chat`, `#settings`, `#split=…`): Back and Forward go through them,
and a split can be bookmarked or kept in a tab of its own. Something waiting for the person shows in the tab's title and
as a dot in that corner.

## Apps

An app is a folder with an `app.json` (`id`, `name`, `version`, `icon`, optionally `graph`, its own tools and the
services behind them, and `https`, the exact addresses its page may reach). Each app is served on an origin of its own,
`http://<id>.localhost:<port>/apps/<id>/`, and given a token of its own in its address. With it, its page calls the
shell's API for itself alone:

- `/shell/apps/<id>/state`: its one JSON document, saved over the revision it read (`ETag`, `If-Match`).
- `/shell/turns`: a turn of the person's agent in one of its folders, as a stream of events, with the tools the app
  names, functions its page answers, and other agents the turn may ask. The shell adds its MCP server to the agent and
  leaves out the person's own MCP servers, connectors and plugins, so an app's turn has only the tools the shell gives
  it; it sets nothing else: how the agent works is its own settings.
- `/shell/folders/<app>/<folder>`: its folders' files.
- `/shell/connections`: its own MCP servers and HTTP APIs, with keys and sign-in (OAuth with PKCE, client
  credentials, refresh token or login) the shell keeps and never shows.
- `/boxes`: its turns' calls held for the person, which the app shows and decides.

An app's tools and connections are its own turns' alone, and it can't reach another app's anything, nor the shell's page,
its rules or its MCP server. The shell's chat gets only the tools no app brought.

## How calls wait

The shell is an MCP server over a graph of tools. A tool is backed by an HTTP API, another MCP server, or an agent
runtime, and its name is a set of terms any order of which finds it. Every call that leaves goes through one pipeline:

1. **Outbox**: the request, built in full, waits until the person sends it; what they approved is what goes.
2. **Inbox**: the whole answer waits until they deliver, edit or withhold it. The shell flags text that tries to
   instruct an agent, credentials, destructive writes, personal data and links.
3. **Rules** decide matching calls without asking (by box, tool, client, effect, or an exact request or answer); deny
   wins, and an answer with a warning always asks.

A graph file (`-graph`) adds clients, tools and rules of the person's own; approvers' decisions are logged to
`log.jsonl` in the data folder. Claude Code and Codex can also use the graph as any MCP client:
`claude mcp add --transport http webapps-shell http://127.0.0.1:8099/mcp`.

## Build

```sh
go build .                          # the program
go test ./...                       # its tests
npm ci && npm run build             # the page, from ui/ into internal/shell/page/js/
installers/build.sh                 # the installers, into dist/ (macOS on a Mac; Windows and Linux on Linux too)
APP=./some-app installers/build.sh  # an app's own: named after it, they install the shell with it and open it
```

AGENTS.md has the checks and rules for changing it.

## Security

Report a vulnerability privately with GitHub's
[Report a vulnerability](https://github.com/matapao/webapps-shell/security/advisories/new).

## License

[MIT](LICENSE)
