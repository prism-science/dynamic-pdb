package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The archive import job's end-to-end tests run the job binary against one RCSB stub that serves
// several entries. The tests share the run's schema and the job's database lock, so none of them
// runs in parallel.

// archiveImportStub serves RCSB for several PDB IDs, each from its own rcsbStub, plus the Search
// endpoint (/search) that lists released and the GraphQL endpoint (/summaries) that serves
// summaries.
type archiveImportStub struct {
	server    *httptest.Server
	mu        sync.Mutex
	entries   map[string]*rcsbStub
	released  []string
	summaries map[string]map[string]any
	// withoutStructureFactors names the entries whose structure factors file answers 404.
	withoutStructureFactors map[string]bool
}

func newArchiveImportStub(t *testing.T) *archiveImportStub {
	t.Helper()
	stub := &archiveImportStub{
		entries:                 map[string]*rcsbStub{},
		summaries:               map[string]map[string]any{},
		withoutStructureFactors: map[string]bool{},
	}
	stub.server = httptest.NewServer(http.HandlerFunc(stub.handle))
	t.Cleanup(stub.server.Close)
	return stub
}

// release makes RCSB list pdbID as released, with summary, and serve its entry.
func (s *archiveImportStub) release(pdbID string, summary map[string]any) *rcsbStub {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := &rcsbStub{pdbID: pdbID, nonce: pdbID + "-nonce"}
	s.entries[pdbID] = entry
	s.released = append(s.released, pdbID)
	s.summaries[pdbID] = summary
	return entry
}

// dropStructureFactors makes RCSB answer 404 for pdbID's structure factors file.
func (s *archiveImportStub) dropStructureFactors(pdbID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withoutStructureFactors[pdbID] = true
}

// setReleased replaces what RCSB lists as released.
func (s *archiveImportStub) setReleased(pdbIDs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append([]string(nil), pdbIDs...)
}

