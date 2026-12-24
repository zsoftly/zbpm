package prometheus

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	tsdbrecord "github.com/prometheus/prometheus/tsdb/record"
	"github.com/prometheus/prometheus/tsdb/tombstones"
)

func TestInspectChunkPreservesStaleBitsAndTombstones(t *testing.T) {
	chunk := chunkenc.NewXOR2Chunk()
	appender, err := chunk.Appender()
	if err != nil {
		t.Fatal(err)
	}
	appender.Append(101, 100, math.Float64frombits(value.StaleNaN))
	appender.Append(0, 200, 1.5)
	samples, physical, logical, err := inspectChunk(chunk, tombstones.Intervals{{Mint: 200, Maxt: 200}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if physical != 2 || logical != 1 {
		t.Fatalf("counts physical=%d logical=%d", physical, logical)
	}
	if samples[0].Float64Bits != strconv.FormatUint(value.StaleNaN, 10) {
		t.Fatalf("stale bits=%s", samples[0].Float64Bits)
	}
	if samples[0].StartTimestamp != "101" {
		t.Fatalf("start timestamp=%s", samples[0].StartTimestamp)
	}
	if !samples[1].Deleted {
		t.Fatal("tombstoned sample was not marked deleted")
	}
	intervals := intervalsForJSON(tombstones.Intervals{{Mint: 200, Maxt: 200}})
	if intervals[0].MinTime != "200" || intervals[0].MaxTime != "200" {
		t.Fatalf("interval=%+v", intervals[0])
	}
}

func TestSourceStateGatesWALWBLAndExemplars(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"wal/00000000", "wbl/00000000", "exemplars/00000000"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state, err := sourceState(root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Complete || state.WALFiles != "1" || state.WBLFiles != "1" || state.ExemplarFiles != "1" {
		t.Fatalf("unexpected source state: %+v", state)
	}
}

func TestRecoverHeadRejectsOverlappingPathsAndUnsupportedState(t *testing.T) {
	root := t.TempDir()
	if _, err := RecoverHead(context.Background(), RecoverHeadOptions{ProtectedSource: root, ScratchCopy: root, Output: filepath.Join(t.TempDir(), "out"), AllowScratch: true}); err == nil {
		t.Fatal("overlapping protected source and scratch copy was accepted")
	}
	scratch := t.TempDir()
	for _, name := range []string{"wbl/00000000", "exemplars/00000000"} {
		path := filepath.Join(scratch, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RecoverHead(context.Background(), RecoverHeadOptions{ProtectedSource: root, ScratchCopy: scratch, Output: filepath.Join(t.TempDir(), "out"), AllowScratch: true}); err == nil {
		t.Fatal("unsupported WBL/exemplar recovery was accepted")
	}
}

func TestRecoverHeadReplaysCopiedWALWithoutChangingSource(t *testing.T) {
	protected := t.TempDir()
	db, err := tsdb.Open(protected, nil, nil, tsdb.DefaultOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	appender := db.Appender(context.Background())
	labelset := labels.FromStrings("__name__", "fixture_metric", "instance", "one")
	if _, err := appender.Append(0, labelset, 1000, math.Float64frombits(value.StaleNaN)); err != nil {
		t.Fatal(err)
	}
	if _, err := appender.Append(0, labelset, 2000, math.Float64frombits(0x3ff8000000000000)); err != nil {
		t.Fatal(err)
	}
	otherLabels := labels.FromStrings("__name__", "fixture_metric", "instance", "two")
	if _, err := appender.Append(0, otherLabels, 3000, 2.5); err != nil {
		t.Fatal(err)
	}
	if err := appender.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	walBefore, err := os.ReadFile(filepath.Join(protected, "wal", "00000000"))
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(t.TempDir(), "scratch")
	copyTree(t, protected, scratch)
	output := filepath.Join(t.TempDir(), "recovered")
	if _, err := RecoverHead(context.Background(), RecoverHeadOptions{ProtectedSource: protected, ScratchCopy: scratch, Output: output, AllowScratch: true}); err != nil {
		t.Fatal(err)
	}
	walAfter, err := os.ReadFile(filepath.Join(protected, "wal", "00000000"))
	if err != nil || !bytes.Equal(walBefore, walAfter) {
		t.Fatalf("protected WAL changed: %v", err)
	}
	var ndjson bytes.Buffer
	manifest, err := Export(context.Background(), Options{Roots: []string{output}, NDJSON: true, RequireComplete: true}, &ndjson)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.EmittedSamples != "3" {
		t.Fatalf("samples=%s", manifest.EmittedSamples)
	}
	var recovered record
	for _, line := range bytes.Split(bytes.TrimSpace(ndjson.Bytes()), []byte{'\n'}) {
		var item record
		if err := json.Unmarshal(line, &item); err != nil {
			t.Fatal(err)
		}
		if identity(item.Labels) == identity(tuples(labelset)) {
			recovered = item
		}
	}
	if recovered.SeriesID == "" {
		t.Fatal("first source series was not exported")
	}
	if len(recovered.Samples) != 2 || recovered.Samples[0].Timestamp != "1000" || recovered.Samples[1].Timestamp != "2000" {
		t.Fatalf("samples=%+v", recovered.Samples)
	}
	if recovered.Samples[0].Float64Bits != strconv.FormatUint(value.StaleNaN, 10) {
		t.Fatalf("stale bits=%s", recovered.Samples[0].Float64Bits)
	}
	seriesID := identity(recovered.Labels)
	otherSeriesID := identity(tuples(otherLabels))
	modulus := uint64(2)
	var remainder, otherRemainder uint64
	for ; modulus < 128; modulus++ {
		remainder, err = seriesSelectionRemainder(seriesID, modulus)
		if err != nil {
			t.Fatal(err)
		}
		otherRemainder, err = seriesSelectionRemainder(otherSeriesID, modulus)
		if err != nil {
			t.Fatal(err)
		}
		if remainder != otherRemainder {
			break
		}
	}
	if remainder == otherRemainder {
		t.Fatal("could not select distinct deterministic cohorts")
	}
	var cohort bytes.Buffer
	cohortManifest, err := Export(context.Background(), Options{Roots: []string{output}, NDJSON: true, RequireComplete: true, SeriesModulus: modulus, SeriesRemainder: remainder}, &cohort)
	if err != nil {
		t.Fatal(err)
	}
	if cohortManifest.WholeSourceComplete || cohortManifest.Blocks[0].PhysicalSamples != manifest.Blocks[0].PhysicalSamples || cohortManifest.EmittedSamples != "2" {
		t.Fatalf("cohort=%+v full=%+v", cohortManifest, manifest)
	}
	var cohortRecords []record
	for _, line := range bytes.Split(bytes.TrimSpace(cohort.Bytes()), []byte{'\n'}) {
		var item record
		if err := json.Unmarshal(line, &item); err != nil {
			t.Fatal(err)
		}
		cohortRecords = append(cohortRecords, item)
	}
	if len(cohortRecords) != 1 || cohortRecords[0].SeriesID != seriesID || len(cohortRecords[0].Samples) != 2 {
		t.Fatalf("cohort records=%+v", cohortRecords)
	}
}

func copyTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCountingWriterStreamsWithoutAccumulating(t *testing.T) {
	var destination bytes.Buffer
	writer := &countingWriter{Writer: &destination}
	for range 1024 {
		if _, err := writer.Write([]byte("chunk\n")); err != nil {
			t.Fatal(err)
		}
	}
	if writer.n != int64(destination.Len()) || writer.n != 6*1024 {
		t.Fatalf("streamed bytes=%d destination=%d", writer.n, destination.Len())
	}
}

func TestInspectChunkDistinguishesHistogramKinds(t *testing.T) {
	histogramChunk := chunkenc.NewHistogramChunk()
	appender, err := histogramChunk.Appender()
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = appender.AppendHistogram(nil, 0, 10, &histogram.Histogram{Schema: 0, Count: 1, Sum: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	histogramSamples, _, _, err := inspectChunk(histogramChunk, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if histogramSamples[0].Kind != "histogram" {
		t.Fatalf("kind=%s", histogramSamples[0].Kind)
	}
	payload, err := base64.StdEncoding.DecodeString(histogramSamples[0].TypedPayloadBase64)
	if err != nil {
		t.Fatal(err)
	}
	decoder := tsdbrecord.NewDecoder(nil, nil)
	decoded, err := decoder.HistogramSamples(payload, nil)
	if err != nil || len(decoded) != 1 || decoded[0].T != 10 || decoded[0].ST != 0 || decoded[0].H.Count != 1 {
		t.Fatalf("decoded=%+v err=%v", decoded, err)
	}

	floatHistogramChunk := chunkenc.NewFloatHistogramChunk()
	appender, err = floatHistogramChunk.Appender()
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = appender.AppendFloatHistogram(nil, 0, 10, &histogram.FloatHistogram{Schema: 0, Count: 1, Sum: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	floatHistogramSamples, _, _, err := inspectChunk(floatHistogramChunk, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if floatHistogramSamples[0].Kind != "floathistogram" {
		t.Fatalf("kind=%s", floatHistogramSamples[0].Kind)
	}
	payload, err = base64.StdEncoding.DecodeString(floatHistogramSamples[0].TypedPayloadBase64)
	if err != nil {
		t.Fatal(err)
	}
	floatDecoded, err := decoder.FloatHistogramSamples(payload, nil)
	if err != nil || len(floatDecoded) != 1 || floatDecoded[0].T != 10 || floatDecoded[0].ST != 0 || floatDecoded[0].FH.Count != 1 {
		t.Fatalf("decoded=%+v err=%v", floatDecoded, err)
	}
}

func TestIdentityIsLengthSafe(t *testing.T) {
	left := identity([]labelTuple{{Name: "ab", Value: "c"}})
	right := identity([]labelTuple{{Name: "a", Value: "bc"}})
	if left == right {
		t.Fatal("ambiguous label tuples produced the same identity")
	}
}

func TestSeriesModulusSelectionIsDeterministic(t *testing.T) {
	seriesID := identity([]labelTuple{{Name: "__name__", Value: "up"}, {Name: "job", Value: "node"}})
	first, err := seriesSelectionRemainder(seriesID, 17)
	if err != nil {
		t.Fatal(err)
	}
	second, err := seriesSelectionRemainder(seriesID, 17)
	if err != nil || first != second || first >= 17 {
		t.Fatalf("unstable remainder %d", first)
	}
	_, err = Export(context.Background(), Options{Roots: []string{t.TempDir()}, SeriesModulus: 2, SeriesRemainder: 2}, nil)
	if err == nil || !strings.Contains(err.Error(), "series remainder") {
		t.Fatalf("invalid modulus selection error=%v", err)
	}
	_, err = Export(context.Background(), Options{Roots: []string{t.TempDir()}, SeriesRemainder: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("remainder without modulus error=%v", err)
	}
}

func TestExportRejectsMissingSelectedULID(t *testing.T) {
	root := t.TempDir()
	block := filepath.Join(root, "actual")
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(block, "meta.json"), []byte(`{"ulid":"actual","minTime":0,"maxTime":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Export(context.Background(), Options{Roots: []string{root}, ULIDs: []string{"missing"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "requested block ULIDs") {
		t.Fatalf("err=%v", err)
	}
}

func TestExportRejectsSymlinkInSource(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	_, err := Export(context.Background(), Options{Roots: []string{root}}, nil)
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("err=%v", err)
	}
}

func TestValidateBlockCandidatesRejectsOverlapAndCompactionReuse(t *testing.T) {
	adjacent := []blockCandidate{{meta: blockMeta{ULID: "a", MinTime: 0, MaxTime: 100}}, {meta: blockMeta{ULID: "b", MinTime: 100, MaxTime: 200}}}
	if err := validateBlockCandidates(adjacent); err != nil {
		t.Fatalf("adjacent blocks rejected: %v", err)
	}
	overlapping := []blockCandidate{{meta: blockMeta{ULID: "a", MinTime: 0, MaxTime: 100}}, {meta: blockMeta{ULID: "b", MinTime: 99, MaxTime: 200}}}
	if err := validateBlockCandidates(overlapping); err == nil || !strings.Contains(err.Error(), "overlapping") {
		t.Fatalf("overlap error=%v", err)
	}
	parent := blockMeta{ULID: "parent", MinTime: 0, MaxTime: 100}
	child := blockMeta{ULID: "child", MinTime: 100, MaxTime: 200}
	child.Compaction.Sources = []string{"parent"}
	if err := validateBlockCandidates([]blockCandidate{{meta: parent}, {meta: child}}); err == nil || !strings.Contains(err.Error(), "source collision") {
		t.Fatalf("source reuse error=%v", err)
	}
	left := blockMeta{ULID: "left", MinTime: 0, MaxTime: 100}
	right := blockMeta{ULID: "right", MinTime: 100, MaxTime: 200}
	left.Compaction.Sources = []string{"ancestor"}
	right.Compaction.Sources = []string{"ancestor"}
	if err := validateBlockCandidates([]blockCandidate{{meta: left}, {meta: right}}); err == nil || !strings.Contains(err.Error(), "shared compaction source") {
		t.Fatalf("shared ancestor error=%v", err)
	}
	if err := validateBlockCandidates([]blockCandidate{{meta: blockMeta{ULID: "empty", MinTime: 5, MaxTime: 5}}}); err == nil || !strings.Contains(err.Error(), "invalid half-open") {
		t.Fatalf("empty interval error=%v", err)
	}
}

func TestRecordPreservesDecimalChunkRef(t *testing.T) {
	encoded, err := json.Marshal(record{ChunkRef: strconv.FormatUint(^uint64(0), 10)})
	if err != nil || !bytes.Contains(encoded, []byte(`"chunk_ref":"18446744073709551615"`)) {
		t.Fatalf("record=%s err=%v", encoded, err)
	}
}

func TestRecoverHeadRejectsMismatchedScratchCopy(t *testing.T) {
	protected := t.TempDir()
	scratch := t.TempDir()
	if err := os.WriteFile(filepath.Join(protected, "source"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "source"), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverHead(context.Background(), RecoverHeadOptions{ProtectedSource: protected, ScratchCopy: scratch, Output: filepath.Join(t.TempDir(), "out"), AllowScratch: true}); err == nil {
		t.Fatal("mismatched scratch copy was accepted")
	}
}

func TestInspectChunkUsesHalfOpenSampleWindowAndOrdinals(t *testing.T) {
	chunk := chunkenc.NewXOR2Chunk()
	appender, err := chunk.Appender()
	if err != nil {
		t.Fatal(err)
	}
	appender.Append(0, 100, 1)
	appender.Append(0, 200, 2)
	appender.Append(0, 300, 3)
	start, end := int64(200), int64(300)
	samples, physical, logical, err := inspectChunk(chunk, nil, &start, &end)
	if err != nil {
		t.Fatal(err)
	}
	if physical != 3 || logical != 3 {
		t.Fatalf("full counts physical=%d logical=%d", physical, logical)
	}
	if len(samples) != 1 || samples[0].Timestamp != "200" || samples[0].Ordinal != "1" {
		t.Fatalf("selected samples=%+v", samples)
	}
}
