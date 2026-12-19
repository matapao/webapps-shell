// Command webapps-shell serves web apps for the person at this computer, with
// a chat with their own agent (Claude Code or Codex), and holds every call
// that leaves the computer until the person lets it through.
//
//	webapps-shell open [file | address] start it if it isn't running, and open it (on an app to install)
//	webapps-shell install ./some-app    install a folder with its app.json, a package (.webapp) or an address
//	webapps-shell serve                 serve in the foreground
//	webapps-shell runtimes              which agents are installed and signed in
//	webapps-shell remote join ...       reach apps from remote devices, through a hub
//	webapps-shell gateway               pass remote devices' TLS to their hosts (run on a public server)
//	webapps-shell enroll-service        give each new shell its credentials at the hub (run beside it)
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/shell"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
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
		if len(args) > 1 {
			fatal("usage: webapps-shell runtimes [URL]")
		}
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
		shell.LeaveConsole()
		fs := flag.NewFlagSet("open", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:8099", "the shell's address")
		data := fs.String("data", shell.DefaultData(), "the shell's data folder")
		app := fs.String("app", "", "the id of an installed app to open, in place of the shell's first page")
		browser := fs.Bool("browser", false, "use the default browser instead of a dedicated window")
		_ = fs.Parse(reorder(args))
		if fs.NArg() > 1 {
			fatal("usage: webapps-shell open [-browser] [flags] [file or link]")
		}
		// A package file or an address opened with WebApps (a .webapp, a webapps: link): offered to install.
		open := shell.Open
		if *browser {
			open = shell.OpenBrowser
		}
		if err := open(context.Background(), *addr, *data, *app, fs.Arg(0)); err != nil {
			shell.ShowError(err)
			fatal(cmd+" failed", "err", err)
		}
		return
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		data := fs.String("data", shell.DefaultData(), "the shell's data folder")
		id := fs.String("id", "", "the app to install, of a catalogue that offers several")
		graph := fs.String("graph", "", "the graph file used with serve, if any")
		_ = fs.Parse(reorder(args))
		if fs.NArg() != 1 {
			fatal("usage: webapps-shell install [-data D] [-graph FILE] [-id APP] <app folder | package file | address>")
		}
		app, err := (shell.Options{Data: *data, Graph: *graph}).InstallFrom(context.Background(), fs.Arg(0), *id)
		if err != nil {
			fatal(cmd+" failed", "err", err)
		}
		fmt.Printf("installed %s %s (restart the shell to add its graph)\n", app.Name, app.Version)
		return
	case "remote":
		if len(args) == 0 || args[0] != "join" {
			fatal("usage: webapps-shell remote join -hub URL -creds FILE [-zone DOMAIN] [-public NAME=APP] [-home NAME] [-ca FILE]")
		}
		if err := remoteJoin(args[1:]); err != nil {
			fatal(cmd+" failed", "err", err)
		}
		return
	case "enroll-service":
		if err := enrollService(args); err != nil {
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
		fatal("unknown command: serve, open, install, runtimes, remote, gateway or enroll-service", "command", cmd)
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
	fs.StringVar(&o.Catalogue, "catalogue", shell.DefaultCatalogue, "the catalogue of apps to add that the shell shows first (webapps.json)")
	fs.StringVar(&o.Enroll, "enroll", "", "a file saying where the shell enrolls at a hub as its hub switch is turned on: {hub, zone, creds, ca}")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fatal("usage: webapps-shell serve [flags]")
	}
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
		if args[i] == "--" {
			flags = append(flags, "--")
			rest = append(rest, args[i+1:]...)
			break
		}
		if args[i] != "-" && strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			// Its value follows it, unless it is given with "=" or is a switch
			// (a bool, as -control) followed by the next flag.
			if !strings.Contains(args[i], "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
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
		name = strings.ToLower(name)
		if _, exists := m[name]; exists {
			return fmt.Errorf("duplicate name %q", name)
		}
		m[name] = value
		return nil
	})
}

