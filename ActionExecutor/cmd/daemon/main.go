// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command actionexecutor is the ActionExecutor daemon entry point. It loads
// configuration, sets up logging, builds the service clients, resolves the
// configured AI chat client, and wires up the AIActionExecutor, the platform
// API catalogue routines run on, and the runner shared by manual and automatic
// runs. It then starts the action
// watcher (automatic runs), the execution-rule watcher (rule changes and users'
// run requests) and the SystemManager heartbeat, and runs until it receives
// SIGINT/SIGTERM.
//
// Like the other daemons it serves no HTTP: a user's Execute reaches it as a
// request from AIManager, and the outcome goes back the same way.
//
// The AI is needed only to *generate* an execution routine. Running an
// already-generated routine is plain JavaScript, so the daemon keeps executing
// actions with no AI configured — only code generation is refused.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"tachyonik/actionexecutor/internal/actionwatcher"
	"tachyonik/actionexecutor/internal/aiexecutor"
	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/autoexecute"
	"tachyonik/actionexecutor/internal/codegen"
	"tachyonik/actionexecutor/internal/config"
	"tachyonik/actionexecutor/internal/executionrulewatcher"
	"tachyonik/actionexecutor/internal/manualrun"
	"tachyonik/actionexecutor/internal/run"
	"tachyonik/actionexecutor/internal/runlimit"
	"tachyonik/actionexecutor/internal/version"
	"tachyonik/lib/aiclient"
	"tachyonik/lib/aimwatcher"
	libbridge "tachyonik/lib/apibridge"
	"tachyonik/lib/apiholder"
	"tachyonik/lib/drain"
	"tachyonik/lib/heartbeat"
	"tachyonik/lib/logger"
	"tachyonik/lib/reload"
	"tachyonik/lib/systemmanager"
)

const moduleName = "actionexecutor"

// resolveAI looks up the AI entry from AIManager and creates the appropriate ChatClient.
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

	cfg.AI.Model = entry.Model
	timeout := time.Duration(cfg.AI.TimeoutSeconds) * time.Second

	client := aiclient.ForProvider(entry.Provider, entry.URL, entry.APIKey, timeout)
	if client == nil {
		logger.Warnf("AI '%s' has unsupported provider %q, AI activities disabled", entry.Name, entry.Provider)
		return nil
	}
	logger.Infof("Using %s AI provider '%s' (model: %s)", entry.Provider, entry.Name, entry.Model)
	return client
}

// loadModuleSettings reads this module's AI settings from AIManager into cfg:
// which AI generates routines, and with which system prompt. Used at startup
// and again whenever the settings change or a feed is imported; it used to be
// written out twice.
func loadModuleSettings(cfg *config.Config, aiMgrClient *aimanager.Client) error {
	setting, err := aiMgrClient.GetModuleAISetting(moduleName)
	if err != nil {
		return err
	}
	cfg.AI.AIName = ""
	if setting.AI != nil {
		cfg.AI.AIName = setting.AI.Name
	}
	cfg.AI.SystemPrompt = setting.SystemPrompt
	if cfg.AI.AIName != "" {
		logger.Infof("Module AI settings loaded: AI=%s, SystemPrompt=%d chars", cfg.AI.AIName, len(cfg.AI.SystemPrompt))
	} else {
		logger.Info("Module AI settings loaded: AI unset (disabled)")
	}
	if cfg.AI.SystemPrompt == "" {
		logger.Warn("ActionExecutor system prompt is empty in AIManager — code generation will be refused until configured (AI → ActionExecutor). Routine execution continues to work.")
	}
	return nil
}

func setupLogging(cfg *config.Config) (*os.File, error) {
	return logger.SetupFromOptions(logger.FileOptions{
		ToConsole: cfg.Log.ToConsole,
		ToFile:    cfg.Log.ToFile,
		FilePath:  cfg.Log.FilePath,
		Level:     cfg.Log.Level,
	})
}

