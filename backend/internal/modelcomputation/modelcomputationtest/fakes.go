// Package modelcomputationtest has in-memory stand-ins for what a modelcomputation.Job uses, for
// the tests of the job and of each kind's computation.
package modelcomputationtest

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
)

// BucketURL is where Files stores objects: a URI under it is stored at the rest of the URI.
const BucketURL = "https://bucket.example.org/"

// PinnedVersion is the cctbx version Checker accepts.
const PinnedVersion = "2026.10"

// Queue hands out its claims once and records what the job did with them: Claims to ClaimDue, and
// ModelClaims to ClaimModelDue by model. A claim of a model in Superseded no longer holds its row.
type Queue struct {
	Claims      []models.ModelComputationClaim
	ModelClaims map[string]models.ModelComputationClaim
	// Leases are the leases the job claimed with.
	Leases     []time.Duration
	Added      int
	Due        int64
	CountRows  []models.ModelComputationCount
	Finished   map[string]models.ModelComputationResult
	Retried    map[string]time.Time
	Deferred   map[string]time.Time
	Details    map[string]string
	Superseded map[string]bool
}

func NewQueue(claims ...models.ModelComputationClaim) *Queue {
	return &Queue{
		Claims:      claims,
		ModelClaims: map[string]models.ModelComputationClaim{},
		Finished:    map[string]models.ModelComputationResult{},
		Retried:     map[string]time.Time{},
		Deferred:    map[string]time.Time{},
		Details:     map[string]string{},
		Superseded:  map[string]bool{},
	}
}

func (q *Queue) held(claim models.ModelComputationClaim) error {
	if q.Superseded[claim.ModelID] {
		return fmt.Errorf("model %s: %w", claim.ModelID, db.ErrModelComputationClaimSuperseded)
	}
	return nil
}

func (q *Queue) AddDue(context.Context, time.Time) (int64, error) {
	q.Added++
	return int64(len(q.Claims)), nil
}

func (q *Queue) DueCount(context.Context) (int64, error) {
	return q.Due, nil
}

func (q *Queue) ClaimDue(_ context.Context, _ time.Time, limit int, lease time.Duration, _ int) ([]models.ModelComputationClaim, error) {
	q.Leases = append(q.Leases, lease)
	count := min(limit, len(q.Claims))
	claimed := q.Claims[:count]
	q.Claims = q.Claims[count:]
	return claimed, nil
}

func (q *Queue) ClaimModelDue(_ context.Context, modelID string, _ time.Time, lease time.Duration, _ int) ([]models.ModelComputationClaim, error) {
	q.Leases = append(q.Leases, lease)
	claim, ok := q.ModelClaims[modelID]
	if !ok {
		return nil, nil
	}
	delete(q.ModelClaims, modelID)
	return []models.ModelComputationClaim{claim}, nil
}

func (q *Queue) Finish(_ context.Context, claim models.ModelComputationClaim, result models.ModelComputationResult) error {
	if err := result.Validate(); err != nil {
		return err
	}
	if err := q.held(claim); err != nil {
		return err
	}
	q.Finished[claim.ModelID] = result
	return nil
}

func (q *Queue) Retry(_ context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.held(claim); err != nil {
		return err
	}
	q.Retried[claim.ModelID] = retryAt
	q.Details[claim.ModelID] = detail
	return nil
}

func (q *Queue) Defer(_ context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.held(claim); err != nil {
		return err
	}
	q.Deferred[claim.ModelID] = retryAt
	q.Details[claim.ModelID] = detail
	return nil
}

func (q *Queue) Counts(context.Context) ([]models.ModelComputationCount, error) {
	return q.CountRows, nil
}

// Files is a bucket in memory: URIs under BucketURL are stored at the rest of the URI.
type Files struct {
	Objects   map[string][]byte
	OpenErr   error
	UploadErr error
}

func NewFiles() *Files {
	return &Files{Objects: map[string][]byte{}}
}

func (f *Files) StoredKey(uri string) (string, bool) {
	return strings.CutPrefix(uri, BucketURL)
}

func (f *Files) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if f.OpenErr != nil {
		return nil, f.OpenErr
	}
	data, ok := f.Objects[key]
	if !ok {
		return nil, cdn.ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *Files) CopyKey(file cdn.FileUpload) (string, error) {
	return file.EntryID + "/models/" + file.ModelID + "/artifacts/" + file.ArtifactID + "/" + file.OriginalFilename, nil
}

func (f *Files) NewWriter(_ context.Context, key string) (cdn.ObjectWriter, error) {
	if f.UploadErr != nil {
		return nil, f.UploadErr
	}
	return &objectWriter{files: f, key: key}, nil
}

func (f *Files) URL(key string) (string, error) {
	return BucketURL + key, nil
}

type objectWriter struct {
	files *Files
	key   string
	data  bytes.Buffer
}

func (w *objectWriter) Write(data []byte) (int, error) { return w.data.Write(data) }
func (w *objectWriter) Abort() error                   { return nil }
func (w *objectWriter) Complete() error {
	w.files.Objects[w.key] = w.data.Bytes()
	return nil
}

// Checker accepts an image whose cctbx is PinnedVersion.
type Checker struct {
	Version string
	Script  string
}

func (c *Checker) CheckVersion(_ context.Context, script string) (mmtbx.Identity, error) {
	c.Script = script
	if c.Version != PinnedVersion {
		return mmtbx.Identity{}, mmtbx.ErrVersion
	}
	return mmtbx.Identity{
		Software: mmtbx.Software{Name: "cctbx", Version: c.Version},
		Script:   mmtbx.Script{Name: script, Version: "1", SHA256: strings.Repeat("c", 64)},
	}, nil
}

// Writer records the changes it is given and returns its outcome.
type Writer struct {
	Changes []revisions.ComputedChange
	Outcome revisions.ComputedOutcome
	Err     error
}

func (w *Writer) Write(_ context.Context, change revisions.ComputedChange) (revisions.ComputedOutcome, error) {
	w.Changes = append(w.Changes, change)
	return w.Outcome, w.Err
}

// Gzipped is text gzipped.
func Gzipped(t *testing.T, text string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := writer.Write([]byte(text))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buffer.Bytes()
}
