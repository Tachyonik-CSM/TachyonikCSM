// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package insightvm speaks the REST API (v3) of a Rapid7 InsightVM Security
// Console, so the proxy can ask it what hosts it knows about (HostAssets), what
// vulnerabilities it currently finds on them (Findings, findings.go) and which
// hosts it scans on a schedule (ScanCoverage, coverage.go).
//
// The console is an appliance in the customer's network: it serves its API
// over HTTPS on the console's own port (3780 unless changed), authenticates
// with HTTP Basic, and pages every collection. Built against Rapid7's
// published OpenAPI document for the API (help.rapid7.com/insightvm/en-us/api/
// api-v3.json), not against a console: field names, paging and error shapes
// are the specification's.
//
// Collections are read in either shape the API document gives them
// (collection.go): {resources, page.totalResources} as its prose shows, or
// {content, page.totalElements} as its schemas define.
//
// The document handed on is the console's own format, trimmed. The pages are
// joined into one answer of the shape the document's prose gives GET
// /api/3/assets — {resources, page} — as if every asset had come on a single
// page, whichever shape the console answered in, and nothing is added to it. Trimming only deletes: a full InsightVM asset carries its installed
// software, services, files, users and scan history and can run to tens of
// kilobytes, so a few hundred hosts would exceed what a source may be. Each
// asset keeps what identifies and summarises it — see keptAssetFields — and its
// history only the latest assessment.
//
// The console's certificate is self-signed on most installations, so the
// usual chain verification cannot apply. Its SHA-256 fingerprint is pinned
// instead, the way an SSH host key is: until a user has confirmed it, the
// handshake is aborted before any request — and so before the credential — is
// sent.
package insightvm

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultPort is where a Security Console serves its web interface and API.
const DefaultPort = 3780

// pageSize is how many assets one request asks for. The API allows up to 500;
// a smaller page keeps each untrimmed response within maxPageBytes even for
// assets with long software lists.
const pageSize = 100

// maxPageBytes caps one untrimmed response. A page that exceeds it is refused
// rather than read without limit.
const maxPageBytes = 64 << 20

// Config is what it takes to reach a console.
type Config struct {
	Host string
	Port int
	// Username and Password are the console account. Held for the life of the
	// call and never written anywhere by this package.
	Username string
	Password string
	// CertFingerprint is the console's TLS certificate in the form Fingerprint
	// returns ("SHA256:AB:CD:…"). Empty means none has been confirmed yet, and
	// no request is sent.
	CertFingerprint string
	// Timeout bounds a whole operation: every page of HostAssets together.
	Timeout time.Duration
}

// Client is a connection to one console.
type Client struct {
	cfg  Config
	http *http.Client
	base string
	// MaxDocumentBytes caps the document HostAssets builds; past it the
	// retrieval stops with a DocumentTooLargeError. Zero means no cap.
	MaxDocumentBytes int
}

// UnknownCertificateError is returned when the console's certificate is not
// the confirmed one, and carries what was offered so it can be shown and
// pinned.
type UnknownCertificateError struct {
	Host     string
	Got      string
	Expected string
}

func (e *UnknownCertificateError) Error() string {
	if e.Expected == "" {
		return fmt.Sprintf("the TLS certificate of %s has not been confirmed (%s)", e.Host, e.Got)
	}
	return fmt.Sprintf("the TLS certificate of %s is %s, but %s was confirmed", e.Host, e.Got, e.Expected)
}

// StatusError is an answer other than 200.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the console answered %d", e.Status)
	}
	return fmt.Sprintf("the console answered %d: %s", e.Status, e.Message)
}

// IsAuthFailure reports whether the console refused the credential. An account
// with two-factor authentication is refused the same way, since a time-based
// token cannot be stored with a credential.
func IsAuthFailure(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusUnauthorized
}

// IsForbidden reports whether the console accepted the credential but the
// account may not read assets.
func IsForbidden(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusForbidden
}

// DocumentTooLargeError is an inventory that exceeded Client.MaxDocumentBytes.
type DocumentTooLargeError struct {
	Limit int
}

func (e *DocumentTooLargeError) Error() string {
	return fmt.Sprintf("the host inventory exceeds the limit of %d bytes", e.Limit)
}

// Fingerprint is how a certificate is named for pinning: SHA-256 over its DER
// encoding, in upper-case hex pairs as browsers show it, behind the same
// "SHA256:" prefix an SSH fingerprint carries.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return "SHA256:" + strings.Join(pairs, ":")
}

// New prepares a client. Nothing is sent until a method is called.
func New(cfg Config) *Client {
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	host := cfg.Host

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Chain verification is replaced by the pin below, not dropped: a
		// console's certificate is self-signed unless its operator replaced
		// it, so no chain would verify, and a pin is the stronger check.
		InsecureSkipVerify: true, //nolint:gosec // pinned in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("%s presented no TLS certificate", host)
			}
			got := Fingerprint(cs.PeerCertificates[0])
			if cfg.CertFingerprint == "" || !strings.EqualFold(got, strings.TrimSpace(cfg.CertFingerprint)) {
				return &UnknownCertificateError{Host: host, Got: got, Expected: cfg.CertFingerprint}
			}
			return nil
		},
	}
	transport := &http.Transport{
		// The console is on the proxy's own network; a proxy configured in
		// the environment for internet traffic must not see this request.
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: cfg.Timeout}).DialContext,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   cfg.Timeout,
		ResponseHeaderTimeout: cfg.Timeout,
	}
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Transport: transport,
			// A redirect could carry the Authorization header to another
			// address. The API never redirects, so one is reported, not followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: "https://" + net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
	}
}