func (s *archiveImportStub) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/search":
		s.mu.Lock()
		released := append([]string(nil), s.released...)
		s.mu.Unlock()
		writeJSON(w, map[string]any{"total_count": len(released), "result_set": released})
	case "/summaries":
		var request struct {
			Variables struct {
				IDs []string `json:"ids"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		entries := make([]map[string]any, 0, len(request.Variables.IDs))
		for _, id := range request.Variables.IDs {
			if summary, ok := s.summaries[id]; ok {
				entries = append(entries, summary)
			}
		}
		s.mu.Unlock()
		writeJSON(w, map[string]any{"data": map[string]any{"entries": entries}})
	default:
		if s.servesNoStructureFactors(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		entry := s.entryFor(r.URL.Path)
		if entry == nil {
			http.NotFound(w, r)
			return
		}
		entry.handle(w, r)
	}
}

func (s *archiveImportStub) servesNoStructureFactors(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for pdbID := range s.withoutStructureFactors {
		if path == "/download/"+pdbID+"-sf.cif" {
			return true
		}
	}
	return false
}

// entryFor returns the entry whose PDB ID the path names, as RCSB's paths do (/entry/9ABC,
// /download/9ABC.cif, /images/structures/ab/9abc/9abc_assembly-1.jpeg); for the author query at
// /graphql, any entry, since they all answer it alike.
func (s *archiveImportStub) entryFor(path string) *rcsbStub {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, entry := range s.entries {
		if path == "/graphql" {
			return entry
		}
		for _, name := range []string{id, strings.ToLower(id)} {
			for _, next := range []string{"/", ".", "-", "_"} {
				if strings.Contains(path, "/"+name+next) {
					return entry
				}
			}
			if strings.HasSuffix(path, "/"+name) {
				return entry
			}
		}
	}
	return nil
}

func (s *archiveImportStub) URL() string {
	return s.server.URL
}

// releasedXRaySummary is RCSB's GraphQL summary of a released X-ray entry with structure factors.
func releasedXRaySummary(pdbID string, resolution float64, related ...map[string]any) map[string]any {
	if related == nil {
		related = []map[string]any{}
	}
	return map[string]any{
		"rcsb_id": pdbID,
		"rcsb_accession_info": map[string]any{
			"initial_release_date":           "2026-11-25T00:00:00Z",
			"has_released_experimental_data": "Y",
			"status_code":                    "REL",
		},
		"exptl":                 []map[string]any{{"method": "X-RAY DIFFRACTION"}},
		"rcsb_entry_info":       map[string]any{"resolution_combined": []float64{resolution}},
		"pdbx_database_related": related,
	}
}

func buildArchiveImportJob(t *testing.T, root string) string {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "archive-import-job")
	cmd := exec.Command(goCommand(), "build", "-o", binaryPath, "./backend/cmd/archive-import-job")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(root, ".tmp", "go-build-cache"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return binaryPath
}

// archiveImportRun is one run of the job binary.
type archiveImportRun struct {
	t      *testing.T
	root   string
	binary string
	rcsb   *archiveImportStub
	s3     *s3Stub
}

// run runs the job in mode with the local config and extraEnv, and returns its output; it fails
// the test when the job exits with an error.
func (r archiveImportRun) run(mode string, extraEnv ...string) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.binary, "-mode", mode)
	cmd.Dir = filepath.Join(r.root, "backend")
	cmd.Env = append(os.Environ(),
		"DYNAMIC_PDB_ENV=local",
		"DYNAMIC_PDB_DB_CONNECTION_PARAMS="+runConnectionParams(),
		"DYNAMIC_PDB_CDN_S3_ENDPOINT="+r.s3.URL(),
		"DYNAMIC_PDB_CDN_S3_ACCESS_KEY_ID=AKIAEXAMPLE",
		"DYNAMIC_PDB_CDN_S3_SECRET_ACCESS_KEY=secret",
		"AWS_EC2_METADATA_DISABLED=true",
	)
	cmd.Env = append(cmd.Env, r.rcsbEnv()...)
	cmd.Env = append(cmd.Env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	require.NoError(r.t, err, output.String())
	return output.String()
}

// rcsbEnv points the job, or a backend, at the stub instead of RCSB and SIFTS.
func (r archiveImportRun) rcsbEnv() []string {
	return []string{
		"DYNAMIC_PDB_RCSB_DATA_URL=" + r.rcsb.URL(),
		"DYNAMIC_PDB_RCSB_FILES_URL=" + r.rcsb.URL(),
		"DYNAMIC_PDB_RCSB_WWW_URL=" + r.rcsb.URL(),
		"DYNAMIC_PDB_RCSB_CDN_URL=" + r.rcsb.URL(),
		"DYNAMIC_PDB_RCSB_SEARCH_URL=" + r.rcsb.URL() + "/search",
		"DYNAMIC_PDB_RCSB_GRAPHQL_URL=" + r.rcsb.URL() + "/summaries",
		"DYNAMIC_PDB_SIFTS_URL=" + r.rcsb.URL(),
	}
}

// backfillEnv turns the backfill on over the stub's release window.
func backfillEnv(extra ...string) []string {
	return append([]string{
		"DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_ENABLED=true",
		"DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_RELEASED_FROM=2026-11-01",
		"DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_RELEASED_TO=2026-11-30",
	}, extra...)
}

func newArchiveImportRun(t *testing.T) archiveImportRun {
	t.Helper()
	root := repoRoot(t)
	s3 := newS3Stub(t)
	t.Cleanup(s3.Close)
	return archiveImportRun{t: t, root: root, binary: buildArchiveImportJob(t, root), rcsb: newArchiveImportStub(t), s3: s3}
}

func skipUnlessIntegration(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}
}

type importLedgerRow struct {
	Outcome       string
	Reason        *string
	EntryID       *string
	ModelID       *string
	OriginalPDBID *string
	Error         *string
	DryRun        bool
	Attempts      int
}

func importLedger(t *testing.T, database integrationDB, pdbID string) importLedgerRow {
	t.Helper()
	var row importLedgerRow
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select outcome, reason, entry_id, model_id, original_pdb_id, error, dry_run, attempts
		 from archive_import_items where pdb_id = $1`, pdbID,
	).Scan(&row.Outcome, &row.Reason, &row.EntryID, &row.ModelID, &row.OriginalPDBID, &row.Error, &row.DryRun, &row.Attempts))
	return row
}

