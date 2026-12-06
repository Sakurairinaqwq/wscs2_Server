package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/bootstrap"
	"wscs2/internal/config"
	"wscs2/internal/game"
	"wscs2/internal/httpapi"
	"wscs2/internal/legacy"
	"wscs2/internal/realtime"
	"wscs2/internal/storage"
	"wscs2/internal/transport"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	root := flag.String("root", "..", "game workspace root")
	configPath := flag.String("config", "server/configs/local.json", "configuration relative to game root")
	check := flag.Bool("check", false, "validate configuration without starting")
	backup := flag.String("backup", "", "write consistent DB backup inside game workspace and exit")
	exportRules := flag.String("export-rules", "", "export development rules inside game workspace and exit")
	abortRace := flag.Uint64("abort-race", 0, "offline: abort one unfinished legacy game ID and exit")
	player := flag.Uint64("player", 0, "owning player ID required for offline race abort")
	dryRun := flag.Bool("dry-run", false, "offline race abort: verify target and print public metadata without changing it")
	flag.Parse()
	maintenance := maintenanceOptions{Check: *check, Backup: *backup, ExportRules: *exportRules, AbortRaceID: *abortRace, PlayerID: *player, DryRun: *dryRun}
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "abort-race":
			maintenance.AbortRequested = true
		case "player":
			maintenance.PlayerRequested = true
		case "dry-run":
			maintenance.DryRunRequested = true
		}
	})
	if err := maintenance.validate(); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	c, err := config.Load(*root, *configPath)
	if err != nil {
		return err
	}
	rules := game.DefaultRules()
	if c.RulesFile != "" {
		f, e := os.Open(c.RulesFile)
		if e != nil {
			return e
		}
		var custom game.Rules
		d := json.NewDecoder(io.LimitReader(f, 4<<20))
		d.DisallowUnknownFields()
		e = d.Decode(&custom)
		if e == nil {
			var extra any
			if d.Decode(&extra) != io.EOF {
				e = errors.New("rules must contain one JSON object")
			}
		}
		_ = f.Close()
		if e != nil {
			return e
		}
		rules = custom
	}
	if err = rules.Validate(); err != nil {
		return fmt.Errorf("rules: %w", err)
	}
	if *exportRules != "" {
		path, e := config.Within(c.Root, *exportRules)
		if e != nil {
			return e
		}
		if e = os.MkdirAll(filepath.Dir(path), 0755); e != nil {
			return e
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			return e
		}
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		e = enc.Encode(rules)
		closeErr := f.Close()
		return errors.Join(e, closeErr)
	}
	var assets servingAssets
	if *check || (*backup == "" && !maintenance.AbortRequested) {
		assets, err = loadServingAssets(c)
		if err != nil {
			return err
		}
	}
	if *check {
		log.Info("configuration valid", "http", c.HTTPAddr, "data_file", c.DataFile, "tables_enabled", assets.tables != nil, "rules", "development values; original remote balance not recovered")
		return nil
	}
	if maintenance.AbortRequested {
		if err := requireExistingMaintenanceDatabase(c.DataFile); err != nil {
			return err
		}
	}
	db, err := storage.Open(c.DataFile)
	if err != nil {
		return err
	}
	defer db.Close()
	if *backup != "" {
		path, e := config.Within(c.Root, *backup)
		if e != nil {
			return e
		}
		if e = os.MkdirAll(filepath.Dir(path), 0755); e != nil {
			return e
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		e = db.Backup(f)
		syncErr := f.Sync()
		closeErr := f.Close()
		return errors.Join(e, syncErr, closeErr)
	}
	service := game.New(db, rules)
	if maintenance.AbortRequested {
		if maintenance.DryRun {
			race, err := pendingOfflineRace(service, maintenance.AbortRaceID, maintenance.PlayerID)
			if err != nil {
				return err
			}
			log.Info("maintenance dry run", "operation", "abort-race", "legacy_game_id", race.LegacyID, "stage_id", race.StageID, "result_present", race.Result != nil, "aborted", race.Aborted)
			return nil
		}
		if err := abortOfflineRace(service, maintenance.AbortRaceID, maintenance.PlayerID); err != nil {
			return err
		}
		log.Info("maintenance complete", "operation", "abort-race", "aborted", true, "reward_granted", false, "energy_refunded", false)
		return nil
	}
	var tcpServer *realtime.Server
	tcpDone := make(chan error, 1)
	if c.TCPAddr != "" {
		listener, e := net.Listen("tcp", c.TCPAddr)
		if e != nil {
			return e
		}
		tcpServer = realtime.New(realtime.Config{Enabled: true, AllowRemote: c.AllowRemoteDevelopment}, service)
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = tcpServer.Shutdown(ctx)
		}()
		go func() {
			log.Info("TCP listening", "address", c.TCPAddr, "scope", "verified login and heartbeat; gameplay operations incomplete")
			tcpDone <- tcpServer.Serve(listener)
		}()
	}
	sessions := auth.New(db, time.Duration(c.SessionHours)*time.Hour)
	legacyHandler, err := legacy.New(service, sessions, c.PublicURL, legacy.WithTableProvider(assets.tables), legacy.WithRoomServers(c.TCPPublicAddr, c.TCPPublicAddr), legacy.WithDiagnostics(c.AccessLog))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", bootstrap.New(bootstrap.Config{BaseURL: c.PublicURL, LegacyGuest: c.LegacyGuest}, service, sessions))
	mux.Handle("/v1/", httpapi.New(service, sessions, rules, assets.resources))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if e := db.Health(); e != nil {
			http.Error(w, "database unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ready"}`)
	})
	metrics := &transport.Metrics{}
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprint(w, `{"game":"我是车神2","apk_version":"2.0.0","backend":"Go","mode":"local reconstruction","device_verified":false}`)
	})
	mux.Handle("/", legacyHandler)
	requestHandler := transport.AccessLog(metrics.Wrap(mux, c.MaxConcurrent, c.MaxBodyBytes), log, transport.AccessLogConfig{Enabled: c.AccessLog, SampleEvery: 1})
	server := &http.Server{Addr: c.HTTPAddr, Handler: requestHandler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		log.Info("HTTP listening", "address", c.HTTPAddr, "public_url", c.PublicURL, "data_file", c.DataFile)
		done <- server.ListenAndServe()
	}()
	select {
	case err = <-tcpDone:
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if e := server.Shutdown(shutdown); e != nil {
			_ = server.Close()
		}
		cancel()
		if !errors.Is(err, realtime.ErrServerClosed) {
			return err
		}
		return nil
	case err = <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		log.Info("shutdown complete")
		return nil
	}
}
