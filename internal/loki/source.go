package archive

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/storage/chunk"
	chunkclient "github.com/grafana/loki/v3/pkg/storage/chunk/client"
	storageconfig "github.com/grafana/loki/v3/pkg/storage/config"
	lokitsdb "github.com/grafana/loki/v3/pkg/storage/stores/shipper/indexshipper/tsdb"
	index "github.com/grafana/loki/v3/pkg/storage/stores/shipper/indexshipper/tsdb/index"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
)

const maxInflatedIndexBytes = 4 << 30

func LoadSources(ctx context.Context, tenant string, roots []string, maxChunks int, indexOnly bool) ([]Reference, []string, error) {
	if maxChunks < 1 {
		return nil, nil, fmt.Errorf("--max-chunks must be positive")
	}
	var refs []Reference
	var warnings []string
	for _, root := range roots {
		if err := rejectSymlinks(root); err != nil {
			return nil, warnings, err
		}
		indexRoot := filepath.Join(root, "index")
		if _, err := os.Stat(indexRoot); os.IsNotExist(err) {
			indexRoot = filepath.Join(root, "chunks", "index")
		}
		err := filepath.WalkDir(indexRoot, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("symbolic link is not allowed: %s", path)
			}
			if entry.IsDir() {
				if entry.Name() == "wal" || entry.Name() == "wals" || strings.Contains(entry.Name(), "delete") {
					warnings = append(warnings, "unresolved local state under "+path)
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".tsdb") && !strings.HasSuffix(entry.Name(), ".tsdb.gz") {
				return nil
			}
			found, err := loadIndex(ctx, root, path, tenant, maxChunks-len(refs), indexOnly)
			if err != nil {
				return fmt.Errorf("decode index %s: %w", path, err)
			}
			refs = append(refs, found...)
			return nil
		})
		if err != nil {
			return nil, warnings, err
		}
		if _, err := os.Stat(filepath.Join(root, "chunks")); err != nil {
			warnings = append(warnings, "chunks directory unavailable under "+root)
		} else if orphan, err := hasOrphanChunks(root, refs); err != nil {
			return nil, warnings, err
		} else if orphan {
			warnings = append(warnings, "orphan chunks are not reconciled under "+filepath.Join(root, "chunks"))
		}
	}
	return refs, warnings, nil
}

