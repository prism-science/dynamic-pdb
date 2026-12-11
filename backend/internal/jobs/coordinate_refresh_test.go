package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

// refreshCopiedAt is when the fixture's models had their coordinate file described: the day of
// the archive load whose copies RCSB later reissued.
var refreshCopiedAt = time.Date(2026, 8, 10, 14, 0, 0, 0, time.UTC)

// refreshRevision is one version of a fake RCSB entry: its date, groups and categories.
type refreshRevision struct {
	version    string
	date       string
	groups     []string
	categories []string
}

// refreshRCSB serves entries and coordinate files by PDB ID; anything else is a 404, and a
// request for an unknown path fails the test.
type refreshRCSB struct {
	t       *testing.T
	mu      sync.Mutex
	entries map[string]rcsb.EntryDetails
	files   map[string]string
}

func (s *refreshRCSB) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/rest/v1/core/entry/"):
		entry, ok := s.entries[strings.TrimPrefix(r.URL.Path, "/rest/v1/core/entry/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(entry); err != nil {
			s.t.Errorf("encode fake RCSB entry: %v", err)
		}
	case strings.HasPrefix(r.URL.Path, "/download/"):
		file, ok := s.files[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/download/"), ".cif")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, err := w.Write([]byte(file)); err != nil {
			s.t.Errorf("write fake RCSB file: %v", err)
		}
	default:
		s.t.Errorf("the refresh asked the fake RCSB for %s, which it does not serve", r.URL.Path)
		http.NotFound(w, r)
	}
}

// refreshEntryDetails is an RCSB entry whose versions are revisions, in order, all of the
// structure model.
func refreshEntryDetails(revisions ...refreshRevision) rcsb.EntryDetails {
	var details rcsb.EntryDetails
	for index, revision := range revisions {
		ordinal := index + 1
		var major, minor int
		_, err := fmt.Sscanf(revision.version, "%d.%d", &major, &minor)
		if err != nil {
			panic(fmt.Sprintf("version %q: %v", revision.version, err))
		}
		details.RevisionHistory = append(details.RevisionHistory, rcsb.EntryRevisionHistory{
			Ordinal: ordinal, DataContentType: structureModelContentType, MajorRevision: major, MinorRevision: minor,
			RevisionDate: revision.date + "T00:00:00.000+00:00",
		})
		for _, group := range revision.groups {
			details.RevisionGroups = append(details.RevisionGroups, rcsb.EntryRevisionGroup{
				Group: group, DataContentType: structureModelContentType, RevisionOrdinal: ordinal,
			})
		}
		for _, category := range revision.categories {
			details.RevisionCategories = append(details.RevisionCategories, rcsb.EntryRevisionCategory{
				Category: category, DataContentType: structureModelContentType, RevisionOrdinal: ordinal,
			})
		}
		details.AccessionInfo = rcsb.EntryAccessionInfo{
			StatusCode: "REL", RevisionDate: revision.date + "T00:00:00.000+00:00",
			MajorRevision: new(major), MinorRevision: new(minor),
		}
	}
	return details
}

// refreshFileText is a small coordinate file whose revision history lists revisions and whose
// atom line carries marker, so two versions of a file differ.
func refreshFileText(pdbID string, marker string, revisions ...refreshRevision) string {
	var text strings.Builder
	text.WriteString("data_" + pdbID + "\n#\nloop_\n")
	for _, column := range []string{"ordinal", "data_content_type", "major_revision", "minor_revision", "revision_date"} {
		text.WriteString("_pdbx_audit_revision_history." + column + "\n")
	}
	for index, revision := range revisions {
		major, minor, _ := strings.Cut(revision.version, ".")
		fmt.Fprintf(&text, "%d 'Structure model' %s %s %s\n", index+1, major, minor, revision.date)
	}
	text.WriteString("#\n_atom_site.id 1\n_atom_site.type_symbol " + marker + "\n#\n")
	return text.String()
}