type importRunRow struct {
	Status            string
	DryRun            bool
	Listed            int
	PreviouslyDecided int
	Added             int
	SkippedRule       int
	HeldRerefinement  int
	AlreadyHeld       int
	Failed            int
}

func lastImportRun(t *testing.T, database integrationDB) importRunRow {
	t.Helper()
	var row importRunRow
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status, dry_run, listed, previously_decided, added, skipped_rule, held_rerefinement,
		        already_held, failed
		 from archive_import_runs order by started_at desc limit 1`,
	).Scan(&row.Status, &row.DryRun, &row.Listed, &row.PreviouslyDecided, &row.Added, &row.SkippedRule,
		&row.HeldRerefinement, &row.AlreadyHeld, &row.Failed))
	return row
}

func listStrings(t *testing.T, database integrationDB, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Conn.QueryContext(t.Context(), query, args...)
	require.NoError(t, err)
	defer func() { assert.NoError(t, rows.Close()) }()
	var values []string
	for rows.Next() {
		var value string
		require.NoError(t, rows.Scan(&value))
		values = append(values, value)
	}
	require.NoError(t, rows.Err())
	return values
}

func countRows(t *testing.T, database integrationDB, query string, args ...any) int {
	t.Helper()
	var count int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(), query, args...).Scan(&count))
	return count
}

func Test_should_add_qualifying_entry_with_its_deposited_model_and_join_the_sync_when_backfill_runs(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	auth := seedUserAndIssueToken(t, database)
	pdbID := integrationPDBID()
	pdbIDLower := strings.ToLower(pdbID)
	job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4))

	// when
	output := job.run("backfill", backfillEnv()...)

	// then
	assert.Contains(t, output, "archive import finished")
	assert.Contains(t, output, "added=1")
	ledger := importLedger(t, database, pdbID)
	assert.Equal(t, "added", ledger.Outcome)
	require.NotNil(t, ledger.EntryID)
	require.NotNil(t, ledger.ModelID)
	entryID, modelID := *ledger.EntryID, *ledger.ModelID
	run := lastImportRun(t, database)
	assert.Equal(t, importRunRow{Status: "complete", Listed: 1, Added: 1}, run)

	var entryState, revisionState, createdBy string
	var thumbnail *string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select e.state, r.state, r.created_by, r.thumbnail_image_url
		 from entries e join entry_revisions r on r.entry_id = e.id
		 where e.id = $1 and r.metadata->'external_refs'->>'pdb' = $2`, entryID, pdbID,
	).Scan(&entryState, &revisionState, &createdBy, &thumbnail))
	assert.Equal(t, "active", entryState)
	assert.Equal(t, "active", revisionState, "a new entry is published at once")
	assert.Equal(t, dataSyncUserID, createdBy)
	require.NotNil(t, thumbnail)
	assert.Contains(t, *thumbnail, entryID+"/artifacts/")
	assert.Equal(t, 1, countString(job.s3.uploadFilenames(), pdbIDLower+"_assembly-1.jpeg"))

	var modelTitle, modelType, purpose, modelPDBID, modelRevisionState string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select r.title, r.metadata->>'model_type', r.metadata->>'purpose', r.metadata->'external_refs'->>'pdb', r.state
		 from models m join model_revisions r on r.model_id = m.id
		 where m.id = $1 and m.entry_id = $2 and m.state = 'active'`, modelID, entryID,
	).Scan(&modelTitle, &modelType, &purpose, &modelPDBID, &modelRevisionState))
	assert.Equal(t, "Deposited model", modelTitle)
	assert.Equal(t, "Deposited", modelType)
	assert.Equal(t, "Reference", purpose)
	assert.Equal(t, pdbID, modelPDBID)
	assert.Equal(t, "active", modelRevisionState)

	var scheduledAt time.Time
	var entryVersion string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select scheduled_at, archive_version from data_sync_jobs where entry_id = $1 and model_id is null`, entryID,
	).Scan(&scheduledAt, &entryVersion))
	assert.WithinRange(t, scheduledAt, time.Now().Add(6*24*time.Hour), time.Now().Add(15*24*time.Hour))
	assert.Equal(t, "1.1", entryVersion, "the sync starts from the version the entry was built from")
	assert.Equal(t, 1, countRows(t, database,
		`select count(*) from data_sync_jobs where entry_id = $1 and model_id = $2 and archive_version = '1.1'`,
		entryID, modelID))

	backend := startBackendWithEnv(t, job.root, buildBackend(t, job.root), job.s3.URL(), job.rcsbEnv())
	found := getJSON[entryListResponse](t, backend.URL+"/v1/entries?pdb_id="+pdbID, auth.AccessToken)
	require.Len(t, found.Items, 1)
	assert.Equal(t, entryID, found.Items[0].ID)
	entry := getJSON[entryDocumentResponse](t, backend.URL+"/v1/entries/"+entryID, auth.AccessToken).Entry()
	assert.Equal(t, new("example structure"), entry.Title)
	assert.Equal(t, []proteinSequence{{Sequence: "ACDE"}}, entry.ProteinSequences)
	assert.Equal(t, map[string]any{"pdb": pdbID}, entry.Metadata["external_refs"])
	artifacts := getJSON[artifactListResponse](t, backend.URL+"/v1/entries/"+entryID+"/artifacts", auth.AccessToken)
	assert.Equal(t, []string{pdbIDLower + ".fasta"}, artifactNames(artifacts.Items))
	modelFiles := listStrings(t, database,
		`select a.name || ' ' || a.level || ' ' || a.type || ' ' || a.format || ' ' || a.uri
		 from model_revisions r
		 join model_revision_artifacts link on link.model_revision_id = r.id
		 join artifacts a on a.id = link.artifact_id
		 where r.model_id = $1`, modelID)
	assert.ElementsMatch(t, []string{
		pdbIDLower + "-sf.cif L1 structure_factors structure_factors_cif " + job.rcsb.URL() + "/download/" + pdbID + "-sf.cif",
		pdbIDLower + ".cif L2 model cif " + job.rcsb.URL() + "/download/" + pdbID + ".cif",
	}, modelFiles)
	models := getJSON[modelListResponse](t, backend.URL+"/v1/entries/"+entryID+"/models", auth.AccessToken)
	require.Len(t, models.Items, 1)
	metricKeys := make([]string, 0, len(models.Items[0].Metrics))
	for _, metric := range models.Items[0].Metrics {
		metricKeys = append(metricKeys, metric.Key)
	}
	assert.ElementsMatch(t, []string{"r_work", "r_free", "clashscore", "ramachandran_outliers"}, metricKeys)

	// The entry joins the sync, and the sync finds nothing to change: the import wrote the values
	// a sync of the same RCSB version gives. A sync run even from an older recorded version adds
	// no revision, and records the version it applied.
	_, err := database.Conn.ExecContext(t.Context(),
		`update data_sync_jobs set scheduled_at = now(), archive_version = '1.0', archive_revision_ordinal = 1
		 where entry_id = $1`, entryID)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return countRows(t, database,
			`select count(*) from data_sync_jobs
			 where entry_id = $1 and archive_version = '1.1' and scheduled_at > now() + interval '6 days'`,
			entryID) == 2
	}, 15*time.Second, 100*time.Millisecond, backend.Logs())
	assert.Equal(t, 1, countRows(t, database, `select count(*) from entry_revisions where entry_id = $1`, entryID))
	assert.Equal(t, 1, countRows(t, database, `select count(*) from model_revisions where model_id = $1`, modelID))
}