func loadIndex(ctx context.Context, root, path, fallbackTenant string, limit int, indexOnly bool) ([]Reference, error) {
	if limit < 1 {
		return nil, fmt.Errorf("chunk selection limit reached")
	}
	indexPath, cleanup, err := inflateIndex(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	idx, _, err := lokitsdb.NewTSDBIndexFromFile(indexPath)
	if err != nil {
		return nil, err
	}
	from, through := model.Time(0), model.Time(math.MaxInt64)
	var refs []Reference
	var callbackErr error
	err = idx.ForSeries(ctx, fallbackTenant, nil, from, through, func(series labels.Labels, fp model.Fingerprint, metas []index.ChunkMeta) bool {
		tenant, cleanSeries, tenantErr := normaliseTenant(series, fallbackTenant)
		if tenantErr != nil {
			callbackErr = tenantErr
			return true
		}
		seriesLabels := labelsFrom(cleanSeries)
		for _, meta := range metas {
			if len(refs) == limit {
				callbackErr = fmt.Errorf("chunk selection limit reached")
				return true
			}
			ref := chunk.Chunk{ChunkRef: logproto.ChunkRef{UserID: tenant, Fingerprint: uint64(fp), From: meta.From(), Through: meta.Through(), Checksum: meta.Checksum}, Metric: cleanSeries}
			key := v13Schema.ExternalKey(ref.ChunkRef)
			objectRelative := filepath.FromSlash(chunkclient.FSEncoder(v13Schema, ref))
			objectPath := filepath.Join(root, "chunks", objectRelative)
			reference := Reference{
				Tenant: tenant, ExternalKey: key, Labels: seriesLabels, IndexEntries: int(meta.Entries),
				IndexFromMS: int64(meta.From()), IndexToMS: int64(meta.Through()), ObjectPath: objectPath,
			}
			if !indexOnly {
				reference.Open = func() (io.ReadCloser, error) { return openChunk(root, filepath.Join("chunks", objectRelative)) }
			}
			refs = append(refs, reference)
		}
		return false
	}, labels.MustNewMatcher(labels.MatchEqual, "", ""))
	if closeErr := idx.Close(); closeErr != nil {
		return nil, closeErr
	}
	if callbackErr != nil {
		return nil, callbackErr
	}
	return refs, err
}

func openChunk(archiveRoot, objectRelative string) (io.ReadCloser, error) {
	root, err := os.OpenRoot(archiveRoot)
	if err != nil {
		return nil, err
	}
	file, openErr := root.Open(objectRelative)
	closeErr := root.Close()
	if openErr != nil {
		return nil, openErr
	}
	if closeErr != nil {
		_ = file.Close()
		return nil, closeErr
	}
	return file, nil
}

func hasOrphanChunks(root string, refs []Reference) (bool, error) {
	referenced := map[string]bool{}
	for _, ref := range refs {
		if ref.ObjectPath != "" {
			referenced[ref.ObjectPath] = true
		}
	}
	orphan := false
	err := filepath.WalkDir(filepath.Join(root, "chunks"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Join(root, "chunks", "index") {
			return filepath.SkipDir
		}
		if !entry.IsDir() && !referenced[path] {
			orphan = true
		}
		return nil
	})
	return orphan, err
}

func inflateIndex(path string) (string, func(), error) {
	if !strings.HasSuffix(path, ".gz") {
		return path, func() {}, nil
	}
	source, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer closeReadOnly(source)
	reader, err := gzip.NewReader(source)
	if err != nil {
		return "", nil, err
	}
	defer closeReadOnly(reader)
	temporaryDir, err := os.MkdirTemp("", "loki-tsdb-")
	if err != nil {
		return "", nil, err
	}
	temporaryPath := filepath.Join(temporaryDir, strings.TrimSuffix(filepath.Base(path), ".gz"))
	temporary, err := os.OpenFile(temporaryPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		cleanupTemporaryDir(temporaryDir)
		return "", nil, err
	}
	written, err := io.Copy(temporary, io.LimitReader(reader, maxInflatedIndexBytes+1))
	closeErr := temporary.Close()
	if err != nil || closeErr != nil || written > maxInflatedIndexBytes {
		cleanupTemporaryDir(temporaryDir)
		if err != nil {
			return "", nil, err
		}
		if closeErr != nil {
			return "", nil, closeErr
		}
		return "", nil, fmt.Errorf("inflated index exceeds %d bytes", maxInflatedIndexBytes)
	}
	return temporaryPath, func() { cleanupTemporaryDir(temporaryDir) }, nil
}

func closeReadOnly(closer io.Closer) {
	// Close errors from read-only archive inputs cannot change source data.
	if err := closer.Close(); err != nil {
		return
	}
}

func cleanupTemporaryDir(path string) {
	// This removes only the reader's freshly created temporary directory.
	if err := os.RemoveAll(path); err != nil {
		return
	}
}

func rejectSymlinks(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("symbolic link is not allowed: %s", root)
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link is not allowed: %s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular source entry is not allowed: %s", path)
		}
		return nil
	})
}

func normaliseTenant(series labels.Labels, fallback string) (string, labels.Labels, error) {
	tenant := fallback
	result := labels.NewScratchBuilder(series.Len())
	series.Range(func(label labels.Label) {
		if label.Name == "__loki_tenant__" {
			tenant = label.Value
		} else {
			result.Add(label.Name, label.Value)
		}
	})
	if tenant == "" {
		return "", labels.EmptyLabels(), fmt.Errorf("single-tenant index requires --tenant")
	}
	if !validTenant(tenant) {
		return "", labels.EmptyLabels(), fmt.Errorf("invalid tenant %q", tenant)
	}
	return tenant, result.Labels(), nil
}

func validTenant(tenant string) bool {
	return tenant != "." && tenant != ".." && !strings.ContainsAny(tenant, `/\\`)
}

var v13Schema = storageconfig.SchemaConfig{Configs: []storageconfig.PeriodConfig{{From: storageconfig.DayTime{Time: model.Time(0)}, IndexType: "tsdb", ObjectType: "filesystem", Schema: "v13"}}}

func labelsFrom(values labels.Labels) []Label {
	result := make([]Label, 0, values.Len())
	values.Range(func(value labels.Label) { result = append(result, Label{Name: value.Name, Value: value.Value}) })
	return ordered(result)
}