func sha256Text(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// The versions of the fixture's entries: 1.0 before the copy, 1.1 after it without new
// coordinates, 1.2 after it with new coordinates.
var (
	refreshV10 = refreshRevision{version: "1.0", date: "2020-01-15"}
	refreshV11 = refreshRevision{
		version: "1.1", date: "2026-08-12",
		groups: []string{"Derived calculations", "Structure summary"}, categories: []string{"chem_comp", "struct_conn"},
	}
	refreshV12AtomSite = refreshRevision{
		version: "1.2", date: "2026-09-02", groups: []string{"Refinement description"}, categories: []string{"atom_site", "refine"},
	}
)

// refreshFixture is the revision fixture with a fake RCSB the refresh reads.
type refreshFixture struct {
	*revisionFixture
	rcsb   *refreshRCSB
	client *rcsb.RemoteClient
	logs   *bytes.Buffer
}

func newRefreshFixture(t *testing.T) *refreshFixture {
	t.Helper()
	fake := &refreshRCSB{t: t, entries: map[string]rcsb.EntryDetails{}, files: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	return &refreshFixture{
		revisionFixture: newRevisionFixture(t),
		rcsb:            fake,
		client:          rcsb.NewClient(rcsb.WithBaseURLs(server.URL, server.URL, server.URL, server.URL), rcsb.WithCacheEntries(0)),
		logs:            &bytes.Buffer{},
	}
}

// coordinateURI is the RCSB coordinate file URL of pdbID on the fake server.
func (f *refreshFixture) coordinateURI(t *testing.T, pdbID string) string {
	t.Helper()
	file, err := f.client.GetFile(context.Background(), pdbID, rcsb.CoordinateFile(pdbID))
	require.NoError(t, err)
	return file.URI
}

// mismatchedModel makes an active Deposited model of pdbID whose primary file is RCSB's coordinate
// file as it was at refreshCopiedAt (copiedText), with a checksum the job found mismatched. RCSB
// now serves entry and file.
func (f *refreshFixture) mismatchedModel(
	t *testing.T,
	pdbID string,
	copiedText string,
	entry rcsb.EntryDetails,
	file string,
	otherFiles ...uuid.UUID,
) fixtureModel {
	t.Helper()
	return f.mismatchedModelAt(t, pdbID, f.coordinateURI(t, pdbID), copiedText, entry, file, otherFiles...)
}

// mismatchedModelAt is mismatchedModel with the model's file at uri; the revision also links
// otherFiles.
func (f *refreshFixture) mismatchedModelAt(
	t *testing.T,
	pdbID string,
	uri string,
	copiedText string,
	entry rcsb.EntryDetails,
	file string,
	otherFiles ...uuid.UUID,
) fixtureModel {
	t.Helper()
	coordinateFile := uuid.New()
	f.exec(t, `insert into artifacts (id, name, level, type, uri, sha256, size_bytes, format, metadata, created_by, created_at)
	           values ($1, $2, 'L2', 'model', $3, $4, $5, 'cif', '{}', $6, $7)`,
		coordinateFile, pdbID+".cif", uri, sha256Text(copiedText), len(copiedText), f.userID, refreshCopiedAt)
	f.exec(t, `insert into artifact_checksums (artifact_id, status, copy_status, sha256, size_bytes, checked_at)
	           values ($1, 'mismatch', 'mismatch', $2, $3, '2026-10-31T09:00:00Z')`,
		coordinateFile, sha256Text(file), len(file))
	model := f.modelWithFile(t, f.entry(t), map[string]any{
		"model_type": "Deposited", "authors": []string{"A. Author"}, "ligands": []string{}, "cofactors": []string{},
		"external_refs": map[string]string{"pdb": pdbID},
	}, coordinateFile, otherFiles...)
	f.indexed(t, model)
	f.rcsb.mu.Lock()
	defer f.rcsb.mu.Unlock()
	f.rcsb.entries[pdbID] = entry
	f.rcsb.files[pdbID] = file
	return model
}

// reissuedModel is a model of pdbID whose file RCSB reissued at version 1.1 without new
// coordinates; its revision also links otherFiles. It returns the model and the file RCSB serves
// now.
func (f *refreshFixture) reissuedModel(t *testing.T, pdbID string, otherFiles ...uuid.UUID) (fixtureModel, string) {
	t.Helper()
	file := refreshFileText(pdbID, "C", refreshV10, refreshV11)
	return f.mismatchedModel(t, pdbID, refreshFileText(pdbID, "C", refreshV10),
		refreshEntryDetails(refreshV10, refreshV11), file, otherFiles...), file
}

// refreshJob makes a refresh job whose pacer does not wait and whose logs the fixture keeps.
func (f *refreshFixture) refreshJob(t *testing.T, cfg CoordinateRefreshConfig) *CoordinateRefreshJob {
	t.Helper()
	if cfg.Rate == 0 {
		cfg.Rate = 1000
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = 2
	}
	job, err := NewCoordinateRefreshJob(f.database, f.client, cfg, slog.New(slog.NewJSONHandler(f.logs, nil)))
	require.NoError(t, err)
	job.sleep = func(context.Context, time.Duration) error { return nil }
	return job
}

func (f *refreshFixture) refresh(t *testing.T, cfg CoordinateRefreshConfig) {
	t.Helper()
	require.NoError(t, f.refreshJob(t, cfg).Run(context.Background()))
}

// logRecords are the run's JSON log lines with message msg.
func (f *refreshFixture) logRecords(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(f.logs.String()), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		if record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

// finished is the last run's "coordinate refresh finished" line.
func (f *refreshFixture) finished(t *testing.T) map[string]any {
	t.Helper()
	records := f.logRecords(t, "coordinate refresh finished")
	require.NotEmpty(t, records)
	return records[len(records)-1]
}

func (f *refreshFixture) artifactRow(t *testing.T, artifactID uuid.UUID) models.Artifact {
	t.Helper()
	artifacts, err := f.database.Artifacts.List(context.Background(), db.ArtifactFilters{ID: &artifactID})
	require.NoError(t, err)
	require.Len(t, artifacts, 1)
	return artifacts[0]
}

func Test_should_write_nothing_and_report_what_rcsb_changed_when_a_dry_run_finds_a_reissued_file(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	model, file := fixture.reissuedModel(t, "1RFA")

	// when
	fixture.refresh(t, CoordinateRefreshConfig{})

	// then
	assert.Equal(t, 1, fixture.revisionCount(t, model))
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
	finished := fixture.finished(t)
	assert.EqualValues(t, 1, finished["examined"])
	assert.EqualValues(t, 1, finished["would_refresh"])
	assert.NotContains(t, finished, "refreshed")
	records := fixture.logRecords(t, "coordinate refresh model")
	require.Len(t, records, 1)
	assert.Equal(t, "would_refresh", records[0]["outcome"])
	assert.Equal(t, "1RFA", records[0]["pdb_id"])
	assert.Equal(t, "1.1", records[0]["rcsb_version"])
	assert.Equal(t, "1.1", records[0]["file_version"])
	assert.Equal(t, sha256Text(file), records[0]["file_sha256"])
	assert.Equal(t, "1.1 (2026-08-12)", records[0]["versions_since_copy"])
	assert.Equal(t, "Derived calculations; Structure summary", records[0]["groups_since_copy"])
	assert.Equal(t, "chem_comp; struct_conn", records[0]["categories_since_copy"])
	assert.Equal(t, false, records[0]["atom_site_changed"])
	assert.Equal(t, true, records[0]["dry_run"])
	splits := fixture.logRecords(t, "coordinate refresh split")
	require.Len(t, splits, 1)
	assert.Equal(t, "Derived calculations; Structure summary", splits[0]["groups_since_copy"])
	assert.EqualValues(t, 1, splits[0]["models"])
	assert.EqualValues(t, 1, splits[0]["would_refresh"])
}

func Test_should_link_a_new_file_with_the_read_bytes_checksum_when_applying_to_a_reissued_file(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	model, file := fixture.reissuedModel(t, "1RFB")
	previous := fixture.artifactRow(t, model.file)

	// when
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

	// then
	active := fixture.active(t, model)
	assert.NotEqual(t, model.revisionID, active.ID)
	require.NotNil(t, active.ParentRevisionID)
	assert.Equal(t, model.revisionID, *active.ParentRevisionID)
	assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
	assert.Equal(t, dataSyncUserID, active.CreatedBy)
	require.NotNil(t, active.PrimaryArtifactID)
	replacement := fixture.artifactRow(t, *active.PrimaryArtifactID)
	assert.NotEqual(t, model.file, replacement.ID)
	assert.Equal(t, previous.Name, replacement.Name)
	assert.Equal(t, previous.URI, replacement.URI)
	assert.Equal(t, previous.Format, replacement.Format)
	assert.Equal(t, models.ArtifactTypeModel, replacement.Type)
	assert.Equal(t, sha256Text(file), stringValue(replacement.SHA256))
	require.NotNil(t, replacement.SizeBytes)
	assert.Equal(t, int64(len(file)), *replacement.SizeBytes)
	assert.Equal(t, map[string]any{archiveVersionMetadataKey: "1.1"}, replacement.Metadata)
	assert.Equal(t, models.ChecksumStatusPending, replacement.Checksum.Status)
	assert.Equal(t, models.ChecksumStatusMismatch, fixture.artifactRow(t, model.file).Checksum.Status)
	assert.ElementsMatch(t, []string{replacement.ID.String(), model.linkedFile.String()},
		fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
	assert.ElementsMatch(t, []string{model.file.String(), model.linkedFile.String()},
		fixture.links(t, "model_revision_artifacts", "artifact_id", model.revisionID))
	assert.Equal(t, []string{fixture.runID.String()}, fixture.links(t, "model_revision_runs", "run_id", active.ID))
	assert.Equal(t, []string{model.metricID.String()}, fixture.links(t, "model_revision_metrics", "metric_id", active.ID))
	assert.Equal(t, models.FieldSources{models.ModelFieldAuthors: {Source: models.FieldSourceDepositor}}, active.FieldSources)
	assert.Equal(t, []string{"A. Author"}, active.Metadata.Authors)
	assert.Nil(t, active.Metadata.AltLocFraction)
	require.NotNil(t, active.ChangeSummary)
	assert.Equal(t, "Coordinate file refreshed from RCSB version 1.1 (2026-08-12): Derived calculations; Structure summary. "+
		"The file read on 2026-08-10 (sha256 "+sha256Text(refreshFileText("1RFB", "C", refreshV10))[:12]+"…) stays on the previous revision.",
		*active.ChangeSummary)
	assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
	assert.EqualValues(t, 1, fixture.finished(t)["refreshed"])
}

func Test_should_find_nothing_to_do_when_a_run_follows_an_applied_one(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	model, _ := fixture.reissuedModel(t, "1RFC")
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

	// when
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

	// then
	assert.Equal(t, 2, fixture.revisionCount(t, model))
	assert.EqualValues(t, 0, fixture.finished(t)["examined"])
}

func Test_should_hold_a_model_whose_coordinates_rcsb_changed_until_the_run_includes_them(t *testing.T) {
	for name, changed := range map[string]refreshRevision{
		"atom_site category":   refreshV12AtomSite,
		"Atomic model group":   {version: "1.2", date: "2026-09-02", groups: []string{"Atomic model"}},
		"same day as the copy": {version: "1.2", date: "2026-08-10", categories: []string{"atom_site"}},
	} {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRefreshFixture(t)
			model := fixture.mismatchedModel(t, "1RFD", refreshFileText("1RFD", "C", refreshV10),
				refreshEntryDetails(refreshV10, changed), refreshFileText("1RFD", "N", refreshV10, changed))

			// when
			fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

			// then
			assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
			assert.EqualValues(t, 1, fixture.finished(t)["atom_site_changed"])
			records := fixture.logRecords(t, "coordinate refresh model")
			assert.Equal(t, true, records[len(records)-1]["atom_site_changed"])

			// when
			fixture.refresh(t, CoordinateRefreshConfig{Apply: true, IncludeAtomSiteChanged: true})

			// then
			assert.NotEqual(t, model.revisionID, fixture.active(t, model).ID)
			assert.EqualValues(t, 1, fixture.finished(t)["refreshed"])
		})
	}
}

func Test_should_not_hold_a_model_when_rcsb_changed_its_coordinates_before_the_copy(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	before := refreshRevision{version: "1.1", date: "2026-08-09", categories: []string{"atom_site"}, groups: []string{"Atomic model"}}
	after := refreshRevision{version: "1.2", date: "2026-08-12", groups: []string{"Structure summary"}}
	model := fixture.mismatchedModel(t, "1RFE", refreshFileText("1RFE", "C", refreshV10, before),
		refreshEntryDetails(refreshV10, before, after), refreshFileText("1RFE", "C", refreshV10, before, after))

	// when
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

	// then
	assert.NotEqual(t, model.revisionID, fixture.active(t, model).ID)
	records := fixture.logRecords(t, "coordinate refresh model")
	require.Len(t, records, 1)
	assert.Equal(t, "1.2 (2026-08-12)", records[0]["versions_since_copy"])
	assert.Equal(t, false, records[0]["atom_site_changed"])
}

func Test_should_leave_a_model_as_it_is_when_rcsb_gives_no_reason_to_refresh(t *testing.T) {
	for name, testCase := range map[string]struct {
		outcome string
		setup   func(t *testing.T, fixture *refreshFixture) fixtureModel
	}{
		"file matches its checksum again": {outcome: "matches_again", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			file := refreshFileText("1RFF", "C", refreshV10)
			return fixture.mismatchedModel(t, "1RFF", file, refreshEntryDetails(refreshV10), file)
		}},
		"file and entry name other versions": {outcome: "version_disagrees", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			return fixture.mismatchedModel(t, "1RFG", refreshFileText("1RFG", "C", refreshV10),
				refreshEntryDetails(refreshV10, refreshV11), refreshFileText("1RFG", "N", refreshV10))
		}},
		"rcsb has no entry": {outcome: "rcsb_not_found", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			model, _ := fixture.reissuedModel(t, "1RFH")
			fixture.rcsb.mu.Lock()
			defer fixture.rcsb.mu.Unlock()
			delete(fixture.rcsb.entries, "1RFH")
			return model
		}},
		"rcsb has no file": {outcome: "rcsb_not_found", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			model, _ := fixture.reissuedModel(t, "1RFI")
			fixture.rcsb.mu.Lock()
			defer fixture.rcsb.mu.Unlock()
			delete(fixture.rcsb.files, "1RFI")
			return model
		}},
		"file is not rcsb's coordinate file": {outcome: "not_rcsb_file", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			file := refreshFileText("1RFJ", "C", refreshV10, refreshV11)
			return fixture.mismatchedModelAt(t, "1RFJ", "https://example.org/1RFJ.cif",
				refreshFileText("1RFJ", "C", refreshV10), refreshEntryDetails(refreshV10, refreshV11), file)
		}},
		"file has no revision history": {outcome: "failed", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			return fixture.mismatchedModel(t, "1RFK", refreshFileText("1RFK", "C", refreshV10),
				refreshEntryDetails(refreshV10, refreshV11), "data_1RFK\n_atom_site.id 1\n")
		}},
		"a revision waits for review": {outcome: "in_review", setup: func(t *testing.T, fixture *refreshFixture) fixtureModel {
			model, _ := fixture.reissuedModel(t, "1RFL")
			fixture.inReview(t, model)
			return model
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRefreshFixture(t)
			model := testCase.setup(t, fixture)
			revisions := fixture.revisionCount(t, model)

			// when
			fixture.refresh(t, CoordinateRefreshConfig{Apply: true})

			// then
			assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
			assert.Equal(t, revisions, fixture.revisionCount(t, model))
			finished := fixture.finished(t)
			assert.EqualValues(t, 1, finished["examined"])
			assert.EqualValues(t, 1, finished[testCase.outcome])
			assert.EqualValues(t, 0, finished["refreshed"])
		})
	}
}

