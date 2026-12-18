// Command blondiebuilder runs the BlondieBuilder service: the dashboard, the job queue and the engine runners.
//
//	blondiebuilder              run in this console and open the dashboard
//	blondiebuilder install      start BlondieBuilder in the background whenever you sign in to Windows
//	blondiebuilder uninstall    stop starting it at sign-in
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/entro"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/unity"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/notify"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/web"
)

var version = "0.1.0-dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:7420", "address the dashboard listens on (keep it on localhost)")
	dataDir := flag.String("data", defaultDataDir(), "folder for the database, clones, builds and logs")
	noOpen := flag.Bool("no-open", false, "do not open the dashboard in a browser")
	background := flag.Bool("background", false, "run without a console window, logging to a file (used by install)")
	restarting := flag.Bool("restarting", false, "started by Restart: wait for the previous copy to free the port")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "BlondieBuilder %s\n\nUsage: blondiebuilder [flags] [install|uninstall|<command>]\nCommands for agents and scripts: blondiebuilder help\n\n", version)
		flag.PrintDefaults()
	}
	flag.Parse()

	switch flag.Arg(0) {
	case "install":
		exitOn(install(*addr, *dataDir))
		fmt.Println("BlondieBuilder will start in the background whenever you sign in to Windows.")
		if lnk, err := createShortcut(*addr, *dataDir); err != nil {
			fmt.Println("Could not make the desktop shortcut:", err)
		} else {
			fmt.Println("Desktop shortcut:", lnk)
		}
		fmt.Println("Starting it now and opening the dashboard…")
		exitOn(openDashboard(*addr, *dataDir))
		return
	case "uninstall":
		exitOn(uninstall())
		removeShortcut()
		fmt.Println("BlondieBuilder will no longer start at sign-in, and the desktop shortcut is gone. A running copy keeps running until you stop it or sign out.")
		return
	case "open":
		// What the desktop shortcut runs: start in the background if needed, then open the dashboard.
		exitOn(openDashboard(*addr, *dataDir))
		return
	case "", "run":
	default:
		os.Exit(runCLI(flag.Arg(0), flag.Args()[1:], *addr, *dataDir))
	}

	dataSet := false
	flag.Visit(func(f *flag.Flag) { dataSet = dataSet || f.Name == "data" })
	var moved string
	if !dataSet {
		*dataDir, moved = migrateDataDir(*dataDir, legacyDataDir())
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		exitOn(err)
	}
	logFile, err := os.OpenFile(filepath.Join(*dataDir, "blondiebuilder.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	exitOn(err)
	if *background {
		hideConsole()
		log.SetOutput(logFile)
	} else {
		log.SetOutput(io.MultiWriter(os.Stderr, logFile))
	}
	if moved != "" {
		log.Print(moved)
	}
	url := "http://" + *addr
	if strings.HasPrefix(*addr, "0.0.0.0") || strings.HasPrefix(*addr, "[::]") {
		log.Printf("warning: listening on every network interface; prefer 127.0.0.1 plus Settings > Extra listen address")
	}

	// One copy per PC: if the port answers, just open it.
	if !*restarting && alreadyRunning(*addr) {
		log.Printf("BlondieBuilder is already running at %s", url)
		if !*noOpen && !*background {
			openBrowser(url)
		}
		return
	}

	st, err := store.Open(filepath.Join(*dataDir, "blondiebuilder.db"))
	exitOn(err)
	defer st.Close()
	exitOn(st.FailInterrupted())
	vault, err := secrets.Open(st, *dataDir)
	exitOn(err)

	engine.Register(unity.New())
	engine.Register(entro.New())

	exec := &pipeline.Executor{
		Store: st,
		Vault: vault,
		Paths: pipeline.Paths{
			Workspaces: filepath.Join(*dataDir, "workspaces"),
			Builds:     filepath.Join(*dataDir, "builds"),
			Jobs:       filepath.Join(*dataDir, "jobs"),
		},
		Discord: &notify.Discord{Webhook: func() string {
			name := st.Setting("discord.credential", "DISCORD_WEBHOOK")
			if name == "" || !vault.Has(name) {
				return ""
			}
			v, _ := vault.Value(name)
			return v
		}},
	}
	q := queue.New(st, exec)
	exec.Enqueued = q.Wake
	q.Restore()

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopSignals()
	ctx, shutdown := context.WithCancel(sigCtx)
	defer shutdown()
	q.Start(ctx)
	scheduler := &automation.Scheduler{Store: st, Vault: vault, Wake: q.Wake}
	scheduler.Start(ctx)

	agents := &agent.Service{Store: st, Exec: exec, Queue: q, Vault: vault, Scheduler: scheduler, BaseURL: func() string {
		if u := st.Setting("dashboard.url", ""); u != "" {
			return u
		}
		return "http://" + *addr
	}}
	exitOn(agent.EnsureCLIKey(st, *dataDir))

	srv := &web.Server{Store: st, Vault: vault, Exec: exec, Queue: q, DataDir: *dataDir, Version: version, Addr: *addr,
		MCP:    &agent.MCP{Service: agents, Store: st, Version: version},
		Agents: agents, Scheduler: scheduler,
		Control: &web.Control{
			Stop: shutdown,
			Restart: func() error {
				// The new copy keeps this copy's flags, runs in the background and waits for the port.
				args := []string{"-restarting", "-no-open", "-background"}
				for _, a := range os.Args[1:] {
					switch strings.TrimLeft(a, "-") {
					case "restarting", "no-open", "background":
					default:
						args = append(args, a)
					}
				}
				if err := startDetached(args...); err != nil {
					return err
				}
				shutdown()
				return nil
			},
		}}
	handler, err := srv.Handler()
	exitOn(err)
	playHandler := srv.PlayHandler()

	addrs := []string{*addr}
	if extra := strings.TrimSpace(st.Setting("listen.extra", "")); extra != "" {
		addrs = append(addrs, extra)
	}
	var servers []*http.Server
	for _, a := range addrs {
		ln, err := listen(a, *restarting && a == *addr)
		if err != nil {
			if a == *addr {
				exitOn(fmt.Errorf("listen on %s: %w", a, err))
			}
			log.Printf("extra listen address %s: %v (skipped)", a, err)
			continue
		}
		hs := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, hs)
		go func() {
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("server %s: %v", a, err)
			}
		}()
		log.Printf("BlondieBuilder %s listening on http://%s", version, a)

		// WebGL builds play from the next port, away from the dashboard's origin (see web.PlayHandler).
		pa, err := web.PlayAddr(a)
		if err == nil {
			var pln net.Listener
			if pln, err = listen(pa, *restarting && a == *addr); err == nil {
				ps := &http.Server{Handler: playHandler, ReadHeaderTimeout: 10 * time.Second}
				servers = append(servers, ps)
				go func() {
					if err := ps.Serve(pln); err != nil && !errors.Is(err, http.ErrServerClosed) {
						log.Printf("play server %s: %v", pa, err)
					}
				}()
			}
		}
		if err != nil {
			log.Printf("WebGL builds can't be played from %s: %v (Play needs the port after the dashboard's)", a, err)
		}
	}
	log.Printf("data folder: %s", *dataDir)
	if !*noOpen && !*background {
		openBrowser(url)
	}

	<-ctx.Done()
	log.Printf("shutting down: cancelling running jobs")
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, hs := range servers {
		hs.Shutdown(drain)
	}
	time.Sleep(500 * time.Millisecond) // let cancelled jobs record their state
}

// listen opens addr; after a restart it retries for up to 30 seconds while the previous copy shuts down.
func listen(addr string, wait bool) (net.Listener, error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil || !wait || time.Now().After(deadline) {
			return ln, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// openDashboard opens the dashboard, starting BlondieBuilder in the background first when it isn't running.
func openDashboard(addr, dataDir string) error {
	if !alreadyRunning(addr) {
		if err := startDetached("-background", "-no-open", "-addr", addr, "-data", dataDir); err != nil {
			return err
		}
		for i := 0; i < 100 && !alreadyRunning(addr); i++ {
			time.Sleep(150 * time.Millisecond)
		}
		if !alreadyRunning(addr) {
			return fmt.Errorf("BlondieBuilder did not start; see %s", filepath.Join(dataDir, "blondiebuilder.log"))
		}
	}
	openBrowser("http://" + addr)
	return nil
}

func alreadyRunning(addr string) bool {
	c := http.Client{Timeout: 700 * time.Millisecond}
	resp, err := c.Get("http://" + addr + "/static/icon.png")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Start()
}

func exitOn(err error) {
	if err != nil {
		log.Printf("error: %v", err)
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