// gateway serves remote devices on a public address: a fixed name's TLS goes,
// unread, to the host it routes to; a random name under the zone has its TLS
// ended here, with the zone's certificate, and goes on as it came to the host
// the name says, over the hub's subjects. Nothing of a connection is logged.
func gateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	listen := fs.String("listen", ":443", "the public address devices connect to")
	hub := fs.String("hub", "", "the NATS hub's URL")
	creds := fs.String("creds", "", "the gateway's NATS credentials file")
	ca := fs.String("ca", "", "the hub's own CA (PEM): trusted alone for the hub's TLS")
	conf := transport.GatewayConf{Routes: map[string]string{}}
	pairs(fs, "route", "NAME=HOST: a fixed name and the host it routes to, its TLS unread (again for more)", conf.Routes)
	conf.Edge = map[string]string{}
	pairs(fs, "edge", "NAME=HOST: a fixed name whose TLS ends here, with -cert, for pages anyone opens (again for more)", conf.Edge)
	fs.StringVar(&conf.Pair, "pair", "", "a name this gateway serves the pairing page on, with -cert")
	fs.StringVar(&conf.Zone, "zone", "", "the domain random names are under, whose TLS ends here")
	fs.StringVar(&conf.ConnZone, "connector-zone", "", "the domain AI chats' connectors are named under, whose TLS ends here with -cert: a public certificate, as chats in browsers reach them from their providers' servers (with a sealed -zone, its parent)")
	fs.BoolVar(&conf.Control, "control", false, "serve the pinned control endpoint for MCP and, with gateway credentials, encrypted device traffic")
	clientCert := fs.String("client-cert", "", "gateway identity certificate for the shell (PEM, with -control)")
	clientKey := fs.String("client-key", "", "gateway identity key for the shell (PEM)")
	cert := fs.String("cert", "", "the zone's certificate (PEM), for *.ZONE: read again as it is renewed")
	key := fs.String("key", "", "its private key (PEM)")
	_ = fs.Parse(reorder(args))
	conf.Zone, conf.ConnZone = strings.ToLower(conf.Zone), strings.ToLower(conf.ConnZone)
	usage := fmt.Errorf("usage: webapps-shell gateway -hub URL -creds FILE [-route NAME=HOST] [-edge NAME=HOST] [-pair NAME] [-zone DOMAIN] [-connector-zone DOMAIN] [-cert FILE -key FILE] [-ca FILE] [-listen :443]\n" +
		"       webapps-shell gateway -control -hub URL -creds FILE -connector-zone DOMAIN -cert FILE -key FILE [-client-cert FILE -client-key FILE] [-ca FILE] [-listen :443]")
	terminatesTLS := conf.Zone != "" || len(conf.Edge) > 0 || conf.Pair != "" || conf.ConnZone != ""
	if fs.NArg() != 0 || *hub == "" || *creds == "" || terminatesTLS != (*cert != "") || terminatesTLS != (*key != "") {
		return usage
	}
	if conf.Control {
		if conf.ConnZone == "" ||
			len(conf.Routes) > 0 || len(conf.Edge) > 0 || conf.Zone != "" || conf.Pair != "" {
			return usage
		}
	} else if len(conf.Routes) == 0 && len(conf.Edge) == 0 && conf.Zone == "" && conf.Pair == "" {
		return usage
	}
	if *clientCert != "" || *clientKey != "" {
		if !conf.Control || *clientCert == "" || *clientKey == "" {
			return usage
		}
		client, err := tls.LoadX509KeyPair(*clientCert, *clientKey)
		if err != nil {
			return fmt.Errorf("gateway identity: %w", err)
		}
		conf.ClientCertificate = &client
	}
	conf.Pair = strings.ToLower(conf.Pair)
	if *cert != "" {
		conf.Cert = transport.CertFiles(*cert, *key)
		if _, err := conf.Cert(nil); err != nil {
			return fmt.Errorf("the zone's certificate: %w", err)
		}
	}
	inbox, name := "_INBOX.gateway", "gateway"
	if conf.Control {
		inbox, name = "_INBOX.control", "control-gateway" // its NATS user is allowed these alone
	}
	opts := []nats.Option{nats.UserCredentials(*creds), nats.CustomInboxPrefix(inbox),
		nats.MaxReconnects(-1), nats.Name(name), nats.RetryOnFailedConnect(true)}
	if *ca != "" {
		opts = append(opts, nats.RootCAs(*ca))
	}
	nc, err := transport.ConnectHub(*hub, opts...)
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
	slog.Info("gateway", "listen", *listen)
	return transport.Gateway(ctx, ln, nc, conf)
}

