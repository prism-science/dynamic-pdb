package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	internaljobs "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

const bucketPrefix = "https://bucket.example.org/"

// mmcifWithTwoChains has protein chain A (entity 1, 3 residues in _entity_poly_seq, 2 modeled)
// and protein chain B (entity 2, not in _entity_poly_seq, 1 modeled), and a ligand.
const mmcifWithTwoChains = "data_TEST\nloop_\n_entity_poly_seq.entity_id\n_entity_poly_seq.num\n_entity_poly_seq.mon_id\n" +
	"1 1 ALA\n1 2 GLY\n1 3 LYS\n#\n" +
	"loop_\n_atom_site.group_PDB\n_atom_site.label_comp_id\n_atom_site.label_asym_id\n" +
	"_atom_site.label_entity_id\n_atom_site.label_seq_id\n_atom_site.auth_seq_id\n_atom_site.auth_asym_id\n" +
	"ATOM ALA A 1 1 1 A\nATOM GLY A 1 2 2 A\nATOM SER B 2 1 1 B\nHETATM GOL C 3 . 301 A\n#\n"

// pdbWithSeqres is a PDB-format file with chain A of 4 SEQRES residues, 2 modeled.
const pdbWithSeqres = "SEQRES   1 A    4  ALA GLY LYS SER\n" +
	"ATOM      1  CA  ALA A   1       1.000   2.000   3.000  1.00 20.00           C\n" +
	"ATOM      2  CA  GLY A   2       1.000   2.000   3.000  1.00 20.00           C\n" +
	"TER       3      GLY A   2\n" +
	"END\n"

type failure struct {
	artifactID uuid.UUID
	message    string
	retryAt    *time.Time
}

type savedIndex struct {
	index  SavedIndex
	readAt time.Time
}

type fakeQueue struct {
	claims   []models.CoordinateIndexClaim
	fasta    map[uuid.UUID]models.ModelFileFASTA
	fastaErr error
	saved    map[uuid.UUID]savedIndex
	saveErr  error
	failures []failure
	// recentSince and recentArchive are what AddMissingSince was asked; requeueSince and
	// requeueNow what RequeueForNewEntries was asked.
	recentSince   time.Time
	recentArchive bool
	requeueSince  time.Time
	requeueNow    time.Time
	// pages are the fill's pages, served in order; pageAfter and pageArchive record each request.
	pages       []models.MissingSetsPage
	pageAfter   []uuid.UUID
	pageArchive []bool
	// pendingFill is what HasPendingFill answers.
	pendingFill bool
	maxAttempts int
	// ensembleType is what the save transaction sees of each file's models; saveConformers records
	// whether each save was asked to store conformer counts.
	ensembleType   map[uuid.UUID]bool
	saveConformers []bool
	// conformerPages are the conformer fill's pages, served in order; conformerAfter and
	// conformerVersion record each request.
	conformerPages   []models.RequeuedSetsPage
	conformerAfter   []uuid.UUID
	conformerVersion []string
	// ensembleTypeSince records each RequeueForEnsembleTypeChanges call, depositedFilesSince and
	// depositedFilesRetries each RequeueForDepositedFiles call.
	ensembleTypeSince     []time.Time
	depositedFilesSince   []time.Time
	depositedFilesRetries []models.ResidueMappingRetries
	// deposited is what DepositedFileOf answers for each model file; depositedErr fails it;
	// depositedAsked records each call.
	deposited      map[uuid.UUID]*models.DepositedFile
	depositedErr   error
	depositedAsked []uuid.UUID
	// memberPages are the member-count fill's pages, served in order; memberAfter and memberVersion
	// record each request. savedMembers records the member count each save was given (nil for none).
	memberPages   []models.RequeuedSetsPage
	memberAfter   []uuid.UUID
	memberVersion []string
	savedMembers  map[uuid.UUID]*int
	// calls records the order of the fill and claim calls a run makes.
	calls []string
	// rowPages are the residue-rows fill's pages, served in order; rowAfter and rowVersion record
	// each request. savedRows records the residue rows each save was asked to store (nil for none).
	rowPages   []models.RequeuedSetsPage
	rowAfter   []uuid.UUID
	rowVersion []string
	savedRows  map[uuid.UUID]*StoredResidueRows
	// rowArchiveCopies records whether each residue-rows fill request took archive copies too.
	rowArchiveCopies []bool
	// fileModels is what ModelOfFile answers for each model file; fileModelErr fails it.
	fileModels   map[uuid.UUID]*models.FileModel
	fileModelErr error
}

func (q *fakeQueue) ModelOfFile(_ context.Context, artifactID uuid.UUID) (*models.FileModel, error) {
	if q.fileModelErr != nil {
		return nil, q.fileModelErr
	}
	return q.fileModels[artifactID], nil
}

func (q *fakeQueue) AddMissingSince(_ context.Context, since time.Time, archiveFiles bool) (int64, error) {
	q.recentSince = since
	q.recentArchive = archiveFiles
	return 0, nil
}

func (q *fakeQueue) AddFillAfter(_ context.Context, after uuid.UUID, _ int, archiveFiles bool) (models.MissingSetsPage, error) {
	q.pageAfter = append(q.pageAfter, after)
	q.pageArchive = append(q.pageArchive, archiveFiles)
	if len(q.pages) == 0 {
		return models.MissingSetsPage{}, nil
	}
	page := q.pages[0]
	q.pages = q.pages[1:]
	return page, nil
}

func (q *fakeQueue) HasPendingFill(context.Context) (bool, error) {
	return q.pendingFill, nil
}

func (q *fakeQueue) RequeueForNewEntries(_ context.Context, since time.Time, now time.Time) (int64, error) {
	q.requeueSince = since
	q.requeueNow = now
	return 0, nil
}

func (q *fakeQueue) DepositedFileOf(_ context.Context, artifactID uuid.UUID) (*models.DepositedFile, error) {
	q.depositedAsked = append(q.depositedAsked, artifactID)
	if q.depositedErr != nil {
		return nil, q.depositedErr
	}
	return q.deposited[artifactID], nil
}

func (q *fakeQueue) RequeueForDepositedFiles(
	_ context.Context,
	since time.Time,
	_ time.Time,
	retries models.ResidueMappingRetries,
) (int64, error) {
	q.depositedFilesSince = append(q.depositedFilesSince, since)
	q.depositedFilesRetries = append(q.depositedFilesRetries, retries)
	return 0, nil
}

func (q *fakeQueue) RequeueForEnsembleTypeChanges(_ context.Context, since time.Time, _ time.Time) (int64, error) {
	q.ensembleTypeSince = append(q.ensembleTypeSince, since)
	return 0, nil
}

func (q *fakeQueue) RequeueForConformersAfter(_ context.Context, after uuid.UUID, _ int, version string, _ time.Time) (models.RequeuedSetsPage, error) {
	q.conformerAfter = append(q.conformerAfter, after)
	q.conformerVersion = append(q.conformerVersion, version)
	if len(q.conformerPages) == 0 {
		return models.RequeuedSetsPage{}, nil
	}
	page := q.conformerPages[0]
	q.conformerPages = q.conformerPages[1:]
	return page, nil
}

