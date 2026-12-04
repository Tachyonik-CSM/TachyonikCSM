// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pins how a version reported after login is worded and bounded.

package tools

import (
	"strings"
	"testing"

	"tachyonik/tachyonikproxy/internal/gmp"
)

func TestGMPToolVersionPrefersTheProductRelease(t *testing.T) {
	for _, c := range []struct {
		in   gmp.VersionInfo
		want string
	}{
		{gmp.VersionInfo{Protocol: "22.7"}, "GMP 22.7"},
		{gmp.VersionInfo{Protocol: "22.7", Vendor: "OPENVAS SCAN 24.10.2"}, "OPENVAS SCAN 24.10.2"},
		{gmp.VersionInfo{}, ""},
	} {
		if got := gmpToolVersionOf(c.in); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanToolVersion(t *testing.T) {
	if got := cleanToolVersion("  6.6.282\n(update)\x00 "); got != "6.6.282 (update)" {
		t.Errorf("got %q", got)
	}
	long := cleanToolVersion(strings.Repeat("ä", 100))
	if len(long) > maxToolVersionLen || !strings.HasPrefix(long, "ää") {
		t.Errorf("not cut to %d bytes: %d", maxToolVersionLen, len(long))
	}
}
