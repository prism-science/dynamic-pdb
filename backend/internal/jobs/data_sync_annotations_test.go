package jobs

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

// rcsbDataServer answers the RCSB data API from documents: a path under /rest/v1/core/ to the
// JSON it returns. Any other path is 404, and a path in broken answers 500.
type rcsbDataServer struct {
	url       string
	mu        sync.Mutex
	documents map[string]string
	broken    map[string]bool
	requests  []string
	// onRequest runs before a document is served, as if something changed the entry meanwhile.
	onRequest func(path string)
}

func newRCSBDataServer(t *testing.T) *rcsbDataServer {
	t.Helper()
	data := &rcsbDataServer{documents: map[string]string{}, broken: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(data.serve))
	t.Cleanup(server.Close)
	data.url = server.URL
	return data
}

func (s *rcsbDataServer) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/rest/v1/core/")
	s.mu.Lock()
	s.requests = append(s.requests, path)
	document, ok := s.documents[path]
	broken := s.broken[path]
	onRequest := s.onRequest
	s.mu.Unlock()
	if broken {
		http.Error(w, "broken", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if onRequest != nil {
		onRequest(path)
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write([]byte(document)); err != nil {
		slog.Error("write test response failed", "err", err)
	}
}

func (s *rcsbDataServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func annotatedEntryDetails() rcsb.EntryDetails {
	weight := 33.8
	details := rcsb.EntryDetails{}
	details.AccessionInfo.InitialReleaseDate = "2020-02-05T00:00:00.000+00:00"
	details.Keywords.Classification = "VIRAL PROTEIN"
	details.Info.MolecularWeight = &weight
	details.Info.SelectedPolymerEntityTypes = "Protein (only)"
	details.Identifiers.AssemblyIDs = []string{"1", "2"}
	return details
}

func Test_should_read_the_oligomeric_state_of_the_first_assembly_when_archive_annotations_are_built(t *testing.T) {
	// given
	data := newRCSBDataServer(t)
	data.documents["assembly/6LU7/1"] = `{"rcsb_struct_symmetry": [{"kind": "Global Symmetry", "oligomeric_state": "Homo 2-mer"}]}`
	data.documents["assembly/6LU7/2"] = `{"rcsb_struct_symmetry": [{"kind": "Global Symmetry", "oligomeric_state": "Monomer"}]}`
	client := rcsb.NewClient(rcsb.WithBaseURLs(data.url, data.url, data.url, data.url))

	// when
	annotations, err := archiveAnnotationsFromRCSB(context.Background(), client, "6LU7", annotatedEntryDetails())

	// then
	require.NoError(t, err)
	assert.Equal(t, &models.EntryArchiveAnnotations{
		ReleaseDate:        new("2020-02-05"),
		Classification:     new("VIRAL PROTEIN"),
		MolecularWeightKDa: new(33.8),
		PolymerEntityTypes: new("Protein (only)"),
		OligomericState:    new("Homo 2-mer"),
	}, annotations)
	assert.Equal(t, []string{"assembly/6LU7/1"}, data.requests)
}

func Test_should_leave_the_oligomeric_state_out_when_rcsb_has_no_first_assembly(t *testing.T) {
	// given: RCSB lists the assembly and answers 404 for it
	data := newRCSBDataServer(t)
	client := rcsb.NewClient(rcsb.WithBaseURLs(data.url, data.url, data.url, data.url))

	// when
	annotations, err := archiveAnnotationsFromRCSB(context.Background(), client, "6LU7", annotatedEntryDetails())

	// then
	require.NoError(t, err)
	require.NotNil(t, annotations)
	assert.Nil(t, annotations.OligomericState)
	assert.Equal(t, new("VIRAL PROTEIN"), annotations.Classification)
}

func Test_should_give_empty_annotations_and_ask_for_no_assembly_when_the_entry_details_are_empty(t *testing.T) {
	// given
	data := newRCSBDataServer(t)
	client := rcsb.NewClient(rcsb.WithBaseURLs(data.url, data.url, data.url, data.url))

	// when
	annotations, err := archiveAnnotationsFromRCSB(context.Background(), client, "6LU7", rcsb.EntryDetails{})

	// then
	require.NoError(t, err)
	assert.Equal(t, &models.EntryArchiveAnnotations{}, annotations)
	assert.Zero(t, data.requestCount())
}

func Test_should_fail_when_the_first_assembly_cannot_be_read(t *testing.T) {
	// given
	data := newRCSBDataServer(t)
	data.broken["assembly/6LU7/1"] = true
	client := rcsb.NewClient(rcsb.WithBaseURLs(data.url, data.url, data.url, data.url))

	// when
	_, err := archiveAnnotationsFromRCSB(context.Background(), client, "6LU7", annotatedEntryDetails())

	// then
	require.Error(t, err)
	assert.NotErrorIs(t, err, rcsb.ErrNotFound)
}

func Test_should_detect_entry_update_when_archive_annotations_changed(t *testing.T) {
	// given
	current := models.EntryRevision{Metadata: models.EntryMetadata{}}
	annotated := models.EntryRevision{Metadata: models.EntryMetadata{
		ArchiveAnnotations: &models.EntryArchiveAnnotations{Classification: new("HYDROLASE")},
	}}

	// when
	changedFromNone, _ := compareEntryUpdate(current, annotated, nil, nil)
	unchanged, _ := compareEntryUpdate(annotated, annotated, nil, nil)

	// then
	assert.True(t, changedFromNone)
	assert.False(t, unchanged)
}
