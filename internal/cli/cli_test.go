package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRequiresSourceAndAction(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run(nil, &stdout, &stderr); err == nil {
		t.Fatal("Run accepted empty arguments")
	}
	if !strings.Contains(stderr.String(), "usage: zbpm") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunHelpSucceeds(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "usage: zbpm") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunRejectsUnsupportedAction(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run([]string{"prometheus", "publish"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "discover|export") {
		t.Fatalf("err = %v", err)
	}
}

func TestPrometheusExportRequiresNewOutput(t *testing.T) {
	path := t.TempDir() + "/existing.ndjson"
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"prometheus", "export", "--root", t.TempDir(), "--manifest", t.TempDir() + "/manifest.json", "--output", path}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "output") {
		t.Fatalf("err = %v", err)
	}
}

func TestPublishExclusiveDoesNotOverwrite(t *testing.T) {
	directory := t.TempDir()
	staging, err := os.CreateTemp(directory, "staging-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staging.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := staging.Close(); err != nil {
		t.Fatal(err)
	}
	destination := directory + "/output.ndjson"
	if err := os.WriteFile(destination, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishExclusive(staging.Name(), destination); err == nil {
		t.Fatal("publishExclusive overwrote an existing destination")
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "existing" {
		t.Fatalf("destination = %q", data)
	}
}

func TestRejectOutputInsideSources(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(parent, "sibling")
	if err := os.Mkdir(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(source, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "source-alias")
	if err := os.Symlink(nested, alias); err != nil {
		t.Skipf("create source alias: %v", err)
	}

	if err := rejectOutputInsideSources([]string{source}, filepath.Join(sibling, "output.ndjson")); err != nil {
		t.Fatalf("sibling destination rejected: %v", err)
	}
	if err := rejectOutputInsideSources([]string{source}, filepath.Join(alias, "output.ndjson")); err == nil || !strings.Contains(err.Error(), "protected source") {
		t.Fatalf("aliased nested destination error = %v", err)
	}
}

func TestRejectTemporaryDirectoryInsideSources(t *testing.T) {
	source := t.TempDir()
	t.Setenv("TMPDIR", source)
	t.Setenv("TMP", source)
	if err := rejectTemporaryDirectoryInsideSources([]string{source}); err == nil || !strings.Contains(err.Error(), "protected source") {
		t.Fatalf("temporary directory error = %v", err)
	}
}