func Test_should_add_deposited_model_with_residue_values_but_no_rscc_when_backfill_runs(t *testing.T) {
	skipUnlessIntegration(t)

	// given: RCSB serves wwPDB's per-residue RSCC, B and occupancy for the new entry
	job := newArchiveImportRun(t)
	database := setupDB(t)
	pdbID := integrationPDBID()
	job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4)).setResidueValues(true)

	// when
	output := job.run("backfill", backfillEnv()...)

	// then: rscc is computed with mmtbx (#241), so the Deposited model gets RCSB's B and
	// occupancy only
	assert.Contains(t, output, "added=1")
	ledger := importLedger(t, database, pdbID)
	require.NotNil(t, ledger.EntryID)
	require.NotNil(t, ledger.ModelID)
	entryID, modelID := *ledger.EntryID, *ledger.ModelID
	var residueDataJSON []byte
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select metadata -> 'residue_data' from model_revisions where model_id = $1 and state = 'active'`, modelID,
	).Scan(&residueDataJSON))
	var residueData []map[string]any
	require.NoError(t, json.Unmarshal(residueDataJSON, &residueData))
	assert.Equal(t, []map[string]any{
		{
			"label_asym_id": "A", "label_seq_id": 1.0, "label_comp_id": "ALA", "auth_asym_id": "A",
			"auth_seq_id": 1.0, "b_iso": 12.5, "occupancy": 1.0,
		},
		{
			"label_asym_id": "A", "label_seq_id": 2.0, "label_comp_id": "CYS", "auth_asym_id": "A",
			"auth_seq_id": 2.0, "occupancy": 0.5,
		},
	}, residueData)

	// The model sync applies the same version from an older recorded one and adds no revision:
	// it gives a model that shows no rscc the same residue data the import gave.
	backend := startBackendWithEnv(t, job.root, buildBackend(t, job.root), job.s3.URL(), job.rcsbEnv())
	_, err := database.Conn.ExecContext(t.Context(),
		`update data_sync_jobs set scheduled_at = now(), archive_version = '1.0', archive_revision_ordinal = 1
		 where entry_id = $1`, entryID)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return countRows(t, database,
			`select count(*) from data_sync_jobs
			 where entry_id = $1 and archive_version = '1.1' and scheduled_at > now() + interval '6 days'`,
			entryID) == 2
	}, 15*time.Second, 100*time.Millisecond, backend.Logs())
	assert.Equal(t, 1, countRows(t, database, `select count(*) from model_revisions where model_id = $1`, modelID))
}

func Test_should_file_rerefinement_of_held_entry_for_review_when_weekly_run_finds_it(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	auth := seedUserAndIssueToken(t, database)
	original := integrationPDBID()
	rerefinement := integrationPDBID()
	job.rcsb.release(original, releasedXRaySummary(original, 1.4))
	job.run("backfill", backfillEnv()...)
	originalEntryID := *importLedger(t, database, original).EntryID
	// The re-refinement fails the rule (2.6 Å); it is filed because it re-refines a held entry.
	job.rcsb.release(rerefinement, releasedXRaySummary(rerefinement, 2.6, map[string]any{
		"db_name": "PDB", "db_id": original, "content_type": "re-refinement", "details": "",
	}))
	job.rcsb.setReleased(rerefinement)
	weekly := []string{
		"DYNAMIC_PDB_ARCHIVE_IMPORT_WEEKLY_ENABLED=true",
		"DYNAMIC_PDB_ARCHIVE_IMPORT_WEEKLY_FIRST_RELEASE_DATE=" + time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02"),
	}

	// when
	output := job.run("weekly", weekly...)

	// then
	assert.Contains(t, output, "held_rerefinement=1")
	ledger := importLedger(t, database, rerefinement)
	assert.Equal(t, "held_rerefinement", ledger.Outcome)
	assert.Equal(t, &original, ledger.OriginalPDBID)
	assert.Equal(t, &originalEntryID, ledger.EntryID)
	require.NotNil(t, ledger.ModelID)
	var revisionID, title, origin, modelPDBID string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select r.id, r.title, r.metadata->>'origin', r.metadata->'external_refs'->>'pdb'
		 from models m join model_revisions r on r.model_id = m.id
		 where m.id = $1 and m.entry_id = $2 and r.state = 'in_review'`, *ledger.ModelID, originalEntryID,
	).Scan(&revisionID, &title, &origin, &modelPDBID))
	assert.Equal(t, "Deposited model (re-refinement "+rerefinement+")", title)
	assert.Equal(t, "archive", origin)
	assert.Equal(t, rerefinement, modelPDBID)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, rerefinement),
		"a re-refinement never becomes an entry of its own")
	assert.Equal(t, 0, countRows(t, database, `select count(*) from data_sync_jobs where model_id = $1`, *ledger.ModelID))

	backend := startBackendWithEnv(t, job.root, buildBackend(t, job.root), job.s3.URL(), job.rcsbEnv())
	patchJSON(t, backend.URL+"/v1/entries/"+originalEntryID+"/models/"+*ledger.ModelID+"/revisions/"+revisionID,
		auth.AccessToken, map[string]any{"state": "active"}, http.StatusConflict)

	again := job.run("weekly", weekly...)
	assert.Contains(t, again, "previously_decided=1")
	assert.Equal(t, 1, countRows(t, database,
		`select count(*) from model_revisions r join models m on m.id = r.model_id
		 where m.entry_id = $1 and r.metadata->'external_refs'->>'pdb' = $2`, originalEntryID, rerefinement))
}

