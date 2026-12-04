// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The version a tool reports once the proxy is logged in to it
// (docs/plans/tool-version-on-login.md). Detection runs without a login and
// often cannot tell an appliance's version; every login a built-in makes —
// credential test, readiness test, a call — reads it as well, and the result
// carries it to TachyonikCSM.
//
// Reading it is a courtesy, never a condition: it is read after the work is
// done, and a version the tool will not give (an account without the right,
// an old appliance) leaves it empty without failing anything.

package tools

import (
	"strings"
	"unicode"

	"tachyonik/lib/logger"
	"tachyonik/tachyonikproxy/internal/gmp"
	"tachyonik/tachyonikproxy/internal/insightvm"
)

// maxToolVersionLen bounds a reported version; longer is cut.
const maxToolVersionLen = 64

// cleanToolVersion keeps a version to one line of printable characters, at
// most maxToolVersionLen of them.
func cleanToolVersion(v string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(v) {
		if !unicode.IsPrint(r) {
			r = ' '
		}
		if b.Len()+len(string(r)) > maxToolVersionLen {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// gmpToolVersionOf words what get_version reported: the product's release
// where the appliance names it, else the protocol version labelled as such —
// "GMP 22.7" is the release line, not the appliance's release.
func gmpToolVersionOf(v gmp.VersionInfo) string {
	if v.Vendor != "" {
		return cleanToolVersion(v.Vendor)
	}
	if v.Protocol != "" {
		return cleanToolVersion("GMP " + v.Protocol)
	}
	return ""
}

// gmpToolVersion asks an authenticated session for its version; "" when it
// cannot be had.
func gmpToolVersion(c *gmp.Client) string {
	v, err := c.VersionInfo()
	if err != nil {
		logger.Debugf("gmp: no version after login: %v", err)
		return ""
	}
	return gmpToolVersionOf(v)
}

// insightvmToolVersion asks the console for its release; "" when the account
// may not read it or the console does not say.
func insightvmToolVersion(c *insightvm.Client) string {
	v, err := c.ProductVersion()
	if err != nil {
		logger.Debugf("insightvm: no version after login: %v", err)
		return ""
	}
	return cleanToolVersion(v)
}
