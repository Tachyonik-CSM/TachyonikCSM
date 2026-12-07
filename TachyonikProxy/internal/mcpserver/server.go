// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mcpserver implements the MCP (Model Context Protocol) server that
// ToolManager talks to: JSON-RPC over HTTP, with an SSE transport for clients
// that want a stream.
//
// It is the proxy's whole public surface — every tool listing, tool call and
// scan reaches the machine through here, and nothing else is exposed.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"tachyonik/lib/logger"
	"tachyonik/tachyonikproxy/internal/config"
	"tachyonik/tachyonikproxy/internal/netscan"
	"tachyonik/tachyonikproxy/internal/platforminfo"
	"tachyonik/tachyonikproxy/internal/tools"
	"tachyonik/tachyonikproxy/internal/toolscan"
	"tachyonik/tachyonikproxy/internal/webcert"
)

// JSON-RPC 2.0 types
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC 2.0 error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeServerError    = -32000
)

// okResp builds a successful JSON-RPC response.
func okResp(id json.RawMessage, result interface{}) *Response {
	return &Response{JSONRPC: "2.0", ID: id, Result: result}
}

// errResp builds a JSON-RPC error response.
func errResp(id json.RawMessage, code int, msg string) *Response {
	return &Response{JSONRPC: "2.0", ID: id, Error: &RPCError{Code: code, Message: msg}}
}

// MCP types
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Capabilities struct {
	Tools *ToolsCapability `json:"tools,omitempty"`
}

type ToolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type InitializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    Capabilities `json:"capabilities"`
	ServerInfo      ServerInfo   `json:"serverInfo"`
	// Tachyonik carries what TachyonikCSM wants to know beyond MCP: where and
	// how this proxy is installed. Other MCP clients ignore the field.
	Tachyonik *TachyonikInfo `json:"tachyonik,omitempty"`
}

// TachyonikInfo is the Tachyonik-specific part of the initialize reply.
type TachyonikInfo struct {
	// Platform is the operating system, architecture and installation
	// method (platforminfo). ToolManager forwards it to ResourceManager, and
	// the WebUI's Upgrade dialog gives the update path that fits.
	Platform *platforminfo.Platform `json:"platform,omitempty"`
}

type ToolsListResult struct {
	Tools []tools.MCPTool `json:"tools"`
}

type ToolCallParams struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments"`
	// Credential is the credential linked to the tool installation, sent by
	// ToolManager beside the arguments and never inside them. It reaches only
	// built-in tools, and is never logged or stored.
	Credential *CallCredential `json:"credential,omitempty"`
	// HostKey is the key confirmed for the installation: an SSH host key or a
	// TLS certificate fingerprint, depending on the built-in.
	HostKey string `json:"hostKey,omitempty"`
}

// CallCredential is a credential as it travels in a call. The channel it
// travels over is the mutually authenticated TLS WebSocket to ToolManager; it
// never steps down to anything less.
type CallCredential struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

// secrets lifts what the call carries into the form the tools package takes.
func (p ToolCallParams) secrets() tools.Secrets {
	s := tools.Secrets{HostKey: p.HostKey}
	if p.Credential != nil {
		s.Login = p.Credential.Login
		s.Password = p.Credential.Password
	}
	return s
}

type ToolCallResult struct {
	Content []interface{} `json:"content"`
	IsError bool          `json:"isError,omitempty"`
	// ToolVersion is the version the tool reported after a built-in logged in
	// to it (docs/plans/tool-version-on-login.md); omitted otherwise.
	ToolVersion string `json:"toolVersion,omitempty"`
}

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Blob     string `json:"blob"`
}

type ResourceContentBlock struct {
	Type     string          `json:"type"`
	Resource ResourceContent `json:"resource"`
}

type ConfigGetResult struct {
	Tools             []config.ToolConfig      `json:"tools"`
	MCPServers        []config.MCPServerConfig `json:"mcpServers"`
	AllowRemoteConfig bool                     `json:"allowRemoteConfig"`
	// NetScanPorts is what the local-network sweep currently probes, so a
	// reader can see what the proxy is actually doing rather than what was
	// last pushed to it.
	NetScanPorts []int `json:"netScanPorts,omitempty"`
	// NetScanDefaultNetwork is the network this proxy derived from where it is
	// installed. TachyonikCSM has no way to know it otherwise — the proxy owns
	// the fact — and shows it as the default network that may be disabled but
	// not removed. Empty when netscan is off or the network could not be
	// resolved.
	NetScanDefaultNetwork string `json:"netScanDefaultNetwork,omitempty"`
	// NetScanNetworks is every range the sweep currently covers, which is the
	// default (unless disabled) plus any added ones.
	NetScanNetworks []string `json:"netScanNetworks,omitempty"`
}