func Test_should_record_failure_and_create_nothing_when_rcsb_fails_for_the_entry(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	pdbID := integrationPDBID()
	entry := job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4))
	entry.setEntryStatus(http.StatusNotFound)

	// when
	output := job.run("backfill", backfillEnv()...)
	first := importLedger(t, database, pdbID)
	firstRun := lastImportRun(t, database)
	job.run("backfill", backfillEnv()...)
	job.run("backfill", backfillEnv()...)
	settled := job.run("backfill", backfillEnv()...)

	// then
	assert.Contains(t, output, "failed=1")
	assert.Equal(t, "failed", first.Outcome)
	require.NotNil(t, first.Error)
	assert.Contains(t, *first.Error, "not found")
	assert.Nil(t, first.EntryID)
	assert.Equal(t, "complete", firstRun.Status, "one entry's failure does not stop the run")
	assert.Equal(t, 3, importLedger(t, database, pdbID).Attempts, "three runs in a row try a failing entry")
	assert.Contains(t, settled, "previously_decided=1")
	assert.Contains(t, settled, "failed=0")
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, pdbID))
	assert.Empty(t, job.s3.uploadFilenames())
}

func Test_should_store_nothing_of_the_entry_when_its_transaction_fails_at_the_ledger_row(t *testing.T) {
	skipUnlessIntegration(t)

	// given an entry whose "added" ledger row, the last write before the thumbnail upload, the
	// database refuses
	job := newArchiveImportRun(t)
	database := setupDB(t)
	pdbID := integrationPDBID()
	job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4))
	refuseAddedLedgerRow(t, database, pdbID)
	syncJobsBefore := countRows(t, database, `select count(*) from data_sync_jobs`)

	// when
	output := job.run("backfill", backfillEnv()...)

	// then the whole transaction is rolled back, nothing is uploaded, and the ledger has the failure
	assert.Contains(t, output, "failed=1")
	ledger := importLedger(t, database, pdbID)
	assert.Equal(t, "failed", ledger.Outcome)
	require.NotNil(t, ledger.Error)
	assert.Contains(t, *ledger.Error, "refused by the test")
	assert.Nil(t, ledger.EntryID)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, pdbID))
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from model_revisions where metadata->'external_refs'->>'pdb' = $1`, pdbID))
	assert.Equal(t, syncJobsBefore, countRows(t, database, `select count(*) from data_sync_jobs`))
	assert.Empty(t, job.s3.uploadFilenames())
}

// refuseAddedLedgerRow makes the database refuse an "added" ledger row for pdbID until the test
// ends, and settles pdbID's failure then (settleFailureAtEnd).
func refuseAddedLedgerRow(t *testing.T, database integrationDB, pdbID string) {
	t.Helper()
	require.Regexp(t, `^[0-9A-Z]{4}$`, pdbID, "the PDB ID goes into the trigger's SQL")
	function := "refuse_added_" + strings.ToLower(pdbID)
	_, err := database.Conn.ExecContext(t.Context(), fmt.Sprintf(
		`create function %[1]s() returns trigger language plpgsql as $$
		 begin
		   if new.pdb_id = '%[2]s' and new.outcome = 'added' then
		     raise exception 'added row of %[2]s refused by the test';
		   end if;
		   return new;
		 end $$;
		 create trigger %[1]s before insert or update on archive_import_items
		   for each row execute function %[1]s();`, function, pdbID))
	require.NoError(t, err)
	settleFailureAtEnd(t, database, pdbID)
	t.Cleanup(func() {
		_, err := database.Conn.ExecContext(context.Background(), fmt.Sprintf(
			`drop trigger %[1]s on archive_import_items; drop function %[1]s();`, function))
		assert.NoError(t, err)
	})
}

// settleFailureAtEnd marks pdbID's failure as tried three times when the test ends, so the runs of
// later tests, whose RCSB stubs do not serve it, do not try it again.
func settleFailureAtEnd(t *testing.T, database integrationDB, pdbID string) {
	t.Helper()
	t.Cleanup(func() {
		_, err := database.Conn.ExecContext(context.Background(),
			`update archive_import_items set attempts = 3 where pdb_id = $1 and outcome = 'failed'`, pdbID)
		assert.NoError(t, err)
	})
}

func Test_should_record_failure_and_add_nothing_when_rcsb_serves_no_structure_factors_the_rule_requires(t *testing.T) {
	skipUnlessIntegration(t)

	// given an entry that meets the rule, released with experimental data, whose structure
	// factors file RCSB does not serve yet
	job := newArchiveImportRun(t)
	database := setupDB(t)
	pdbID := integrationPDBID()
	job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4))
	job.rcsb.dropStructureFactors(pdbID)
	settleFailureAtEnd(t, database, pdbID)

	// when
	output := job.run("backfill", backfillEnv()...)

	// then it is a failure the next runs try again, and nothing of it is stored
	assert.Contains(t, output, "failed=1")
	ledger := importLedger(t, database, pdbID)
	assert.Equal(t, "failed", ledger.Outcome)
	require.NotNil(t, ledger.Error)
	assert.Contains(t, *ledger.Error, "no structure factors file")
	assert.Equal(t, 1, ledger.Attempts)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, pdbID))
	assert.Empty(t, job.s3.uploadFilenames())
}

func Test_should_file_rerefinement_under_its_original_when_one_run_adds_both(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	original := integrationPDBID()
	rerefinement := integrationPDBID()
	// RCSB lists the re-refinement first, and it meets the rule (1.8 Å) on its own.
	job.rcsb.release(rerefinement, releasedXRaySummary(rerefinement, 1.8, map[string]any{
		"db_name": "PDB", "db_id": original, "content_type": "re-refinement", "details": "",
	}))
	job.rcsb.release(original, releasedXRaySummary(original, 1.4))

	// when
	output := job.run("backfill", backfillEnv()...)

	// then
	assert.Contains(t, output, "added=1")
	assert.Contains(t, output, "held_rerefinement=1")
	originalEntryID := importLedger(t, database, original).EntryID
	require.NotNil(t, originalEntryID)
	ledger := importLedger(t, database, rerefinement)
	assert.Equal(t, "held_rerefinement", ledger.Outcome)
	assert.Equal(t, &original, ledger.OriginalPDBID)
	assert.Equal(t, originalEntryID, ledger.EntryID)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, rerefinement),
		"a re-refinement never becomes an entry of its own")
}

func Test_should_record_what_it_would_do_and_create_nothing_when_dry_run_runs(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	pdbID := integrationPDBID()
	job.rcsb.release(pdbID, releasedXRaySummary(pdbID, 1.4))

	// when
	output := job.run("backfill", backfillEnv("DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_DRY_RUN=true")...)

	// then
	assert.Contains(t, output, "dry_run=true")
	ledger := importLedger(t, database, pdbID)
	assert.Equal(t, "added", ledger.Outcome, "added means would add in a dry run")
	assert.True(t, ledger.DryRun)
	assert.Nil(t, ledger.EntryID)
	run := lastImportRun(t, database)
	assert.True(t, run.DryRun)
	assert.Equal(t, 1, run.Added)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' = $1`, pdbID))
	assert.Empty(t, job.s3.uploadFilenames())
}

