// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads the daemon's configuration from, in increasing order of
// precedence, built-in defaults, config.yaml and environment variables.
//
// It covers the sweep interval, the routines' execution budget, the four service endpoints SourceImporter talks
// to (ResourceManager, AssetManager, AIManager, SystemManager) with their
// internal service keys, the SystemManager heartbeat, and logging. The AI
// section holds only what a bootstrap needs: the authoritative AI assignment and
// system prompt are fetched from AIManager at startup and refreshed live.
//
// The services' settings follow AssetManager's layout (SI-OPS-06): sections
// resourcemanager:, assetmanager:, systemmanager:, aimanager:, and variables
// SOURCEIMPORTER_<SERVICE>_URL / _INTERNAL_SERVICE_KEY. The names before
// 2026-12-10 — sections rscmanager: and ai_manager:, the unprefixed
// variables — are read for one release with a warning (SI-OPS-16).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"tachyonik/lib/settings"
)

type Config struct {
	ResourceManager ResourceManagerConfig
	AssetManager    AssetManagerConfig
	SystemManager   SystemManagerConfig
	AIManager       AIManagerConfig
	Importer        ImporterConfig
	AI              AIConfig
	Heartbeat       HeartbeatConfig
	Log             LogConfig
	// Warnings are settings read under a name that is deprecated, logged at
	// startup (SI-OPS-08, SI-OPS-16).
	Warnings []string
}

// HeartbeatConfig controls the liveness signal sent to SystemManager.
type HeartbeatConfig struct {
	IntervalSeconds int
}

type ImporterConfig struct {
	// SweepIntervalSeconds: how often the whole source list is gone
	// through, as a safety net for what no message brings (SI-IMP-21).
	SweepIntervalSeconds int
	// JSExecTimeoutSeconds bounds one call into a routine (SI-SEC-08,
	// SI-OPS-15). 0 switches the budget off, which only the environment can
	// ask for: in the file a 0 cannot be told from an absent key.
	JSExecTimeoutSeconds int
}

type ResourceManagerConfig struct {
	URL                string
	InternalServiceKey string
}

type AssetManagerConfig struct {
	URL                string
	InternalServiceKey string
}

type SystemManagerConfig struct {
	URL                string
	InternalServiceKey string
}

type AIManagerConfig struct {
	URL                string
	InternalServiceKey string
}

type AIConfig struct {
	AIName       string // resolved from AIManager at runtime
	Model        string // resolved from AIManager at runtime
	SystemPrompt string // resolved from AIManager at runtime
}

type LogConfig struct {
	FilePath  string
	ToConsole bool
	ToFile    bool
	Level     string
}

// FileServiceConfig is a service's section in config.yaml.
type FileServiceConfig struct {
	URL                string `yaml:"url"`
	InternalServiceKey string `yaml:"internal_service_key"`
}

// FileConfig represents the structure of config.yaml
type FileConfig struct {
	ResourceManager FileServiceConfig `yaml:"resourcemanager"`
	AssetManager    FileServiceConfig `yaml:"assetmanager"`
	SystemManager   FileServiceConfig `yaml:"systemmanager"`
	AIManager       FileServiceConfig `yaml:"aimanager"`
	// OldResourceManager and OldAIManager are the sections' names before
	// 2026-12-10, read for one release when the new one is absent
	// (SI-OPS-16).
	OldResourceManager *FileServiceConfig `yaml:"rscmanager"`
	OldAIManager       *FileServiceConfig `yaml:"ai_manager"`
	Importer           struct {
		// PollInterval is accepted for one release and ignored (SI-OPS-17).
		PollInterval         int `yaml:"poll_interval"`
		SweepIntervalSeconds int `yaml:"sweep_interval_seconds"`
		JSExecTimeoutSeconds int `yaml:"js_exec_timeout_seconds"`
	} `yaml:"importer"`
	Heartbeat struct {
		IntervalSeconds int `yaml:"interval_seconds"`
	} `yaml:"heartbeat"`
	Log struct {
		FilePath  string `yaml:"file_path"`
		ToConsole bool   `yaml:"to_console"`
		ToFile    bool   `yaml:"to_file"`
		Level     string `yaml:"level"`
	} `yaml:"log"`
}

