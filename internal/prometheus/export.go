// Package prometheus inventories immutable local Prometheus TSDB blocks without
// opening a database or replaying its WAL.
package prometheus

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/tsdb/chunks"
	"github.com/prometheus/prometheus/tsdb/index"
	tsdbrecord "github.com/prometheus/prometheus/tsdb/record"
	"github.com/prometheus/prometheus/tsdb/tombstones"
)

// Options identifies local, restored TSDB roots. NDJSON must be explicitly
// enabled because it can contain metric label values.
type Options struct {
	Roots           []string
	ULIDs           []string
	MinTime         *int64
	MaxTime         *int64
	SampleStart     *int64
	SampleEnd       *int64
	MaxSeries       int64
	MaxRecords      int64
	SeriesModulus   uint64
	SeriesRemainder uint64
	NDJSON          bool
	RequireComplete bool
}

// Manifest is the structured, JSON-safe inventory. All potentially lossy
// integer values use decimal strings.
type Manifest struct {
	Format              string            `json:"format"`
	Complete            bool              `json:"complete"`
	WholeSourceComplete bool              `json:"whole_source_complete"`
	Selection           Selection         `json:"selection"`
	ExportBytes         string            `json:"export_bytes"`
	Blocks              []Block           `json:"blocks"`
	SourceStates        []SourceState     `json:"source_states"`
	Kinds               map[string]string `json:"kinds"`
	EmittedKinds        map[string]string `json:"emitted_kinds"`
	EmittedSeries       string            `json:"emitted_series"`
	EmittedRecords      string            `json:"emitted_records"`
	EmittedSamples      string            `json:"emitted_samples"`
}

// Selection describes bounded sample selection. Sample timestamps use an
// inclusive start and exclusive end: [sample_start, sample_end).
type Selection struct {
	SampleStart     string `json:"sample_start,omitempty"`
	SampleEnd       string `json:"sample_end,omitempty"`
	MaxSeries       string `json:"max_series,omitempty"`
	MaxRecords      string `json:"max_records,omitempty"`
	SeriesModulus   string `json:"series_modulus,omitempty"`
	SeriesRemainder string `json:"series_remainder,omitempty"`
	Restricted      bool   `json:"restricted"`
}

type SourceState struct {
	Root            string `json:"root"`
	WALFiles        string `json:"wal_files"`
	WALBytes        string `json:"wal_bytes"`
	HeadChunkFiles  string `json:"head_chunk_files"`
	HeadChunkBytes  string `json:"head_chunk_bytes"`
	WBLFiles        string `json:"wbl_files"`
	WBLBytes        string `json:"wbl_bytes"`
	ExemplarFiles   string `json:"exemplar_files"`
	ExemplarBytes   string `json:"exemplar_bytes"`
	Complete        bool   `json:"complete"`
	ExcludedMessage string `json:"excluded_message,omitempty"`
}

type Block struct {
	ULID             string            `json:"ulid"`
	Provenance       []string          `json:"provenance"`
	ContentSHA256    string            `json:"content_sha256"`
	MinTime          string            `json:"min_time"`
	MaxTime          string            `json:"max_time"`
	Bytes            string            `json:"bytes"`
	PhysicalSamples  string            `json:"physical_samples"`
	LogicalSamples   string            `json:"logical_samples"`
	TombstoneEntries string            `json:"tombstone_entries"`
	Kinds            map[string]string `json:"kinds"`
	EmittedRecords   string            `json:"emitted_records"`
	EmittedSamples   string            `json:"emitted_samples"`
}

type record struct {
	Type           string       `json:"type"`
	ULID           string       `json:"ulid"`
	ChunkRef       string       `json:"chunk_ref"`
	Provenance     []string     `json:"provenance"`
	SeriesID       string       `json:"series_id"`
	Labels         []labelTuple `json:"labels"`
	Encoding       string       `json:"encoding"`
	RawChunkBase64 string       `json:"raw_chunk_base64"`
	Samples        []sample     `json:"samples"`
	Tombstones     []interval   `json:"tombstones,omitempty"`
	Physical       string       `json:"physical_samples"`
	Logical        string       `json:"logical_samples"`
}

