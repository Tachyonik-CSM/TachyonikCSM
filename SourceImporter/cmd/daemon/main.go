// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command sourceimporter is the SourceImporter daemon entry point. It loads
// configuration, sets up logging, builds the ResourceManager/AssetManager/
// AIManager/SystemManager clients, resolves the configured AI chat client, and
// wires up the AIImporter and the Importer. It then starts the AIManager
// watchers (live AI-settings, import-rule and API catalogue changes) and the SystemManager
// heartbeat, and runs the poll loop that drives importing until it receives
// SIGINT/SIGTERM.
//
// The AI is optional here in a way worth stating: it is needed only to
// *generate* an import routine. Executing an already-generated routine is plain
// JavaScript, so the daemon starts and keeps importing with no AI configured —
// only code generation is refused.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"tachyonik/lib/aiclient"
	"tachyonik/lib/aimwatcher"
	"tachyonik/lib/heartbeat"
	"tachyonik/lib/logger"
	"tachyonik/lib/reload"
	"tachyonik/lib/systemmanager"
	"tachyonik/sourceimporter/internal/aiimporter"
	"tachyonik/sourceimporter/internal/aimanager"
	"tachyonik/sourceimporter/internal/assetmanager"
	"tachyonik/sourceimporter/internal/codegen"
	"tachyonik/sourceimporter/internal/config"
	"tachyonik/sourceimporter/internal/importer"
	"tachyonik/sourceimporter/internal/importrulewatcher"
	"tachyonik/sourceimporter/internal/outputschema"
	"tachyonik/sourceimporter/internal/rscmanager"
	"tachyonik/sourceimporter/internal/version"
)

// resolveAI looks up the AI entry from AIManager and creates the appropriate ChatClient.
// Returns nil if no AI is configured or the AI cannot be resolved (logs a warning).
func resolveAI(cfg *config.Config, aiMgrClient *aimanager.Client) codegen.ChatClient {
	if cfg.AI.AIName == "" {
		logger.Warn("No AI configured (ai.name is empty), AI activities disabled")
		return nil
	}

	entry, err := aiMgrClient.GetAIByName(cfg.AI.AIName)
	if err != nil {
		logger.Warnf("AI '%s' not available, AI activities disabled: %v", cfg.AI.AIName, err)
		return nil
	}

	// Store the resolved model in config for CodeGenerator use
	cfg.AI.Model = entry.Model

	client := buildChatClient(entry)
	if client == nil {
		logger.Warnf("AI '%s' has unsupported provider %q, AI activities disabled", entry.Name, entry.Provider)
		return nil
	}
	logger.Infof("Using %s AI provider '%s' (model: %s)", entry.Provider, entry.Name, entry.Model)
	return client
}

// buildChatClient dispatches on entry.Provider. Unknown providers return
// nil so the caller can disable AI rather than silently routing traffic
// to the wrong wire format. openai|mistral|google|manual share an
// OpenAI-compatible client; google supports the OpenAI shape via its
// /v1beta/openai endpoint, but the entry URL must point there.
func buildChatClient(entry *aimanager.AIEntry) codegen.ChatClient {
	return aiclient.ForProvider(entry.Provider, entry.URL, entry.APIKey, 0)
}

func setupLogging(cfg *config.Config) (*os.File, error) {
	return logger.SetupFromOptions(logger.FileOptions{
		ToConsole: cfg.Log.ToConsole,
		ToFile:    cfg.Log.ToFile,
		FilePath:  cfg.Log.FilePath,
		Level:     cfg.Log.Level,
	})
}