type ConfigUpdateParams struct {
	Tools      []config.ToolConfig      `json:"tools,omitempty"`
	MCPServers []config.MCPServerConfig `json:"mcpServers,omitempty"`
	// NetScanPorts replaces the ports the local-network sweep probes.
	//
	// Absent — which is what every push carries unless TachyonikCSM has a port
	// list configured for this proxy — leaves the local setting alone. That
	// matters because config/update arrives every few minutes: a field that
	// meant "clear it" when missing would blank the local config repeatedly.
	NetScanPorts []int `json:"netScanPorts,omitempty"`
	// NetScanExtraNetworks replaces the networks swept ALONGSIDE the proxy's
	// own. The proxy's own network is never sent: it belongs to the proxy, and
	// a copy held by the platform would go stale the moment the proxy moved.
	//
	// nil (the key absent) leaves the selection alone; an empty array clears
	// the added networks, which is a thing an operator can legitimately ask
	// for. The two are distinguishable here precisely because they mean
	// different things.
	NetScanExtraNetworks []string `json:"netScanExtraNetworks"`
	// NetScanDefaultEnabled says whether to sweep the proxy's own network.
	// Absent leaves it as it is.
	NetScanDefaultEnabled *bool `json:"netScanDefaultEnabled,omitempty"`
}

// ConfigUpdateResult answers config/update. RejectedTools names the pushed
// tools that were refused and left out; everything else was applied.
type ConfigUpdateResult struct {
	Status        string         `json:"status"`
	RejectedTools []RejectedTool `json:"rejectedTools,omitempty"`
}

type ToolsScanResult struct {
	Tools []toolscan.ToolResult `json:"tools"`
	// Incomplete says the scan could not look everywhere it normally would, so
	// a tool missing from Tools may merely be unseen. The platform then adds
	// what was found and removes nothing.
	Incomplete       bool   `json:"incomplete,omitempty"`
	IncompleteReason string `json:"incompleteReason,omitempty"`
}

// Server implements the MCP JSON-RPC server logic.
type Server struct {
	config      *config.Config
	registry    *tools.Registry
	version     string
	netScan     toolscan.NetScanProvider
	initialized atomic.Bool
	mu          sync.RWMutex
	// platform is where and how this proxy is installed (SetPlatform); nil
	// until set, and then not reported.
	platform *platforminfo.Platform
}

// NewServer creates a new MCP server. version is the proxy's binary
// version, threaded through from cmd/server's main.version (set via
// -ldflags at build time). It is reported on the wire in
// initialize.serverInfo.version so ToolManager — and therefore the
// ResourceManager `proxies.version` column — sees what's actually
// running, not a hard-coded placeholder.
// NewServer builds the MCP server. netScan supplies the local-network sweep to
// tool-detection routines and may be nil (sweep disabled or unavailable), in
// which case the netscan JS API reports itself not ready.
//
// A typed nil would defeat the nil check inside the scanner, so an untyped nil
// interface is preserved rather than stored as a non-nil interface holding a
// nil pointer.
func NewServer(cfg *config.Config, registry *tools.Registry, version string, netScan toolscan.NetScanProvider) *Server {
	if version == "" {
		version = "dev"
	}
	return &Server{
		config:   cfg,
		registry: registry,
		version:  version,
		netScan:  netScan,
	}
}

// HandleRequest processes a single JSON-RPC request and returns a response.
func (s *Server) HandleRequest(raw []byte) *Response {
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return errResp(nil, codeParseError, "Parse error")
	}

	if req.JSONRPC != "2.0" {
		return errResp(req.ID, codeInvalidRequest, "Invalid Request: jsonrpc must be 2.0")
	}

	logger.Debugf("MCP request: method=%s", req.Method)

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "notifications/initialized":
		return nil // notification, no response
	case "tools/list":
		return s.handleToolsList(req)
	case "tools/call":
		return s.handleToolsCall(req)
	case "tools/scan":
		return s.handleToolsScan(req)
	case "credential/test":
		return s.handleCredentialTest(req)
	case "web/certificate":
		return s.handleWebCertificate(req)
	case "config/get":
		return s.handleConfigGet(req)
	case "config/update":
		return s.handleConfigUpdate(req)
	case "activity/get":
		return s.handleActivityGet(req)
	case "netscan/run":
		return s.handleNetScanRun(req)
	case "netscan/get":
		return s.handleNetScanGet(req)
	case "ping":
		return okResp(req.ID, map[string]string{})
	default:
		return errResp(req.ID, codeMethodNotFound, fmt.Sprintf("Method not found: %s", req.Method))
	}
}

