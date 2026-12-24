// Command gueltad receives telemetry batches and loads them into ClickHouse.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"guelta/internal/appkey"
	"guelta/internal/loader"
	"guelta/internal/metrics"
	"guelta/internal/server"
	"guelta/internal/spool"
)

func main() {
	path := flag.String("config", "gueltad.json", "configuration file")
	app := flag.String("key", "", "print the write key for this app ID and exit; needs "+keySecretEnv)
	flag.Parse()
	if *app != "" {
		key, err := appkey.Issue(os.Getenv(keySecretEnv), *app)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(key)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(*path, log); err != nil {
		log.Error("gueltad stopped", "error", err)
		os.Exit(1)
	}
}

func run(path string, log *slog.Logger) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	sp, err := spool.Open(cfg.spool)
	if err != nil {
		return err
	}
	defer sp.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	reg := &metrics.Registry{}
	srv := server.New(cfg.server, sp, reg, log)
	ld := loader.New(cfg.clickhouse, sp, reg, log)

	public := &http.Server{
		Addr: cfg.listen, Handler: srv.Public(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second, // 64 KB over a very slow link
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	private := &http.Server{Addr: cfg.adminListen, Handler: srv.Private(), ReadTimeout: 10 * time.Second}

	failed := make(chan error, 2)
	for _, s := range []*http.Server{public, private} {
		go func() { failed <- s.ListenAndServe() }()
	}
	loaderDone := make(chan struct{})
	go func() { ld.Run(ctx); close(loaderDone) }()
	log.Info("gueltad started", "listen", cfg.listen, "admin", cfg.adminListen, "apps", len(cfg.server.Apps), "issued_keys", cfg.server.KeySecret != "", "backlog", sp.Stats().Sealed)

	if cfg.server.KeySecret == "" {
		log.Warn("no " + keySecretEnv + ": issued keys get 503 until it is set; only keys listed in apps work")
	}

	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	stop()
	grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = public.Shutdown(grace)
	_ = private.Close()
	<-loaderDone
	return err // whatever is still spooled is loaded at the next start
}