func main() {
	// Route subcommand before anything else. Asking a binary its version must
	// work wherever the binary does — from a package script, as another user,
	// on a host where the configured log path is not writable — and
	// setupLogging is fatal on a log file it cannot open. Neither `version`
	// nor `help` needs the configuration, so neither should be able to fail on
	// it.
	//
	// Flags are accepted as well as bare words, matching TachyonikProxy:
	// `sourceimporter version` and `sourceimporter --version` both
	// work, so neither habit is wrong.
	for _, arg := range os.Args[1:] {
		switch arg {
		case "help", "--help", "-h":
			runHelp()
			return
		case "version", "--version", "-v":
			fmt.Printf("Tachyonik SourceImporter %s\n", version.Version)
			return
		}
	}

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		// Before logging is set up: standard error reaches journalctl and
		// docker logs. Running on defaults instead would be worse.
		fmt.Fprintf(os.Stderr, "SourceImporter cannot start: %v\n", err)
		os.Exit(1)
	}

	// Setup logging based on configuration
	logFile, err := setupLogging(cfg)
	if err != nil {
		logger.Fatalf("Failed to setup logging: %v", err)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	logger.Startup("SourceImporter", version.Version)

	runDaemon(cfg)
}

// runDaemon starts the daemon with polling, AI import support, and watchers.
// setupAIImporter builds the AI importer and starts the watchers that keep it
// current.
//
// Constructed unconditionally. AI is only required to *generate* import
// routines; loading and executing already-generated ("passed") routines is pure
// JS and needs none. Gating the whole subsystem on an AI being configured would
// mean a daemon with AI unset applies no import routines at all and marks every
// source "No import routine".
//
// Returns the revisit requests, which the caller hands to the Importer — the
// watcher closures fill them whenever a rule changes or the rules reload, so
// the next poll re-examines resources parked in "No import routine" and failed
// imports of the changed rule's type. Shared rather than a method call because
// these closures are built before the Importer exists.
//
// Also returns a close function rather than deferring the watcher's own
// shutdown, which would fire when this function returns instead of when the
// daemon stops. It is never nil, so the caller can defer it unconditionally.
func setupAIImporter(cfg *config.Config, rscManagerClient *rscmanager.Client, aiMgrClient *aimanager.Client, assetManagerClient *assetmanager.Client, chatClient codegen.ChatClient) (*aiimporter.AIImporter, *importer.Revisit, func()) {
	// Generation requests made before this moment are left behind by an
	// earlier run.
	startedAt := time.Now()
	revisitImport := &importer.Revisit{}

	aiImp := aiimporter.New(rscManagerClient, aiMgrClient, assetManagerClient, chatClient, cfg)
	aiImp.SetChatClientFactory(buildChatClient)

	// The import rules and their routines. Loaded now, and again on every
	// reconnect to AIManager and after a feed import; a load that fails is
	// tried again every 30 s until one succeeds. The first load that succeeds
	// clears the generation requests an earlier run left standing.
	var requestsCleared atomic.Bool
	loadRules := func() error {
		if err := aiImp.LoadRules(); err != nil {
			return err
		}
		if requestsCleared.CompareAndSwap(false, true) {
			aiImp.ClearStandingRequests(startedAt)
		}
		return nil
	}
	loadedAtStartup := true
	if err := loadRules(); err != nil {
		logger.Errorf("Failed to load import rules, trying again every %s: %v", reload.DefaultRetry, err)
		loadedAtStartup = false
	}
	// A later load may import what had no routine or failed before: it
	// requests both for the next poll.
	ruleLoader := reload.New("the import rules", func() error {
		if err := loadRules(); err != nil {
			return err
		}
		revisitImport.RulesReloaded()
		return nil
	})
	ruleLoader.Start()
	if !loadedAtStartup {
		// Also when AIManager's WebSocket stays down while its API is back.
		time.AfterFunc(reload.DefaultRetry, ruleLoader.Request)
	}
	closeWatcher := ruleLoader.Stop
	if chatClient == nil {
		logger.Info("AI importer initialized: no AI configured, code generation disabled; existing import routines will still be applied")
	}

	// AssetManager's document from the platform API catalogue: the schemas
	// of the records a routine returns (internal/outputschema), which a
	// generation and the import log need.
	loadOutputSchemas := func() { loadOutputSchemas(aiMgrClient, aiImp.OutputSchemas()) }
	loadOutputSchemas()

	// Shared module-settings refresh — used by both the
	// MODULE_AI_SETTING_UPDATED watcher and the FEED_IMPORTED reload
	// path below. See SourceAnalyser's daemon for full rationale.
	refreshModuleSettings := func() {
		setting, err := aiMgrClient.GetModuleAISetting("sourceimporter")
		if err != nil {
			logger.Warnf("Failed to re-fetch module AI settings: %v", err)
			return
		}
		if setting.AI != nil {
			cfg.AI.AIName = setting.AI.Name
			cfg.AI.SystemPrompt = setting.SystemPrompt
		} else {
			cfg.AI.AIName = ""
			cfg.AI.SystemPrompt = setting.SystemPrompt
		}
		if cfg.AI.SystemPrompt == "" {
			logger.Warn("SourceImporter system prompt is empty in AIManager — code generation will be refused until configured.")
		}
		newClient := resolveAI(cfg, aiMgrClient)
		if newClient != nil {
			aiImp.SetChatClient(newClient)
			logger.Info("AI chat client re-resolved successfully via AIManager settings")
		} else {
			logger.Warn("AI re-resolution via AIManager settings resulted in nil client")
		}
	}

	// Start AIManager settings watcher for real-time AI config changes
	// and API catalogue updates (also fired on every reconnect, so a document
	// missed while disconnected is read then).
	aimw := aimwatcher.New(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey, aimwatcher.Handlers{
		ModuleName:            "sourceimporter",
		OnModuleSettingChange: refreshModuleSettings,
		OnAPICatalogueUpdated: loadOutputSchemas,
	})
	aimw.Start()
	// Closed with the daemon, not when this function returns: a deferred
	// Close here stopped the watcher right after startup.
	closeWatcher = func() { ruleLoader.Stop(); _ = aimw.Close() }
	logger.Info("AIManager settings watcher started")

	// Start import rule watcher. FEED_IMPORTED triggers a full
	// LoadRules() rebuild plus module-settings refresh — see
	// SourceAnalyser's daemon for the rationale. The watcher calls it on
	// every (re)connect as well, which loads what a connection that was down
	// has missed, and the rules a startup without AIManager could not load.
	irw, err := importrulewatcher.New(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey, func(event importrulewatcher.RuleChangeEvent) {
		aiImp.HandleRuleChange(event)
		// A changed/created rule may match resources previously parked in
		// "No import routine", and its routine — generated, regenerated or
		// switched — may now import what failed before. Request both for the
		// next poll; failed imports only of this rule's type.
		var ruleType string
		if rule, ok := aiImp.Rules()[event.RuleID]; ok {
			ruleType = rule.Type
		}
		revisitImport.RuleChanged(ruleType)
	}, func() {
		logger.Info("FEED_IMPORTED: reloading import rules + module settings")
		refreshModuleSettings()
		ruleLoader.Request()
	})
	if err != nil {
		logger.Errorf("Failed to create import rule watcher: %v", err)
	} else {
		irw.Start()
		// NOT deferred here: this function returns long before the
		// daemon does, and closing the watcher on the way out would
		// leave it deaf to every later rule change. The caller owns
		// the lifetime.
		closeWatcher = func() {
			ruleLoader.Stop()
			_ = aimw.Close()
			if cerr := irw.Close(); cerr != nil {
				logger.Warnf("Import rule watcher close: %v", cerr)
			}
		}
		logger.Info("Import rule watcher started")
	}

	return aiImp, revisitImport, closeWatcher
}