func (s *Server) handleInitialize(req Request) *Response {
	s.initialized.Store(true)
	return okResp(req.ID, InitializeResult{
		ProtocolVersion: "2024-11-05",
		Capabilities: Capabilities{
			Tools: &ToolsCapability{ListChanged: false},
		},
		ServerInfo: ServerInfo{
			Name:    s.config.Proxy.Name,
			Version: s.version,
		},
		Tachyonik: s.tachyonikInfo(),
	})
}

// SetPlatform records where and how this proxy is installed, reported in
// every initialize reply. Detected once at startup: it does not change while
// the process runs.
func (s *Server) SetPlatform(p platforminfo.Platform) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.platform = &p
}

func (s *Server) tachyonikInfo() *TachyonikInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.platform == nil {
		return nil
	}
	p := *s.platform
	return &TachyonikInfo{Platform: &p}
}

func (s *Server) handleToolsList(req Request) *Response {
	toolList := s.registry.ListTools()
	return okResp(req.ID, ToolsListResult{Tools: toolList})
}

func (s *Server) handleToolsCall(req Request) *Response {
	var params ToolCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, codeInvalidParams, "Invalid params")
	}

	result, err := s.registry.CallTool(params.Name, params.Arguments, params.secrets())
	if err != nil {
		return okResp(req.ID, ToolCallResult{
			Content: []interface{}{ContentBlock{Type: "text", Text: err.Error()}},
			IsError: true,
		})
	}

	content := []interface{}{ContentBlock{Type: "text", Text: result.Content}}

	// Append resource content blocks for output files
	for _, f := range result.OutputFiles {
		content = append(content, ResourceContentBlock{
			Type: "resource",
			Resource: ResourceContent{
				URI:      "file://" + f.Filename,
				MimeType: f.MimeType,
				Blob:     f.Data,
			},
		})
	}

	return okResp(req.ID, ToolCallResult{
		Content:     content,
		IsError:     result.IsError,
		ToolVersion: result.ToolVersion,
	})
}

// CredentialTestParams asks whether a credential opens a session on a tool.
// Protocol names the built-in family: "gmp" (OPENVAS SCAN) or "insightvm"
// (Rapid7 InsightVM Security Console).
type CredentialTestParams struct {
	Protocol   string                 `json:"protocol"`
	Arguments  map[string]interface{} `json:"arguments"`
	Credential *CallCredential        `json:"credential,omitempty"`
	HostKey    string                 `json:"hostKey,omitempty"`
}

// handleCredentialTest answers credential/test. Always a result rather than an
// error response: "the appliance refused it" is a successful test with a
// negative answer, and the caller needs the structure to say what to do next.
func (s *Server) handleCredentialTest(req Request) *Response {
	var params CredentialTestParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, codeInvalidParams, "Invalid params")
	}
	secrets := ToolCallParams{Credential: params.Credential, HostKey: params.HostKey}.secrets()

	switch params.Protocol {
	case "gmp":
		return okResp(req.ID, tools.TestGMPCredential(params.Arguments, secrets))
	case "insightvm":
		return okResp(req.ID, tools.TestInsightVMCredential(params.Arguments, secrets))
	default:
		return okResp(req.ID, tools.CredentialTestResult{
			Message: fmt.Sprintf("credential testing is not available for protocol %q", params.Protocol),
		})
	}
}

// WebCertificateParams is what web/certificate takes: the https address of a
// tool's web interface.
type WebCertificateParams struct {
	URL string `json:"url"`
}

// handleWebCertificate answers web/certificate with the TLS certificate the
// address presents, so the user can confirm it and compare it with what their
// browser shows. Only a handshake: no request, no credential. Always a result;
// an unreachable address is a result that says so.
func (s *Server) handleWebCertificate(req Request) *Response {
	var params WebCertificateParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, codeInvalidParams, "Invalid params")
	}
	return okResp(req.ID, webcert.Read(context.Background(), params.URL))
}

type ToolsScanParams struct {
	Routines []toolscan.RoutineInput `json:"routines"`
}