func (q *fakeQueue) RequeueForMemberCountsAfter(_ context.Context, after uuid.UUID, _ int, version string, _ time.Time) (models.RequeuedSetsPage, error) {
	q.memberAfter = append(q.memberAfter, after)
	q.memberVersion = append(q.memberVersion, version)
	if len(q.memberPages) == 0 {
		return models.RequeuedSetsPage{}, nil
	}
	page := q.memberPages[0]
	q.memberPages = q.memberPages[1:]
	return page, nil
}

func (q *fakeQueue) RequeueForResidueRowsAfter(
	_ context.Context,
	after uuid.UUID,
	_ int,
	version string,
	archiveCopies bool,
	_ time.Time,
) (models.RequeuedSetsPage, error) {
	q.rowAfter = append(q.rowAfter, after)
	q.rowVersion = append(q.rowVersion, version)
	q.rowArchiveCopies = append(q.rowArchiveCopies, archiveCopies)
	if len(q.rowPages) == 0 {
		return models.RequeuedSetsPage{}, nil
	}
	page := q.rowPages[0]
	q.rowPages = q.rowPages[1:]
	return page, nil
}

func (q *fakeQueue) ClaimDue(_ context.Context, _ time.Time, limit int, _ time.Duration, maxAttempts int) ([]models.CoordinateIndexClaim, error) {
	q.maxAttempts = maxAttempts
	q.calls = append(q.calls, "claim")
	taken := q.claims[:min(limit, len(q.claims))]
	q.claims = q.claims[len(taken):]
	return taken, nil
}

func (q *fakeQueue) RecordFailure(_ context.Context, artifactID uuid.UUID, message string, retryAt *time.Time) error {
	q.failures = append(q.failures, failure{artifactID: artifactID, message: message, retryAt: retryAt})
	return nil
}

// Save resolves the read against the file's FASTA records, and its conformer counts against the
// file's model types, as DatabaseQueue.Save does inside its transaction.
func (q *fakeQueue) Save(
	_ context.Context,
	artifactID uuid.UUID,
	read cif.CoordinateIndex,
	mapping *models.FileResidueMapping,
	readAt time.Time,
	conformers bool,
	rows *StoredResidueRows,
) (SavedIndex, error) {
	q.saveConformers = append(q.saveConformers, conformers)
	if q.saveErr != nil {
		return SavedIndex{}, q.saveErr
	}
	if q.fastaErr != nil {
		return SavedIndex{}, q.fastaErr
	}
	index, err := resolveIndex(read, q.fasta[artifactID])
	if err != nil {
		return SavedIndex{}, err
	}
	if conformers {
		stored, err := storedConformers(read.Conformers, mapping, q.ensembleType[artifactID])
		if err != nil {
			return SavedIndex{}, err
		}
		index.Conformers = &stored
	}
	if q.savedMembers == nil {
		q.savedMembers = map[uuid.UUID]*int{}
	}
	q.savedMembers[artifactID] = read.MemberCount()
	if rows != nil {
		// What DatabaseQueue.Save stores must convert.
		if _, err := residueValueSetWrite(*rows); err != nil {
			return SavedIndex{}, err
		}
	}
	if q.savedRows == nil {
		q.savedRows = map[uuid.UUID]*StoredResidueRows{}
	}
	q.savedRows[artifactID] = rows
	q.saved[artifactID] = savedIndex{index: index, readAt: readAt}
	return index, nil
}

type fakeFiles struct {
	contents map[string][]byte
	openErr  error
	// opened counts the opens of each key; delay makes opening a key take that long, or until the
	// context ends.
	opened map[string]int
	delay  map[string]time.Duration
	// failAfter makes reading a key fail with readErr once its contents are read.
	failAfter map[string]bool
	readErr   error
	// written holds each object stored by key; writeErr fails every write.
	written  map[string][]byte
	writeErr error
}

func (f *fakeFiles) CopyKey(file cdn.FileUpload) (string, error) {
	return file.EntryID + "/models/" + file.ModelID + "/artifacts/" + file.ArtifactID + "/" + file.OriginalFilename, nil
}

func (f *fakeFiles) NewWriter(_ context.Context, key string) (cdn.ObjectWriter, error) {
	return &fakeWriter{files: f, key: key}, nil
}

func (f *fakeFiles) URL(key string) (string, error) {
	return bucketPrefix + key, nil
}

// fakeWriter stores its bytes in its fakeFiles on Complete.
type fakeWriter struct {
	files   *fakeFiles
	key     string
	content bytes.Buffer
}

func (w *fakeWriter) Write(content []byte) (int, error) {
	if w.files.writeErr != nil {
		return 0, w.files.writeErr
	}
	return w.content.Write(content)
}

func (w *fakeWriter) Complete() error {
	if w.files.written == nil {
		w.files.written = map[string][]byte{}
	}
	w.files.written[w.key] = w.content.Bytes()
	return nil
}

func (w *fakeWriter) Abort() error {
	return nil
}

// failingReader returns its contents, then err.
type failingReader struct {
	contents io.Reader
	err      error
}

func (r *failingReader) Read(buffer []byte) (int, error) {
	read, err := r.contents.Read(buffer)
	if errors.Is(err, io.EOF) {
		return read, r.err
	}
	return read, err
}

func (f *fakeFiles) StoredKey(uri string) (string, bool) {
	key, ok := strings.CutPrefix(uri, bucketPrefix)
	return key, ok
}

func (f *fakeFiles) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.opened == nil {
		f.opened = map[string]int{}
	}
	f.opened[key]++
	if delay, slow := f.delay[key]; slow {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	contents, ok := f.contents[key]
	if !ok {
		return nil, errors.New("no such object")
	}
	if f.failAfter[key] {
		return io.NopCloser(&failingReader{contents: bytes.NewReader(contents), err: f.readErr}), nil
	}
	return io.NopCloser(bytes.NewReader(contents)), nil
}

var testNow = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

func newTestJob(t *testing.T, queue *fakeQueue, files *fakeFiles, cfg Config) *CoordinateIndexJob {
	t.Helper()
	return newTestJobWith(t, queue, files, cfg)
}

func newTestJobWith(t *testing.T, queue *fakeQueue, files *fakeFiles, cfg Config, options ...Option) *CoordinateIndexJob {
	t.Helper()
	if queue.saved == nil {
		queue.saved = map[uuid.UUID]savedIndex{}
	}
	job, err := NewCoordinateIndexJob(queue, files, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), options...)
	require.NoError(t, err)
	job.now = func() time.Time { return testNow }
	job.sleep = func(context.Context, time.Duration) error { return nil }
	return job
}

func testConfig() Config {
	return Config{ClaimFor: 4 * time.Minute, FileTimeout: 10 * time.Minute, RecentWindow: 48 * time.Hour, FillBatchSize: 2}
}

func storedClaim(key string, format *string, attempts int) models.CoordinateIndexClaim {
	uri := bucketPrefix + key
	return models.CoordinateIndexClaim{ArtifactID: uuid.New(), Name: key, URI: &uri, Format: format, Attempts: attempts}
}

func ptr[T any](value T) *T {
	return &value
}

func gzipped(t *testing.T, text string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := writer.Write([]byte(text))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buffer.Bytes()
}