// Load loads configuration with priority: env vars > config.yaml > defaults
//
// It refuses a configuration it cannot use: a file that exists but cannot
// be read or parsed, or a key it does not know (a misspelt key would leave
// its setting at the default without a word). Running on defaults the
// operator did not mean is worse than not starting. A missing file is fine:
// the defaults and the environment run a local development setup. A
// number, true/false or log-level value it cannot use — from the file or
// the environment — is refused as well, every one of them in one error.
func Load() (*Config, error) {
	// 1. Set built-in defaults
	cfg := &Config{
		ResourceManager: ResourceManagerConfig{
			URL:                "http://localhost:8080",
			InternalServiceKey: "",
		},
		AssetManager: AssetManagerConfig{
			URL:                "http://localhost:8081",
			InternalServiceKey: "",
		},
		SystemManager: SystemManagerConfig{
			URL:                "http://localhost:8083",
			InternalServiceKey: "",
		},
		Importer: ImporterConfig{
			SweepIntervalSeconds: 300,
			JSExecTimeoutSeconds: 30,
		},
		Heartbeat: HeartbeatConfig{
			IntervalSeconds: 10,
		},
		AIManager: AIManagerConfig{
			URL: "http://localhost:8085",
		},
		AI: AIConfig{
			AIName:       "",
			Model:        "",
			SystemPrompt: "",
		},
		Log: LogConfig{
			FilePath:  "./sourceimporter.log",
			ToConsole: true,
			ToFile:    true,
			Level:     "INFO",
		},
	}

	// 2. Parse config.yaml
	var fileCfg *FileConfig
	configPath := getEnv("SOURCEIMPORTER_CONFIG", "./config.yaml")
	fileData, err := os.ReadFile(configPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		log.Printf("No configuration file at %s; using the defaults and the environment", configPath)
	case err != nil:
		return nil, fmt.Errorf("configuration file %s cannot be read: %w", configPath, err)
	default:
		var fc FileConfig
		if err := decodeStrict(fileData, &fc); err != nil {
			return nil, fmt.Errorf("configuration file %s cannot be used: %w", configPath, err)
		}
		fileCfg = &fc
	}

	// 3. Apply config.yaml on top of defaults, then 4. the environment on
	// top (overrides everything). The reader collects every value that
	// cannot be used, from both, and stops the daemon with the whole list.
	r := settings.NewReader(configPath)
	if fileCfg != nil {
		applyFileConfig(cfg, fileCfg, r)
	}
	applyEnvOverrides(cfg, r)
	if err := r.Err(); err != nil {
		return nil, err
	}
	// The warnings name the sweep interval in effect, known only now.
	for n, w := range cfg.Warnings {
		cfg.Warnings[n] = strings.ReplaceAll(w, sweepPlaceholder, strconv.Itoa(cfg.Importer.SweepIntervalSeconds))
	}

	return cfg, nil
}

// applyFileConfig applies non-zero values from the parsed config.yaml onto cfg.
// A 0 reads as an absent key (YAML cannot tell them apart); a negative number
// or an unknown log level is recorded in r.
func applyFileConfig(cfg *Config, fileCfg *FileConfig, r *settings.Reader) {
	applyOldSection(cfg, r, &cfg.ResourceManager.URL, &cfg.ResourceManager.InternalServiceKey, "rscmanager", "resourcemanager", fileCfg.OldResourceManager, fileCfg.ResourceManager)
	applyFileService(&cfg.ResourceManager.URL, &cfg.ResourceManager.InternalServiceKey, fileCfg.ResourceManager)
	applyFileService(&cfg.AssetManager.URL, &cfg.AssetManager.InternalServiceKey, fileCfg.AssetManager)
	applyFileService(&cfg.SystemManager.URL, &cfg.SystemManager.InternalServiceKey, fileCfg.SystemManager)
	applyOldSection(cfg, r, &cfg.AIManager.URL, &cfg.AIManager.InternalServiceKey, "ai_manager", "aimanager", fileCfg.OldAIManager, fileCfg.AIManager)
	applyFileService(&cfg.AIManager.URL, &cfg.AIManager.InternalServiceKey, fileCfg.AIManager)
	r.FileInt("importer.sweep_interval_seconds", fileCfg.Importer.SweepIntervalSeconds, &cfg.Importer.SweepIntervalSeconds, settings.Min(1))
	if fileCfg.Importer.PollInterval != 0 {
		cfg.Warnings = append(cfg.Warnings, r.File()+": importer.poll_interval is ignored: sources are imported when ResourceManager announces them, and the whole list is gone through every importer.sweep_interval_seconds (now "+sweepPlaceholder+" s); remove poll_interval, the next release refuses it")
	}
	r.FileInt("importer.js_exec_timeout_seconds", fileCfg.Importer.JSExecTimeoutSeconds, &cfg.Importer.JSExecTimeoutSeconds, settings.Min(1))
	r.FileInt("heartbeat.interval_seconds", fileCfg.Heartbeat.IntervalSeconds, &cfg.Heartbeat.IntervalSeconds, settings.Min(1))
	if fileCfg.Log.FilePath != "" {
		cfg.Log.FilePath = fileCfg.Log.FilePath
	}
	r.FileLevel("log.level", fileCfg.Log.Level, &cfg.Log.Level)
	cfg.Log.ToConsole = fileCfg.Log.ToConsole
	cfg.Log.ToFile = fileCfg.Log.ToFile
}

// applyFileService takes a section's non-empty values.
func applyFileService(url, key *string, f FileServiceConfig) {
	if f.URL != "" {
		*url = f.URL
	}
	if f.InternalServiceKey != "" {
		*key = f.InternalServiceKey
	}
}