func (s *Server) handleToolsScan(req Request) *Response {
	var params ToolsScanParams
	if req.Params != nil {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(req.ID, codeInvalidParams, "Invalid params")
		}
	}

	scanner := toolscan.NewWithNetScan(s.netScan)
	scanner.SetVersion(s.version)
	results := scanner.Scan(params.Routines)

	detectedCount := 0
	for _, r := range results {
		if r.Detected {
			detectedCount++
		}
	}

	result := ToolsScanResult{Tools: results}
	if p, ok := s.netScan.(netScanPending); ok && p.Pending() {
		result.Incomplete = true
		result.IncompleteReason = "the network sweep has not completed its first pass since the proxy started"
	}

	if result.Incomplete {
		logger.Infof("Tool scan completed: %d results (%d detected) from %d routines — incomplete: %s",
			len(results), detectedCount, len(params.Routines), result.IncompleteReason)
	} else {
		logger.Infof("Tool scan completed: %d results (%d detected) from %d routines", len(results), detectedCount, len(params.Routines))
	}
	return okResp(req.ID, result)
}

func (s *Server) handleConfigGet(req Request) *Response {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return okResp(req.ID, ConfigGetResult{
		Tools:             s.config.Tools,
		MCPServers:        s.config.MCPServers,
		AllowRemoteConfig: s.config.AllowRemoteConfig,
		NetScanPorts:      s.config.NetScan.Ports,
		// Read from the scanner, not re-derived from the config: what an
		// operator is shown has to be the network the sweep actually uses.
		// There is more than one "primary IPv4" in this codebase and they can
		// disagree on a multi-homed host.
		NetScanDefaultNetwork: s.netScanDefaultNetwork(),
		NetScanNetworks:       s.netScanNetworks(),
	})
}

// RejectedTool is a pushed tool the proxy refused, and why.
type RejectedTool struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// screenPushedTools enforces a minimum security floor on tools delivered via a
// remote config/update, so a push cannot weaken local execution policy.
//
// Each tool is judged on its own. A push carries every tool of every rule the
// platform has for this proxy, so refusing it whole for one faulty rule took
// all the others down with it — and the symptom, "tool not found" on tools
// that were fine, pointed nowhere near the cause. A refused tool is left out
// and named in the answer; the rest are applied.
func screenPushedTools(tools []config.ToolConfig) (accepted []config.ToolConfig, rejected []RejectedTool) {
	accepted = make([]config.ToolConfig, 0, len(tools))
	for _, t := range tools {
		if reason := pushedToolProblem(t); reason != "" {
			name := t.Name
			if strings.TrimSpace(name) == "" {
				name = "(unnamed)"
			}
			rejected = append(rejected, RejectedTool{Name: name, Reason: reason})
			continue
		}
		accepted = append(accepted, t)
	}
	return accepted, rejected
}

// pushedToolProblem says what disqualifies a pushed tool, or "" when nothing.
func pushedToolProblem(t config.ToolConfig) string {
	if strings.TrimSpace(t.Name) == "" {
		return "the tool has an empty name"
	}
	if strings.TrimSpace(t.Command) == "" {
		return "the tool has an empty command"
	}
	if strings.TrimSpace(t.AllowedChars) == "" {
		return "allowed_chars is not set (a remote push may not disable argument validation)"
	}
	// Compiled the way the executor compiles it, so a pattern that would fail
	// every call is refused here, where it is reported, instead.
	if _, err := regexp.Compile("^[" + t.AllowedChars + "]*$"); err != nil {
		return fmt.Sprintf("allowed_chars is not a valid character class: %v", err)
	}
	return ""
}

// validatePushedNetScanPorts checks a remotely pushed port list.
//
// Only what the proxy itself must guarantee: that every entry is a port. How
// MANY ports are reasonable is TachyonikCSM's policy (proxy.max_netscan_ports
// there), deliberately not duplicated here — a second, invisible limit on this
// side would reject a list an admin had just been told was acceptable.
func validatePushedNetScanPorts(ports []int) error {
	seen := make(map[int]struct{}, len(ports))
	for _, p := range ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("rejected config update: %d is not a port (1-65535)", p)
		}
		if _, dup := seen[p]; dup {
			return fmt.Errorf("rejected config update: port %d is listed twice", p)
		}
		seen[p] = struct{}{}
	}
	return nil
}

// netScanPortSetter is the part of the netscan scanner this file needs.
// Asserted rather than required, so a build with no sweep — where netScan is a
// nil interface — simply has nothing to reconfigure.
type netScanPortSetter interface {
	SetPorts([]int)
}

