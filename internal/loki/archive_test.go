package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/grafana/loki/v3/pkg/chunkenc"
	"github.com/grafana/loki/v3/pkg/compression"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/storage/chunk"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
)

func TestScanPreservesMultiplicityPrecisionAndFinalBoundary(t *testing.T) {
	ts := time.Unix(0, 1234567890123456789)
	ref := fixtureReference(t, ts, []string{"first", "second"})
	var output bytes.Buffer
	summary, err := Scan(context.Background(), []Reference{ref, ref}, &output)
	if err != nil {
		t.Fatal(err)
	}
	if summary.UniqueChunks != 1 || summary.ActualEntries != 2 {
		t.Fatalf("summary = %#v", summary)
	}
	var records []Record
	decoder := json.NewDecoder(&output)
	for decoder.More() {
		var record Record
		if err := decoder.Decode(&record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if len(records) != 2 || records[0].TimestampNanosecond != "1234567890123456789" || records[1].EntryOrdinal != 1 {
		t.Fatalf("records = %#v", records)
	}
}

func TestScanRejectsMissingAndConflictingObjects(t *testing.T) {
	if _, err := Scan(context.Background(), []Reference{{Tenant: "tenant", ExternalKey: "x"}}, &bytes.Buffer{}); err == nil {
		t.Fatal("missing object did not fail")
	}
	ref := fixtureReference(t, time.Unix(0, 1), []string{"line"})
	conflict := ref
	conflict.Open = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte("conflict"))), nil }
	if _, err := Scan(context.Background(), []Reference{ref, conflict}, &bytes.Buffer{}); err == nil {
		t.Fatal("byte conflict did not fail")
	}
}

func TestInflateCompressedShippedIndex(t *testing.T) {
	compressed, err := os.CreateTemp(t.TempDir(), "index-*.tsdb.gz")
	if err != nil {
		t.Fatal(err)
	}
	writer := gzip.NewWriter(compressed)
	if _, err := writer.Write([]byte("upstream-tsdb-fixture")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	inflated, cleanup, err := inflateIndex(compressed.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	got, err := os.ReadFile(inflated)
	if err != nil || string(got) != "upstream-tsdb-fixture" {
		t.Fatalf("inflated = %q, %v", got, err)
	}
}

func TestIndexOnlyDeduplicatesReferencesWithoutOpeningChunks(t *testing.T) {
	opened := false
	refs := []Reference{{Tenant: "tenant", ExternalKey: "key", IndexEntries: 3, Open: func() (io.ReadCloser, error) { opened = true; return nil, nil }}, {Tenant: "tenant", ExternalKey: "key", IndexEntries: 3}}
	summary, err := IndexOnly(refs)
	if err != nil || opened || summary.Complete || summary.UniqueChunks != 1 || summary.IndexEntries != 3 {
		t.Fatalf("summary = %#v, opened = %t", summary, opened)
	}
}

func TestHasOrphanChunksAcceptsIndexDerivedObjectPath(t *testing.T) {
	root := t.TempDir()
	objectPath := filepath.Join(root, "chunks", "tenant", "chunk")
	if err := os.MkdirAll(filepath.Dir(objectPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objectPath, []byte("chunk"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphan, err := hasOrphanChunks(root, []Reference{{ObjectPath: objectPath}})
	if err != nil || orphan {
		t.Fatalf("orphan=%t err=%v", orphan, err)
	}
}

func TestNormaliseTenantRejectsPathTraversal(t *testing.T) {
	for _, tenant := range []string{"..", "tenant/other", `tenant\\other`} {
		if _, _, err := normaliseTenant(labels.EmptyLabels(), tenant); err == nil {
			t.Fatalf("accepted tenant %q", tenant)
		}
	}
}

func TestLoadSourcesRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadSources(context.Background(), "tenant", []string{root}, 1, true); err == nil {
		t.Fatal("LoadSources accepted a symlink")
	}
}

func TestRepeatedReferencesRejectDisagreeingIndexMetadata(t *testing.T) {
	first := fixtureReference(t, time.Unix(15, 0), []string{"fixture"})
	second := first
	second.IndexEntries++
	refs := []Reference{first, second}
	if _, err := IndexOnly(refs); err == nil {
		t.Fatal("accepted conflicting index counts")
	}
	if _, err := Scan(context.Background(), refs, io.Discard); err == nil {
		t.Fatal("accepted conflicting index counts for identical chunk bytes")
	}
}
func fixtureReference(t *testing.T, timestamp time.Time, lines []string) Reference {
	t.Helper()
	data := chunkenc.NewMemChunk(chunkenc.ChunkFormatV4, compression.Snappy, chunkenc.UnorderedWithStructuredMetadataHeadBlockFmt, 1024, 0)
	for _, line := range lines {
		if _, err := data.Append(&logproto.Entry{Timestamp: timestamp, Line: line}); err != nil {
			t.Fatal(err)
		}
	}
	if err := data.Close(); err != nil {
		t.Fatal(err)
	}
	chk := chunk.NewChunk("tenant", 1, labels.EmptyLabels(), chunkenc.NewFacade(data, 0, 0), model.TimeFromUnixNano(timestamp.UnixNano()), model.TimeFromUnixNano(timestamp.UnixNano()))
	raw, err := chk.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	return Reference{Tenant: "tenant", ExternalKey: v13Schema.ExternalKey(chk.ChunkRef), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }, IndexEntries: len(lines)}
}
