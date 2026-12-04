// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the vulnerability findings and the scan coverage against a fake
// console that answers in the shape of the API document's schemas
// ({"content", "page": {"totalElements"}}) — the asset tests in
// insightvm_test.go use the shape of its prose ({"resources", "totalResources"}),
// so both are covered. As there, the values follow the document, not a console.

package insightvm

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// schemaConsole serves fixed collections and objects by path, paging the
// collections in the schemas' shape.
type schemaConsole struct {
	mu          sync.Mutex
	collections map[string][]interface{} // paged
	unpaged     map[string][]interface{} // {"content": […]} without a page
	objects     map[string]interface{}
	hits        map[string]int
}

func newSchemaConsole() *schemaConsole {
	return &schemaConsole{collections: map[string][]interface{}{}, unpaged: map[string][]interface{}{}, objects: map[string]interface{}{}, hits: map[string]int{}}
}

func (f *schemaConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.Path]++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json;charset=UTF-8")
	if items, ok := f.collections[r.URL.Path]; ok {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		start, end := page*size, page*size+size
		if start > len(items) {
			start = len(items)
		}
		if end > len(items) {
			end = len(items)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"content": items[start:end],
			"page":    map[string]int{"number": page, "size": size, "totalPages": (len(items) + size - 1) / size, "totalElements": len(items)},
			"links":   []interface{}{},
		})
		return
	}
	if items, ok := f.unpaged[r.URL.Path]; ok {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"content": items, "links": []interface{}{}})
		return
	}
	if obj, ok := f.objects[r.URL.Path]; ok {
		_ = json.NewEncoder(w).Encode(obj)
		return
	}
	http.NotFound(w, r)
}

func asset(id int, ip string, total int) map[string]interface{} {
	return map[string]interface{}{
		"id": id, "ip": ip, "hostName": "h" + strconv.Itoa(id),
		"vulnerabilities": map[string]int{"total": total},
		"software":        []interface{}{map[string]string{"product": "big"}},
		"links":           []interface{}{map[string]string{"href": "x"}},
	}
}