// newAPICatalogue makes the holder of the platform API catalogue, read-write,
// with where this daemon reaches each manager. A call may take as long as a
// run: a tool run takes minutes (PA-BR-10).
func newAPICatalogue(cfg *config.Config) *apiholder.Holder {
	ep := func(url, key string) apiholder.Endpoint { return apiholder.Endpoint{BaseURL: url, ServiceKey: key} }
	return apiholder.New(map[string]apiholder.Endpoint{
		"assetmanager":    ep(cfg.AssetManager.URL, cfg.AssetManager.InternalServiceKey),
		"systemmanager":   ep(cfg.SystemManager.URL, cfg.SystemManager.InternalServiceKey),
		"resourcemanager": ep(cfg.ResourceManager.URL, cfg.ResourceManager.InternalServiceKey),
		"actionmanager":   ep(cfg.ActionManager.URL, cfg.ActionManager.InternalServiceKey),
		"aimanager":       ep(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey),
		"toolmanager":     ep(cfg.ToolManager.URL, cfg.ToolManager.InternalServiceKey),
	}, libbridge.ReadWrite, libbridge.Options{CallTimeout: cfg.ExecutionTimeout()})
}

func main() {
	// Route subcommand before anything else. Asking a binary its version must
	// work wherever the binary does — from a package script, as another user,
	// on a host where the configured log path is not writable — and
	// setupLogging is fatal on a log file it cannot open. Neither `version`
	// nor `help` needs the configuration, so neither should be able to fail on
	// it.
	//
	// Flags are accepted as well as bare words, matching ActionGenerator:
	// `actionexecutor version` and `actionexecutor --version` both work, so
	// neither habit is wrong.
	for _, arg := range os.Args[1:] {
		switch arg {
		case "help", "--help", "-h":
			runHelp()
			return
		case "version", "--version", "-v":
			fmt.Printf("Tachyonik ActionExecutor %s\n", version.Version)
			return
		}
	}

	cfg, err := config.Load()
	if err != nil {
		// Before logging is set up: standard error reaches journalctl and
		// docker logs. Running on defaults instead would be worse.
		fmt.Fprintf(os.Stderr, "ActionExecutor cannot start: %v\n", err)
		os.Exit(1)
	}

	logFile, err := setupLogging(cfg)
	if err != nil {
		logger.Fatalf("Failed to setup logging: %v", err)
	}
	if logFile != nil {
		defer logFile.Close()
	}
	logger.Startup("ActionExecutor", version.Version)

	runDaemon(cfg)
}

func runHelp() {
	fmt.Println("Tachyonik ActionExecutor")
	fmt.Println()
	fmt.Println("Usage: actionexecutor [command]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  (none)      Start the ActionExecutor daemon (default)")
	fmt.Println("  help        Show this help message")
	fmt.Println("  version     Print the build version and exit")
}