// loadOutputSchemas reads AssetManager's document from the platform API
// catalogue into holder. Without it imports run as before — AssetManager
// checks what it receives — and only a generation whose system prompt asks
// for {{OUTPUT_SCHEMA}} is held back; the schemas loaded before stay when the
// catalogue cannot be read.
func loadOutputSchemas(aiMgrClient *aimanager.Client, holder *outputschema.Holder) {
	cat, err := aiMgrClient.GetAPICatalogue()
	if err != nil {
		logger.Warnf("The platform API catalogue cannot be read yet; a routine's records are not checked, and a generation that asks for %s is held back until it can: %v", outputschema.Placeholder, err)
		return
	}
	for _, d := range cat.Documents {
		if d.Module != outputschema.Module {
			continue
		}
		if err := holder.Load(d.Document); err != nil {
			logger.Errorf("API catalogue: the record schemas cannot be read from AssetManager's document: %v", err)
			return
		}
		logger.Infof("API catalogue loaded: record schemas from AssetManager's document version %s (fingerprint %.12s)", holder.Current().Version(), cat.Fingerprint)
		return
	}
	logger.Warnf("API catalogue: AssetManager has not registered its document; a routine's records are not checked, and a generation that asks for %s is held back until it does", outputschema.Placeholder)
}

