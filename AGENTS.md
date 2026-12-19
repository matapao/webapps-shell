# Working on WebApps

Keep apps usable without an agent. Preserve local work and keep the shell independent of specific apps.
Use parallel agents for independent tasks. Agree on file ownership before editing.

## Verify every change

Run from the repository root. Report what ran, any failures and anything left untested.

```sh
gofmt -l .                         # expect no output
go vet ./... && GOOS=windows go vet ./...
golangci-lint run                  # v2
go test -race -shuffle=on -count=1 ./...
go mod tidy -diff
npm ci --ignore-scripts && npm run check && npm run build && npm test
git diff --exit-code -- internal/shell/page/js
```

For workflow changes, also run `actionlint && zizmor --persona=auditor .github/workflows`.
Pin actions by full commit. Give each job minimum permissions and a time limit. Keep Mac builds out of CI.

Tests use only 127.0.0.1, temporary data and fixtures they create. Never call a model or sleep to wait
for a result. Test changes to holding, sending or answering calls alongside the existing cases.
Never test on the owner’s profile or port 8099. Stop the test server when finished.

```sh
work=$(mktemp -d)
go build -o "$work/webapps-shell" .
"$work/webapps-shell" install -data "$work/data" ./some-app
"$work/webapps-shell" serve -data "$work/data" -addr 127.0.0.1:4721
```

## Find the right code

| Area | Start here |
| --- | --- |
| CLI, launch and browser access | `main.go`, `internal/shell/{launch,window,browser}.go` |
| App origins, files, versions and replacement | `internal/shell/{origins,install,catalogue,seal,reset,revisions}.go` |
| Creator, app actions and work | `ui/{creator,actions,work}.ts`, `internal/shell/{making,work}.go` |
| Providers, tool graphs and approval | `internal/agentruntimes`, `internal/graph`, `internal/gates` |
| Connectors and per-installation grants | `internal/shell/connectors.go`, `internal/resources` |
| Rooms and local resource sockets | `internal/rooms`, `ui/rooms.ts`, `ui/wires.ts` |
| Devices, pairing and remote access | `internal/shell/{direct,remote,seat,relay,enroll}.go`, pinned Indre transport |
| Encrypted browser channel | `cmd/pagehost`, `internal/pagehost`, `internal/channel`, `internal/shell/{channel,wrap}.go` |
| Windows package, data move and idle end | `installers/msix`, `internal/shell/{packaged_windows,adopt,rest}.go` |
| External chats, enrollment and operations | `internal/shell/assistants.go`, `internal/hubconfig`, `deploy/` |

## Preserve the boundaries

- Validate the origin, token and installation before opening a resource. Scope data, folders, tools,
  connections, grants, sessions and rules to their installation. Recheck access when it changes.
- Route every service and graph call through an app turn, outbox and inbox. Never give app clients
  or nodes a zone of their own. An app’s rules apply only to its own tools. An action cannot
  approve a call or call a tool directly.
- Give app turns only the shell’s MCP server. Keep the owner’s servers, connectors and plugins out.
  Owner chat uses the configured Claude Code or Codex with the shell’s MCP server added.
  Do not add a sandbox, provider permission mode or harness wrapper.
- The local owner reviews every registered action for the selected open app. Keep its conversation,
  message port and work separate from Home, Creator, other apps, paired devices and external chats.
  Creator and editing tools must use the same deployment checks.
- Limit external chats to authorized app creation, code and history. Never expose app data, actions
  or approvals through those tools.
- Keep credentials in Settings. The shell copies agent credentials directly. Never send secrets
  through pages, prompts, logs or approval cards. Enroll with the public key only.
  Never store or log enrollment requests.
- Show the source and network access and ask before installing an external app. A replacement from another
  source starts fresh, including history, data, connections, grants, rules and device access.
- Verify locked files before serving. Never edit a locked app. A maker lock forbids unlocking,
  copying or replacing the app except for a newer version from the original source.
  Keep locks independent of shell signing keys.

## Build and ship

- Edit TypeScript in `ui/`. Rebuild and commit `internal/shell/page/js/`. Never edit generated JS by hand.
  Keep interface copy plain in English, Bokmål and Nynorsk in `ui/words.ts`.
- Prefer the Go standard library. Stay within pinned Indre, the MCP Go SDK, `x/oauth2`, go-git,
  `rsc.io/qr`, NATS with JWT and nkeys, `x/crypto/acme`, coder/websocket and the CloudEvents Go SDK.
  Use the NATS server only in tests.
  The page bundles only legacy room cryptography and the pinned `uqr` encoder.
  After dependency changes run `python3 -I installers/notices.py`. Name and justify each lint suppression.
- For installer changes run `installers/build.sh windows linux` and `installers/smoke.sh`.
  Build the Mac disk image on a Mac with `MAC_SIGN` and `MAC_NOTARY` for release.
  An app bundle built with `APP` produces a package and also needs `MAC_INSTALLER_SIGN`.
  Preserve file and link handling. Installers leave a running shell alone until the next launch.
- For changes to the Windows package in `installers/msix`, run the Windows package workflow. The package keeps its
  data in `~/.webapps-shell`, outside AppData, and takes over the installer's folder once. It ends when unused,
  as Windows updates no package that runs.
- Keep documentation in README.md and AGENTS.md only. Keep local notes, handoffs and lab files outside Git.
- Leave pushes, tags, releases and GitHub settings to the owner unless explicitly authorized.
