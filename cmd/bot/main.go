package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"tlmsc/internal/api"
	"tlmsc/internal/beets"
	"tlmsc/internal/config"
	"tlmsc/internal/cover"
	"tlmsc/internal/crate"
	"tlmsc/internal/download"
	"tlmsc/internal/health"
	"tlmsc/internal/listenbrainz"
	"tlmsc/internal/mcpserver"
	"tlmsc/internal/navidrome"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
	"tlmsc/internal/telegram"
	"tlmsc/internal/web"
)

func main() {
	// Load configuration
	cfg := config.LoadFromEnv()

	// Telegram is optional now, but if it runs it must have an allow-list.
	// Refusing to start is deliberate, and matches segundo's router: the bot
	// lives in a shared supergroup, and without an allow-list anyone who can
	// see the group could spend Carlos's download quota and write to his
	// library. Defaulting to "open" would make that the state nobody notices.
	if cfg.TelegramToken != "" && cfg.AllowedIDs == "" {
		fmt.Println("Error: TELEGRAM_ALLOWED_IDS not set — without an allow-list the bot is open to anyone")
		os.Exit(1)
	}

	if cfg.DebugMode {
		fmt.Println("Debug mode enabled")
		fmt.Printf("Staging path: %s\n", cfg.StagingPath)
		fmt.Printf("Search sources: %v\n", cfg.Sources)
		fmt.Printf("Database: %s\n", cfg.DBPath)
	}

	// Initialize clients
	streamripClient := streamrip.NewClient(cfg.DebugMode)
	if !streamripClient.CheckStreamripInstalled() {
		fmt.Println("Error: streamrip is not installed. Please install it with: pip install streamrip")
		os.Exit(1)
	}

	jobStore, err := store.NewStore(cfg.DBPath)
	if err != nil {
		fmt.Printf("Error opening job database: %v\n", err)
		os.Exit(1)
	}
	defer jobStore.Close()

	library := navidrome.NewClient(cfg.NavidromeURL, cfg.NavidromeUser, cfg.NavidromePassword)
	if library.Enabled() {
		fmt.Printf("[navidrome] Using %s as %s for library checks and rescans\n", cfg.NavidromeURL, cfg.NavidromeUser)
	} else {
		fmt.Println("[navidrome] NAVIDROME_URL, NAVIDROME_USER or NAVIDROME_PASSWORD not set: library check and rescan disabled")
	}

	downloadWorker := download.NewWorker(streamripClient, cfg.DebugMode)
	importer := beets.NewImporter(cfg.StagingPath, cfg.DebugMode)
	checker := sourceHealth(cfg, library)

	svc := crate.NewService(jobStore, crate.Deps{
		Sources:  cfg.Sources,
		Search:   streamripClient.Search,
		Lookup:   cover.Lookup,
		Download: downloadWorker.Download,
		Folder:   importer.AlbumDir,
		HasAudio: beets.HasMusicFiles,
		Import:   importer.ImportDir,
		HasAlbum: library.HasAlbum,
		Rescan:   library.StartScan,
		Health:   checker,
	}, cfg.DebugMode)
	// The checker logs every transition. Web Push (TLM-20) plugs in here:
	// checker.Notify(svc.NotifySourceDown, svc.NotifySourceUp).
	checker.Notify(nil, nil)

	// Setup context for graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Channel for signaling shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	var wg sync.WaitGroup

	// Telegram bot, if configured. It must subscribe to job updates before
	// the worker starts.
	if cfg.TelegramToken != "" {
		tgBot := startTelegram(ctx, &wg, cfg, svc)
		if tgBot == nil {
			os.Exit(1)
		}
	} else {
		fmt.Println("[telegram] TELEGRAM_BOT_TOKEN not set: bot disabled, API only")
	}

	// Start the download worker; it resumes interrupted jobs first.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := svc.Run(ctx); err != nil && err != context.Canceled {
			fmt.Printf("[crate] Worker error: %v\n", err)
		}
	}()

	// Source health: first round after ~10 s, then hourly.
	wg.Add(1)
	go func() {
		defer wg.Done()
		checker.Run(ctx)
	}()

	// The ListenBrainz inbox, if configured.
	startInbox(ctx, &wg, cfg, svc)

	// Start the HTTP API
	if cfg.CrateToken == "" {
		fmt.Println("[crate] CRATE_TOKEN not set: API, MCP and web UI are unauthenticated")
	}
	// MCP sits beside the UI. The web UI serves its own pages and hands
	// /api/ and /healthz on to the API.
	apiServer := api.NewServer(svc, cfg.CrateToken)
	mux := http.NewServeMux()
	mux.Handle("/mcp", apiServer.RequireToken(mcpserver.NewHandler(svc)))
	mux.Handle("/", web.NewServer(svc, cfg.CrateToken, cfg.DebugMode).Handler(apiServer.Handler()))
	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		fmt.Printf("[crate] API listening on %s\n", cfg.Addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Printf("[crate] API server error: %v\n", err)
			sigChan <- syscall.SIGTERM
		}
	}()

	fmt.Println("Crate is running. Press Ctrl+C to exit.")

	// Wait for shutdown signal
	<-sigChan
	fmt.Println("\nShutting down...")

	// Cancel all goroutines
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		fmt.Printf("[crate] API shutdown: %v\n", err)
	}

	// Wait for all goroutines to finish
	wg.Wait()

	fmt.Println("Crate stopped gracefully")
}

