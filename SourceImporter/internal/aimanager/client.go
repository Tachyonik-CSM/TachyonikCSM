// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package aimanager is the client for the AIManager internal API. It supplies
// the import rules and their generated routines, the per-module AI assignment
// and system prompt, the AI provider entries a rule may name to override the
// module default, and the platform API catalogue, whose AssetManager document
// describes the records a routine returns.
package aimanager

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"tachyonik/lib/restclient"
)

// AIEntry represents an AI provider entry returned by AIManager.
// Provider selects the wire protocol (anthropic | openai | google |
// mistral | ollama | manual). The chat-client factory dispatches on
// this — without it, all keyed providers were routed through the
// Anthropic client, which broke Mistral/OpenAI/Google calls.
type AIEntry struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	URL      string `json:"url"`
	APIKey   string `json:"apiKey"`
}

// Client is an HTTP client for the AIManager internal API. The request
// plumbing lives in tachyonik/lib/restclient; what remains here is the wire types
// and one line per endpoint.
type Client struct {
	rc *restclient.Client
}

// NewClient creates a new AIManager client.
func NewClient(baseURL, serviceKey string) *Client {
	return &Client{rc: restclient.New(baseURL, serviceKey, 5*time.Second)}
}

// ModuleAISetting represents the per-module AI configuration from AIManager.
type ModuleAISetting struct {
	ModuleName   string   `json:"moduleName"`
	DefaultAIID  *int64   `json:"defaultAiId"`
	SystemPrompt string   `json:"systemPrompt"`
	AI           *AIEntry `json:"ai,omitempty"`
}

// GetModuleAISetting fetches the AI setting for a given module via the internal API.
func (c *Client) GetModuleAISetting(moduleName string) (*ModuleAISetting, error) {
	var setting ModuleAISetting
	path := "/api/internal/module-ai-settings/" + url.PathEscape(moduleName)
	if err := c.rc.JSON("GET", path, nil, &setting, http.StatusOK); err != nil {
		return nil, err
	}
	return &setting, nil
}

// GetAIByName fetches an AI entry by exact name from AIManager.
func (c *Client) GetAIByName(name string) (*AIEntry, error) {
	return c.getAI(
		"/api/internal/ais/by-name/"+url.PathEscape(name),
		fmt.Sprintf("AI '%s' not found in AIManager", name),
	)
}

// GetAIByID fetches an AI entry by ID from AIManager.
func (c *Client) GetAIByID(id int64) (*AIEntry, error) {
	return c.getAI(
		fmt.Sprintf("/api/internal/ais/%d", id),
		fmt.Sprintf("AI with ID %d not found in AIManager", id),
	)
}

// getAI fetches an AI entry, replacing a 404 with notFoundMsg so each caller's
// "which AI was missing" wording survives the shared request path.
func (c *Client) getAI(path, notFoundMsg string) (*AIEntry, error) {
	var entry AIEntry
	if err := c.rc.JSON("GET", path, nil, &entry, http.StatusOK); err != nil {
		var statusErr *restclient.StatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
			return nil, errors.New(notFoundMsg)
		}
		return nil, err
	}
	return &entry, nil
}

// ImportRule represents an import rule from AIManager
type ImportRule struct {
	ID                  int64   `json:"id"`
	Type                string  `json:"type"`
	Version             string  `json:"version"`
	Description         string  `json:"description"`
	RulePrompt          string  `json:"rulePrompt"`
	ActiveRoutine       *int64  `json:"activeRoutine"`
	AI                  *int64  `json:"ai"`
	GenerateRequestedAt *string `json:"generateRequestedAt"`
	// Whether the routine the pending request generates is to become the
	// active one once it passes its checks.
	GenerateActivate bool `json:"generateActivate"`
	// Temporary marks a rule AIManager created for one "Import this resource
	// with AI" job (docs/plans/resource-import-with-ai.md): its routine is
	// generated and run in that job's test only, never imported with
	// (SI-IMP-23). AIManager leaves such rules out of the rule list.
	Temporary bool `json:"temporary,omitempty"`
}

// ListImportRulesResponse represents the list import rules API response
type ListImportRulesResponse struct {
	ImportRules []ImportRule `json:"importRules"`
	Total       int          `json:"total"`
}