type labelTuple struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type sample struct {
	Kind               string `json:"kind"`
	Timestamp          string `json:"timestamp"`
	StartTimestamp     string `json:"start_timestamp"`
	Float64Bits        string `json:"float64_bits,omitempty"`
	TypedPayloadBase64 string `json:"typed_payload_base64,omitempty"`
	Deleted            bool   `json:"deleted"`
	Ordinal            string `json:"ordinal"`
}
type interval struct {
	MinTime string `json:"min_time"`
	MaxTime string `json:"max_time"`
}

// Export reads only compacted blocks. It fails closed on invalid block files,
// index/chunk decoding errors, duplicate ULIDs with different contents, and an
// unknown sample type. WAL and head files are inventoried but excluded.
func Export(ctx context.Context, options Options, output io.Writer) (Manifest, error) {
	if len(options.Roots) == 0 {
		return Manifest{}, errors.New("at least one local TSDB root is required")
	}
	if (options.SampleStart == nil) != (options.SampleEnd == nil) {
		return Manifest{}, errors.New("sample start and end must be supplied together")
	}
	if options.SampleStart != nil && *options.SampleStart >= *options.SampleEnd {
		return Manifest{}, errors.New("sample start must precede sample end")
	}
	if options.MaxSeries < 0 || options.MaxRecords < 0 {
		return Manifest{}, errors.New("output caps must not be negative")
	}
	if options.SeriesModulus > 0 && options.SeriesRemainder >= options.SeriesModulus {
		return Manifest{}, errors.New("series remainder must be smaller than series modulus")
	}
	if options.SeriesModulus == 0 && options.SeriesRemainder != 0 {
		return Manifest{}, errors.New("series remainder requires a nonzero series modulus")
	}
	selection := Selection{MaxSeries: capString(options.MaxSeries), MaxRecords: capString(options.MaxRecords)}
	if options.SampleStart != nil {
		selection.SampleStart = strconv.FormatInt(*options.SampleStart, 10)
		selection.SampleEnd = strconv.FormatInt(*options.SampleEnd, 10)
	}
	selection.Restricted = len(options.ULIDs) > 0 || options.MinTime != nil || options.MaxTime != nil ||
		options.SampleStart != nil || options.MaxSeries > 0 || options.MaxRecords > 0 || options.SeriesModulus > 0
	if options.SeriesModulus > 0 {
		selection.SeriesModulus = strconv.FormatUint(options.SeriesModulus, 10)
		selection.SeriesRemainder = strconv.FormatUint(options.SeriesRemainder, 10)
	}
	manifest := Manifest{
		Format: "betterpulse-prometheus-tsdb-v1", Complete: true, WholeSourceComplete: !selection.Restricted,
		Selection: selection, Kinds: map[string]string{}, EmittedKinds: map[string]string{},
		EmittedSeries: "0", EmittedRecords: "0", EmittedSamples: "0",
	}
	if options.NDJSON && output == nil {
		return Manifest{}, errors.New("NDJSON export requires a staging writer")
	}
	var written *countingWriter
	if options.NDJSON {
		written = &countingWriter{Writer: output}
		output = written
	} else {
		output = nil
	}
	selected := make(map[string]struct{}, len(options.ULIDs))
	for _, ulid := range options.ULIDs {
		selected[ulid] = struct{}{}
	}
	included := map[string]bool{}
	seen := map[string]int{}
	candidates := []blockCandidate{}
	emittedSeries := map[string]bool{}
	foundBlocks := 0
	for _, root := range options.Roots {
		if err := rejectSymlinks(root); err != nil {
			return Manifest{}, err
		}
		state, err := sourceState(root)
		if err != nil {
			return Manifest{}, err
		}
		manifest.SourceStates = append(manifest.SourceStates, state)
		if !state.Complete {
			manifest.Complete = false
			manifest.WholeSourceComplete = false
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return Manifest{}, fmt.Errorf("read TSDB root %q: %w", root, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(root, entry.Name())
			if isRuntimeDirectory(entry.Name()) {
				continue
			}
			meta, err := readBlockMeta(path)
			if err != nil {
				return Manifest{}, fmt.Errorf("block candidate %q: %w", path, err)
			}
			foundBlocks++
			fingerprint, err := directorySHA256(path)
			if err != nil {
				return Manifest{}, err
			}
			if existing, ok := seen[meta.ULID]; ok {
				if candidates[existing].fingerprint != fingerprint {
					return Manifest{}, fmt.Errorf("conflicting duplicate block ULID %s", meta.ULID)
				}
				candidates[existing].provenance = append(candidates[existing].provenance, path)
				continue
			}
			seen[meta.ULID] = len(candidates)
			candidates = append(candidates, blockCandidate{meta: meta, path: path, fingerprint: fingerprint, provenance: []string{path}})
		}
	}
	if foundBlocks == 0 {
		return Manifest{}, errors.New("TSDB root contains no compacted blocks")
	}
	if err := validateBlockCandidates(candidates); err != nil {
		return Manifest{}, err
	}
	for _, candidate := range candidates {
		meta := candidate.meta
		if len(selected) > 0 {
			if _, ok := selected[meta.ULID]; !ok {
				continue
			}
		}
		if options.MinTime != nil && meta.MaxTime < *options.MinTime {
			continue
		}
		if options.MaxTime != nil && meta.MinTime > *options.MaxTime {
			continue
		}
		block, emitted, err := exportBlock(ctx, candidate.path, candidate.fingerprint, output, options, &manifest, emittedSeries)
		if err != nil {
			return Manifest{}, err
		}
		block.Provenance = candidate.provenance
		included[block.ULID] = true
		manifest.Blocks = append(manifest.Blocks, block)
		addCounts(manifest.Kinds, block.Kinds)
		manifest.EmittedRecords = add(manifest.EmittedRecords, emitted.records)
		manifest.EmittedSamples = add(manifest.EmittedSamples, emitted.samples)
	}
	var missing []string
	for ulid := range selected {
		if !included[ulid] {
			missing = append(missing, ulid)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return Manifest{}, fmt.Errorf("requested block ULIDs were not included: %s", strings.Join(missing, ", "))
	}
	sort.Slice(manifest.Blocks, func(i, j int) bool { return manifest.Blocks[i].ULID < manifest.Blocks[j].ULID })
	if written != nil {
		manifest.ExportBytes = strconv.FormatInt(written.n, 10)
	}
	if options.RequireComplete && !manifest.Complete {
		return Manifest{}, errors.New("TSDB has excluded WAL, WBL, head, or exemplar data")
	}
	return manifest, nil
}

func capString(value int64) string {
	if value == 0 {
		return ""
	}
	return strconv.FormatInt(value, 10)
}

type countingWriter struct {
	io.Writer
	n int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.n += int64(n)
	return n, err
}

type emittedCounts struct{ records, samples int64 }

func exportBlock(ctx context.Context, path, fingerprint string, output io.Writer, options Options, manifest *Manifest, emittedSeries map[string]bool) (Block, emittedCounts, error) {
	b, err := tsdb.OpenBlock(nil, path, nil, nil)
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("open block %q: %w", path, err)
	}
	defer closeReadOnly(b)
	block := Block{ULID: b.Meta().ULID.String(), ContentSHA256: fingerprint, MinTime: strconv.FormatInt(b.MinTime(), 10), MaxTime: strconv.FormatInt(b.MaxTime(), 10), Bytes: strconv.FormatInt(b.Size(), 10), Kinds: map[string]string{}}
	ir, err := b.Index()
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("block %s index: %w", block.ULID, err)
	}
	defer closeReadOnly(ir)
	cr, err := b.Chunks()
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("block %s chunks: %w", block.ULID, err)
	}
	defer closeReadOnly(cr)
	tr, err := b.Tombstones()
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("block %s tombstones: %w", block.ULID, err)
	}
	defer closeReadOnly(tr)
	block.TombstoneEntries = strconv.FormatUint(tr.Total(), 10)
	k, v := index.AllPostingsKey()
	postings, err := ir.Postings(ctx, k, v)
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("block %s postings: %w", block.ULID, err)
	}
	var builder labels.ScratchBuilder
	var emitted emittedCounts
	previousRecords, err := strconv.ParseInt(manifest.EmittedRecords, 10, 64)
	if err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("read accumulated record count: %w", err)
	}
	for postings.Next() {
		if err := ctx.Err(); err != nil {
			return Block{}, emittedCounts{}, err
		}
		ref := postings.At()
		var metasReal []chunks.Meta
		builder.Reset()
		if err := ir.Series(ref, &builder, &metasReal); err != nil {
			return Block{}, emittedCounts{}, fmt.Errorf("block %s series %d: %w", block.ULID, ref, err)
		}
		seriesLabels := tuples(builder.Labels())
		seriesID := identity(seriesLabels)
		selectedSeries := true
		if options.SeriesModulus > 0 {
			remainder, err := seriesSelectionRemainder(seriesID, options.SeriesModulus)
			if err != nil {
				return Block{}, emittedCounts{}, err
			}
			selectedSeries = remainder == options.SeriesRemainder
		}
		intervals, err := tr.Get(ref)
		if err != nil {
			return Block{}, emittedCounts{}, fmt.Errorf("block %s tombstones for series %s: %w", block.ULID, seriesID, err)
		}
		for _, meta := range metasReal {
			chunk, iterable, err := cr.ChunkOrIterable(meta)
			if err != nil || iterable != nil || chunk == nil {
				return Block{}, emittedCounts{}, fmt.Errorf("block %s chunk %d: unsupported or corrupt chunk: %w", block.ULID, meta.Ref, err)
			}
			if !chunkenc.IsValidEncoding(chunk.Encoding()) {
				return Block{}, emittedCounts{}, fmt.Errorf("block %s chunk %d: unsupported encoding %d", block.ULID, meta.Ref, chunk.Encoding())
			}
			samples, physical, logical, err := inspectChunk(chunk, intervals, options.SampleStart, options.SampleEnd)
			if err != nil {
				return Block{}, emittedCounts{}, fmt.Errorf("block %s chunk %d: %w", block.ULID, meta.Ref, err)
			}
			block.PhysicalSamples = add(block.PhysicalSamples, physical)
			block.LogicalSamples = add(block.LogicalSamples, logical)
			for _, s := range samples {
				block.Kinds[s.Kind] = add(block.Kinds[s.Kind], 1)
			}
			mayEmit := selectedSeries && output != nil && len(samples) > 0 && (options.MaxRecords == 0 || previousRecords+emitted.records < options.MaxRecords)
			if mayEmit && !emittedSeries[seriesID] && options.MaxSeries > 0 && int64(len(emittedSeries)) >= options.MaxSeries {
				mayEmit = false
			}
			if mayEmit {
				if !emittedSeries[seriesID] {
					emittedSeries[seriesID] = true
					manifest.EmittedSeries = add(manifest.EmittedSeries, 1)
				}
				raw, err := json.Marshal(record{Type: "chunk", ULID: block.ULID, ChunkRef: strconv.FormatUint(uint64(meta.Ref), 10), Provenance: []string{path}, SeriesID: seriesID, Labels: seriesLabels, Encoding: chunk.Encoding().String(), RawChunkBase64: base64.StdEncoding.EncodeToString(chunk.Bytes()), Samples: samples, Tombstones: intervalsForJSON(intervals), Physical: strconv.FormatInt(physical, 10), Logical: strconv.FormatInt(logical, 10)})
				if err != nil {
					return Block{}, emittedCounts{}, err
				}
				if _, err := output.Write(append(raw, '\n')); err != nil {
					return Block{}, emittedCounts{}, err
				}
				emitted.records++
				emitted.samples += int64(len(samples))
				for _, sample := range samples {
					manifest.EmittedKinds[sample.Kind] = add(manifest.EmittedKinds[sample.Kind], 1)
				}
			}
		}
	}
	if err := postings.Err(); err != nil {
		return Block{}, emittedCounts{}, fmt.Errorf("block %s postings: %w", block.ULID, err)
	}
	block.EmittedRecords = strconv.FormatInt(emitted.records, 10)
	block.EmittedSamples = strconv.FormatInt(emitted.samples, 10)
	return block, emitted, nil
}