// chainSummaries writes each chain as "chain length/source residues protein".
func chainSummaries(chains []models.IndexedChain) []string {
	summaries := make([]string, 0, len(chains))
	for _, chain := range chains {
		length, source := 0, models.ChainLengthSource("")
		if chain.DepositedLength != nil {
			length = *chain.DepositedLength
		}
		if chain.LengthSource != nil {
			source = *chain.LengthSource
		}
		summaries = append(summaries, fmt.Sprintf("%s %d/%s %d %t", chain.AuthAsymID, length, source, chain.ModeledResidues, chain.Protein))
	}
	return summaries
}

func Test_should_save_the_chains_when_stored_files_are_read(t *testing.T) {
	cases := map[string]struct {
		contents []byte
		format   *string
		want     []string
	}{
		"mmCIF declared as mmcif": {
			contents: []byte(mmcifWithTwoChains), format: ptr("mmcif"),
			want: []string{"A 3/entity_poly_seq 2 true", "B 0/ 1 true"},
		},
		"gzipped mmCIF, no format": {
			contents: gzipped(t, mmcifWithTwoChains),
			want:     []string{"A 3/entity_poly_seq 2 true", "B 0/ 1 true"},
		},
		"PDB format declared as pdb": {
			contents: []byte(pdbWithSeqres), format: ptr("pdb"),
			want: []string{"A 4/seqres 2 true"},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			claim := storedClaim("e1/models/m1/artifacts/a1/model", testCase.format, 1)
			queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
			files := &fakeFiles{contents: map[string][]byte{"e1/models/m1/artifacts/a1/model": testCase.contents}}
			job := newTestJob(t, queue, files, testConfig())

			// when
			err := job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, queue.failures)
			require.Contains(t, queue.saved, claim.ArtifactID)
			assert.Equal(t, testCase.want, chainSummaries(queue.saved[claim.ArtifactID].index.Chains))
			assert.Equal(t, testNow, queue.saved[claim.ArtifactID].readAt)
			assert.Equal(t, 0, queue.saved[claim.ArtifactID].index.Entries)
		})
	}
}

func Test_should_take_a_missing_length_from_the_entry_fasta_when_the_file_states_none(t *testing.T) {
	// given: chain A's length is in the file; chain B's only in the entry's FASTA records.
	claim := storedClaim("k", ptr("mmcif"), 1)
	queue := &fakeQueue{
		claims: []models.CoordinateIndexClaim{claim},
		fasta: map[uuid.UUID]models.ModelFileFASTA{claim.ArtifactID: {
			EntryIDs: []string{"entry-1"},
			Records: []models.FASTARecordLength{
				{EntryID: "entry-1", Header: "1ABC_1|Chain A|first", Length: 99},
				{EntryID: "entry-1", Header: "1ABC_2|Chains B, C|second", Length: 120},
			},
		}},
	}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithTwoChains)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then: the file's own length wins for chain A.
	require.NoError(t, err)
	saved := queue.saved[claim.ArtifactID].index
	assert.Equal(t, []string{"A 3/entity_poly_seq 2 true", "B 120/fasta_auth_chain 1 true"}, chainSummaries(saved.Chains))
	assert.Equal(t, 1, saved.Entries)
	assert.Empty(t, saved.Warnings)
}

func Test_should_fail_for_good_when_no_retry_can_change_the_outcome(t *testing.T) {
	cases := map[string]struct {
		claim    models.CoordinateIndexClaim
		contents []byte
		want     string
	}{
		"no uri": {
			claim: models.CoordinateIndexClaim{ArtifactID: uuid.New(), Attempts: 1},
			want:  "locate the file: artifact has no uri",
		},
		"unknown declared format": {
			claim:    storedClaim("k", ptr("xyz"), 1),
			contents: []byte(mmcifWithTwoChains),
			want:     `open the structure: declared format: unknown model file format "xyz"`,
		},
		"neither mmCIF nor PDB": {
			claim:    storedClaim("k", nil, 1),
			contents: []byte("hello\n"),
			want:     "open the structure: first bytes: the file starts like neither mmCIF nor PDB format",
		},
		"archive file not copied": {
			claim: models.CoordinateIndexClaim{
				ArtifactID: uuid.New(), URI: ptr("https://files.rcsb.org/download/1ABC.cif"),
				CopyStatus: ptr(models.CopyStatusOverLimit), Attempts: 1,
			},
			want: "locate the file: the file is not in our bucket, and the checksum job kept no copy of it (copy status over_limit)",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			queue := &fakeQueue{claims: []models.CoordinateIndexClaim{testCase.claim}}
			files := &fakeFiles{contents: map[string][]byte{"k": testCase.contents}}
			job := newTestJob(t, queue, files, testConfig())

			// when
			err := job.Run(context.Background())

			// then
			require.NoError(t, err)
			require.Len(t, queue.failures, 1)
			assert.Equal(t, testCase.want, queue.failures[0].message)
			assert.Nil(t, queue.failures[0].retryAt)
		})
	}
}

func Test_should_read_the_checksum_copy_when_an_archive_file_was_copied_into_our_bucket(t *testing.T) {
	// given
	claim := models.CoordinateIndexClaim{
		ArtifactID: uuid.New(), URI: ptr("https://files.rcsb.org/download/1ABC.cif"), Format: ptr("cif"),
		CopyStatus: ptr(models.CopyStatusCopied), StoredURI: ptr(bucketPrefix + "copies/1ABC.cif"), Attempts: 1,
	}
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"copies/1ABC.cif": []byte(mmcifWithTwoChains)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.failures)
	assert.Len(t, queue.saved[claim.ArtifactID].index.Chains, 2)
}

func Test_should_retry_after_a_doubling_delay_and_then_fail_when_the_file_cannot_be_opened(t *testing.T) {
	// given: the same broken file at its first, second and third attempt.
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{
		storedClaim("k", ptr("mmcif"), 1),
		storedClaim("k", ptr("mmcif"), 2),
		storedClaim("k", ptr("mmcif"), 3),
	}}
	files := &fakeFiles{openErr: errors.New("connection reset")}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, queue.failures, 3)
	assert.Equal(t, ptr(testNow.Add(10*time.Minute)), queue.failures[0].retryAt)
	assert.Equal(t, ptr(testNow.Add(20*time.Minute)), queue.failures[1].retryAt)
	assert.Nil(t, queue.failures[2].retryAt)
	assert.Equal(t, "open the file: connection reset", queue.failures[2].message)
	assert.Equal(t, maxAttempts, queue.maxAttempts)
}

func Test_should_retry_when_the_entry_fasta_records_cannot_be_read(t *testing.T) {
	// given
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{storedClaim("k", ptr("mmcif"), 1)}, fastaErr: errors.New("timeout")}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithTwoChains)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, queue.failures, 1)
	assert.Equal(t, "save the chains: timeout", queue.failures[0].message)
	assert.NotNil(t, queue.failures[0].retryAt)
	assert.Empty(t, queue.saved)
}

func Test_should_fail_when_the_coordinates_are_cut_off_after_the_last_retry(t *testing.T) {
	// given: the file ends inside a row, at its last attempt.
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{storedClaim("k", ptr("mmcif"), maxAttempts)}}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(strings.TrimSuffix(mmcifWithTwoChains, "301 A\n#\n"))}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, queue.failures, 1)
	assert.Contains(t, queue.failures[0].message, "ended inside a row")
	assert.Nil(t, queue.failures[0].retryAt)
}

