package rcsb

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// searchServer answers the Search API at /search and GraphQL at /graphql with the handlers set,
// and keeps the decoded body of each request.
type searchServer struct {
	search  http.HandlerFunc
	graphQL http.HandlerFunc
	bodies  []map[string]any
	agents  []string
}

func newSearchTestClient(t *testing.T, server *searchServer) *SearchClient {
	t.Helper()
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The handler runs outside the test's goroutine, so it reports with assert, not require.
		contents, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var body map[string]any
		assert.NoError(t, json.Unmarshal(contents, &body))
		server.bodies = append(server.bodies, body)
		server.agents = append(server.agents, r.Header.Get("User-Agent"))
		assert.Equal(t, http.MethodPost, r.Method)
		switch r.URL.Path {
		case "/search":
			server.search(w, r)
		case "/graphql":
			server.graphQL(w, r)
		default:
			t.Errorf("unknown RCSB path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(httpServer.Close)
	return NewSearchClient(WithSearchURLs(httpServer.URL+"/search", httpServer.URL+"/graphql"))
}

func day(value string) time.Time {
	date, err := time.Parse(time.DateOnly, value)
	if err != nil {
		panic(err)
	}
	return date
}

func Test_should_list_released_entries_in_window_when_rcsb_search_answers(t *testing.T) {
	// given
	server := &searchServer{search: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"total_count": 2, "result_set": ["9abc", " 9ABD "]}`))
	}}
	client := newSearchTestClient(t, server)

	// when
	ids, err := client.ListReleased(t.Context(), day("2026-11-25"), day("2026-12-02"))

	// then
	require.NoError(t, err)
	assert.Equal(t, []string{"9ABC", "9ABD"}, ids)
	require.Len(t, server.bodies, 1)
	parameters := server.bodies[0]["query"].(map[string]any)["parameters"].(map[string]any)
	assert.Equal(t, "rcsb_accession_info.initial_release_date", parameters["attribute"])
	assert.Equal(t, map[string]any{
		"from": "2026-11-25", "to": "2026-12-02", "include_lower": true, "include_upper": true,
	}, parameters["value"])
	options := server.bodies[0]["request_options"].(map[string]any)
	assert.Equal(t, true, options["return_all_hits"])
	assert.Equal(t, []any{"experimental"}, options["results_content_type"])
	assert.Contains(t, server.agents[0], "dynamic-pdb-archive-import")
}

func Test_should_return_no_entries_when_rcsb_search_answers_no_content(t *testing.T) {
	// given
	server := &searchServer{search: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}}
	client := newSearchTestClient(t, server)

	// when
	ids, err := client.ListReleased(t.Context(), day("2026-12-02"), day("2026-12-02"))

	// then
	require.NoError(t, err)
	assert.Empty(t, ids)
}

func Test_should_fail_when_rcsb_search_returns_fewer_entries_than_it_counts(t *testing.T) {
	// given
	server := &searchServer{search: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"total_count": 3, "result_set": ["9ABC", "9ABD"]}`))
	}}
	client := newSearchTestClient(t, server)

	// when
	_, err := client.ListReleased(t.Context(), day("2026-11-25"), day("2026-12-02"))

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "returned 2 of 3 entries")
}

func Test_should_reject_window_when_it_ends_before_it_starts(t *testing.T) {
	// given
	client := NewSearchClient(WithSearchURLs("http://127.0.0.1:1/search", "http://127.0.0.1:1/graphql"))

	// when
	_, err := client.ListReleased(t.Context(), day("2026-12-02"), day("2026-12-01"))

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "ends (2026-12-01) before it starts (2026-12-02)")
}