func seriesSelectionRemainder(seriesID string, modulus uint64) (uint64, error) {
	if modulus == 0 {
		return 0, errors.New("series modulus must be nonzero")
	}
	if len(seriesID) < 16 {
		return 0, errors.New("invalid stable series identity")
	}
	value, err := strconv.ParseUint(seriesID[:16], 16, 64)
	if err != nil {
		return 0, fmt.Errorf("parse stable series identity: %w", err)
	}
	return value % modulus, nil
}

func inspectChunk(chunk chunkenc.Chunk, intervals tombstones.Intervals, start, end *int64) ([]sample, int64, int64, error) {
	it := chunk.Iterator(nil)
	var samples []sample
	var physical, logical int64
	for kind := it.Next(); kind != chunkenc.ValNone; kind = it.Next() {
		physical++
		var timestamp, startTimestamp int64
		s := sample{Kind: kind.String()}
		switch kind {
		case chunkenc.ValFloat:
			var value float64
			timestamp, value = it.At()
			s.Float64Bits = strconv.FormatUint(math.Float64bits(value), 10)
		case chunkenc.ValHistogram:
			var histogramValue *histogram.Histogram
			timestamp, histogramValue = it.AtHistogram(nil)
			payload, err := encodeHistogramPayload(timestamp, it.AtST(), histogramValue)
			if err != nil {
				return nil, 0, 0, err
			}
			s.TypedPayloadBase64 = base64.StdEncoding.EncodeToString(payload)
		case chunkenc.ValFloatHistogram:
			var histogramValue *histogram.FloatHistogram
			timestamp, histogramValue = it.AtFloatHistogram(nil)
			payload, err := encodeFloatHistogramPayload(timestamp, it.AtST(), histogramValue)
			if err != nil {
				return nil, 0, 0, err
			}
			s.TypedPayloadBase64 = base64.StdEncoding.EncodeToString(payload)
		default:
			return nil, 0, 0, fmt.Errorf("unsupported sample type %d", kind)
		}
		startTimestamp = it.AtST()
		s.Timestamp = strconv.FormatInt(timestamp, 10)
		s.StartTimestamp = strconv.FormatInt(startTimestamp, 10)
		s.Deleted = deleted(intervals, timestamp)
		s.Ordinal = strconv.FormatInt(physical-1, 10)
		if start == nil || (timestamp >= *start && timestamp < *end) {
			samples = append(samples, s)
		}
		if !s.Deleted {
			logical++
		}
	}
	if err := it.Err(); err != nil {
		return nil, 0, 0, err
	}
	return samples, physical, logical, nil
}