func Test_should_count_a_refused_save_as_a_failed_attempt_when_the_database_rejects_the_chains(t *testing.T) {
	// given
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{storedClaim("k", ptr("mmcif"), 1)}, saveErr: errors.New("invalid byte sequence")}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithTwoChains)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then: the run goes on, and the set is retried later.
	require.NoError(t, err)
	require.Len(t, queue.failures, 1)
	assert.Equal(t, "save the chains: invalid byte sequence", queue.failures[0].message)
	assert.Equal(t, ptr(testNow.Add(10*time.Minute)), queue.failures[0].retryAt)
}

func Test_should_stop_claiming_when_the_run_reaches_its_file_cap(t *testing.T) {
	// given
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{
		storedClaim("k", ptr("mmcif"), 1),
		storedClaim("k", ptr("mmcif"), 1),
		storedClaim("k", ptr("mmcif"), 1),
	}}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithTwoChains)}}
	cfg := testConfig()
	cfg.MaxFilesPerRun = 2
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Len(t, queue.saved, 2)
	assert.Len(t, queue.claims, 1)
}

func Test_should_record_nothing_when_the_run_is_stopped_during_a_read(t *testing.T) {
	// given: the run's context ends before the file is opened.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{storedClaim("k", ptr("mmcif"), 1)}}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithTwoChains)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(ctx)

	// then: the claim lapses with its lease and the file is read again.
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, queue.failures)
	assert.Empty(t, queue.saved)
}

func Test_should_refuse_a_config_when_a_setting_is_out_of_range(t *testing.T) {
	// given
	valid := testConfig()
	withChange := func(change func(*Config)) Config {
		cfg := valid
		change(&cfg)
		return cfg
	}
	cases := map[string]Config{
		"negative file cap":      withChange(func(cfg *Config) { cfg.MaxFilesPerRun = -1 }),
		"no claiming time":       withChange(func(cfg *Config) { cfg.ClaimFor = 0 }),
		"no file timeout":        withChange(func(cfg *Config) { cfg.FileTimeout = 0 }),
		"no recent window":       withChange(func(cfg *Config) { cfg.RecentWindow = 0 }),
		"no fill batch size":     withChange(func(cfg *Config) { cfg.FillBatchSize = 0 }),
		"negative batch size":    withChange(func(cfg *Config) { cfg.FillBatchSize = -5 }),
		"negative claiming time": withChange(func(cfg *Config) { cfg.ClaimFor = -time.Minute }),
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

			// then
			require.Error(t, err)
		})
	}
}

func Test_should_queue_recent_files_and_new_fasta_over_the_recent_window_when_a_run_starts(t *testing.T) {
	// given
	queue := &fakeQueue{}
	cfg := testConfig()
	cfg.ArchiveFiles = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, testNow.Add(-48*time.Hour), queue.recentSince)
	assert.True(t, queue.recentArchive)
	assert.Equal(t, testNow.Add(-48*time.Hour), queue.requeueSince, "model revisions of the window")
	assert.Equal(t, testNow, queue.requeueNow)
	assert.Empty(t, queue.pageAfter, "the fill is off")
}

func Test_should_page_through_every_artifact_and_pause_between_pages_when_the_fill_is_on(t *testing.T) {
	// given: two full pages of two artifacts, then a short one.
	first, second := uuid.New(), uuid.New()
	queue := &fakeQueue{pages: []models.MissingSetsPage{
		{Scanned: 2, Added: 1, LastArtifactID: first},
		{Scanned: 2, Added: 2, LastArtifactID: second},
		{Scanned: 1, Added: 0, LastArtifactID: uuid.New()},
	}}
	cfg := testConfig()
	cfg.Fill = true
	cfg.ArchiveFiles = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)
	pauses := 0
	job.sleep = func(context.Context, time.Duration) error {
		pauses++
		return nil
	}

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{uuid.Nil, first, second}, queue.pageAfter)
	assert.Equal(t, []bool{true, true, true}, queue.pageArchive)
	assert.Equal(t, 2, pauses, "a pause after each full page")
}

func Test_should_skip_the_fill_scan_when_sets_it_queued_are_still_pending(t *testing.T) {
	// given
	queue := &fakeQueue{pendingFill: true, pages: []models.MissingSetsPage{{Scanned: 1, Added: 1}}}
	cfg := testConfig()
	cfg.Fill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.pageAfter)
}

// mmcifWithAlternates has LYS 1 with letters A 0.6 and B 0.4, and LYS 2 with B at 0.05.
const mmcifWithAlternates = "data_TEST\nloop_\n_atom_site.group_PDB\n_atom_site.type_symbol\n_atom_site.label_atom_id\n" +
	"_atom_site.label_alt_id\n_atom_site.label_comp_id\n_atom_site.label_asym_id\n_atom_site.label_seq_id\n" +
	"_atom_site.occupancy\n_atom_site.auth_seq_id\n_atom_site.auth_asym_id\n_atom_site.pdbx_PDB_model_num\n" +
	"ATOM C CB A LYS A 1 0.60 1 A 1\nATOM C CB B LYS A 1 0.40 1 A 1\n" +
	"ATOM C CB A LYS A 2 0.95 2 A 1\nATOM C CB B LYS A 2 0.05 2 A 1\n#\n"

// pdbEnsemble is a PDB-format file with two MODEL frames of one residue.
const pdbEnsemble = "MODEL        1\n" +
	"ATOM      1  CA  ALA A   1       1.000   2.000   3.000  1.00 20.00           C\n" +
	"ENDMDL\nMODEL        2\n" +
	"ATOM      1  CA  ALA A   1       1.500   2.000   3.000  1.00 20.00           C\n" +
	"ENDMDL\nEND\n"

func conformerSummaries(conformers *models.FileConformers) []string {
	summaries := make([]string, 0, len(conformers.Counts))
	for _, count := range conformers.Counts {
		summaries = append(summaries, fmt.Sprintf("%s %d x%d", count.ResidueType, count.ConformerCount, count.Residues))
	}
	return summaries
}

func Test_should_store_no_conformer_counts_when_residue_counts_are_off(t *testing.T) {
	// given
	claim := storedClaim("k", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithAlternates)}}
	job := newTestJob(t, queue, files, testConfig())

	// when
	err := job.Run(context.Background())

	// then: the chains are saved as before, without counts.
	require.NoError(t, err)
	assert.Equal(t, []bool{false}, queue.saveConformers)
	assert.Nil(t, queue.saved[claim.ArtifactID].index.Conformers)
	assert.Len(t, queue.saved[claim.ArtifactID].index.Chains, 1)
}

func Test_should_store_the_conformer_counts_with_the_chains_when_residue_counts_are_on(t *testing.T) {
	// given
	claim := storedClaim("k", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"k": []byte(mmcifWithAlternates)}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, []bool{true}, queue.saveConformers)
	conformers := queue.saved[claim.ArtifactID].index.Conformers
	require.NotNil(t, conformers)
	assert.Equal(t, models.ConformerScopeCounted, conformers.Scope)
	assert.Equal(t, cif.ResidueCountVersion, conformers.Version)
	assert.Equal(t, []string{"LYS 1 x1", "LYS 2 x1"}, conformerSummaries(conformers))
	assert.Equal(t, ptr(models.ResidueKeyLabel), conformers.Key)
	assert.Equal(t, ptr(2), conformers.Residues)
	assert.Equal(t, ptr(1), conformers.MultiConformerResidues)
	assert.False(t, conformers.ReadAsEnsembleType)
}