// Probe checks that the credential may read the console's assets, and returns
// how many there are. It reads a single asset, so it costs the console next to
// nothing and tests exactly the permission HostAssets needs.
func (c *Client) Probe() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	q := url.Values{}
	q.Set("page", "0")
	q.Set("size", "1")
	body, err := c.get(ctx, "/api/3/assets", q)
	if err != nil {
		return 0, err
	}
	p, err := decodeCollection(body, "/api/3/assets")
	if err != nil {
		return 0, err
	}
	if p.total < 0 {
		return len(p.items), nil
	}
	return p.total, nil
}

// HostAssets is the console's host inventory, cut down and joined.
type HostAssets struct {
	// Document is the JSON document described in the package comment.
	Document []byte
	// Count is how many assets it holds.
	Count int
}

// document is what HostAssets returns: the API's own page shape, holding the
// whole inventory as page 0 of 1. The page-level links are not carried over;
// they point at the console's pages, which no longer match.
type document struct {
	Resources []json.RawMessage `json:"resources"`
	Page      documentPage      `json:"page"`
}

type documentPage struct {
	Number         int `json:"number"`
	Size           int `json:"size"`
	TotalPages     int `json:"totalPages"`
	TotalResources int `json:"totalResources"`
}

// HostAssets returns every asset the account may see.
//
// The pages are read in id order. An inventory that changes while it is being
// read — its total moves, or an asset turns up twice — is an error rather than
// a document, and so is one that ends short of the total the console reported:
// a partial list imported as the whole would look complete.
func (c *Client) HostAssets() (*HostAssets, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()

	resources, total, err := c.allAssets(ctx, c.MaxDocumentBytes)
	if err != nil {
		return nil, err
	}
	pages := 1
	if len(resources) == 0 {
		pages = 0 // as the API reports an empty collection
	}
	doc, err := json.Marshal(document{
		Resources: nonNil(resources),
		Page: documentPage{
			Number:         0,
			Size:           len(resources),
			TotalPages:     pages,
			TotalResources: total,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("could not build the inventory document: %w", err)
	}
	if c.MaxDocumentBytes > 0 && len(doc) > c.MaxDocumentBytes {
		return nil, &DocumentTooLargeError{Limit: c.MaxDocumentBytes}
	}
	return &HostAssets{Document: doc, Count: len(resources)}, nil
}

// allAssets reads every asset in id order, trimmed (trimAsset), and returns
// them with the console's total. An asset returned twice means the inventory
// changed while it was read. limit, when positive, caps the trimmed assets'
// size together (DocumentTooLargeError).
func (c *Client) allAssets(ctx context.Context, limit int) ([]json.RawMessage, int, error) {
	var (
		resources []json.RawMessage
		seen      = map[string]bool{}
		size      = 0
	)
	total, err := c.readAll(ctx, "/api/3/assets", "id,ASC", "assets", func(raw json.RawMessage) error {
		trimmed, id, err := trimAsset(raw)
		if err != nil {
			return fmt.Errorf("asset %d of the list: %w", len(resources)+1, err)
		}
		if id != "" {
			if seen[id] {
				return fmt.Errorf("asset %s was returned twice — the inventory changed while it was read; try again", id)
			}
			seen[id] = true
		}
		size += len(trimmed) + 1
		if limit > 0 && size > limit {
			return &DocumentTooLargeError{Limit: limit}
		}
		resources = append(resources, trimmed)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return resources, total, nil
}

// nonNil keeps an empty inventory a JSON array rather than null.
func nonNil(r []json.RawMessage) []json.RawMessage {
	if r == nil {
		return []json.RawMessage{}
	}
	return r
}

// get sends one authenticated request and returns the body of a 200 answer.
func (c *Client) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.cfg.Username+":"+c.cfg.Password)))
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		var uc *UnknownCertificateError
		if errors.As(err, &uc) {
			return nil, uc
		}
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read the answer: %w", err)
	}
	if len(body) > maxPageBytes {
		return nil, fmt.Errorf("one page of the answer exceeds %d bytes", maxPageBytes)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		return body, nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, &StatusError{Status: resp.StatusCode, Message: "redirected to " + resp.Header.Get("Location") + "; not followed"}
	default:
		return nil, &StatusError{Status: resp.StatusCode, Message: errorMessage(body)}
	}
}

// errorMessage reads the console's reason from an error body, which the API
// shapes as {"status": "...", "message": "..."}.
func errorMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil && e.Message != "" {
		return truncate(e.Message)
	}
	return truncate(strings.TrimSpace(string(body)))
}

func truncate(s string) string {
	const max = 200
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// ProductVersion is the console's release as GET /api/3/administration/info
// reports it (version.semantic, e.g. "6.6.282"). The call may need more rights
// than reading assets — the API document does not say which — so the caller
// treats an error as "no version", never as a failed login.
func (c *Client) ProductVersion() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	var info struct {
		Version *struct {
			Semantic string `json:"semantic"`
		} `json:"version"`
	}
	if err := c.getObject(ctx, "/api/3/administration/info", &info); err != nil {
		return "", err
	}
	if info.Version == nil || strings.TrimSpace(info.Version.Semantic) == "" {
		return "", fmt.Errorf("the console's information states no version")
	}
	return strings.TrimSpace(info.Version.Semantic), nil
}