func encodeHistogramPayload(timestamp, startTimestamp int64, value *histogram.Histogram) ([]byte, error) {
	if value == nil {
		return nil, errors.New("nil histogram sample")
	}
	encoder := tsdbrecord.Encoder{EnableSTStorage: true}
	encoded, remaining := encoder.HistogramSamples([]tsdbrecord.RefHistogramSample{{T: timestamp, ST: startTimestamp, H: value}}, nil)
	if len(remaining) != 0 {
		return nil, errors.New("histogram payload was not encoded")
	}
	return encoded, nil
}

func encodeFloatHistogramPayload(timestamp, startTimestamp int64, value *histogram.FloatHistogram) ([]byte, error) {
	if value == nil {
		return nil, errors.New("nil float histogram sample")
	}
	encoder := tsdbrecord.Encoder{EnableSTStorage: true}
	encoded, remaining := encoder.FloatHistogramSamples([]tsdbrecord.RefFloatHistogramSample{{T: timestamp, ST: startTimestamp, FH: value}}, nil)
	if len(remaining) != 0 {
		return nil, errors.New("float histogram payload was not encoded")
	}
	return encoded, nil
}

func deleted(intervals tombstones.Intervals, timestamp int64) bool {
	for _, i := range intervals {
		if timestamp >= i.Mint && timestamp <= i.Maxt {
			return true
		}
	}
	return false
}
func intervalsForJSON(input tombstones.Intervals) []interval {
	output := make([]interval, 0, len(input))
	for _, value := range input {
		output = append(output, interval{MinTime: strconv.FormatInt(value.Mint, 10), MaxTime: strconv.FormatInt(value.Maxt, 10)})
	}
	return output
}
func tuples(ls labels.Labels) []labelTuple {
	out := make([]labelTuple, 0)
	ls.Range(func(l labels.Label) {
		out = append(out, labelTuple{Name: l.Name, Value: l.Value})
	})
	return out
}
func identity(ls []labelTuple) string {
	h := sha256.New()
	for _, l := range ls {
		// hash.Hash writes never fail.
		_, _ = fmt.Fprintf(h, "%d:%s%d:%s", len(l.Name), l.Name, len(l.Value), l.Value)
	}
	return hex.EncodeToString(h.Sum(nil))
}
func add(current string, n int64) string {
	value, _ := strconv.ParseInt(current, 10, 64)
	return strconv.FormatInt(value+n, 10)
}
func addCounts(destination, source map[string]string) {
	for k, v := range source {
		n, _ := strconv.ParseInt(v, 10, 64)
		destination[k] = add(destination[k], n)
	}
}

