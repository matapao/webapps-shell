// Command webapps-shell serves web apps for the person at this computer, with
// a chat with their own agent (Claude Code or Codex), and holds every call
// that leaves the computer until the person lets it through.
//
//	webapps-shell open                  start it if it isn't running, and open it
//	webapps-shell install ./some-app    install a folder with its app.json
//	webapps-shell serve                 serve in the foreground
//	webapps-shell runtimes              which agents are installed and signed in
//	webapps-shell remote join ...       reach apps from remote devices, through a hub
//	webapps-shell gateway               pass remote devices' TLS to their hosts (run on a public server)
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/shell"
	"github.com/matapao/webapps-shell/internal/tunnel"
	"github.com/nats-io/nats.go"
)

// fatal says why the command can't go on, and ends it.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...) //nolint:gosec // G706: slog's text handler quotes what it is given, so nothing forges a line
	os.Exit(1)
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "runtimes":
		if err := agentruntimes.UseLoginPath(context.Background()); err != nil {
			slog.Warn("the login shell's PATH isn't read", "err", err)
		}
		url := "http://127.0.0.1:8099/mcp"
		if len(args) > 0 {
			url = args[0]
		}
		agentruntimes.Report(url)
		return
	case "open":
		fs := flag.NewFlagSet("open", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:8099", "the shell's address")
		data := fs.String("data", shell.DefaultData(), "the shell's data folder")
		app := fs.String("app", "", "the id of an installed app to open, in place of the shell's first page")
		_ = fs.Parse(args)
		if err := os.MkdirAll(*data, 0o700); err != nil {
			fatal(cmd+" failed", "err", err)
		}
		if _, err := shell.InstallShipped(*data); err != nil { // for a shell that is running already
			fatal(cmd+" failed", "err", err)
		}
		if err := shell.Open(context.Background(), *addr, *data, *app); err != nil {
			fatal(cmd+" failed", "err", err)
		}
		return
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		data := fs.String("data", shell.DefaultData(), "the shell's data folder")
		_ = fs.Parse(reorder(args))
		if fs.NArg() != 1 {
			fatal("usage: webapps-shell install [-data D] <app folder>")
		}
		app, err := shell.Install(*data, fs.Arg(0))
		if err != nil {
			fatal(cmd+" failed", "err", err)
		}
		fmt.Printf("installed %s %s (restart the shell to add its graph)\n", app.Name, app.Version)
		return
	case "remote":
		if len(args) == 0 || args[0] != "join" {
			fatal("usage: webapps-shell remote join -hub URL -creds FILE [-name NAME=APP] [-domain D] [-acme URL] [-cert F -key F]")
		}
		if err := remoteJoin(args[1:]); err != nil {
			fatal(cmd+" failed", "err", err)
		}
		return
	case "gateway":
		if err := gateway(args); err != nil {
			fatal(cmd+" failed", "err", err)
		}
		return
	case "serve":
		if err := agentruntimes.UseLoginPath(context.Background()); err != nil { // before anything finds or starts a runtime
			slog.Warn("the login shell's PATH isn't read", "err", err)
		}
	default:
		fatal("unknown command: serve, open, install, runtimes, remote or gateway", "command", cmd)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var o shell.Options
	fs.StringVar(&o.Graph, "graph", "", "graph JSON file; without one the graph starts empty, and apps and their connections add to it")
	fs.StringVar(&o.Addr, "addr", "127.0.0.1:8099", "HTTP address: the shell at /, Streamable HTTP MCP at /mcp, the approvals API at /boxes and /rules")
	fs.StringVar(&o.Data, "data", shell.DefaultData(), "the shell's data folder: its token, apps, their state, folders and connections, rules and log")
	fs.BoolVar(&o.Stdio, "stdio", false, "serve MCP over stdio, for clients that start the server themselves")
	fs.IntVar(&o.MaxChars, "max-chars", 20000, "longest text in one result; graph_result pages through the rest")
	fs.BoolVar(&o.GraphTools, "graph-tools", true, "offer graph_find, graph_describe, graph_call, graph_run and graph_result")
	fs.StringVar(&o.AskIn, "ask-in-client", "none", "also ask clients that declare elicitation, in their own UI: none (approvers only), outbox, or both. Only for clients that show the question to a person: some answer on their own in unattended modes")
	fs.StringVar(&o.Rules, "rules", "", "file that keeps rules added by approvers across restarts (default: rules.json in the data folder)")
	fs.StringVar(&o.Log, "log", "", "file the decision log is appended to, JSON lines (default: log.jsonl in the data folder)")
	_ = fs.Parse(args)
	// Interrupted, told to stop or its terminal closed, the shell stops its
	// turns' runtimes first.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	if err := shell.Serve(ctx, o); err != nil {
		fatal("the shell stopped", "err", err)
	}
}