// netScanActivity is the same arrangement for what the sweep is doing now.
type netScanActivity interface {
	Activity() netscan.Activity
}

// ActivityResult answers activity/get: what the proxy is doing on its own, for
// the platform to show (docs/plans/proxy-activity.md). Tool calls and tool
// scans are the platform's own requests, so it knows them already; the
// network sweep runs on the proxy's own schedule.
type ActivityResult struct {
	NetworkSweep netscan.Activity `json:"networkSweep"`
}

func (s *Server) handleActivityGet(req Request) *Response {
	var res ActivityResult
	if a, ok := s.netScan.(netScanActivity); ok {
		res.NetworkSweep = a.Activity()
	}
	return okResp(req.ID, res)
}

// netScanRunner is the same arrangement for a sweep started from the
// platform, and netScanReporter for the last sweep's result
// (docs/plans/proxy-scan-results-and-orphaned-tools.md).
type netScanRunner interface {
	RunNow() bool
}

type netScanReporter interface {
	Report() netscan.Report
}

// NetScanRunResult answers netscan/run.
type NetScanRunResult struct {
	Status string `json:"status"` // "started" or "alreadyRunning"
}

// errNetScanDisabled is what netscan/run and netscan/get answer on a proxy
// without a network sweep.
const errNetScanDisabled = "network sweep is disabled"

// netScanEnabled reports whether there is a sweep to run or ask: a nil
// interface, or one holding a nil *netscan.Scanner, is none.
func (s *Server) netScanEnabled() bool {
	if s.netScan == nil {
		return false
	}
	if sc, ok := s.netScan.(*netscan.Scanner); ok && sc == nil {
		return false
	}
	return true
}

// handleNetScanRun starts a sweep now, unless one runs.
func (s *Server) handleNetScanRun(req Request) *Response {
	r, ok := s.netScan.(netScanRunner)
	if !ok || !s.netScanEnabled() {
		return errResp(req.ID, codeServerError, errNetScanDisabled)
	}
	if r.RunNow() {
		logger.Infof("netscan: sweep started on request of the platform")
		return okResp(req.ID, NetScanRunResult{Status: "started"})
	}
	return okResp(req.ID, NetScanRunResult{Status: "alreadyRunning"})
}

// handleNetScanGet answers the last completed sweep, without page bodies.
func (s *Server) handleNetScanGet(req Request) *Response {
	r, ok := s.netScan.(netScanReporter)
	if !ok || !s.netScanEnabled() {
		return errResp(req.ID, codeServerError, errNetScanDisabled)
	}
	return okResp(req.ID, r.Report())
}

// netScanPending is the same arrangement for whether the sweep has completed a
// first pass, which a tools/scan result has to report.
type netScanPending interface {
	Pending() bool
}

// netScanNetworkSetter is the same arrangement for the swept networks. Kept
// separate from the provider interface so that interface stays the single
// Snapshot() method the JS bridge relies on, nil-receiver behaviour included.
type netScanNetworkSetter interface {
	SetNetworkSelection(defaultEnabled bool, extraCIDRs []string) error
	Network() string
	Networks() []string
}

// netScanDefaultNetwork reports the proxy's own network, or "" when there is
// no sweep to ask.
func (s *Server) netScanDefaultNetwork() string {
	if r, ok := s.netScan.(netScanNetworkSetter); ok {
		return r.Network()
	}
	return ""
}

// netScanNetworks reports every range currently swept.
func (s *Server) netScanNetworks() []string {
	if r, ok := s.netScan.(netScanNetworkSetter); ok {
		return r.Networks()
	}
	return nil
}

// applyNetworkSelection validates and applies a pushed network selection to
// the running sweep.
//
// Applied BEFORE the config is written, so a selection the scanner refuses
// leaves both the sweep and the stored config exactly as they were — the
// alternative is a config.yaml naming ranges the sweep never accepted.
//
// Fields the push leaves out keep their current values, which is why the
// current ones are read back here rather than assumed.
func (s *Server) applyNetworkSelection(params ConfigUpdateParams) error {
	setter, ok := s.netScan.(netScanNetworkSetter)
	if !ok {
		// No sweep to retarget. The values are still stored and persisted, so
		// a restart with netscan enabled picks them up.
		return nil
	}

	s.mu.RLock()
	defaultEnabled := s.config.NetScan.NetworkEnabled == nil || *s.config.NetScan.NetworkEnabled
	extras := s.config.NetScan.ExtraNetworks
	s.mu.RUnlock()

	if params.NetScanDefaultEnabled != nil {
		defaultEnabled = *params.NetScanDefaultEnabled
	}
	if params.NetScanExtraNetworks != nil {
		extras = params.NetScanExtraNetworks
	}
	return setter.SetNetworkSelection(defaultEnabled, extras)
}