// logStartupConfig records what the daemon is running with, so a support log
// answers "which URLs, which log level" without asking for the config file.
func logStartupConfig(cfg *config.Config) {
	logger.Infof("Version: %s", version.Version)
	logger.Info("Configuration loaded:")
	logger.Infof("  ResourceManager URL: %s", cfg.ResourceManager.URL)
	logger.Infof("  AssetManager URL: %s", cfg.AssetManager.URL)
	logger.Infof("  SystemManager URL: %s", cfg.SystemManager.URL)
	logger.Infof("  AIManager URL: %s", cfg.AIManager.URL)
	logger.Infof("  Poll Interval: %d seconds", cfg.Importer.PollInterval)
	if cfg.Importer.JSExecTimeoutSeconds > 0 {
		logger.Infof("  JS Exec Timeout: %ds", cfg.Importer.JSExecTimeoutSeconds)
	} else {
		logger.Infof("  JS Exec Timeout: off")
	}
	logger.Infof("  Log File: %s", cfg.Log.FilePath)
	logger.Infof("  Log to Console: %v", cfg.Log.ToConsole)
	logger.Infof("  Log to File: %v", cfg.Log.ToFile)
	logger.Infof("  Log Level: %s", cfg.Log.Level)
	// Settings read under their names before 2026-12-10 (SI-OPS-16).
	for _, w := range cfg.Warnings {
		logger.Warnf("%s", w)
	}
}

// requireConfig stops the daemon when something it cannot work without is
// missing. Fatal rather than a returned error on purpose: there is no degraded
// mode here — without ResourceManager it has nothing to import, and without
// AssetManager nowhere to put the result.
func requireConfig(cfg *config.Config) {
	for _, req := range []struct {
		value string
		name  string
	}{
		{cfg.ResourceManager.URL, "ResourceManager URL"},
		{cfg.ResourceManager.InternalServiceKey, "ResourceManager Internal Service Key"},
		{cfg.AssetManager.URL, "AssetManager URL"},
		{cfg.AssetManager.InternalServiceKey, "AssetManager Internal Service Key"},
	} {
		if req.value == "" {
			logger.Fatalf("%s is required", req.name)
		}
	}
}

