// Package cli provides the offline ZBPM command dispatcher.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	loki "github.com/zsoftly/zbpm/internal/loki"
	"github.com/zsoftly/zbpm/internal/prometheus"
)

// Run dispatches safe, local-only discovery and export actions.
func Run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprintln(stdout, "usage: zbpm <prometheus|loki> <discover|export> [options]")
		return nil
	}
	if len(args) < 2 {
		return usage(stderr)
	}
	switch args[0] {
	case "prometheus":
		return runPrometheus(args[1:], stdout, stderr)
	case "loki":
		return runLoki(args[1:], stdout, stderr)
	default:
		return usage(stderr)
	}
}

func usage(stderr io.Writer) error {
	_, _ = fmt.Fprintln(stderr, "usage: zbpm <prometheus|loki> <discover|export> [options]")
	return errors.New("source and action are required")
}

func runPrometheus(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "discover" && args[0] != "export") {
		return errors.New("usage: zbpm prometheus <discover|export> --root PATH --manifest PATH [options]")
	}
	action := args[0]
	flags := flag.NewFlagSet("prometheus "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var roots, ulids paths
	flags.Var(&roots, "root", "local restored TSDB root (repeatable)")
	flags.Var(&ulids, "ulid", "compacted block ULID to include (repeatable)")
	manifestPath := flags.String("manifest", "", "new manifest JSON path")
	outputPath := flags.String("output", "", "new NDJSON path; required for export")
	minTime := flags.String("min-time", "", "inclusive block lower bound in milliseconds")
	maxTime := flags.String("max-time", "", "inclusive block upper bound in milliseconds")
	sampleStart := flags.String("sample-start", "", "inclusive sample timestamp in milliseconds")
	sampleEnd := flags.String("sample-end", "", "exclusive sample timestamp in milliseconds")
	maxSeries := flags.Int64("max-series", 0, "maximum emitted series; zero is unlimited")
	maxRecords := flags.Int64("max-records", 0, "maximum emitted chunk records; zero is unlimited")
	seriesModulus := flags.Uint64("series-modulus", 0, "deterministic series selection modulus; zero disables")
	seriesRemainder := flags.Uint64("series-remainder", 0, "selected series modulus remainder")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if len(roots) == 0 || *manifestPath == "" {
		return errors.New("--root and --manifest are required")
	}
	if action == "export" && *outputPath == "" {
		return errors.New("export requires --output")
	}
	if action == "export" && filepath.Clean(*outputPath) == filepath.Clean(*manifestPath) {
		return errors.New("--output and --manifest must differ")
	}
	destinations := []string{*manifestPath}
	if action == "export" {
		destinations = append(destinations, *outputPath)
	}
	if err := rejectOutputInsideSources([]string(roots), destinations...); err != nil {
		return err
	}
	if err := requireNew(*manifestPath); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if action == "export" {
		if err := requireNew(*outputPath); err != nil {
			return fmt.Errorf("output: %w", err)
		}
	}
	options := prometheus.Options{Roots: roots, ULIDs: ulids, NDJSON: action == "export", RequireComplete: action == "export", MaxSeries: *maxSeries, MaxRecords: *maxRecords, SeriesModulus: *seriesModulus, SeriesRemainder: *seriesRemainder}
	var err error
	if options.MinTime, err = parseOptionalMillis("--min-time", *minTime); err != nil {
		return err
	}
	if options.MaxTime, err = parseOptionalMillis("--max-time", *maxTime); err != nil {
		return err
	}
	if options.MinTime != nil && options.MaxTime != nil && *options.MinTime > *options.MaxTime {
		return errors.New("--min-time must not exceed --max-time")
	}
	if (*sampleStart == "") != (*sampleEnd == "") {
		return errors.New("--sample-start and --sample-end must be supplied together")
	}
	if options.SampleStart, err = parseOptionalMillis("--sample-start", *sampleStart); err != nil {
		return err
	}
	if options.SampleEnd, err = parseOptionalMillis("--sample-end", *sampleEnd); err != nil {
		return err
	}
	var output *os.File
	if action == "export" {
		output, err = createStaging(*outputPath, ".zbpm-prometheus-*.ndjson")
		if err != nil {
			return err
		}
		defer cleanupStaging(output.Name())
	}
	manifest, err := prometheus.Export(context.Background(), options, output)
	if output != nil {
		closeErr := output.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return err
	}
	manifestStage, err := stageJSON(*manifestPath, manifest)
	if err != nil {
		return err
	}
	defer cleanupStaging(manifestStage)
	if output != nil {
		if err := publishExclusive(output.Name(), *outputPath); err != nil {
			return fmt.Errorf("publish output: %w", err)
		}
	}
	if err := publishExclusive(manifestStage, *manifestPath); err != nil {
		return fmt.Errorf("publish manifest: %w", err)
	}
	if err := json.NewEncoder(stdout).Encode(manifest); err != nil {
		return fmt.Errorf("artifacts committed but result report failed: %w", err)
	}
	return nil
}