func Test_should_store_no_conformer_counts_when_the_file_is_an_ensemble(t *testing.T) {
	cases := map[string]struct {
		contents     string
		format       string
		ensembleType bool
		want         models.ConformerScope
	}{
		"model frames":               {contents: pdbEnsemble, format: "pdb", want: models.ConformerScopeEnsembleModelFrames},
		"model frames, Ensemble too": {contents: pdbEnsemble, format: "pdb", ensembleType: true, want: models.ConformerScopeEnsembleModelFrames},
		"one frame of an Ensemble":   {contents: mmcifWithAlternates, format: "mmcif", ensembleType: true, want: models.ConformerScopeEnsembleModelType},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			claim := storedClaim("k", ptr(testCase.format), 1)
			queue := &fakeQueue{
				claims:       []models.CoordinateIndexClaim{claim},
				ensembleType: map[uuid.UUID]bool{claim.ArtifactID: testCase.ensembleType},
			}
			files := &fakeFiles{contents: map[string][]byte{"k": []byte(testCase.contents)}}
			cfg := testConfig()
			cfg.ResidueCounts = true
			job := newTestJob(t, queue, files, cfg)

			// when
			err := job.Run(context.Background())

			// then: no counts and no totals; the chains are saved.
			require.NoError(t, err)
			conformers := queue.saved[claim.ArtifactID].index.Conformers
			require.NotNil(t, conformers)
			assert.Equal(t, testCase.want, conformers.Scope)
			assert.Empty(t, conformers.Counts)
			assert.Nil(t, conformers.Key)
			assert.Nil(t, conformers.Residues)
			assert.Nil(t, conformers.MultiConformerResidues)
			assert.Equal(t, testCase.ensembleType, conformers.ReadAsEnsembleType)
			assert.Len(t, queue.saved[claim.ArtifactID].index.Chains, 1)
		})
	}
}

func Test_should_queue_every_page_for_conformer_counts_when_the_residue_fill_is_on(t *testing.T) {
	// given: two full pages and a short one.
	first, second := uuid.New(), uuid.New()
	queue := &fakeQueue{conformerPages: []models.RequeuedSetsPage{
		{Scanned: 2, Requeued: 2, LastArtifactID: first},
		{Scanned: 2, Requeued: 1, LastArtifactID: second},
		{Scanned: 1, Requeued: 0, LastArtifactID: uuid.New()},
	}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then: each page starts after the last one, for the current counts.
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{uuid.Nil, first, second}, queue.conformerAfter)
	assert.Equal(t, []string{cif.ResidueCountVersion, cif.ResidueCountVersion, cif.ResidueCountVersion}, queue.conformerVersion)
}

func Test_should_queue_nothing_for_conformer_counts_when_fill_rows_are_pending(t *testing.T) {
	// given
	queue := &fakeQueue{pendingFill: true, conformerPages: []models.RequeuedSetsPage{{Scanned: 1, Requeued: 1}}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.conformerAfter)
}

func Test_should_refuse_the_residue_fill_when_residue_counts_are_off(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.ResidueFill = true

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.ErrorContains(t, err, "residue_fill needs residue_counts")
}

func Test_should_fail_when_a_read_names_an_unknown_residue_key(t *testing.T) {
	// given
	counts := cif.ConformerCounts{Residues: 1, Key: cif.ResidueKey("sequence"), Rows: []cif.ResidueConformers{{ResidueType: "LYS", ConformerCount: 1, Residues: 1}}}

	// when
	_, err := fileConformers(counts, false)

	// then
	require.ErrorContains(t, err, `unknown residue key "sequence"`)
}

func Test_should_look_for_usable_deposited_files_only_when_residue_counts_are_on(t *testing.T) {
	for _, countsOn := range []bool{false, true} {
		// given
		queue := &fakeQueue{}
		cfg := testConfig()
		cfg.ResidueCounts = countsOn
		job := newTestJob(t, queue, &fakeFiles{}, cfg)

		// when
		err := job.Run(context.Background())

		// then: off, no read maps residue numbering, so none records a mapping to retry.
		require.NoError(t, err)
		if countsOn {
			assert.Equal(t, []time.Time{testNow.Add(-cfg.RecentWindow)}, queue.depositedFilesSince)
			assert.Equal(t, []models.ResidueMappingRetries{{Counts: true}}, queue.depositedFilesRetries,
				"only the counts' outcomes, while no rows are stored")
		} else {
			assert.Empty(t, queue.depositedFilesSince)
		}
	}
}

func Test_should_store_no_residue_mapping_when_the_file_is_read_as_an_ensemble_by_type(t *testing.T) {
	// given: a PDB-format file of an Ensemble model; its entry has no deposited mmCIF.
	claim := storedClaim("model.pdb", ptr("pdb"), 1)
	queue := &fakeQueue{
		claims:       []models.CoordinateIndexClaim{claim},
		deposited:    map[uuid.UUID]*models.DepositedFile{claim.ArtifactID: nil},
		ensembleType: map[uuid.UUID]bool{claim.ArtifactID: true},
	}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.pdb": []byte(pdbWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then: an ensemble keeps no counts, so there is no mapping to record or retry.
	require.NoError(t, err)
	saved := queue.saved[claim.ArtifactID].index
	require.NotNil(t, saved.Conformers)
	assert.Equal(t, models.ConformerScopeEnsembleModelType, saved.Conformers.Scope)
	assert.Nil(t, saved.Conformers.Mapping)
}

func Test_should_look_for_ensemble_type_changes_only_when_residue_counts_are_on(t *testing.T) {
	for _, countsOn := range []bool{false, true} {
		// given
		queue := &fakeQueue{}
		cfg := testConfig()
		cfg.ResidueCounts = countsOn
		job := newTestJob(t, queue, &fakeFiles{}, cfg)

		// when
		err := job.Run(context.Background())

		// then: off, a read keeps the Ensemble state it found, so the same files would be queued
		// on every run.
		require.NoError(t, err)
		if countsOn {
			assert.Equal(t, []time.Time{testNow.Add(-cfg.RecentWindow)}, queue.ensembleTypeSince)
		} else {
			assert.Empty(t, queue.ensembleTypeSince)
		}
	}
}

// pdbWithAlternates is a qFit-style PDB-format file: LYS 10 of chain A with letters A and B.
const pdbWithAlternates = "ATOM      1  CB ALYS A  10       1.000   2.000   3.000  0.50 20.00           C\n" +
	"ATOM      2  CB BLYS A  10       1.500   2.000   3.000  0.50 20.00           C\n" +
	"ATOM      3  CB  ARG A  11       1.000   2.000   3.000  1.00 20.00           C\n" +
	"END\n"

// depositedWithScheme is the deposited mmCIF of the same entry: its _pdbx_poly_seq_scheme maps chain
// A residues 10 and 11 to label chain A residues 1 and 2.
const depositedWithScheme = "data_DEP\nloop_\n_pdbx_poly_seq_scheme.asym_id\n_pdbx_poly_seq_scheme.seq_id\n" +
	"_pdbx_poly_seq_scheme.mon_id\n_pdbx_poly_seq_scheme.pdb_seq_num\n_pdbx_poly_seq_scheme.pdb_mon_id\n" +
	"_pdbx_poly_seq_scheme.pdb_strand_id\n_pdbx_poly_seq_scheme.pdb_ins_code\n" +
	"A 1 LYS 10 LYS A .\nA 2 ARG 11 ARG A .\n#\n"