func Test_should_file_rerefinement_once_its_failed_original_is_imported_when_a_later_run_retries_both(t *testing.T) {
	skipUnlessIntegration(t)

	// given: RCSB fails the original on the first run; its re-refinement fails the rule (2.6 Å)
	job := newArchiveImportRun(t)
	database := setupDB(t)
	original := integrationPDBID()
	rerefinement := integrationPDBID()
	originalEntry := job.rcsb.release(original, releasedXRaySummary(original, 1.4))
	job.rcsb.release(rerefinement, releasedXRaySummary(rerefinement, 2.6, map[string]any{
		"db_name": "PDB", "db_id": original, "content_type": "re-refinement", "details": "",
	}))
	originalEntry.setEntryStatus(http.StatusNotFound)
	job.run("backfill", backfillEnv()...)
	waiting := importLedger(t, database, rerefinement)
	originalEntry.setEntryStatus(0)

	// when
	output := job.run("backfill", backfillEnv()...)

	// then
	assert.Equal(t, "failed", waiting.Outcome, "it waits for its original")
	assert.Contains(t, output, "added=1")
	assert.Contains(t, output, "held_rerefinement=1")
	originalEntryID := importLedger(t, database, original).EntryID
	require.NotNil(t, originalEntryID)
	ledger := importLedger(t, database, rerefinement)
	assert.Equal(t, "held_rerefinement", ledger.Outcome)
	assert.Equal(t, originalEntryID, ledger.EntryID)
	assert.Equal(t, 1, ledger.Attempts)
}