func Test_should_report_changed_meanwhile_when_the_listed_revision_is_no_longer_active(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	model, _ := fixture.reissuedModel(t, "1RFM")
	job := fixture.refreshJob(t, CoordinateRefreshConfig{Apply: true})
	listed, err := fixture.database.CoordinateRefresh.MismatchedAfter(context.Background(), "", 10, nil)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	found, err := job.examine(context.Background(), listed[0])
	require.NoError(t, err)
	require.Equal(t, refreshRefresh, found.outcome)
	listed[0].RevisionID = uuid.New()

	// when
	outcome, err := job.write(context.Background(), listed[0], found)

	// then
	require.NoError(t, err)
	assert.Equal(t, refreshChangedMeanwhile, outcome)
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
}

func Test_should_refresh_only_the_named_models_and_stop_at_the_limit(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	first, _ := fixture.reissuedModel(t, "1RFN")
	second, _ := fixture.reissuedModel(t, "1RFO")
	third, _ := fixture.reissuedModel(t, "1RFP")

	// when
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true, PDBIDs: []string{"1RFO", "1RFP"}, Limit: 1})

	// then: the run takes models in ID order, which the fixture's random entry IDs decide
	assert.Equal(t, first.revisionID, fixture.active(t, first).ID)
	refreshed := 0
	for _, named := range []fixtureModel{second, third} {
		if fixture.active(t, named).ID != named.revisionID {
			refreshed++
		}
	}
	assert.Equal(t, 1, refreshed)
	finished := fixture.finished(t)
	assert.Equal(t, "limit", finished["stopped_by"])
	assert.EqualValues(t, 1, finished["refreshed"])
}