func depositedFile(key string) *models.DepositedFile {
	uri := bucketPrefix + key
	return &models.DepositedFile{ArtifactID: uuid.New(), EntryID: "entry-1", URI: &uri, Format: ptr("mmcif")}
}

func Test_should_key_residues_by_mapped_label_numbering_when_the_entry_has_a_deposited_mmcif(t *testing.T) {
	// given: two PDB-format files of one entry; its deposited mmCIF maps their residues.
	first, second := storedClaim("first.pdb", ptr("pdb"), 1), storedClaim("second.pdb", ptr("pdb"), 1)
	deposited := depositedFile("deposited.cif")
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{first, second},
		deposited: map[uuid.UUID]*models.DepositedFile{first.ArtifactID: deposited, second.ArtifactID: deposited},
	}
	files := &fakeFiles{contents: map[string][]byte{
		"first.pdb": []byte(pdbWithAlternates), "second.pdb": []byte(pdbWithAlternates), "deposited.cif": []byte(depositedWithScheme),
	}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: both keyed by mapped label numbering, counts unchanged; the deposited file read once.
	require.NoError(t, err)
	for _, claim := range []models.CoordinateIndexClaim{first, second} {
		conformers := queue.saved[claim.ArtifactID].index.Conformers
		require.NotNil(t, conformers)
		assert.Equal(t, ptr(models.ResidueKeyMapped), conformers.Key)
		assert.Equal(t, &models.FileResidueMapping{Outcome: models.ResidueMappingMapped, CheckedAt: testNow}, conformers.Mapping)
		assert.Equal(t, []string{"ARG 1 x1", "LYS 2 x1"}, conformerSummaries(conformers))
		assert.Empty(t, queue.saved[claim.ArtifactID].index.Warnings)
	}
	assert.Equal(t, 1, files.opened["deposited.cif"])
}

func Test_should_save_the_mapping_warning_when_the_mapping_leaves_a_residue_by_author_numbering(t *testing.T) {
	// given: a deposited scheme that gives LYS 10 and LYS 12 of chain A the same label residue.
	claim := storedClaim("model.pdb", ptr("pdb"), 1)
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{claim},
		deposited: map[uuid.UUID]*models.DepositedFile{claim.ArtifactID: depositedFile("deposited.cif")},
	}
	model := "ATOM      1  CB  LYS A  10       1.000   2.000   3.000  1.00 20.00           C\n" +
		"ATOM      2  CB  LYS A  12       1.000   2.000   3.000  1.00 20.00           C\n" +
		"END\n"
	scheme := "data_DEP\nloop_\n_pdbx_poly_seq_scheme.asym_id\n_pdbx_poly_seq_scheme.seq_id\n" +
		"_pdbx_poly_seq_scheme.mon_id\n_pdbx_poly_seq_scheme.pdb_seq_num\n_pdbx_poly_seq_scheme.pdb_mon_id\n" +
		"_pdbx_poly_seq_scheme.pdb_strand_id\n_pdbx_poly_seq_scheme.pdb_ins_code\n" +
		"A 1 LYS 10 LYS A .\nA 1 LYS 12 LYS A .\n#\n"
	files := &fakeFiles{contents: map[string][]byte{"model.pdb": []byte(model), "deposited.cif": []byte(scheme)}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: two residues, one mapped and one by author numbering, with the reason.
	require.NoError(t, err)
	saved := queue.saved[claim.ArtifactID].index
	require.NotNil(t, saved.Conformers)
	assert.Equal(t, ptr(models.ResidueKeyMixed), saved.Conformers.Key)
	assert.Equal(t, []string{"LYS 1 x2"}, conformerSummaries(saved.Conformers))
	assert.Equal(t, []string{"1 residues kept author numbering: the deposited mmCIF gives each the label numbering of a different residue in this file"}, saved.Warnings)
}

func Test_should_keep_author_numbering_with_a_warning_when_no_mapping_can_be_read(t *testing.T) {
	notCopied := depositedFile("deposited.cif")
	notCopied.URI = ptr("https://files.rcsb.org/download/7ABC.cif")
	pdbFormat := depositedFile("deposited.cif")
	pdbFormat.Format = ptr("pdb")
	cases := map[string]struct {
		deposited   *models.DepositedFile
		contents    string
		wantWarning string
		wantMapping models.ResidueMapping
	}{
		"no deposited model": {wantWarning: "has no active Deposited model", wantMapping: models.ResidueMappingNoDepositedModel},
		"no scheme in the file": {
			deposited: depositedFile("deposited.cif"), contents: "data_DEP\n_entry.id DEP\n",
			wantWarning: "has no _pdbx_poly_seq_scheme", wantMapping: models.ResidueMappingDepositedUnusable,
		},
		"not an mmCIF file": {
			deposited: pdbFormat, contents: pdbWithAlternates,
			wantWarning: "is not an mmCIF file", wantMapping: models.ResidueMappingDepositedUnusable,
		},
		"file missing": {deposited: depositedFile("missing.cif"), wantWarning: "could not be opened", wantMapping: models.ResidueMappingDepositedUnavailable},
		// A gzip header that breaks off may be the stream, not the file: read again on the next copy.
		"gzip header cut off": {
			deposited: depositedFile("deposited.cif"), contents: "\x1f\x8b\x08",
			wantWarning: "could not be opened", wantMapping: models.ResidueMappingDepositedUnavailable,
		},
		"not copied yet": {deposited: notCopied, wantWarning: "could not be located", wantMapping: models.ResidueMappingDepositedUnavailable},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			claim := storedClaim("model.pdb", ptr("pdb"), 1)
			queue := &fakeQueue{
				claims:    []models.CoordinateIndexClaim{claim},
				deposited: map[uuid.UUID]*models.DepositedFile{claim.ArtifactID: testCase.deposited},
			}
			contents := map[string][]byte{"model.pdb": []byte(pdbWithAlternates)}
			if testCase.contents != "" {
				contents["deposited.cif"] = []byte(testCase.contents)
			}
			cfg := testConfig()
			cfg.ResidueCounts = true
			job := newTestJob(t, queue, &fakeFiles{contents: contents}, cfg)

			// when
			err := job.Run(context.Background())

			// then: saved, keyed by author numbering, with the reason, and the outcome a later
			// requeue looks for.
			require.NoError(t, err)
			saved := queue.saved[claim.ArtifactID].index
			require.NotNil(t, saved.Conformers)
			assert.Equal(t, ptr(models.ResidueKeyAuthor), saved.Conformers.Key)
			assert.Equal(t, &models.FileResidueMapping{Outcome: testCase.wantMapping, CheckedAt: testNow}, saved.Conformers.Mapping)
			require.Len(t, saved.Warnings, 1)
			assert.Contains(t, saved.Warnings[0], testCase.wantWarning)
		})
	}
}