// GetImportRules fetches the effective import rules (one per type, highest version,
// with a passed active routine) from AIManager.
func (c *Client) GetImportRules() ([]ImportRule, error) {
	var rulesResp ListImportRulesResponse
	if err := c.rc.JSON("GET", "/api/internal/import-rules", nil, &rulesResp, http.StatusOK); err != nil {
		return nil, err
	}
	return rulesResp.ImportRules, nil
}

// GetImportRuleByID fetches a single import rule by ID via internal API
func (c *Client) GetImportRuleByID(id int64) (*ImportRule, error) {
	var rule ImportRule
	path := fmt.Sprintf("/api/internal/import-rules/%d", id)
	if err := c.rc.JSON("GET", path, nil, &rule, http.StatusOK); err != nil {
		return nil, err
	}
	return &rule, nil
}

// Routine represents a generated routine stored in AIManager
type Routine struct {
	ID          int64  `json:"id"`
	Code        string `json:"code"`
	Rule        int64  `json:"rule"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	Model       string `json:"model"`
	SHA256      string `json:"sha256"`
	GeneratedAt string `json:"generatedAt"`
	Status      string `json:"status"` // "passed" or "failed"
	Log         string `json:"log"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// CreateRoutineRequest is the payload for creating a routine
type CreateRoutineRequest struct {
	Code        string `json:"code"`
	Rule        int64  `json:"rule"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	Model       string `json:"model"`
	SHA256      string `json:"sha256"`
	GeneratedAt string `json:"generatedAt"`
	Status      string `json:"status"` // "passed" or "failed"
	Log         string `json:"log"`
}

// CreateRoutine stores a generated routine in AIManager.
func (c *Client) CreateRoutine(payload CreateRoutineRequest) (*Routine, error) {
	var routine Routine
	if err := c.rc.JSON("POST", "/api/internal/routines", payload, &routine, http.StatusCreated); err != nil {
		return nil, err
	}
	return &routine, nil
}

// GetRoutine fetches a single routine by ID from AIManager.
func (c *Client) GetRoutine(id int64) (*Routine, error) {
	var routine Routine
	path := fmt.Sprintf("/api/internal/routines/%d", id)
	if err := c.rc.JSON("GET", path, nil, &routine, http.StatusOK); err != nil {
		return nil, err
	}
	return &routine, nil
}

// ClearGenerateRequest clears the generate_requested_at flag on an import rule
// via the internal PATCH endpoint.
// ClearGenerateRequest clears the pending flag and records WHY the
// generation failed — an empty reason meaning it succeeded.
//
// The reason used to go only to this daemon's log, where the person who
// pressed the button never saw it: a failed generation and a successful
// one looked identical in the UI.
//
// activateRoutineID, when not 0, is made the rule's active routine in the
// same request: the generated routine, when the request asked for that and
// it passed.
func (c *Client) ClearGenerateRequest(ruleID int64, reason string, activateRoutineID int64) error {
	payload := map[string]any{"clearGenerateRequest": true, "generateError": reason}
	if activateRoutineID != 0 {
		payload["activeRoutine"] = activateRoutineID
	}
	path := fmt.Sprintf("/api/internal/import-rules/%d", ruleID)
	return c.rc.JSON("PATCH", path, payload, nil, http.StatusOK)
}

// APIDocument is one module's document in the platform API catalogue.
type APIDocument struct {
	Module   string `json:"module"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Document string `json:"document"`
}

// APICatalogue is the platform API catalogue as AIManager serves it.
type APICatalogue struct {
	Documents   []APIDocument `json:"documents"`
	Fingerprint string        `json:"fingerprint"`
}

// GetAPICatalogue reads the platform API catalogue: every registered
// manager's API document (docs/specs/01-platform-api-catalogue.md, §4).
// SourceImporter reads AssetManager's from it, for the records a routine
// returns (TachyonikLib outputschema).
func (c *Client) GetAPICatalogue() (*APICatalogue, error) {
	var out APICatalogue
	if err := c.rc.JSON("GET", "/api/internal/api-catalogue", nil, &out, http.StatusOK); err != nil {
		return nil, err
	}
	return &out, nil
}
