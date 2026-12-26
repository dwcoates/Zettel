package agreements

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestTheStoreFileNamesTheStoreTheServiceRuns pins metrics/store.json, the
// address every runtime pushes its final values to, to the store the
// launchd plist runs and the job its scrape config names: a push to another
// port is lost, and a push under another job writes series no scrape writes.
func TestTheStoreFileNamesTheStoreTheServiceRuns(t *testing.T) {
	// Arrange
	root := sourcescan.RepoRoot(t)
	read := func(rel string) string {
		raw, err := repofiles.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}
	var store struct {
		ImportURL string `json:"import_url"`
		Job       string `json:"job"`
	}
	if err := json.Unmarshal([]byte(read("metrics/store.json")), &store); err != nil {
		t.Fatalf("decode metrics/store.json: %v", err)
	}
	listen := regexp.MustCompile(`-httpListenAddr=([0-9.]+:\{metrics-port\})`).FindStringSubmatch(read("metrics/requirements.json"))
	job := regexp.MustCompile(`(?m)^\s*-\s*job_name:\s*(\S+)`).FindStringSubmatch(read("metrics/scrape.yml"))

	// Act
	wantURL := ""
	if listen != nil {
		wantURL = "http://" + listen[1] + "/api/v1/import/prometheus"
	}

	// Assert
	if listen == nil || store.ImportURL != wantURL {
		t.Fatalf("store.json import_url = %q, want %q (the plist's -httpListenAddr)", store.ImportURL, wantURL)
	}
	if job == nil || store.Job != job[1] {
		t.Fatalf("store.json job = %q, want scrape.yml's job_name %v", store.Job, job)
	}
}

// TestTheMetricsStoreCapsItsQueryCachesAndNeverItsTotal pins the metrics
// store's memory flags (metrics/AGENTS.md, "Its memory"): the two caches a
// burst of queries grows are capped, and the total is not, because the total
// is also what a 30-day query is allowed.
func TestTheMetricsStoreCapsItsQueryCachesAndNeverItsTotal(t *testing.T) {
	// Arrange
	raw, err := repofiles.ReadFile(filepath.Join(sourcescan.RepoRoot(t), "metrics/requirements.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Requirements []struct {
			ID   string   `json:"id"`
			Args []string `json:"args"`
		} `json:"requirements"`
	}

	// Act
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode metrics/requirements.json: %v", err)
	}
	flags := map[string]string{}
	for _, r := range manifest.Requirements {
		if r.ID != "service-victoriametrics" {
			continue
		}
		for _, arg := range r.Args {
			name, value, _ := strings.Cut(arg, "=")
			flags[name] = value
		}
	}

	// Assert
	for _, capped := range []string{"-storage.cacheSizeIndexDBDataBlocks", "-storage.cacheSizeStorageMetricName"} {
		if flags[capped] == "" {
			t.Errorf("the metrics store's %s is not set: that cache grows with the machine's memory", capped)
		}
	}
	for _, total := range []string{"-memory.allowedBytes", "-memory.allowedPercent"} {
		if value, set := flags[total]; set {
			t.Errorf("the metrics store sets %s=%s, which also cuts what its 30-day queries are allowed", total, value)
		}
	}
}
