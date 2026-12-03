package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/rickhw/puma-talk/internal/server"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// A declared file is authoritative; unreadable or empty files fail closed.
func secretSetting(name string) (string, error) {
	if path := os.Getenv(name + "_FILE"); path != "" {
		value, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("cannot read %s_FILE", name)
		}
		text := strings.TrimSpace(string(value))
		if text == "" {
			return "", fmt.Errorf("%s_FILE is empty", name)
		}
		return text, nil
	}
	return strings.TrimSpace(os.Getenv(name)), nil
}
func main() {
	addr := flag.String("addr", env("PUMA_ADDR", "127.0.0.1:8080"), "listen address")
	dir := flag.String("data", env("PUMA_DATA_DIR", "runtime"), "runtime database/files")
	source := flag.String("import", "", "import per-interview-v1 data and exit")
	refresh := flag.Bool("refresh-statistics", false, "refresh public YouTube counts and exit")
	flag.Parse()
	store, err := server.Open(*dir)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	if *source != "" {
		n, e := store.Import(*source)
		if e != nil {
			log.Fatal(e)
		}
		log.Printf("imported %d videos", n)
		return
	}
	if *refresh {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ok, failed, e := store.RefreshStatistics(ctx)
		log.Printf("statistics: %d successful, %d failed", ok, failed)
		if e != nil {
			log.Fatal(e)
		}
		if failed > 0 {
			os.Exit(1)
		}
		return
	}
	googleID, e := secretSetting("GOOGLE_CLIENT_ID")
	if e != nil {
		log.Fatal(e)
	}
	googleSecret, e := secretSetting("GOOGLE_CLIENT_SECRET")
	if e != nil {
		log.Fatal(e)
	}
	cfg := server.Config{PublicURL: env("PUBLIC_URL", "http://127.0.0.1:8080"), PublicRead: env("PUBLIC_READ", "true") != "false", WebDir: env("PUMA_WEB_DIR", "web"), StaticDir: env("PUMA_STATIC_DIR", "dist"), WorkerDir: env("PUMA_WORKER_DIR", "worker"), GoogleID: googleID, GoogleSecret: googleSecret, WriteEmails: strings.Split(os.Getenv("WRITE_EMAILS"), ",")}
	app, err := server.New(store, cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go app.RunScheduler(ctx)
	httpServer := &http.Server{Addr: *addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdown)
	}()
	log.Printf("PUMA server listening on %s", *addr)
	if err = httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