func Test_should_look_for_the_deposited_mmcif_again_for_each_file_while_it_is_unavailable(t *testing.T) {
	// given: two PDB-format files of one entry whose deposited mmCIF is not in the bucket yet.
	first, second := storedClaim("first.pdb", ptr("pdb"), 1), storedClaim("second.pdb", ptr("pdb"), 1)
	deposited := depositedFile("missing.cif")
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{first, second},
		deposited: map[uuid.UUID]*models.DepositedFile{first.ArtifactID: deposited, second.ArtifactID: deposited},
	}
	files := &fakeFiles{contents: map[string][]byte{"first.pdb": []byte(pdbWithAlternates), "second.pdb": []byte(pdbWithAlternates)}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: the run does not keep the failure, since a copy may come before the second file.
	require.NoError(t, err)
	assert.Equal(t, 2, files.opened["missing.cif"])
	for _, claim := range []models.CoordinateIndexClaim{first, second} {
		conformers := queue.saved[claim.ArtifactID].index.Conformers
		require.NotNil(t, conformers)
		assert.Equal(t, &models.FileResidueMapping{Outcome: models.ResidueMappingDepositedUnavailable, CheckedAt: testNow}, conformers.Mapping)
	}
}

func Test_should_record_a_deposited_mmcif_whose_read_breaks_off_as_unavailable(t *testing.T) {
	// given: two PDB-format files of one entry; reading its deposited mmCIF fails part way, as when
	// the connection is reset.
	first, second := storedClaim("first.pdb", ptr("pdb"), 1), storedClaim("second.pdb", ptr("pdb"), 1)
	deposited := depositedFile("deposited.cif")
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{first, second},
		deposited: map[uuid.UUID]*models.DepositedFile{first.ArtifactID: deposited, second.ArtifactID: deposited},
	}
	files := &fakeFiles{
		contents: map[string][]byte{
			"first.pdb": []byte(pdbWithAlternates), "second.pdb": []byte(pdbWithAlternates),
			"deposited.cif": []byte(depositedWithScheme[:len(depositedWithScheme)/2]),
		},
		failAfter: map[string]bool{"deposited.cif": true},
		readErr:   errors.New("connection reset by peer"),
	}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: both saved by author numbering, recorded as unavailable (read again on the entry's next
	// copy), and the failure not kept for the second file.
	require.NoError(t, err)
	assert.Equal(t, 2, files.opened["deposited.cif"])
	for _, claim := range []models.CoordinateIndexClaim{first, second} {
		saved := queue.saved[claim.ArtifactID].index
		require.NotNil(t, saved.Conformers)
		assert.Equal(t, &models.FileResidueMapping{Outcome: models.ResidueMappingDepositedUnavailable, CheckedAt: testNow}, saved.Conformers.Mapping)
		require.Len(t, saved.Warnings, 1)
		assert.Contains(t, saved.Warnings[0], "connection reset by peer")
	}
}

func Test_should_retry_the_file_when_the_deposited_file_lookup_fails(t *testing.T) {
	// given
	claim := storedClaim("model.pdb", ptr("pdb"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}, depositedErr: errors.New("connection reset")}
	cfg := testConfig()
	cfg.ResidueCounts = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.pdb": []byte(pdbWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then: nothing saved; retried later.
	require.NoError(t, err)
	assert.NotContains(t, queue.saved, claim.ArtifactID)
	require.Len(t, queue.failures, 1)
	assert.Contains(t, queue.failures[0].message, "connection reset")
	assert.NotNil(t, queue.failures[0].retryAt)
}

func Test_should_not_look_for_a_mapping_when_it_cannot_change_the_counts_or_counts_are_off(t *testing.T) {
	cases := map[string]struct {
		key      string
		contents string
		format   string
		counts   bool
	}{
		"counts off":                    {key: "model.pdb", contents: pdbWithAlternates, format: "pdb", counts: false},
		"mmCIF with label numbering":    {key: "model.cif", contents: mmcifWithAlternates, format: "mmcif", counts: true},
		"an ensemble with model frames": {key: "model.pdb", contents: pdbEnsemble, format: "pdb", counts: true},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			claim := storedClaim(testCase.key, ptr(testCase.format), 1)
			queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
			cfg := testConfig()
			cfg.ResidueCounts = testCase.counts
			job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{testCase.key: []byte(testCase.contents)}}, cfg)

			// when
			err := job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, queue.depositedAsked)
			assert.Contains(t, queue.saved, claim.ArtifactID)
		})
	}
}

func Test_should_retry_the_file_when_the_claim_deadline_ends_while_the_deposited_mmcif_is_read(t *testing.T) {
	// given: one deadline covers the claim's reads; the deposited file takes longer than it.
	claim := storedClaim("model.pdb", ptr("pdb"), 1)
	deposited := depositedFile("deposited.cif")
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{claim},
		deposited: map[uuid.UUID]*models.DepositedFile{claim.ArtifactID: deposited},
	}
	files := &fakeFiles{
		contents: map[string][]byte{"model.pdb": []byte(pdbWithAlternates), "deposited.cif": []byte(depositedWithScheme)},
		delay:    map[string]time.Duration{"deposited.cif": time.Second},
	}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.FileTimeout = 50 * time.Millisecond
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: not saved without its mapping, retried later, and no failed mapping kept for the run.
	require.NoError(t, err)
	assert.NotContains(t, queue.saved, claim.ArtifactID)
	require.Len(t, queue.failures, 1)
	assert.Contains(t, queue.failures[0].message, "deadline exceeded")
	assert.NotNil(t, queue.failures[0].retryAt)
	_, cached := job.mappings.get(deposited.ArtifactID)
	assert.False(t, cached)
}

func Test_should_start_the_mapping_cache_over_when_it_would_hold_too_many_residues(t *testing.T) {
	// given: two mappings that fit together, then one that does not fit with them.
	mappingOf := func(residues int) residueMapping {
		var scheme strings.Builder
		scheme.WriteString("data_X\nloop_\n_pdbx_poly_seq_scheme.asym_id\n_pdbx_poly_seq_scheme.seq_id\n" +
			"_pdbx_poly_seq_scheme.mon_id\n_pdbx_poly_seq_scheme.pdb_seq_num\n_pdbx_poly_seq_scheme.pdb_mon_id\n" +
			"_pdbx_poly_seq_scheme.pdb_strand_id\n_pdbx_poly_seq_scheme.pdb_ins_code\n")
		for number := 1; number <= residues; number++ {
			fmt.Fprintf(&scheme, "A %d ALA %d ALA A .\n", number, number)
		}
		mapping, err := cif.ReadResidueMapping(context.Background(), strings.NewReader(scheme.String()))
		require.NoError(t, err)
		return residueMapping{mapping: mapping}
	}
	cache := newResidueMappings()
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	half := maxCachedMappedResidues / 2

	// when
	cache.put(first, mappingOf(half))
	cache.put(second, mappingOf(half))
	_, firstKept := cache.get(first)
	cache.put(third, mappingOf(10))

	// then
	assert.True(t, firstKept, "two halves fit")
	_, firstAfter := cache.get(first)
	_, secondAfter := cache.get(second)
	_, thirdAfter := cache.get(third)
	assert.False(t, firstAfter)
	assert.False(t, secondAfter)
	assert.True(t, thirdAfter)
	assert.Equal(t, 10, cache.residues)
}

// fakeMemberCountWriter is a member-count writer that records each Write.
type fakeMemberCountWriter struct {
	queue  *fakeQueue
	limits []int
	report internaljobs.MemberCountReport
	err    error
}

