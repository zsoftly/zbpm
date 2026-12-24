// Package archive scans restored Loki filesystem chunks without contacting Loki.
package archive

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/grafana/loki/pkg/push"
	"github.com/grafana/loki/v3/pkg/chunkenc"
	"github.com/grafana/loki/v3/pkg/logproto"
	logql "github.com/grafana/loki/v3/pkg/logql/log"
	"github.com/grafana/loki/v3/pkg/storage/chunk"
	"github.com/prometheus/prometheus/model/labels"
)

const maxEncodedChunkBytes = 64 << 20

// Reference is one index reference and the exact object bytes it resolves to.
type Reference struct {
	Tenant       string
	Labels       []Label
	ExternalKey  string
	Open         func() (io.ReadCloser, error)
	ObjectPath   string
	IndexEntries int
	IndexFromMS  int64
	IndexToMS    int64
}

// Label retains Loki's canonical label order in exported output.
type Label struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Record is the lossless NDJSON wire format. Lines are always base64 encoded so
// invalid UTF-8 survives a JSON round trip.
type Record struct {
	Tenant              string  `json:"tenant"`
	Labels              []Label `json:"labels"`
	TimestampNanosecond string  `json:"timestamp_nanosecond"`
	LineEncoding        string  `json:"line_encoding"`
	LineBase64          string  `json:"line_base64"`
	StructuredMetadata  []Label `json:"structured_metadata"`
	ChunkID             string  `json:"chunk_id"`
	EntryOrdinal        int     `json:"entry_ordinal"`
}

// Summary intentionally separates index metadata from decoded records.
type Summary struct {
	ReferencedChunks int            `json:"referenced_chunks"`
	UniqueChunks     int            `json:"unique_chunks"`
	IndexEntries     int            `json:"index_entries"`
	IndexFromMS      int64          `json:"index_from_ms"`
	IndexToMS        int64          `json:"index_to_ms"`
	ActualEntries    int            `json:"actual_entries"`
	RawBytes         int64          `json:"raw_bytes"`
	TypeCounts       map[string]int `json:"type_counts"`
	Complete         bool           `json:"complete"`
	Warnings         []string       `json:"warnings"`
}

// IndexOnly reports the exact index metadata without opening chunk objects.
// It is intentionally incomplete and cannot verify chunk bytes or records.
func IndexOnly(refs []Reference) (Summary, error) {
	summary := Summary{TypeCounts: map[string]int{}, Complete: false, Warnings: []string{"index-only: chunk bytes and decoded records were not verified"}}
	seen := map[string]int{}
	for index, ref := range refs {
		summary.ReferencedChunks++
		identity := ref.Tenant + "\x00" + ref.ExternalKey
		if prior, ok := seen[identity]; ok {
			if !sameIndexMetadata(refs[prior], ref) {
				return summary, fmt.Errorf("inconsistent index metadata for chunk %q", ref.ExternalKey)
			}
			continue
		}
		seen[identity] = index
		summary.countIndexedChunk(ref)
	}
	return summary, nil
}

func sameIndexMetadata(left, right Reference) bool {
	return left.Tenant == right.Tenant && left.IndexEntries == right.IndexEntries &&
		left.IndexFromMS == right.IndexFromMS && left.IndexToMS == right.IndexToMS &&
		slices.Equal(left.Labels, right.Labels)
}

func (summary *Summary) countIndexedChunk(ref Reference) {
	if summary.UniqueChunks == 0 || ref.IndexFromMS < summary.IndexFromMS {
		summary.IndexFromMS = ref.IndexFromMS
	}
	if summary.UniqueChunks == 0 || ref.IndexToMS > summary.IndexToMS {
		summary.IndexToMS = ref.IndexToMS
	}
	summary.UniqueChunks++
	summary.IndexEntries += ref.IndexEntries
}

// Scan decodes each unique raw object. Repeated identical references are safe;
// conflicting bytes for an external key are a hard failure.
func Scan(ctx context.Context, refs []Reference, out io.Writer) (Summary, error) {
	summary := Summary{TypeCounts: map[string]int{}, Complete: true}
	type verifiedReference struct {
		index  int
		digest [sha256.Size]byte
	}
	seen := map[string]verifiedReference{}
	for index, ref := range refs {
		summary.ReferencedChunks++
		if ref.Open == nil {
			return summary, fmt.Errorf("missing referenced chunk %q", ref.ExternalKey)
		}
		raw, err := readChunk(ctx, ref)
		if err != nil {
			return summary, fmt.Errorf("missing referenced chunk %q: %w", ref.ExternalKey, err)
		}
		digest := sha256.Sum256(raw)
		identity := ref.Tenant + "\x00" + ref.ExternalKey
		if prior, ok := seen[identity]; ok {
			if !sameIndexMetadata(refs[prior.index], ref) {
				return summary, fmt.Errorf("inconsistent index metadata for chunk %q", ref.ExternalKey)
			}
			if prior.digest != digest {
				return summary, fmt.Errorf("byte conflict for chunk %q", ref.ExternalKey)
			}
			continue
		}
		seen[identity] = verifiedReference{index: index, digest: digest}
		summary.countIndexedChunk(ref)
		summary.RawBytes += int64(len(raw))
		if err := decodeReference(ctx, ref, raw, out, &summary); err != nil {
			return summary, fmt.Errorf("chunk %q: %w", ref.ExternalKey, err)
		}
	}
	return summary, nil
}