// enrollService is the hub's enrollment service: each shell turned on with
// nothing set up gets credentials of its own here (internal/shell/enroll.go).
func enrollService(args []string) error {
	fs := flag.NewFlagSet("enroll-service", flag.ExitOnError)
	hub := fs.String("hub", "", "the NATS hub's URL")
	creds := fs.String("creds", "", "the enrollment service's NATS credentials for the configured signer policy")
	signer := fs.String("signer", "", "the file with the account's key, or one of its signing keys, that signs each host's credentials")
	account := fs.String("account", "", "the account's public key, when -signer is a signing key")
	operatorJWT := fs.String("operator-jwt", "", "trusted operator JWT for scoped enrollment")
	accountJWT := fs.String("account-jwt", "", "deployed account JWT with the scoped host signer, requires -operator-jwt")
	ca := fs.String("ca", "", "the hub's own CA (PEM)")
	_ = fs.Parse(reorder(args))
	if fs.NArg() != 0 || *hub == "" || *creds == "" || *signer == "" {
		return fmt.Errorf("usage: webapps-shell enroll-service -hub URL -creds FILE -signer FILE [-account KEY] [-operator-jwt FILE -account-jwt FILE] [-ca FILE]")
	}
	seed, err := os.ReadFile(*signer)
	if err != nil {
		return err
	}
	kp, err := nkeys.FromSeed([]byte(strings.TrimSpace(string(seed))))
	clear(seed)
	if err != nil {
		return fmt.Errorf("the signer: %w", err)
	}
	defer kp.Wipe()
	service, err := shell.NewEnrollmentSigner(kp, *account, *operatorJWT, *accountJWT)
	if err != nil {
		return err
	}
	opts := []nats.Option{nats.UserCredentials(*creds), nats.MaxReconnects(-1), nats.Name("enroll"), nats.RetryOnFailedConnect(true)}
	if *ca != "" {
		opts = append(opts, nats.RootCAs(*ca))
	}
	nc, err := transport.ConnectHub(*hub, opts...)
	if err != nil {
		return err
	}
	defer nc.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return service.Serve(ctx, nc)
}

// remoteJoin keeps the hub and this shell's credentials, for remote devices.
func remoteJoin(args []string) error {
	fs := flag.NewFlagSet("remote join", flag.ExitOnError)
	data := fs.String("data", shell.DefaultData(), "the shell's data folder")
	creds := fs.String("creds", "", "this shell's NATS credentials file (its user is its name at the hub)")
	ca := fs.String("ca", "", "the hub's own CA (PEM): trusted alone for the hub's TLS")
	var conf shell.RemoteConf
	fs.StringVar(&conf.Hub, "hub", "", "the NATS hub's URL")
	fs.StringVar(&conf.Zone, "zone", "", "the gateway's domain for random names: each app turned on gets one, and the AI chats' connector")
	conf.Public = map[string]string{}
	pairs(fs, "public", "NAME=APP: the name an app is reached by from anywhere, as its files alone (again for more)", conf.Public)
	fs.StringVar(&conf.Home, "home", "", "the name the public home is reached by: the public apps' icons")
	fs.BoolVar(&conf.Own, "own", false, "sealed names under the zone: their TLS ends here, with a root of this shell's own")
	fs.StringVar(&conf.Pair, "pair", "", "the gateway's pairing page, which a pairing code opens first (with -own)")
	fs.StringVar(&conf.ConnZone, "connector-zone", "", "the domain the AI chats' connector is named under, whose TLS the gateway ends with a public certificate (default: the zone, or with -own its parent)")
	fs.BoolVar(&conf.Control, "control", false, "use the pinned control listener for MCP and, with -wrap, encrypted device traffic")
	fs.StringVar(&conf.Wrap, "wrap", "", "page host domain for encrypted device traffic on the control endpoint")
	fs.StringVar(&conf.GatewayPin, "gateway-pin", "", "SHA-256 of the gateway identity's public key (SPKI, lowercase hex)")
	fs.StringVar(&conf.HostSigner, "host-signer", "", "public account key that signed the scoped host credentials")
	_ = fs.Parse(reorder(args))
	if conf.Control && conf.ConnZone == "" {
		return errors.New("-control needs -connector-zone: the control edge's domain")
	}
	conf.Home, conf.Zone, conf.ConnZone = strings.ToLower(conf.Home), strings.ToLower(conf.Zone), strings.ToLower(conf.ConnZone)
	if fs.NArg() != 0 || conf.Hub == "" || *creds == "" || len(conf.Public) == 0 && conf.Home == "" && conf.Zone == "" && conf.Wrap == "" {
		return fmt.Errorf("usage: webapps-shell remote join -hub URL -creds FILE [-zone DOMAIN] [-public NAME=APP] [-home NAME] [-ca FILE] [-data D]\n" +
			"       webapps-shell remote join -hub URL -creds FILE -control -connector-zone DOMAIN -wrap PAGES -gateway-pin HEX -host-signer KEY [-ca FILE] [-data D]")
	}
	got, err := shell.RemoteJoin(*data, conf, *creds, *ca)
	if err != nil {
		return err
	}
	fmt.Printf("joined the hub as %s; restart the shell to use the new settings\n", got.Host)
	return nil
}