func sourceState(root string) (SourceState, error) {
	if err := rejectSymlinks(root); err != nil {
		return SourceState{}, err
	}
	state := SourceState{Root: root, Complete: true}
	var err error
	state.WALFiles, state.WALBytes, err = fileInventory(filepath.Join(root, "wal"))
	if err != nil {
		return state, err
	}
	state.HeadChunkFiles, state.HeadChunkBytes, err = fileInventory(filepath.Join(root, "chunks_head"))
	if err != nil {
		return state, err
	}
	state.WBLFiles, state.WBLBytes, err = fileInventory(filepath.Join(root, "wbl"))
	if err != nil {
		return state, err
	}
	state.ExemplarFiles, state.ExemplarBytes, err = fileInventory(filepath.Join(root, "exemplars"))
	if err != nil {
		return state, err
	}
	if state.WALFiles != "0" || state.HeadChunkFiles != "0" || state.WBLFiles != "0" || state.ExemplarFiles != "0" {
		state.Complete = false
		state.ExcludedMessage = "WAL, WBL, head, or exemplar files inventoried but excluded; no live recovery or repair was attempted"
	}
	return state, nil
}

type blockMeta struct {
	ULID       string `json:"ulid"`
	MinTime    int64  `json:"minTime"`
	MaxTime    int64  `json:"maxTime"`
	Compaction struct {
		Sources []string `json:"sources"`
		Parents []struct {
			ULID string `json:"ulid"`
		} `json:"parents"`
	} `json:"compaction"`
}

