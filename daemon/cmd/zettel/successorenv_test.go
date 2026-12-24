package main

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/internal/checkout"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/userenv"
)

// hotspotManifest is a requirements manifest (paths.RequirementsManifest)
// that declares the hotspot setting.
func hotspotManifest(t *testing.T) string {
	t.Helper()
	manifest := filepath.Join(t.TempDir(), "requirements.json")
	body := `{"requirements": [{"id": "h", "kind": "env", "name": "ZETTEL_PERSISTENT_WIFI_HOTSPOT"}]}`
	if err := os.WriteFile(manifest, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return manifest
}

// envFileRecord is the record Emacs leaves of envFile
// (stateroot.Layout.EnvFileRecord).
func envFileRecord(t *testing.T, envFile string) string {
	t.Helper()
	record := filepath.Join(t.TempDir(), "env-file")
	if err := os.WriteFile(record, []byte(envFile+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return record
}

// withNoEditorNames clears what the Emacs running the suite set for itself,
// which Successor would drop and record too.
func withNoEditorNames(t *testing.T) {
	t.Helper()
	for _, n := range userenv.EditorNames {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

func TestSuccessorEnvironRecordsEachSettingItChanges(t *testing.T) {
	// Arrange
	envFile := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(envFile, []byte(`("ZETTEL_PERSISTENT_WIFI_HOTSPOT=phone")`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZETTEL_PERSISTENT_WIFI_HOTSPOT", "")
	os.Unsetenv("ZETTEL_PERSISTENT_WIFI_HOTSPOT")
	withNoEditorNames(t)
	log := dlog.NewTestLogger()

	// Act
	env, err := successorEnviron(envFileRecord(t, envFile), hotspotManifest(t), log)()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, kv := range env {
		found = found || kv == "ZETTEL_PERSISTENT_WIFI_HOTSPOT=phone"
	}
	if !found {
		t.Fatal("the spawned environment lacks the env file's hotspot")
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: opSuccessorEnv})
	if !ok || rec.Context["name"] != "ZETTEL_PERSISTENT_WIFI_HOTSPOT" || rec.Context["now_set"] != true {
		t.Fatalf("record = %+v (found %v), want the hotspot's change recorded", rec, ok)
	}
}

func TestSuccessorEnvironRecordsAnUnreadableEnvFileAtError(t *testing.T) {
	// Arrange
	gone := filepath.Join(t.TempDir(), "gone")
	log := dlog.NewTestLogger()

	// Act
	env, err := successorEnviron(envFileRecord(t, gone), hotspotManifest(t), log)()

	// Assert
	if err == nil || env != nil {
		t.Fatalf("successorEnviron = %v, %v; want the failure and no environment", env, err)
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opSuccessorEnv})
	if !ok || rec.Context["env_file"] != gone || rec.Context["cause"] == "" {
		t.Fatalf("record = %+v (found %v), want the failure at ERROR naming the env file and its cause", rec, ok)
	}
}

func TestSuccessorEnvironRecordsAnUnusableRecordAtError(t *testing.T) {
	// Arrange
	record := envFileRecord(t, "relative/env")
	log := dlog.NewTestLogger()

	// Act
	env, err := successorEnviron(record, hotspotManifest(t), log)()

	// Assert
	if err == nil || env != nil {
		t.Fatalf("successorEnviron = %v, %v; want the failure and no environment", env, err)
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opSuccessorEnv})
	if !ok || rec.Context["record"] != record || rec.Context["cause"] == "" {
		t.Fatalf("record = %+v (found %v), want the failure at ERROR naming the record and its cause", rec, ok)
	}
}

func TestSuccessorEnvironReadsTheManifestOfTheRealModuleRoot(t *testing.T) {
	// Arrange: this package sits at <module root>/daemon/cmd/zettel, and
	// the module root is what paths.Checkout names.
	moduleRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(envFile, []byte(`()`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = successorEnviron(envFileRecord(t, envFile), checkout.RequirementsManifest(moduleRoot), dlog.NewTestLogger())()

	// Assert
	if err != nil {
		t.Fatalf("successorEnviron over the real module root = %v, want the manifest read", err)
	}
}