func runLoki(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "discover" && args[0] != "export") {
		return errors.New("usage: zbpm loki <discover|export> --source PATH [options]")
	}
	action := args[0]
	flags := flag.NewFlagSet("loki "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var sources paths
	flags.Var(&sources, "source", "local restored Loki root (repeatable)")
	tenant := flags.String("tenant", "", "tenant for single-tenant indexes")
	maxChunks := flags.Int("max-chunks", 10000, "maximum chunks to inspect")
	outputPath := flags.String("output", "", "new NDJSON path; required for export")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if len(sources) == 0 {
		return errors.New("--source is required")
	}
	if action == "export" && *outputPath == "" {
		return errors.New("export requires --output")
	}
	if err := rejectTemporaryDirectoryInsideSources([]string(sources)); err != nil {
		return err
	}
	if action == "export" {
		if err := rejectOutputInsideSources([]string(sources), *outputPath); err != nil {
			return err
		}
		if err := requireNew(*outputPath); err != nil {
			return fmt.Errorf("output: %w", err)
		}
	}
	refs, warnings, err := loki.LoadSources(context.Background(), *tenant, sources, *maxChunks, action == "discover")
	if err != nil {
		return err
	}
	var output *os.File
	if action == "export" {
		output, err = createStaging(*outputPath, ".zbpm-loki-*.ndjson")
		if err != nil {
			return err
		}
		defer cleanupStaging(output.Name())
	}
	var summary loki.Summary
	if action == "discover" {
		summary, err = loki.IndexOnly(refs)
		summary.Warnings = append(summary.Warnings, "discovery does not decode chunks or verify records")
	} else {
		summary, err = loki.Scan(context.Background(), refs, output)
	}
	if output != nil {
		closeErr := output.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return err
	}
	summary.Warnings = append(summary.Warnings, warnings...)
	summary.Complete = action == "export" && len(warnings) == 0 && summary.UniqueChunks > 0
	if action == "export" && !summary.Complete {
		return errors.New("export withheld: scan is incomplete")
	}
	if output != nil {
		if err := publishExclusive(output.Name(), *outputPath); err != nil {
			return fmt.Errorf("publish output: %w", err)
		}
	}
	if err := json.NewEncoder(stdout).Encode(summary); err != nil {
		return fmt.Errorf("artifact committed but result report failed: %w", err)
	}
	return nil
}

type paths []string

func (p *paths) String() string         { return fmt.Sprint([]string(*p)) }
func (p *paths) Set(value string) error { *p = append(*p, value); return nil }

func parseOptionalMillis(name, raw string) (*int64, error) {
	if raw == "" {
		return nil, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &value, nil
}

func requireNew(path string) error {
	if path == "" {
		return errors.New("path is required")
	}
	_, err := os.Lstat(path)
	if err == nil {
		return fmt.Errorf("refusing to overwrite existing path %q", path)
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("inspect path: %w", err)
	}
	return nil
}

func rejectOutputInsideSources(sources []string, destinations ...string) error {
	canonicalSources := make([]string, 0, len(sources))
	for _, source := range sources {
		canonicalSource, err := canonicalExisting(source)
		if err != nil {
			return fmt.Errorf("resolve source %q: %w", source, err)
		}
		canonicalSources = append(canonicalSources, canonicalSource)
	}
	for _, destination := range destinations {
		if destination == "" {
			continue
		}
		canonicalDestination, err := canonicalNew(destination)
		if err != nil {
			return fmt.Errorf("resolve destination %q: %w", destination, err)
		}
		for index, canonicalSource := range canonicalSources {
			inside, err := pathIsInside(canonicalSource, canonicalDestination)
			if err != nil {
				return fmt.Errorf("compare destination %q with source %q: %w", destination, sources[index], err)
			}
			if inside {
				return fmt.Errorf("refusing destination %q: its parent resolves inside protected source %q", destination, sources[index])
			}
		}
	}
	return nil
}

func rejectTemporaryDirectoryInsideSources(sources []string) error {
	return rejectOutputInsideSources(sources, filepath.Join(os.TempDir(), ".zbpm-temporary"))
}

func pathIsInside(source, destination string) (bool, error) {
	relative, err := filepath.Rel(source, destination)
	if err != nil {
		return false, err
	}
	if relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)) {
		return true, nil
	}

	sourceInfo, err := os.Stat(source)
	if err != nil {
		return false, err
	}
	for directory := filepath.Dir(destination); ; directory = filepath.Dir(directory) {
		directoryInfo, err := os.Stat(directory)
		if err != nil {
			return false, err
		}
		if os.SameFile(sourceInfo, directoryInfo) {
			return true, nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return false, nil
		}
	}
}

func canonicalExisting(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func canonicalNew(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

func createStaging(destination, pattern string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(destination), pattern)
}

func stageJSON(destination string, value any) (string, error) {
	file, err := createStaging(destination, ".zbpm-*.json")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := json.NewEncoder(file).Encode(value); err != nil {
		closeStaging(file)
		cleanupStaging(name)
		return "", err
	}
	if err := file.Close(); err != nil {
		cleanupStaging(name)
		return "", err
	}
	return name, nil
}

func publishExclusive(staging, destination string) error {
	if err := os.Link(staging, destination); err != nil {
		return err
	}
	return os.Remove(staging)
}

func closeStaging(file *os.File) {
	if err := file.Close(); err != nil {
		return
	}
}

func cleanupStaging(path string) {
	// Staging cleanup is best effort; it never changes a caller-provided path.
	if err := os.Remove(path); err != nil {
		return
	}
}