// applyOldSection reads a section under its name before 2026-12-10, for one
// release, when the new section is absent, with a warning either way
// (SI-OPS-16).
func applyOldSection(cfg *Config, r *settings.Reader, url, key *string, oldName, newName string, old *FileServiceConfig, current FileServiceConfig) {
	if old == nil {
		return
	}
	if current != (FileServiceConfig{}) {
		cfg.Warnings = append(cfg.Warnings, r.File()+": the section "+oldName+" is ignored, as "+newName+" is set; remove "+oldName+", the next release refuses it")
		return
	}
	cfg.Warnings = append(cfg.Warnings, r.File()+": the section "+oldName+" is deprecated: rename it to "+newName+"; the next release refuses it")
	applyFileService(url, key, *old)
}

// applyEnvOverrides applies environment variable overrides onto cfg. An empty
// variable counts as unset; a value it cannot use is recorded in r.
func applyEnvOverrides(cfg *Config, r *settings.Reader) {
	// SOURCEIMPORTER_<SERVICE>_URL and SOURCEIMPORTER_<SERVICE>_INTERNAL_SERVICE_KEY
	// (SI-OPS-06); the names before 2026-12-10 are read for one release when
	// the new one is not set, with a warning (SI-OPS-16).
	for _, svc := range []struct {
		url, key       *string
		prefix         string
		oldURL, oldKey string
	}{
		{&cfg.ResourceManager.URL, &cfg.ResourceManager.InternalServiceKey, "SOURCEIMPORTER_RESOURCEMANAGER_", "RESOURCEMANAGER_URL", "RESOURCEMANAGER_INTERNAL_SERVICE_KEY"},
		{&cfg.AssetManager.URL, &cfg.AssetManager.InternalServiceKey, "SOURCEIMPORTER_ASSETMANAGER_", "ASSETMANAGER_URL", "ASSETMANAGER_INTERNAL_SERVICE_KEY"},
		{&cfg.SystemManager.URL, &cfg.SystemManager.InternalServiceKey, "SOURCEIMPORTER_SYSTEMMANAGER_", "SYSTEMMANAGER_URL", "SYSTEMMANAGER_INTERNAL_SERVICE_KEY"},
		{&cfg.AIManager.URL, &cfg.AIManager.InternalServiceKey, "SOURCEIMPORTER_AIMANAGER_", "SOURCEIMPORTER_AI_MANAGER_URL", "AIMANAGER_INTERNAL_SERVICE_KEY"},
	} {
		envService(cfg, svc.url, svc.prefix+"URL", svc.oldURL)
		envService(cfg, svc.key, svc.prefix+"INTERNAL_SERVICE_KEY", svc.oldKey)
	}
	r.Int("SOURCEIMPORTER_SWEEP_INTERVAL_SECONDS", &cfg.Importer.SweepIntervalSeconds, settings.Min(1))
	if os.Getenv("SOURCEIMPORTER_POLL_INTERVAL") != "" {
		cfg.Warnings = append(cfg.Warnings, "SOURCEIMPORTER_POLL_INTERVAL is ignored: sources are imported when ResourceManager announces them, and the whole list is gone through every SOURCEIMPORTER_SWEEP_INTERVAL_SECONDS (now "+sweepPlaceholder+" s); remove the variable, the next release no longer reads it")
	}
	r.Int("SOURCEIMPORTER_JS_EXEC_TIMEOUT_SECONDS", &cfg.Importer.JSExecTimeoutSeconds, settings.Min(1), settings.ZeroMeansOff())
	r.Int("SOURCEIMPORTER_HEARTBEAT_INTERVAL_SECONDS", &cfg.Heartbeat.IntervalSeconds, settings.Min(1))
	if logPath := os.Getenv("SOURCEIMPORTER_LOG_FILE"); logPath != "" {
		cfg.Log.FilePath = logPath
	}
	r.Bool("SOURCEIMPORTER_LOG_TO_CONSOLE", &cfg.Log.ToConsole)
	r.Bool("SOURCEIMPORTER_LOG_TO_FILE", &cfg.Log.ToFile)
	r.Level("SOURCEIMPORTER_LOG_LEVEL", &cfg.Log.Level)
}

// envService takes a service setting from the variable name, or else from its
// old name, warning about the old one (SI-OPS-16). The warning names the
// variable, never its value: a key is a secret (SI-SEC-02).
func envService(cfg *Config, dst *string, name, oldName string) {
	value := os.Getenv(name)
	if old := os.Getenv(oldName); old != "" {
		if value != "" {
			cfg.Warnings = append(cfg.Warnings, oldName+" is ignored, as "+name+" is set; remove it, the next release no longer reads it")
		} else {
			cfg.Warnings = append(cfg.Warnings, oldName+" is deprecated: set "+name+" instead; the next release no longer reads it")
			value = old
		}
	}
	if value != "" {
		*dst = value
	}
}

// sweepPlaceholder stands for the sweep interval in a warning written before
// the interval is final.
const sweepPlaceholder = "{sweep}"

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// decodeStrict parses YAML into out, refusing a key out does not have. An
// empty file is an empty configuration.
func decodeStrict(data []byte, out interface{}) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
