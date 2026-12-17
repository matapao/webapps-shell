# Working on webapps-shell

For people and coding agents who change this repository.

## Checks

All of these must pass (CI runs the same). Report what ran and what it said.

```sh
gofmt -l .                                    # prints nothing
go vet ./... && GOOS=windows go vet ./...
golangci-lint run                             # v2
go test -race -shuffle=on -count=1 ./...
go mod tidy -diff
npm ci --ignore-scripts && npm run check && npm run build && npm test
git diff --exit-code -- internal/shell/page/js
actionlint && zizmor --persona=auditor .github/workflows   # when a workflow changes
```

- Tests reach nothing beyond 127.0.0.1, call no model, never sleep for time to pass, and set up what they read.
- A change to how a call is held, sent or answered gets a test beside the existing ones.
- Installers: `installers/build.sh windows linux`, then `installers/smoke.sh`. Build the macOS disk image on a Mac,
  signed and notarized there for a release (`MAC_SIGN`, `MAC_NOTARY`). With `APP`, the Mac build produces a package
  and also needs `MAC_INSTALLER_SIGN`. Keep Mac builds out of CI.

## Try it

Never on the person's own shell (their `webapps-shell` data folder, port 8099):

```sh
go build -o /tmp/ws/webapps-shell .
/tmp/ws/webapps-shell install -data /tmp/ws/data ./some-app
/tmp/ws/webapps-shell serve -data /tmp/ws/data -addr 127.0.0.1:4721
```

Stop it afterwards.

## Layout

- `main.go`: the command and its flags.
- `internal/graph`: the tools and the services behind them.
- `internal/agentruntimes`: Claude Code and Codex, and how a turn runs one.
- `internal/gates`: the MCP server, and the outbox, inbox and rules every call goes through.
- `internal/shell`: the server, apps, their versions (git) and storage, turns, connections, sign-in, the name, other
  devices (`direct.go` on this computer's networks, `relay.go` through the hub, the one part that knows of it;
  `seat.go` what a device may ask at its home), saved views, public names, apps from elsewhere (`catalogue.go`:
  `.webapp` packages, catalogues, offers the person installs), sealed apps (`seal.go`: a locked app runs only as it
  was locked), an app replaced by one from elsewhere starting over (`reset.go`), connectors (`connectors.go`: the person's own, the apps
  that may use each, what their agents reach), AI chats (`assistants.go`: they make and change apps, and never use
  one), and enrolling at a hub (`enroll.go`, and the hub's enrollment service).
- `internal/shell/work.go` handles app tasks. `ui/work.ts` routes the owner's panel, and `ui/actions.ts`
  registers app operations. Creator's file editor and WebApps editing tools both use `deploy`.
- `internal/resources` scopes grants and connector instances to an installation. The shell verifies the page's
  origin and token before opening its wires. Service and graph calls still pass through turns and both gates.
- `github.com/matapao/indre/transport` provides NATS streams and gateway routing. The shell chooses which names
  use device TLS, public TLS or the pinned control channel. Indre's optional local broker is separate.
- `internal/rooms`: an app's pages' rooms, live messaging as CloudEvents; it knows no app.
- `ui/`: the page's TypeScript, built into `internal/shell/page/js/` (committed).
- `installers/`: every installer installs WebApps, or updates the one there; an app's carries the app. Each makes
  `.webapp` files and `webapps:` links open with WebApps (`webapps-shell open <file or link>`): on macOS its executable
  is an AppleScript droplet (`launcher.applescript`), as only such a launcher is given what is opened with it. No
  installer script stops a running WebApps: the next `open` has it step down for the new program or the apps it
  brought (`internal/shell/launch.go`).

## Rules

- Only the standard library, the pinned Indre module, the MCP Go SDK and `golang.org/x/oauth2` (sign-in); for apps' versions go-git
  (`github.com/go-git/go-git/v5`, on this computer only); for other devices `rsc.io/qr`, and for the relay
  NATS's Go client (with its jwt and nkeys) and `golang.org/x/crypto` (ACME) (nats-server in tests only); for rooms
  `github.com/coder/websocket` and CloudEvents' Go SDK (`github.com/cloudevents/sdk-go/v2`).
  Where a maintained, standard library does a job, use it rather than a hand-written one. The page's only runtime dependencies are the bundled cryptography used by the legacy rooms client and the pinned `uqr` encoder for local QR images.
  The program carries their licenses: after a dependency changes, `python3 -I installers/notices.py` (a test checks).
- An app's turn gets the shell's MCP server and none of the person's own servers, connectors or plugins. The chat is
  the person's own Claude Code or Codex as they set it up, with the shell's MCP server added. No sandbox,
  permission mode or wrapper of a harness.
- An app reaches only its own: its origin, token, tools, connections, folders and document, and the connectors the
  person lets it use. What it sends with one of those waits for the person: an app's rule is for its own tools alone.
- The person's keys are given in Settings, never in a chat; one an agent of theirs holds is copied by the shell, never
  passed through the page.
- Every call of an app's that reaches a service passes the outbox and the inbox: an app's clients and nodes never get a
  zone of their own. An app from elsewhere is installed only at the person's word, after they saw what it reaches.
- Secrets are never shown, logged or put in a request the person approves.
- A locked app is served only while its files are as they were locked; nothing of the shell's or an agent's changes
  one, and one its maker locked ("editable": false) is unlocked, copied or replaced by nothing but what comes after it
  where it came from. No signatures or keys of the shell's own.
- An app replaced by one from elsewhere (another catalogue listing, or a file) keeps nothing of the one before: no
  data, versions, connections, permissions, rules or devices.
- The local owner can use only an open app's registered UI actions through that app's conversation, after
  reviewing each proposal. Keep its port, data and work separate from home, Creator, other apps, remote
  chats and devices. No action may approve a call or bypass the outbox or inbox. Service tools stay scoped
  to the app's turns and explicit grants in Settings.
- Enrolling at a hub sends a key's public half alone, and the service keeps and logs nothing of an ask.
- Nothing here names a particular app, or shapes one: what WebApps tells an agent is what an app can use, never how it
  looks.
- The page's words are for anyone, of any trade: plain words in English, bokmål and nynorsk (`ui/words.ts`).
- No Markdown but README.md and AGENTS.md.
- CI actions are pinned by full commit, with least permissions and a time limit.

## Don't

- Push, tag, release or change GitHub's settings: that is the owner's.
- Add a dependency beyond those above, hand-edit `internal/shell/page/js/`, or add a `//nolint` without the linter's name and why.
