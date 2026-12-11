# Working on webapps-shell

For the people and coding agents who change this repository; README.md says what the shell does and how to use it.

## Check your work

Each of these must pass before you say a change works; say what you ran and what it said. CI runs the same (`.github/workflows/checks.yml`).

```sh
gofmt -l .                                    # prints nothing
go vet ./... && GOOS=windows go vet ./...
golangci-lint run                             # v2, .golangci.yml
go test -race -shuffle=on -count=1 ./...
go mod tidy -diff
npm ci --ignore-scripts && npm run build && git diff --exit-code -- internal/shell/page/js   # the page
actionlint && zizmor --persona=auditor .github/workflows                       # after a workflow changes
```

- Tests start their own stand-ins (HTTP and MCP servers, a stand-in agent) on 127.0.0.1 and reach nothing beyond it; none calls a model, none sleeps for time to pass (wait for the condition), and each sets up what it reads, as they run shuffled.
- A change to how the shell holds, sends or answers a call gets a test beside the ones on the same thing (`internal/gates/gates_test.go`, `internal/shell/shell_test.go`, `internal/shell/origins_test.go`, `internal/shell/oauth_test.go`).
- The installers: `installers/build.sh windows linux` and `installers/smoke.sh` on what it built; the Installers workflow installs each on its system. The macOS package is built and installed on a Mac.

## Try it

Never on the person's own shell: not their data folder (`webapps-shell` in their config folder) nor its port (8099). A shell of its own, on a new scratch folder and another port:

```sh
go build -o /tmp/ws/webapps-shell .
/tmp/ws/webapps-shell install -data /tmp/ws/data ./some-app
/tmp/ws/webapps-shell serve -data /tmp/ws/data -addr 127.0.0.1:4721   # prints its address with the token
```

Stop it afterwards.

## Layout

- `main.go`: the command (`package main`), its subcommands and flags only; `go install github.com/matapao/webapps-shell@latest` installs it. The rest is in `internal/`, each package exporting only what another uses:
  - `internal/graph`: the graph (`graph.go`, `search.go`), its client kinds (`kinds.go`: HTTP, MCP, agent runtime) and the request a call would send (`request.go`).
  - `internal/agentruntimes`: the agent runtimes the shell coordinates, Claude Code and Codex: where they are, whether they are signed in (`runtimes.go`), the headless harness a turn runs one in (`headless.go`), and how its official command is started and stopped (`command.go`).
  - `internal/gates`: the graph served over MCP (`server.go`, `render.go`) and the gates every call that leaves goes through: the outbox, the inbox and rules (`pipeline.go`, `boxes.go`) and the approvals API (`approvals.go`).
  - `internal/shell`: the shell: serving and opening it (`serve.go`), apps and their documents (`shell.go`, `state.go`), whose origin and token a request is from (`origins.go`), turns (`turns.go`), connections and sign-in (`registry.go`, `oauth.go`), and the page it embeds (`page/`).
- `ui/`: the page's TypeScript (`shell.ts` its views, `layout.ts` the addresses and splits, `stage.ts` the panes, `chat.ts`, `cards.ts`); `internal/shell/page/`: what the program serves, the page's HTML and CSS and, in `js/`, the JavaScript `npm run build` makes from `ui/` (committed, as the Go build needs no Node).
- `installers/`: the macOS package, the Windows setup and the Linux `.run`, of WebApps (the shell, as the person sees it) or an app's own (`APP`), `build.sh` that makes them and `smoke.sh` that checks one installed. Every installer installs WebApps, or updates the WebApps already there (one bundle, AppId, folder and menu entry), whose icon opens WebApps; an app's carries the app in `apps/` beside the program, which the shell adds to the apps it has as it starts (`shell.InstallShipped`). The person names it in its settings (`internal/shell/name.go`): the macOS app's folder, the Start menu entry or the Linux menu entry takes the name, given again as it starts after an installer made its entry anew, and an update finds it by its bundle id (the macOS package relocates to it), AppId and folder.

## Rules

- **No dependencies but one.** The Go program uses the standard library and the official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk`), nothing else. The page uses no library: TypeScript is its one tool, a dev dependency, and nothing of it ships.
- **The shell adds its MCP server to an agent's harness, and nothing else.** The least each harness needs to have the server and its tools: Claude Code's `--mcp-config` and `--allowedTools mcp__webapps-shell`, Codex's `-c mcp_servers.webapps-shell.url` and `default_tools_approval_mode=approve` (headless, Codex refuses a tool it would ask about; the shell's gates ask instead). And none of the person's own: a turn gets no MCP server, connector or plugin they set up for themselves (Claude Code's `--strict-mcp-config`, which leaves out their claude.ai connectors too; Codex's `--ignore-user-config` and `-c features.apps=false`, which leave out their config.toml, its servers and plugins, and their ChatGPT apps; a Codex turn runs on Codex's default model unless the app names one). No sandbox, permission mode, VM, container or wrapper of a harness: what an agent may do is its own settings'.
- **An app is the app's.** Each app is on its own origin (`http://<id>.localhost:<port>`) with its own token (`internal/shell/origins.go`): every route takes an app's request for that app alone, and a test shows it (`origins_test.go`). Its tools, connections, folders and document are its own turns' alone; its `app.json` graph and connections are services it reaches, never a program it starts here nor a zone of their own. The shell's chat gets only the tools no app brought, and never acts in an app. Every held call is in the gates' API (`/boxes`): an app sees and decides its own, the person all; the rules are the person's alone.
- **Secrets stay in the shell.** A connection's keys, inputs and tokens are never shown, logged, or put in a request the person approves.
- Nothing here names a particular app: an app is any folder with an `app.json`.
- The only Markdown is README.md and AGENTS.md.
- CI: actions pinned by full commit with their version beside it, least permissions, no credentials kept, a time limit on every job.

## Don't

- Push, tag, release or change GitHub's settings: that is the owner's to do.
- Add a Go module besides the MCP SDK, or an npm runtime dependency, a hand-edited file in `internal/shell/page/js/`, or a `//nolint` without the linter's name and why.