// startTelegram builds the bot on the shared tool layer and starts polling.
// It returns nil if the bot could not be set up.
func startTelegram(ctx context.Context, wg *sync.WaitGroup, cfg *config.Config, svc *crate.Service) *telegram.Bot {
	tgBot, err := telegram.NewBot(cfg.TelegramToken, cfg.AllowedIDs, cfg.DebugMode)
	if err != nil {
		fmt.Printf("Error initializing bot: %v\n", err)
		return nil
	}

	me, err := tgBot.GetMe()
	if err != nil {
		fmt.Printf("Error getting bot info: %v\n", err)
		return nil
	}

	fmt.Printf("Bot @%s started successfully\n", me.UserName)

	handlers := telegram.NewHandlers(tgBot, svc, cfg.StagingPath, cfg.DebugMode)

	// Register command handlers
	tgBot.RegisterHandler("start", handlers.HandleStart)
	tgBot.RegisterHandler("help", handlers.HandleHelp)
	tgBot.RegisterHandler("search", handlers.HandleSearch)
	tgBot.RegisterHandler("queue", handlers.HandleQueue)
	tgBot.RegisterHandler("import", handlers.HandleImport)

	// Register command menu in Telegram
	if err := tgBot.SetCommands(); err != nil {
		fmt.Printf("[telegram] Failed to set command menu: %v\n", err)
	}

	// Register callback handler
	tgBot.RegisterCallbackHandler(handlers.HandleCallback)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := tgBot.Start(ctx); err != nil && err != context.Canceled {
			fmt.Printf("Bot error: %v\n", err)
		}
	}()
	return tgBot
}

// startInbox runs the scheduler that fills the inbox from ListenBrainz. An
// empty LISTENBRAINZ_USER turns the feature off.
func startInbox(ctx context.Context, wg *sync.WaitGroup, cfg *config.Config, svc *crate.Service) {
	if cfg.ListenBrainzUser == "" {
		fmt.Println("[inbox] LISTENBRAINZ_USER not set: ListenBrainz inbox disabled")
		return
	}
	lb := listenbrainz.NewClient("", cfg.ListenBrainzToken)
	runner := crate.NewInboxRunner(svc, crate.InboxOptions{
		Feeds:      crate.ListenBrainzFeeds(lb, cfg.ListenBrainzUser, cfg.ListenBrainzFollow),
		AutoPerDay: cfg.ListenBrainzAutoPerDay,
	})
	fmt.Printf("[inbox] ListenBrainz inbox for %s, following %v, up to %d auto request(s) a day\n",
		cfg.ListenBrainzUser, cfg.ListenBrainzFollow, cfg.ListenBrainzAutoPerDay)
	wg.Add(1)
	go func() {
		defer wg.Done()
		runner.Run(ctx)
	}()
}

// ripDeezerQuality is the Deezer quality rip downloads at: streamrip's
// default config has [deezer] quality = 2 (FLAC), and the entrypoint leaves
// it alone. The Deezer check calls an account that cannot stream it degraded.
const ripDeezerQuality = 2

// sourceHealth builds the checks for whatever is configured: the Deezer ARL,
// slskd and Navidrome.
func sourceHealth(cfg *config.Config, library *navidrome.Client) *health.Checker {
	client := &http.Client{Timeout: 15 * time.Second}
	var checks []health.Check
	if cfg.Health.DeezerARL != "" {
		checks = append(checks, health.DeezerCheck(cfg.Health.DeezerARL, ripDeezerQuality, client))
	} else {
		fmt.Println("[health] DEEZER_ARL not set: Deezer login not checked")
	}
	if cfg.Health.SlskdURL != "" && cfg.Health.SlskdAPIKey != "" {
		checks = append(checks, health.SlskdCheck(cfg.Health.SlskdURL, cfg.Health.SlskdAPIKey, client))
	}
	if library.Enabled() {
		checks = append(checks, health.NavidromeCheck(cfg.NavidromeUser, library.Ping))
	}
	return health.NewChecker(checks...)
}
