package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // embed zone info so the scratch image knows Europe/Amsterdam
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" { // for Docker HEALTHCHECK (image has no curl)
		port := env("LISTEN", ":8080")
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://127.0.0.1" + port[strings.LastIndex(port, ":"):] + "/healthz")
		if err != nil || resp.StatusCode != 200 {
			os.Exit(1)
		}
		return
	}

	dataDir := env("DATA_DIR", "./data")
	st, err := OpenStore(dataDir)
	if err != nil {
		log.Fatal(err)
	}
	settings, err := LoadSettings(dataDir)
	if err != nil {
		log.Fatal(err)
	}

	demo := os.Getenv("DEMO") == "1"
	base := env("LAUNDRY_URL", "https://duwo.multiposs.nl")
	client := NewClient(base, "", "")
	if demo {
		base = startDemoSite()
		client = NewClient(base, "demo", "demo")
		log.Printf("DEMO mode: using a fake laundry site at %s", base)
	}
	notifier := NewNotifier()
	sched := NewScheduler(st, client, notifier)
	a := newAuth("")
	settings.Apply(sched, client, a, notifier, demo)

	if v, _ := settings.Get("LAUNDRY_EMAIL"); v == "" && !demo {
		log.Print("note: no laundry login yet; set it under Preferences")
	}
	if v, _ := settings.Get("UI_PASSWORD"); v == "" {
		log.Print("warning: no page password; anyone who can reach the page can use it (set one under Preferences)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sched.Run(ctx)

	srv := &http.Server{
		Addr: env("LISTEN", ":8080"),
		Handler: (&Server{st: st, sched: sched, client: client, auth: a, settings: settings,
			notify: notifier, demo: demo}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	c := sched.Config()
	log.Printf("laundry: listening on %s; booking opens daily at %s (%s), %d days ahead",
		srv.Addr, (time.Time{}).Add(c.OpenTime).Format("15:04:05"), siteLoc(), c.DaysAhead)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