// enabledWord renders a tri-state flag for the log line: what a push said
// about the proxy's own network, including having said nothing.
func enabledWord(v *bool) string {
	switch {
	case v == nil:
		return "unchanged"
	case *v:
		return "enabled"
	default:
		return "disabled"
	}
}

func (s *Server) handleConfigUpdate(req Request) *Response {
	if !s.config.AllowRemoteConfig {
		return errResp(req.ID, codeInvalidRequest, "Remote configuration updates are disabled")
	}

	var params ConfigUpdateParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, codeInvalidParams, "Invalid params")
	}

	// Validation floor for remotely-pushed tools. A remote push must not be
	// able to register a tool that disables argument validation (empty
	// allowed_chars) or runs an empty/blank command — combined with flag
	// handling that would widen this into arbitrary execution. Tools that fall
	// below it are dropped one by one; see screenPushedTools.
	var rejected []RejectedTool
	if params.Tools != nil {
		params.Tools, rejected = screenPushedTools(params.Tools)
		for _, r := range rejected {
			logger.Warnf("Remote config: refused tool %q: %s", r.Name, r.Reason)
		}
	}
	if len(params.NetScanPorts) > 0 {
		if err := validatePushedNetScanPorts(params.NetScanPorts); err != nil {
			return errResp(req.ID, codeInvalidParams, err.Error())
		}
	}
	// The networks a push may add are validated by the scanner itself, against
	// the same private-range and size rules a locally configured one faces.
	// The platform validates too, but this is the floor that does not depend
	// on the platform being well behaved: whatever arrives, this proxy probes
	// only RFC1918 space, and only in units of at most a /24.
	networksChanged := params.NetScanExtraNetworks != nil || params.NetScanDefaultEnabled != nil
	if networksChanged {
		if err := s.applyNetworkSelection(params); err != nil {
			return errResp(req.ID, codeInvalidParams, err.Error())
		}
	}

	s.mu.Lock()
	if params.Tools != nil {
		s.config.Tools = params.Tools
		s.registry.UpdateTools(params.Tools)
	}
	if params.MCPServers != nil {
		s.config.MCPServers = params.MCPServers
	}
	if len(params.NetScanPorts) > 0 {
		s.config.NetScan.Ports = append([]int(nil), params.NetScanPorts...)
	}
	if params.NetScanExtraNetworks != nil {
		s.config.NetScan.ExtraNetworks = append([]string(nil), params.NetScanExtraNetworks...)
	}
	if params.NetScanDefaultEnabled != nil {
		enabled := *params.NetScanDefaultEnabled
		s.config.NetScan.NetworkEnabled = &enabled
	}
	s.mu.Unlock()

	// Apply to the running sweep. Unlike a pushed mcpServers list, which waits
	// for a restart, this takes effect on the next sweep — a proxy in someone
	// else's network should not need restarting to change what it probes.
	if len(params.NetScanPorts) > 0 {
		if setter, ok := s.netScan.(netScanPortSetter); ok {
			setter.SetPorts(params.NetScanPorts)
			logger.Infof("netscan ports set remotely to %v", params.NetScanPorts)
		} else {
			// Stored and persisted, so a restart picks it up; there is just no
			// running sweep to retarget.
			logger.Infof("netscan ports stored as %v; no sweep is running to apply them to", params.NetScanPorts)
		}
	}

	if networksChanged {
		logger.Infof("netscan networks set remotely: own network %s, added %v",
			enabledWord(params.NetScanDefaultEnabled), params.NetScanExtraNetworks)
	}

	// Persist config — to the same resolved path the config was loaded
	// from, never a CWD-relative fallback (a remote config push must not
	// scatter config.yaml copies into the daemon's working directory).
	configPath := config.GetConfigPath()
	if err := config.SaveConfig(s.config, configPath); err != nil {
		logger.Errorf("Failed to save config: %v", err)
	}

	logger.Infof("Configuration updated remotely")
	return okResp(req.ID, ConfigUpdateResult{Status: "updated", RejectedTools: rejected})
}