func Test_should_record_rerefinement_as_filed_when_dry_run_would_add_its_original(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	original := integrationPDBID()
	rerefinement := integrationPDBID()
	job.rcsb.release(original, releasedXRaySummary(original, 1.4))
	job.rcsb.release(rerefinement, releasedXRaySummary(rerefinement, 2.6, map[string]any{
		"db_name": "PDB", "db_id": original, "content_type": "re-refinement", "details": "",
	}))

	// when
	output := job.run("backfill", backfillEnv("DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_DRY_RUN=true")...)

	// then
	assert.Contains(t, output, "added=1")
	assert.Contains(t, output, "held_rerefinement=1")
	ledger := importLedger(t, database, rerefinement)
	assert.Equal(t, "held_rerefinement", ledger.Outcome, "as the real run would file it")
	assert.True(t, ledger.DryRun)
	assert.Equal(t, &original, ledger.OriginalPDBID)
	assert.Nil(t, ledger.EntryID, "the dry run created no entry to file it under")
	assert.Nil(t, ledger.ModelID)
	assert.Equal(t, 0, countRows(t, database,
		`select count(*) from entry_revisions where metadata->'external_refs'->>'pdb' in ($1, $2)`,
		original, rerefinement))
}

func Test_should_stop_partial_at_the_cap_and_go_on_next_run_when_backfill_has_more(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	first := integrationPDBID()
	second := integrationPDBID()
	job.rcsb.release(first, releasedXRaySummary(first, 1.4))
	job.rcsb.release(second, releasedXRaySummary(second, 1.6))
	env := backfillEnv("DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_MAX_ENTRIES_PER_RUN=1")

	// when
	job.run("backfill", env...)
	firstRun := lastImportRun(t, database)
	job.run("backfill", env...)
	secondRun := lastImportRun(t, database)

	// then
	assert.Equal(t, importRunRow{Status: "partial", Listed: 2, Added: 1}, firstRun)
	assert.Equal(t, importRunRow{Status: "complete", Listed: 2, PreviouslyDecided: 1, Added: 1}, secondRun)
	assert.Equal(t, "added", importLedger(t, database, first).Outcome)
	assert.Equal(t, "added", importLedger(t, database, second).Outcome)
}

func Test_should_exit_without_a_run_when_mode_is_off(t *testing.T) {
	skipUnlessIntegration(t)

	// given
	job := newArchiveImportRun(t)
	database := setupDB(t)
	runsBefore := countRows(t, database, `select count(*) from archive_import_runs`)

	// when
	output := job.run("weekly")

	// then
	assert.Contains(t, output, "archive import disabled")
	assert.Equal(t, runsBefore, countRows(t, database, `select count(*) from archive_import_runs`))
}