func TestFindingsAreJoinedTrimmedAndExceptionsLeftOut(t *testing.T) {
	f := newSchemaConsole()
	f.collections["/api/3/assets"] = []interface{}{asset(1, "10.0.0.1", 2), asset(2, "10.0.0.2", 0), asset(3, "10.0.0.3", 1)}
	f.collections["/api/3/assets/1/vulnerabilities"] = []interface{}{
		map[string]interface{}{"id": "ssl-sweet32", "status": "vulnerable", "since": "2026-11-01T00:00:00Z", "instances": 1,
			"results": []interface{}{
				map[string]interface{}{"port": 443, "protocol": "tcp", "status": "vulnerable-version", "proof": "<p>long</p>", "exceptions": []int{1}},
				map[string]interface{}{"port": 8443, "protocol": "tcp", "status": "vulnerable-with-exception-applied"},
			},
			"links": []interface{}{}},
		map[string]interface{}{"id": "excepted", "status": "invulnerable", "results": []interface{}{}},
	}
	f.collections["/api/3/assets/3/vulnerabilities"] = []interface{}{
		map[string]interface{}{"id": "ssl-sweet32", "status": "vulnerable", "results": []interface{}{
			map[string]interface{}{"port": 443, "protocol": "tcp", "status": "vulnerable-potential"}}},
	}
	f.objects["/api/3/vulnerabilities/ssl-sweet32"] = map[string]interface{}{
		"id": "ssl-sweet32", "title": "Sweet32", "severity": "Severe", "severityScore": 5,
		"cvss":        map[string]interface{}{"v3": map[string]interface{}{"score": 7.5, "vector": "V"}, "links": []interface{}{}},
		"cves":        []string{"CVE-2016-2183"},
		"description": map[string]string{"html": "<p>…</p>", "text": "…"},
		"pci":         map[string]string{"status": "Fail"},
		"links":       []interface{}{},
	}
	c, _ := start(t, f, "right")

	got, err := c.Findings()
	if err != nil {
		t.Fatal(err)
	}
	if got.Assets != 2 || got.Findings != 2 || got.Vulnerabilities != 1 {
		t.Errorf("assets %d findings %d vulnerabilities %d, want 2 2 1", got.Assets, got.Findings, got.Vulnerabilities)
	}
	if f.hits["/api/3/assets/2/vulnerabilities"] != 0 {
		t.Error("an asset without vulnerabilities was asked for its findings")
	}
	if f.hits["/api/3/vulnerabilities/ssl-sweet32"] != 1 {
		t.Errorf("the definition was read %d times, want once", f.hits["/api/3/vulnerabilities/ssl-sweet32"])
	}
	doc := string(got.Document)
	for _, gone := range []string{"proof", "exceptions", "excepted", "8443", "description", "pci", "links", "software"} {
		if strings.Contains(doc, gone) {
			t.Errorf("%q should have been left out: %s", gone, doc)
		}
	}
	var parsed struct {
		Resources []struct {
			IP       string `json:"ip"`
			Findings []struct {
				ID      string `json:"id"`
				Results []struct {
					Port   int    `json:"port"`
					Status string `json:"status"`
				} `json:"results"`
			} `json:"findings"`
		} `json:"resources"`
		Vulnerabilities []struct {
			Title string `json:"title"`
			CVSS  struct {
				V3 struct {
					Score float64 `json:"score"`
				} `json:"v3"`
			} `json:"cvss"`
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(got.Document, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Resources) != 2 || parsed.Resources[0].IP != "10.0.0.1" || parsed.Resources[1].IP != "10.0.0.3" {
		t.Fatalf("resources %+v", parsed.Resources)
	}
	if r := parsed.Resources[0].Findings[0].Results; len(r) != 1 || r[0].Port != 443 || r[0].Status != "vulnerable-version" {
		t.Errorf("results %+v", r)
	}
	if v := parsed.Vulnerabilities; len(v) != 1 || v[0].Title != "Sweet32" || v[0].CVSS.V3.Score != 7.5 {
		t.Errorf("vulnerabilities %+v", v)
	}
}

func TestAnAnswerOfNoKnownShapeIsRefused(t *testing.T) {
	f := newSchemaConsole()
	f.objects["/api/3/assets"] = map[string]interface{}{"items": []interface{}{asset(1, "10.0.0.1", 1)}}
	c, _ := start(t, f, "right")
	if _, err := c.HostAssets(); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Fatalf("want a refusal naming the shape, got %v", err)
	}
}

func TestTheAssetsAreReadInTheSchemasShapeToo(t *testing.T) {
	f := newSchemaConsole()
	var list []interface{}
	for i := 0; i < 250; i++ {
		list = append(list, asset(i+1, "10.1.0."+strconv.Itoa(i%250), 0))
	}
	f.collections["/api/3/assets"] = list
	c, _ := start(t, f, "right")
	got, err := c.HostAssets()
	if err != nil || got.Count != 250 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if n, err := c.Probe(); err != nil || n != 250 {
		t.Errorf("probe: %d, %v", n, err)
	}
}

func schedule(id int, enabled bool, every string, interval int, next bool, subset map[string]interface{}) map[string]interface{} {
	s := map[string]interface{}{"id": id, "scanName": "scan " + strconv.Itoa(id), "enabled": enabled}
	if every != "" {
		s["repeat"] = map[string]interface{}{"every": every, "interval": interval}
	}
	if next {
		s["nextRuntimes"] = []string{"2026-12-10T02:00:00Z"}
	}
	if subset != nil {
		s["assets"] = subset
	}
	return s
}

func TestTheScanCoverageOfAConsole(t *testing.T) {
	f := newSchemaConsole()
	f.collections["/api/3/sites"] = []interface{}{
		map[string]interface{}{"id": 1, "name": "Office", "type": "static"},
		map[string]interface{}{"id": 2, "name": "Cloud", "type": "dynamic"},
	}
	f.unpaged["/api/3/sites/1/scan_schedules"] = []interface{}{
		schedule(10, true, "week", 1, true, nil), // the site's scope, every 7 days
		schedule(11, true, "hour", 12, true, map[string]interface{}{ // a subset, every 12 h → 1 day
			"includedTargets": map[string]interface{}{"addresses": []string{"10.0.0.20"}},
		}),
		schedule(12, false, "day", 1, true, nil),         // disabled
		schedule(13, true, "", 0, true, nil),             // one-off
		schedule(14, true, "day", 1, false, nil),         // nothing left to run
		schedule(15, true, "fortnight", 1, true, nil),    // unknown unit
		schedule(16, true, "day-of-month", 1, true, nil), // 35 days, same scope: the week stays
	}
	f.objects["/api/3/sites/1/included_targets"] = map[string]interface{}{"addresses": []string{"10.0.0.0/27", "10.0.1.1 - 10.0.1.9", "printer.lab"}}
	f.objects["/api/3/sites/1/excluded_targets"] = map[string]interface{}{"addresses": []string{"10.0.0.5"}}
	f.unpaged["/api/3/sites/1/included_asset_groups"] = []interface{}{map[string]interface{}{"id": 7, "name": "DMZ"}}
	f.unpaged["/api/3/sites/1/excluded_asset_groups"] = []interface{}{}
	f.objects["/api/3/asset_groups/7/assets"] = map[string]interface{}{"resources": []int{100}}
	f.collections["/api/3/assets"] = []interface{}{asset(100, "192.168.5.5", 0), asset(200, "172.16.0.9", 0)}
	f.unpaged["/api/3/sites/2/scan_schedules"] = []interface{}{schedule(20, true, "date-of-month", 2, true, nil)}
	f.collections["/api/3/sites/2/assets"] = []interface{}{asset(200, "172.16.0.9", 0)}
	c, _ := start(t, f, "right")

	table, err := c.ScanCoverage()
	if err != nil {
		t.Fatal(err)
	}
	want := "target|scan-interval\n" +
		"10.0.0.0-10.0.0.4|7\n10.0.0.6-10.0.0.31|7\n10.0.0.20|1\n10.0.1.1-10.0.1.9|7\n" +
		"172.16.0.9|62\n192.168.5.5|7\nprinter.lab|7\n"
	if got := string(table.Render()); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if table.Scheduled != 4 || len(table.Skipped) != 4 {
		t.Errorf("scheduled %d, skipped %+v", table.Scheduled, table.Skipped)
	}
}

func TestRepeatDays(t *testing.T) {
	for _, c := range []struct {
		every    string
		interval int
		want     int
	}{{"hour", 1, 1}, {"hour", 36, 2}, {"day", 3, 3}, {"week", 2, 14}, {"date-of-month", 1, 31}, {"day-of-month", 3, 105}, {"day", 0, 1}} {
		if got, err := repeatDays(c.every, c.interval); err != nil || got != c.want {
			t.Errorf("%s %d: %d, %v; want %d", c.every, c.interval, got, err, c.want)
		}
	}
	if _, err := repeatDays("minute", 5); err == nil {
		t.Error("an unknown unit was accepted")
	}
}