func (f *fakeMemberCountWriter) Write(_ context.Context, limit int) (internaljobs.MemberCountReport, error) {
	f.limits = append(f.limits, limit)
	f.queue.calls = append(f.queue.calls, "member counts")
	return f.report, f.err
}

func memberCountConfig() Config {
	cfg := testConfig()
	cfg.MemberCounts = true
	cfg.MemberCountsPerRun = 7
	cfg.MemberCountsRate = 5
	return cfg
}

// pdbThreeModels is a PDB-format file with three MODEL blocks of one residue each.
const pdbThreeModels = "MODEL        1\n" +
	"ATOM      1  CA  ALA A   1       1.000   2.000   3.000  1.00 20.00           C\n" +
	"ENDMDL\n" +
	"MODEL        2\n" +
	"ATOM      1  CA  ALA A   1       1.100   2.000   3.000  1.00 20.00           C\n" +
	"ENDMDL\n" +
	"MODEL        3\n" +
	"ATOM      1  CA  ALA A   1       1.200   2.000   3.000  1.00 20.00           C\n" +
	"ENDMDL\n" +
	"END\n"

func Test_should_save_the_member_count_the_read_finds_when_a_file_is_read(t *testing.T) {
	cases := map[string]struct {
		contents string
		want     *int
	}{
		"three models":   {contents: pdbThreeModels, want: ptr(3)},
		"a single model": {contents: pdbWithSeqres, want: nil},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			claim := storedClaim("e1/models/m1/artifacts/a1/model", ptr("pdb"), 1)
			queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
			files := &fakeFiles{contents: map[string][]byte{"e1/models/m1/artifacts/a1/model": []byte(testCase.contents)}}
			job := newTestJob(t, queue, files, testConfig())

			// when
			err := job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, queue.failures)
			require.Contains(t, queue.savedMembers, claim.ArtifactID)
			assert.Equal(t, testCase.want, queue.savedMembers[claim.ArtifactID])
		})
	}
}

func Test_should_queue_every_page_for_member_counts_when_the_member_count_fill_is_on(t *testing.T) {
	// given: a full page and a short one.
	first := uuid.New()
	queue := &fakeQueue{memberPages: []models.RequeuedSetsPage{
		{Scanned: 2, Requeued: 2, LastArtifactID: first},
		{Scanned: 1, Requeued: 1, LastArtifactID: uuid.New()},
	}}
	cfg := testConfig()
	cfg.MemberCountFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then: each page starts after the last one, for files read before this reader.
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{uuid.Nil, first}, queue.memberAfter)
	assert.Equal(t, []string{cif.CoordinateIndexVersion, cif.CoordinateIndexVersion}, queue.memberVersion)
}

func Test_should_queue_nothing_for_member_counts_when_fill_rows_are_pending(t *testing.T) {
	// given
	queue := &fakeQueue{pendingFill: true, memberPages: []models.RequeuedSetsPage{{Scanned: 1, Requeued: 1}}}
	cfg := testConfig()
	cfg.MemberCountFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.memberAfter)
}

func Test_should_queue_nothing_for_member_counts_when_the_member_count_fill_is_off(t *testing.T) {
	// given
	queue := &fakeQueue{memberPages: []models.RequeuedSetsPage{{Scanned: 1, Requeued: 1}}}
	job := newTestJob(t, queue, &fakeFiles{}, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.memberAfter)
}

func Test_should_write_member_counts_before_reading_files_when_member_counts_are_on(t *testing.T) {
	// given
	claim := storedClaim("e1/models/m1/artifacts/a1/model", ptr("pdb"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"e1/models/m1/artifacts/a1/model": []byte(pdbWithSeqres)}}
	writer := &fakeMemberCountWriter{queue: queue, report: internaljobs.MemberCountReport{
		Listed:   2,
		Outcomes: map[internaljobs.MemberCountOutcome]int{internaljobs.MemberCountWritten: 2},
	}}
	job := newTestJobWith(t, queue, files, memberCountConfig(), WithMemberCounts(writer))

	// when
	err := job.Run(context.Background())

	// then: one write of the run's cap, then the reads.
	require.NoError(t, err)
	assert.Equal(t, []int{7}, writer.limits)
	require.NotEmpty(t, queue.calls)
	assert.Equal(t, "member counts", queue.calls[0])
	assert.Contains(t, queue.saved, claim.ArtifactID)
}

func Test_should_write_no_member_counts_when_member_counts_are_off(t *testing.T) {
	// given
	queue := &fakeQueue{}
	writer := &fakeMemberCountWriter{queue: queue}
	job := newTestJobWith(t, queue, &fakeFiles{}, testConfig(), WithMemberCounts(writer))

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, writer.limits)
}

func Test_should_read_the_due_files_and_then_fail_the_run_when_the_member_count_writes_fail(t *testing.T) {
	// given
	claim := storedClaim("e1/models/m1/artifacts/a1/model", ptr("pdb"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"e1/models/m1/artifacts/a1/model": []byte(pdbThreeModels)}}
	writer := &fakeMemberCountWriter{queue: queue, err: errors.New("database gone")}
	job := newTestJobWith(t, queue, files, memberCountConfig(), WithMemberCounts(writer))

	// when
	err := job.Run(context.Background())

	// then
	require.ErrorContains(t, err, "write member counts: database gone")
	assert.Equal(t, []string{"member counts", "claim"}, queue.calls[:2])
	assert.Contains(t, queue.savedMembers, claim.ArtifactID)
}

func Test_should_refuse_the_config_when_member_counts_are_on_without_a_writer(t *testing.T) {
	// given
	cfg := memberCountConfig()

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.ErrorContains(t, err, "member_counts needs a member count writer")
}

func Test_should_refuse_the_config_when_a_member_count_setting_is_out_of_range(t *testing.T) {
	// given
	withChange := func(change func(*Config)) Config {
		cfg := memberCountConfig()
		change(&cfg)
		return cfg
	}
	cases := map[string]struct {
		cfg  Config
		want string
	}{
		"no writes a run":       {cfg: withChange(func(cfg *Config) { cfg.MemberCountsPerRun = 0 }), want: "member_counts_per_run must be positive"},
		"negative writes a run": {cfg: withChange(func(cfg *Config) { cfg.MemberCountsPerRun = -1 }), want: "member_counts_per_run must be positive"},
		"no rate":               {cfg: withChange(func(cfg *Config) { cfg.MemberCountsRate = 0 }), want: "member_counts_rate must be a positive number"},
		"negative rate":         {cfg: withChange(func(cfg *Config) { cfg.MemberCountsRate = -2 }), want: "member_counts_rate must be a positive number"},
		"rate not a number":     {cfg: withChange(func(cfg *Config) { cfg.MemberCountsRate = math.NaN() }), want: "member_counts_rate must be a positive number"},
		"infinite rate":         {cfg: withChange(func(cfg *Config) { cfg.MemberCountsRate = math.Inf(1) }), want: "member_counts_rate must be a positive number"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, testCase.cfg, nil, WithMemberCounts(&fakeMemberCountWriter{}))

			// then
			require.ErrorContains(t, err, testCase.want)
		})
	}
}

func Test_should_accept_member_count_settings_when_member_counts_are_off(t *testing.T) {
	// given: the per-run cap and rate only matter with member_counts on.
	cfg := testConfig()
	cfg.MemberCountsPerRun = 0
	cfg.MemberCountsRate = 0

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.NoError(t, err)
}