func Test_should_retry_rcsb_search_when_it_answers_too_many_requests(t *testing.T) {
	// given
	attempts := 0
	server := &searchServer{search: func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"total_count": 1, "result_set": ["9ABC"]}`))
	}}
	client := newSearchTestClient(t, server)

	// when
	ids, err := client.ListReleased(t.Context(), day("2026-11-25"), day("2026-12-02"))

	// then
	require.NoError(t, err)
	assert.Equal(t, []string{"9ABC"}, ids)
	assert.Equal(t, 2, attempts)
}

func Test_should_read_entry_summaries_when_rcsb_graphql_answers(t *testing.T) {
	// given
	server := &searchServer{graphQL: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data": {"entries": [
			{
				"rcsb_id": "9ABD",
				"rcsb_accession_info": {"initial_release_date": "2026-12-02T00:00:00Z", "has_released_experimental_data": "N", "status_code": "REL"},
				"exptl": [{"method": "SOLUTION NMR"}],
				"rcsb_entry_info": {"resolution_combined": null},
				"pdbx_database_related": null
			},
			{
				"rcsb_id": "9abc",
				"rcsb_accession_info": {"initial_release_date": "2026-11-25T00:00:00Z", "has_released_experimental_data": "Y", "status_code": "REL"},
				"exptl": [{"method": "X-RAY DIFFRACTION"}, {"method": "NEUTRON DIFFRACTION"}],
				"rcsb_entry_info": {"resolution_combined": [1.45, 2.1]},
				"pdbx_database_related": [{"db_name": "PDB", "db_id": "1ABC", "content_type": "re-refinement", "details": ""}]
			},
			null
		]}}`))
	}}
	client := newSearchTestClient(t, server)

	// when
	summaries, err := client.GetEntrySummaries(t.Context(), []string{"9ABC", "9ABD", "9ABE"})

	// then
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	assert.Equal(t, EntrySummary{
		PDBID:               "9ABC",
		ReleasedOn:          new(day("2026-11-25")),
		StatusCode:          "REL",
		Methods:             []string{"X-RAY DIFFRACTION", "NEUTRON DIFFRACTION"},
		HasExperimentalData: true,
		Resolution:          new(1.45),
		Related:             []EntryRelatedEntry{{DBName: "PDB", DBID: "1ABC", ContentType: "re-refinement"}},
	}, summaries["9ABC"])
	assert.Equal(t, EntrySummary{
		PDBID:      "9ABD",
		ReleasedOn: new(day("2026-12-02")),
		StatusCode: "REL",
		Methods:    []string{"SOLUTION NMR"},
	}, summaries["9ABD"])
	assert.NotContains(t, summaries, "9ABE")
	assert.Equal(t, map[string]any{"ids": []any{"9ABC", "9ABD", "9ABE"}}, server.bodies[0]["variables"])
}

func Test_should_fail_when_rcsb_graphql_answers_with_errors(t *testing.T) {
	// given
	server := &searchServer{graphQL: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data": null, "errors": [{"message": "bad field"}, {"message": "too many"}]}`))
	}}
	client := newSearchTestClient(t, server)

	// when
	_, err := client.GetEntrySummaries(t.Context(), []string{"9ABC"})

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "RCSB GraphQL errors: bad field; too many")
}

func Test_should_refuse_ids_when_they_are_more_than_one_summary_batch(t *testing.T) {
	// given
	client := NewSearchClient(WithSearchURLs("http://127.0.0.1:1/search", "http://127.0.0.1:1/graphql"))
	ids := make([]string, MaxSummaryBatch+1)
	for index := range ids {
		ids[index] = "9ABC"
	}

	// when
	_, err := client.GetEntrySummaries(t.Context(), ids)

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "at most 100")
}

func Test_should_send_no_request_when_no_ids_are_asked_for(t *testing.T) {
	// given
	client := NewSearchClient(WithSearchURLs("http://127.0.0.1:1/search", "http://127.0.0.1:1/graphql"))

	// when
	summaries, err := client.GetEntrySummaries(t.Context(), nil)

	// then
	require.NoError(t, err)
	assert.Empty(t, summaries)
}