// reorder puts flags before the arguments, so "install DIR -data D" works.
func reorder(args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			if !strings.Contains(args[i], "=") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		rest = append(rest, args[i])
	}
	return append(flags, rest...)
}

// pairs is a flag given again for each name=value, kept by its lower-case name.
func pairs(fs *flag.FlagSet, flag, usage string, m map[string]string) {
	fs.Func(flag, usage, func(v string) error {
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" || value == "" {
			return fmt.Errorf("want name=value, not %q", v)
		}
		m[strings.ToLower(name)] = value
		return nil
	})
}

// gateway serves remote devices on a public address: each device's TLS goes,
// unread, to the host its name routes to, over the hub's subjects.
func gateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	listen := fs.String("listen", ":443", "the public address devices connect to")
	hub := fs.String("hub", "", "the NATS hub's URL")
	creds := fs.String("creds", "", "the gateway's NATS credentials file")
	ca := fs.String("ca", "", "the hub's own CA (PEM): trusted alone for the hub's TLS")
	routes := map[string]string{}
	pairs(fs, "route", "NAME=HOST: a name and the host it routes to (again for more)", routes)
	_ = fs.Parse(reorder(args))
	if *hub == "" || *creds == "" || len(routes) == 0 {
		return fmt.Errorf("usage: webapps-shell gateway -hub URL -creds FILE -route NAME=HOST [-ca FILE] [-listen :443]")
	}
	opts := []nats.Option{nats.UserCredentials(*creds), nats.CustomInboxPrefix("_INBOX.gateway"),
		nats.MaxReconnects(-1), nats.Name("gateway"), nats.RetryOnFailedConnect(true)}
	if *ca != "" {
		opts = append(opts, nats.RootCAs(*ca))
	}
	nc, err := nats.Connect(*hub, opts...)
	if err != nil {
		return err
	}
	defer nc.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		return err
	}
	slog.Info("gateway", "listen", *listen, "names", len(routes))
	return tunnel.Gateway(ctx, ln, nc, routes)
}

// remoteJoin keeps the hub and this shell's credentials, for remote devices.
func remoteJoin(args []string) error {
	fs := flag.NewFlagSet("remote join", flag.ExitOnError)
	data := fs.String("data", shell.DefaultData(), "the shell's data folder")
	creds := fs.String("creds", "", "this shell's NATS credentials file (its user is its name at the hub)")
	ca := fs.String("ca", "", "the hub's own CA (PEM): trusted alone for the hub's TLS")
	var conf shell.RemoteConf
	fs.StringVar(&conf.Hub, "hub", "", "the NATS hub's URL")
	conf.Names = map[string]string{}
	pairs(fs, "name", "NAME=APP: the name an app is reached by, from the person's devices (again for more)", conf.Names)
	conf.Public = map[string]string{}
	pairs(fs, "public", "NAME=APP: the name an app is reached by from anywhere, as its files alone (again for more)", conf.Public)
	fs.StringVar(&conf.Home, "home", "", "the name the public home is reached by: the public apps' icons")
	_ = fs.Parse(reorder(args))
	conf.Home = strings.ToLower(conf.Home)
	if conf.Hub == "" || *creds == "" || len(conf.Names)+len(conf.Public) == 0 && conf.Home == "" {
		return fmt.Errorf("usage: webapps-shell remote join -hub URL -creds FILE [-name NAME=APP] [-public NAME=APP] [-home NAME] [-ca FILE] [-data D]")
	}
	got, err := shell.RemoteJoin(*data, conf, *creds, *ca)
	if err != nil {
		return err
	}
	fmt.Printf("joined %s as %s; restart the shell, then turn remote devices on for an app\n", got.Hub, got.Host)
	return nil
}