// runDaemon starts the daemon: load rules, start watchers, pick up waiting run requests.
func runDaemon(cfg *config.Config) {
	// Generation requests made before this moment are left behind by an
	// earlier run.
	startedAt := time.Now()
	logger.Info("Configuration loaded:")
	logger.Infof("  AIManager URL: %s", cfg.AIManager.URL)
	logger.Infof("  AI Timeout: %ds", cfg.AI.TimeoutSeconds)
	logger.Infof("  AssetManager URL: %s", cfg.AssetManager.URL)
	logger.Infof("  SystemManager URL: %s", cfg.SystemManager.URL)
	logger.Infof("  ResourceManager URL: %s", cfg.ResourceManager.URL)
	logger.Infof("  ActionManager URL: %s", cfg.ActionManager.URL)
	logger.Infof("  ToolManager URL: %s", cfg.ToolManager.URL)
	logger.Infof("  Run time limit: %ds", cfg.Execution.TimeoutSeconds)
	logger.Infof("  Automatic runs per user and rule an hour: %s", runLimitText(cfg.Execution.AutoRunLimitPerHour))
	logger.Infof("  Chat runs per user and rule an hour: %s", runLimitText(cfg.Execution.ChatRunLimitPerHour))
	logger.Infof("  Heartbeat interval: %ds", cfg.Heartbeat.IntervalSeconds)
	logger.Infof("  Log File: %s", cfg.Log.FilePath)
	logger.Infof("  Log Level: %s", cfg.Log.Level)
	logger.Infof("  Log to console: %t, to file: %t", cfg.Log.ToConsole, cfg.Log.ToFile)

	// Initialize AIManager client
	aiMgrClient := aimanager.NewClient(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey)

	// Fetch initial AI settings from AIManager. Without them there is no AI
	// to generate with; running routines does not need one.
	if err := loadModuleSettings(cfg, aiMgrClient); err != nil {
		logger.Warnf("Failed to fetch module AI settings from AIManager, AI disabled: %v", err)
		cfg.AI.AIName = ""
	}

	// Create AIActionExecutor with the default AI chat client
	aiExec := aiexecutor.New(aiMgrClient, resolveAI(cfg, aiMgrClient), cfg)

	// The platform API catalogue, and the read-write bridge built from it,
	// that routines run on (docs/specs/01-platform-api-catalogue.md). Loaded
	// before the rules, so a routine is checked against it as it loads.
	apiCatalogue := newAPICatalogue(cfg)
	loadAPICatalogue := func() {
		cat, err := aiMgrClient.GetAPICatalogue()
		if err != nil {
			logger.Warnf("The platform API catalogue cannot be read yet, routines do not run until it can: %v", err)
			return
		}
		docs := make([]apiholder.Document, len(cat.Documents))
		for i, d := range cat.Documents {
			docs[i] = apiholder.Document{Module: d.Module, Document: d.Document}
		}
		if err := apiCatalogue.Load(cat.Fingerprint, docs); err != nil {
			logger.Warnf("API catalogue: %v", err)
		}
		logger.Infof("API catalogue loaded: %d documents, fingerprint %.12s", len(cat.Documents), cat.Fingerprint)
		for _, gap := range apiCatalogue.Gaps() {
			logger.Warnf("API catalogue: %s", gap)
		}
	}
	loadAPICatalogue()
	aiExec.SetCatalogue(apiCatalogue)

	// The execution rules and their active routines. Loaded now, and again
	// on every reconnect to AIManager and after a feed import; a load that
	// fails is tried again every 30 s until one succeeds. The first load that
	// succeeds clears the generation requests an earlier run left standing.
	var requestsCleared atomic.Bool
	loadRules := func() error {
		if err := aiExec.LoadRules(); err != nil {
			return err
		}
		if requestsCleared.CompareAndSwap(false, true) {
			aiExec.ClearStandingRequests(startedAt)
		}
		return nil
	}
	loadedAtStartup := true
	if err := loadRules(); err != nil {
		logger.Errorf("Failed to load execution rules, trying again every %s: %v", reload.DefaultRetry, err)
		loadedAtStartup = false
	}

	// Shared module-settings refresh — used by both the
	// MODULE_AI_SETTING_UPDATED watcher and the FEED_IMPORTED reload
	// path below. See SourceAnalyser's daemon for full rationale.
	refreshModuleSettings := func() {
		if err := loadModuleSettings(cfg, aiMgrClient); err != nil {
			logger.Warnf("Failed to re-fetch module AI settings: %v", err)
			return
		}
		newClient := resolveAI(cfg, aiMgrClient)
		if newClient != nil {
			aiExec.SetChatClient(newClient)
			logger.Info("AI chat client re-resolved successfully via AIManager settings")
		} else {
			logger.Warn("AI re-resolution via AIManager settings resulted in nil client")
		}
	}

	// Start AIManager settings watcher for real-time AI config changes
	aimw := aimwatcher.New(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey, aimwatcher.Handlers{ModuleName: moduleName, OnModuleSettingChange: refreshModuleSettings})
	aimw.Start()
	defer aimw.Close()
	logger.Info("AIManager settings watcher started")

	// One runner for manual and automatic runs alike: it reports each result
	// to AIManager and writes the audit entry through SystemManager.
	smClient := systemmanager.NewClient(cfg.SystemManager.URL, cfg.SystemManager.InternalServiceKey)
	runner := run.New(cfg, aiMgrClient, smClient)
	runner.SetCatalogue(apiCatalogue)

	// Manual runs: a user's Execute arrives as a request from AIManager.
	// Every run — manual or automatic — is a unit a stop lets finish, and
	// records when it has to cut it off (TachyonikLib drain).
	var gate drain.Gate
	// The watchers that start runs, closed first on a stop: from then on
	// nothing new is reacted to.
	var stopWatching []func() error

	manualRuns := manualrun.New(aiMgrClient, aiExec, runner)
	manualRuns.SetGate(&gate)
	manualRuns.SetChatLimit(runlimit.New(cfg.Execution.ChatRunLimitPerHour))

	// A later load is followed by the run requests still waiting: a run
	// needs its rule's routine, so they are picked up once it is loaded.
	// Picking up is safe to repeat — a request is claimed before it runs.
	ruleLoader := reload.New("the execution rules", func() error {
		if err := loadRules(); err != nil {
			return err
		}
		manualRuns.PickUpPending()
		return nil
	})
	ruleLoader.Start()
	stopWatching = append(stopWatching, func() error { ruleLoader.Stop(); return nil })
	if !loadedAtStartup {
		// Also when AIManager's WebSocket stays down while its API is back.
		time.AfterFunc(reload.DefaultRetry, ruleLoader.Request)
	}

	// Start execution rule watcher. FEED_IMPORTED triggers a full
	// LoadRules() rebuild plus module-settings refresh; EXECUTION_REQUESTED
	// is a user's request to run a rule now. Every (re)connect loads the rules
	// again — a connection that was down has missed the changes announced
	// meanwhile, and a startup that could not reach AIManager has none yet —
	// and then picks up the requests made while the connection was down.
	erw, err := executionrulewatcher.New(cfg.AIManager.URL, cfg.AIManager.InternalServiceKey, func(event executionrulewatcher.RuleChangeEvent) {
		logger.Infof("Execution rule %d changed (%s), regenerating...", event.RuleID, event.Type)
		aiExec.HandleRuleChange(event)
	}, func() {
		logger.Info("FEED_IMPORTED: reloading execution rules + module settings")
		refreshModuleSettings()
		ruleLoader.Request()
	})
	if err != nil {
		logger.Errorf("Failed to create execution rule watcher: %v", err)
	} else {
		// A changed catalogue rebuilds the bridge and re-checks the active
		// routines against it (PA-RT-06, -08).
		erw.SetCatalogueUpdatedHandler(func() {
			loadAPICatalogue()
			if err := aiExec.LoadRules(); err != nil {
				logger.Errorf("Failed to reload execution rules after the API catalogue changed: %v", err)
			}
		})
		erw.SetRunRequestHandler(manualRuns.OnRequested)
		// The first connection follows a successful startup load directly
		// and needs no second one.
		var connectedBefore atomic.Bool
		erw.SetConnectHandler(func() {
			if !connectedBefore.Swap(true) && loadedAtStartup {
				manualRuns.PickUpPending()
				return
			}
			logger.Info("Connected to AIManager: loading the execution rules again")
			ruleLoader.Request()
		})
		erw.Start()
		stopWatching = append(stopWatching, erw.Close)
		logger.Info("Execution rule watcher started")
	}

	// Create auto-execute handler and start action watcher
	autoExecHandler := autoexecute.New(aiMgrClient, aiExec, runner, cfg)
	autoExecHandler.SetGate(&gate)
	aw := actionwatcher.New(cfg.ActionManager.URL, cfg.ActionManager.InternalServiceKey, func(action actionwatcher.Action) {
		go autoExecHandler.OnActionCreated(action)
	})
	aw.Start()
	stopWatching = append(stopWatching, aw.Close)
	logger.Info("ActionManager action watcher started (auto-execute)")

	// Start liveness heartbeat to SystemManager.
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	heartbeat.Start(heartbeatCtx, heartbeat.Config{
		ServiceName:        "ActionExecutor",
		IntervalSeconds:    cfg.Heartbeat.IntervalSeconds,
		SystemManagerURL:   cfg.SystemManager.URL,
		InternalServiceKey: cfg.SystemManager.InternalServiceKey,
	}, logger.Errorf)

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	logger.Info("ActionExecutor daemon is running. Press Ctrl+C to stop.")
	<-quit

	logger.Info("Shutting down ActionExecutor daemon...")

	// Stop reacting to messages, let the runs in progress finish — a run and
	// the report of its outcome belong together — then close the rest. A run
	// still going when the wait is up is reported and audited as cut off. A
	// generation in progress is not waited for; its request is cleared at the
	// next start.
	for _, closeWatcher := range stopWatching {
		_ = closeWatcher()
	}
	gate.Stop()
	if running := gate.Wait(shutdownDrain); len(running) > 0 {
		logger.Warnf("Stopping although %s did not finish within %s; recorded as cut off", strings.Join(running, ", "), shutdownDrain)
	}
	stopHeartbeat()
	logger.Info("Daemon stopped")
}

// shutdownDrain bounds how long a stop waits for the runs in progress. A run
// may take up to execution.timeout_seconds (280 s by default) — too long to
// wait out on every stop — so a longer one is cut off and recorded. The
// container is given 75 s (stop_grace_period in compose.yaml).
const shutdownDrain = 60 * time.Second

// runLimitText is a run limit as the startup log shows it (AE-OPS-15): 0,
// which only the environment can set, switches the limit off.
func runLimitText(perHour int) string {
	if perHour <= 0 {
		return "no limit"
	}
	return fmt.Sprintf("%d", perHour)
}
