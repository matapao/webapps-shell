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

## Make an app

Click **Make an app** on the home and give it a name. The app fills the window, with a chat with your Claude Code or
Codex on its right; the agent works in the app's own folder, and the app reloads as it finishes. Every change is kept as
a version: **Changes** shows what changed in its files, and **History** goes back to any version. **Make a copy** gives
you your own copy of any app, its history and all, to change as you like; **Lock** keeps an app as it is. An app opened
from the home is changed from its corner menu.

Or ask for one in the chat, or in the Claude Code or Codex you already use once WebApps is added to it:

```sh
claude mcp add --transport http webapps http://127.0.0.1:8099/mcp
codex mcp add webapps --url http://127.0.0.1:8099/mcp
```

The agent reads what an app can use with the `app_api` tool, writes the app's folder and installs it with `install_app`.

An app is a folder of static files with an `app.json` (`id`, `name`, `version`, `icon`; optionally `graph`, its tools,
and `https`, the addresses its page may reach). Its page gets an origin and a token of its own, and this API:

- `/shell/apps/<id>/state`: its JSON document
- `/shell/turns`: tasks run by the person's agent, with the app's tools
- `/shell/folders/<app>/<folder>`: its files
- `/shell/connections`: its services, whose keys and sign-in the shell keeps
- `/boxes`: its calls waiting for the person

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