type blockCandidate struct {
	meta        blockMeta
	path        string
	fingerprint string
	provenance  []string
}

func validateBlockCandidates(candidates []blockCandidate) error {
	byID := make(map[string]blockCandidate, len(candidates))
	for _, candidate := range candidates {
		if candidate.meta.MinTime >= candidate.meta.MaxTime {
			return fmt.Errorf("invalid half-open block interval: %s [%d,%d)", candidate.meta.ULID, candidate.meta.MinTime, candidate.meta.MaxTime)
		}
		byID[candidate.meta.ULID] = candidate
	}
	ancestorOwners := map[string]string{}
	for _, candidate := range candidates {
		for _, source := range candidate.meta.Compaction.Sources {
			if source == candidate.meta.ULID {
				continue
			}
			if owner, ok := ancestorOwners[source]; ok && owner != candidate.meta.ULID {
				return fmt.Errorf("shared compaction source ancestor %s in blocks %s and %s", source, owner, candidate.meta.ULID)
			}
			ancestorOwners[source] = candidate.meta.ULID
			if other, ok := byID[source]; ok {
				return fmt.Errorf("compaction source collision: block %s [%d,%d) and source %s [%d,%d) are both present", candidate.meta.ULID, candidate.meta.MinTime, candidate.meta.MaxTime, other.meta.ULID, other.meta.MinTime, other.meta.MaxTime)
			}
		}
		for _, parent := range candidate.meta.Compaction.Parents {
			if parent.ULID == candidate.meta.ULID {
				continue
			}
			if owner, ok := ancestorOwners[parent.ULID]; ok && owner != candidate.meta.ULID {
				return fmt.Errorf("shared compaction parent ancestor %s in blocks %s and %s", parent.ULID, owner, candidate.meta.ULID)
			}
			ancestorOwners[parent.ULID] = candidate.meta.ULID
			if other, ok := byID[parent.ULID]; ok {
				return fmt.Errorf("compaction parent collision: block %s [%d,%d) and parent %s [%d,%d) are both present", candidate.meta.ULID, candidate.meta.MinTime, candidate.meta.MaxTime, other.meta.ULID, other.meta.MinTime, other.meta.MaxTime)
			}
		}
	}
	sorted := append([]blockCandidate(nil), candidates...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].meta.MinTime != sorted[j].meta.MinTime {
			return sorted[i].meta.MinTime < sorted[j].meta.MinTime
		}
		return sorted[i].meta.ULID < sorted[j].meta.ULID
	})
	for i := 1; i < len(sorted); i++ {
		if sorted[i].meta.MinTime < sorted[i-1].meta.MaxTime {
			return fmt.Errorf("overlapping blocks: %s [%d,%d) and %s [%d,%d)", sorted[i-1].meta.ULID, sorted[i-1].meta.MinTime, sorted[i-1].meta.MaxTime, sorted[i].meta.ULID, sorted[i].meta.MinTime, sorted[i].meta.MaxTime)
		}
	}
	return nil
}