func Test_should_count_a_model_whose_sync_job_applied_an_older_version(t *testing.T) {
	// given
	fixture := newRefreshFixture(t)
	model, _ := fixture.reissuedModel(t, "1RFQ")
	fixture.exec(t, `insert into data_sync_jobs (entry_id, model_id, scheduled_at, archive_revision_ordinal, archive_version)
	                 values ($1, $2, now(), 1, '1.0')`, model.entryID, model.id)

	// when
	fixture.refresh(t, CoordinateRefreshConfig{})

	// then
	assert.EqualValues(t, 1, fixture.finished(t)["sync_version_behind"])
	assert.Equal(t, true, fixture.logRecords(t, "coordinate refresh model")[0]["sync_version_behind"])
}

func Test_should_queue_a_refreshed_model_for_rscc_again_when_its_last_attempt_failed_on_the_old_file(t *testing.T) {
	// given: an X-ray model with its structure factors, whose RSCC failed on the reissued file
	fixture := newRefreshFixture(t)
	structureFactors := uuid.New()
	fixture.exec(t, `insert into artifacts (id, name, level, type, uri, created_by, created_at)
	                 values ($1, '1RFR-sf.cif', 'L2', 'structure_factors', 'https://files.rcsb.org/download/1RFR-sf.cif', $2, now())`,
		structureFactors, fixture.userID)
	model, _ := fixture.reissuedModel(t, "1RFR", structureFactors)
	fixture.exec(t, `update entry_revisions set metadata = '{"method": "X-ray crystallography", "external_refs": {"pdb": "1RFR"}}'
	                 where entry_id = $1`, model.entryID)
	fixture.exec(t, `insert into model_computations (model_id, kind, model_artifact_id, status, reason, finished_at)
	                 values ($1, 'model_rscc', $2, 'failed', 'model_file_not_stored', now())`, model.id, model.file)
	software := models.ComputationSoftware{Name: "cctbx", Version: "2025.4"}
	queued, err := fixture.database.ModelComputations.AddModelRSCCDue(context.Background(), software, time.Now().UTC())
	require.NoError(t, err)
	require.Zero(t, queued)

	// when
	fixture.refresh(t, CoordinateRefreshConfig{Apply: true})
	queued, err = fixture.database.ModelComputations.AddModelRSCCDue(context.Background(), software, time.Now().UTC())

	// then
	require.NoError(t, err)
	assert.EqualValues(t, 1, queued)
	var row struct {
		Status   string    `db:"status"`
		Artifact uuid.UUID `db:"model_artifact_id"`
	}
	require.NoError(t, fixture.raw.Get(&row, `select status, model_artifact_id from model_computations where model_id = $1`, model.id))
	assert.Equal(t, "pending", row.Status)
	assert.Equal(t, *fixture.active(t, model).PrimaryArtifactID, row.Artifact)
}