func readChunk(ctx context.Context, ref Reference) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := ref.Open()
	if err != nil {
		return nil, err
	}
	// A restored archive is untrusted; cap one encoded chunk before decoding it.
	data, readErr := io.ReadAll(io.LimitReader(r, maxEncodedChunkBytes+1))
	if closeErr := r.Close(); closeErr != nil && readErr == nil {
		return nil, closeErr
	}
	if readErr != nil {
		return nil, readErr
	}
	if len(data) > maxEncodedChunkBytes {
		return nil, fmt.Errorf("encoded chunk exceeds %d bytes", maxEncodedChunkBytes)
	}
	return data, nil
}

func decodeReference(ctx context.Context, ref Reference, raw []byte, out io.Writer, summary *Summary) error {
	if err := validateLabels(ref.Labels); err != nil {
		return err
	}
	chk, err := chunk.ParseExternalKey(ref.Tenant, ref.ExternalKey)
	if err != nil {
		return fmt.Errorf("parse external key: %w", err)
	}
	if err := chk.Decode(chunk.NewDecodeContext(), raw); err != nil {
		return fmt.Errorf("decode and crc verification: %w", err)
	}
	if !sameLabels(ref.Labels, labelsFrom(chk.Metric)) {
		return fmt.Errorf("decoded chunk labels differ from index labels")
	}
	facade, ok := chk.Data.(*chunkenc.Facade)
	if !ok {
		return fmt.Errorf("unsupported decoded chunk data %T", chk.Data)
	}
	from, through := facade.Bounds()
	to := inclusiveEnd(through)
	it, err := facade.LokiChunk().Iterator(ctx, from, to, logproto.FORWARD, logql.NewNoopPipeline().ForStream(labels.EmptyLabels()))
	if err != nil {
		return fmt.Errorf("create iterator: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			closeReadOnly(it)
		}
	}()
	actual := 0
	for ordinal := 0; it.Next(); ordinal++ {
		entry := it.At()
		record := Record{
			Tenant: ref.Tenant, Labels: ordered(ref.Labels), TimestampNanosecond: fmt.Sprintf("%d", entry.Timestamp.UnixNano()),
			LineEncoding: "base64", LineBase64: base64.StdEncoding.EncodeToString([]byte(entry.Line)),
			StructuredMetadata: orderedMetadata(entry.StructuredMetadata), ChunkID: ref.ExternalKey, EntryOrdinal: ordinal,
		}
		if !utf8.ValidString(entry.Line) {
			summary.TypeCounts["binary_line"]++
		} else {
			summary.TypeCounts["utf8_line"]++
		}
		if out != nil {
			if err := json.NewEncoder(out).Encode(record); err != nil {
				return fmt.Errorf("write record: %w", err)
			}
		}
		summary.ActualEntries++
		actual++
	}
	if err := it.Err(); err != nil {
		return fmt.Errorf("iterate entries: %w", err)
	}
	closeErr := it.Close()
	closed = true
	if closeErr != nil {
		return fmt.Errorf("close iterator: %w", closeErr)
	}
	if actual != ref.IndexEntries {
		return fmt.Errorf("decoded entry count %d differs from index entry count %d", actual, ref.IndexEntries)
	}
	return nil
}

func sameLabels(left, right []Label) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func inclusiveEnd(t time.Time) time.Time {
	if t.UnixNano() == math.MaxInt64 {
		return t
	}
	return t.Add(time.Nanosecond)
}

func ordered(labels []Label) []Label {
	result := append([]Label(nil), labels...)
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func orderedMetadata(values push.LabelsAdapter) []Label {
	result := make([]Label, 0, len(values))
	for _, value := range values {
		result = append(result, Label{Name: value.Name, Value: value.Value})
	}
	return result
}

func validateLabels(values []Label) error {
	for _, value := range values {
		if !utf8.ValidString(value.Name) || !utf8.ValidString(value.Value) {
			return fmt.Errorf("invalid UTF-8 in label")
		}
	}
	return nil
}