func readBlockMeta(path string) (blockMeta, error) {
	f, err := os.Open(filepath.Join(path, "meta.json"))
	if err != nil {
		return blockMeta{}, err
	}
	defer closeReadOnly(f)
	var meta blockMeta
	if err := json.NewDecoder(f).Decode(&meta); err != nil {
		return blockMeta{}, err
	}
	if meta.ULID == "" {
		return blockMeta{}, errors.New("meta.json has no ULID")
	}
	return meta, nil
}
func isRuntimeDirectory(name string) bool {
	return name == "wal" || name == "wbl" || name == "chunks_head" || name == "exemplars"
}
func fileInventory(path string) (string, string, error) {
	var files, bytes int64
	err := filepath.WalkDir(path, func(_ string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files++
		bytes += info.Size()
		return nil
	})
	if os.IsNotExist(err) {
		return "0", "0", nil
	}
	return strconv.FormatInt(files, 10), strconv.FormatInt(bytes, 10), err
}
func directorySHA256(root string) (string, error) {
	if err := rejectSymlinks(root); err != nil {
		return "", err
	}
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		rel, _ := filepath.Rel(root, path)
		// hash.Hash writes never fail.
		_, _ = fmt.Fprintf(h, "%d:%s", len(rel), rel)
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		if _, err = io.Copy(h, f); err != nil {
			if closeErr := f.Close(); closeErr != nil {
				return "", errors.Join(err, closeErr)
			}
			return "", err
		}
		if err = f.Close(); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func rejectSymlinks(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("symbolic link is not allowed: %s", root)
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link is not allowed: %s", path)
		}
		return nil
	})
}

func closeReadOnly(closer io.Closer) {
	// Archive inputs are opened read-only; a close error cannot alter the source.
	if err := closer.Close(); err != nil {
		return
	}
}