func runDaemon(cfg *config.Config) {
	logStartupConfig(cfg)
	requireConfig(cfg)

	// Initialize API clients
	assetManagerClient := assetmanager.NewClient(cfg.AssetManager.URL, cfg.AssetManager.InternalServiceKey)
	logger.Info("AssetManager API client initialized")

	rscManagerClient := rscmanager.NewClient(cfg.ResourceManager.URL, cfg.ResourceManager.InternalServiceKey)
	logger.Info("ResourceManager API client initialized")

	// Initialize AIManager client and resolve AI
	aiMgrClient := aimanager.NewClient(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey)

	// Fetch initial AI settings from AIManager
	moduleSetting, err := aiMgrClient.GetModuleAISetting("sourceimporter")
	if err != nil {
		logger.Warnf("Failed to fetch module AI settings from AIManager, AI disabled: %v", err)
		cfg.AI.AIName = ""
	} else if moduleSetting.AI != nil {
		cfg.AI.AIName = moduleSetting.AI.Name
		cfg.AI.SystemPrompt = moduleSetting.SystemPrompt
		logger.Infof("Module AI settings loaded: AI=%s, SystemPrompt=%d chars", cfg.AI.AIName, len(cfg.AI.SystemPrompt))
	} else {
		cfg.AI.AIName = ""
		cfg.AI.SystemPrompt = moduleSetting.SystemPrompt
		logger.Info("Module AI settings loaded: AI unset (disabled)")
	}
	if cfg.AI.SystemPrompt == "" {
		logger.Warn("SourceImporter system prompt is empty in AIManager — code generation will be refused until configured (Settings → SourceImporter → System Prompt). Source ingestion via existing routines continues to work.")
	}

	// Resolve AI chat client from AIManager
	chatClient := resolveAI(cfg, aiMgrClient)

	// chatClient may be nil — see setupAIImporter, which tolerates it and picks
	// up a later AI assignment live.
	aiImp, revisitImport, closeWatcher := setupAIImporter(cfg, rscManagerClient, aiMgrClient, assetManagerClient, chatClient)
	defer closeWatcher()

	// aiImp may be nil if AI is unavailable; the Importer is nil-safe.
	imp := importer.New(assetManagerClient, rscManagerClient, aiImp)
	imp.SetRevisit(revisitImport)
	// The sources an earlier run left half way, in "Importing" or
	// "Re-importing", are taken up by the first passes (SI-IMP-20).
	revisitImport.Started()
	// Wire SystemManager audit-event client. Best-effort: nil-safe in Importer.
	smClient := systemmanager.NewClient(cfg.SystemManager.URL, cfg.SystemManager.InternalServiceKey)
	imp.SetAuditEmitter(smClient)
	logger.Info("Importer initialized")

	// Start liveness heartbeat to SystemManager.
	heartbeat.Start(context.Background(), heartbeat.Config{
		ServiceName:        "SourceImporter",
		IntervalSeconds:    cfg.Heartbeat.IntervalSeconds,
		SystemManagerURL:   cfg.SystemManager.URL,
		InternalServiceKey: cfg.SystemManager.InternalServiceKey,
	}, logger.Errorf)

	runPollingLoop(cfg, imp)
}

// runPollingLoop drives the daemon until a termination signal arrives.
//
// Both passes are attempted on every tick, and an error in one does not skip
// the other: a source that cannot be imported must not also stop re-imports
// from being noticed.
//
// The signal is watched on its own goroutine, so it reaches a pass that is
// running: the pass finishes the source it is on and takes no further one,
// rather than the whole pass being waited for (SI-OPS-09).
func runPollingLoop(cfg *config.Config, imp *importer.Importer) {
	ticker := time.NewTicker(time.Duration(cfg.Importer.PollInterval) * time.Second)
	defer ticker.Stop()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	stop := make(chan struct{})
	go func() {
		sig := <-sigChan
		logger.Infof("Received signal: %v. Finishing the source being imported, then shutting down...", sig)
		imp.Stop()
		close(stop)
	}()

	logger.Infof("SourceImporter daemon is running. Checking every %d seconds...", cfg.Importer.PollInterval)

	for {
		select {
		case <-ticker.C:
			// New sources (status: Analysed).
			if err := imp.ProcessSources(); err != nil {
				logger.Errorf("Error processing sources: %v", err)
			}
			if imp.Stopping() {
				break
			}
			// Re-imports (status: Imported, outdated importer version).
			if err := imp.ProcessReImports(); err != nil {
				logger.Errorf("Error processing re-imports: %v", err)
			}

		case <-stop:
		}
		if imp.Stopping() {
			logger.Info("Daemon stopped")
			return
		}
	}
}

func runHelp() {
	fmt.Printf("Tachyonik SourceImporter %s\n", version.Version)
	fmt.Println()
	fmt.Println("Usage: sourceimporter [command]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  (none)      Start the SourceImporter daemon (default)")
	fmt.Println("  version     Print version and exit")
	fmt.Println("  help        Show this help message")
}
