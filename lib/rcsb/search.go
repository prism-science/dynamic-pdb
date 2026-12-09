package rcsb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	defaultSearchURL  = "https://search.rcsb.org/rcsbsearch/v2/query"
	defaultGraphQLURL = "https://data.rcsb.org/graphql"

	searchURLEnv  = "DYNAMIC_PDB_RCSB_SEARCH_URL"
	graphQLURLEnv = "DYNAMIC_PDB_RCSB_GRAPHQL_URL"

	// MaxSummaryBatch is the most PDB IDs one GetEntrySummaries call takes.
	MaxSummaryBatch = 100
	// searchUserAgent names the client to RCSB, which asks heavy users to identify themselves.
	searchUserAgent = "dynamic-pdb-archive-import (+https://dynamicpdb.com)"
)

// SearchClient lists the entries RCSB released in a date window (Search API) and reads, 100 at a
// time, the fields the archive import rule needs (GraphQL). Both are POST requests, retried like
// the REST client's GETs: on 429, 5xx and network errors, with backoff.
type SearchClient struct {
	httpClient *http.Client
	searchURL  string
	graphQLURL string
}

// SearchOption configures a SearchClient.
type SearchOption func(*SearchClient)

// WithSearchURLs sets the Search API and GraphQL endpoints; an empty value keeps RCSB's.
func WithSearchURLs(searchURL string, graphQLURL string) SearchOption {
	return func(client *SearchClient) {
		client.searchURL = cleanBaseURL(searchURL, defaultSearchURL)
		client.graphQLURL = cleanBaseURL(graphQLURL, defaultGraphQLURL)
	}
}

// NewSearchClient returns a client of RCSB's public endpoints, or of the ones the
// DYNAMIC_PDB_RCSB_SEARCH_URL and DYNAMIC_PDB_RCSB_GRAPHQL_URL variables name.
func NewSearchClient(options ...SearchOption) *SearchClient {
	client := &SearchClient{
		httpClient: &http.Client{Timeout: defaultHTTPTimeout},
		searchURL:  cleanBaseURL(os.Getenv(searchURLEnv), defaultSearchURL),
		graphQLURL: cleanBaseURL(os.Getenv(graphQLURLEnv), defaultGraphQLURL),
	}
	for _, option := range options {
		option(client)
	}
	return client
}

// EntrySummary is what the archive import rule reads about one released entry.
type EntrySummary struct {
	PDBID string
	// ReleasedOn is the entry's initial release date; nil when RCSB gives none.
	ReleasedOn *time.Time
	// StatusCode is the entry's status code, REL for a released entry.
	StatusCode string
	// Methods are the entry's experimental methods, as RCSB spells them (X-RAY DIFFRACTION).
	Methods []string
	// HasExperimentalData is true when the entry's experimental data is released: structure
	// factors for a diffraction entry.
	HasExperimentalData bool
	// Resolution is rcsb_entry_info.resolution_combined[0], the value an archive entry stores;
	// nil when RCSB gives none.
	Resolution *float64
	// Related are the entry's _pdbx_database_related rows.
	Related []EntryRelatedEntry
}

// ListReleased returns the PDB IDs of the experimental entries whose initial release date is
// from from to to, both included, in release order. An empty window returns no IDs.
func (c *SearchClient) ListReleased(ctx context.Context, from time.Time, to time.Time) ([]string, error) {
	if to.Before(from) {
		return nil, fmt.Errorf("list RCSB releases: window ends (%s) before it starts (%s)",
			to.Format(time.DateOnly), from.Format(time.DateOnly))
	}
	request := map[string]any{
		"query": map[string]any{
			"type":    "terminal",
			"service": "text",
			"parameters": map[string]any{
				"attribute": "rcsb_accession_info.initial_release_date",
				"operator":  "range",
				"value": map[string]any{
					"from":          from.Format(time.DateOnly),
					"to":            to.Format(time.DateOnly),
					"include_lower": true,
					"include_upper": true,
				},
			},
		},
		"return_type": "entry",
		"request_options": map[string]any{
			"return_all_hits":      true,
			"results_verbosity":    "compact",
			"results_content_type": []string{"experimental"},
			"sort": []map[string]string{{
				"sort_by":   "rcsb_accession_info.initial_release_date",
				"direction": "asc",
			}},
		},
	}
	contents, err := c.post(ctx, c.searchURL, request)
	if err != nil {
		return nil, fmt.Errorf("list RCSB releases from %s to %s: %w",
			from.Format(time.DateOnly), to.Format(time.DateOnly), err)
	}
	if len(contents) == 0 {
		return []string{}, nil
	}
	var response struct {
		TotalCount int      `json:"total_count"`
		ResultSet  []string `json:"result_set"`
	}
	if err := json.Unmarshal(contents, &response); err != nil {
		return nil, fmt.Errorf("decode RCSB search response: %w", err)
	}
	if len(response.ResultSet) != response.TotalCount {
		return nil, fmt.Errorf("RCSB search returned %d of %d entries", len(response.ResultSet), response.TotalCount)
	}
	ids := make([]string, 0, len(response.ResultSet))
	for _, id := range response.ResultSet {
		ids = append(ids, strings.ToUpper(strings.TrimSpace(id)))
	}
	return ids, nil
}

const entrySummaryQuery = `query EntrySummaries($ids: [String!]!) {
  entries(entry_ids: $ids) {
    rcsb_id
    rcsb_accession_info { initial_release_date has_released_experimental_data status_code }
    exptl { method }
    rcsb_entry_info { resolution_combined }
    pdbx_database_related { db_name db_id content_type details }
  }
}`

// GetEntrySummaries reads the summaries of at most MaxSummaryBatch entries in one request. An ID
// RCSB serves no released entry for is missing from the result.
func (c *SearchClient) GetEntrySummaries(ctx context.Context, pdbIDs []string) (map[string]EntrySummary, error) {
	if len(pdbIDs) > MaxSummaryBatch {
		return nil, fmt.Errorf("get RCSB entry summaries: %d IDs, at most %d", len(pdbIDs), MaxSummaryBatch)
	}
	summaries := make(map[string]EntrySummary, len(pdbIDs))
	if len(pdbIDs) == 0 {
		return summaries, nil
	}
	contents, err := c.post(ctx, c.graphQLURL, map[string]any{
		"query":     entrySummaryQuery,
		"variables": map[string]any{"ids": pdbIDs},
	})
	if err != nil {
		return nil, fmt.Errorf("get RCSB entry summaries: %w", err)
	}
	var response entrySummaryResponse
	if err := json.Unmarshal(contents, &response); err != nil {
		return nil, fmt.Errorf("decode RCSB entry summaries: %w", err)
	}
	if len(response.Errors) > 0 {
		messages := make([]string, 0, len(response.Errors))
		for _, graphQLError := range response.Errors {
			messages = append(messages, graphQLError.Message)
		}
		return nil, fmt.Errorf("RCSB GraphQL errors: %s", strings.Join(messages, "; "))
	}
	for _, entry := range response.Data.Entries {
		if entry == nil {
			continue
		}
		summary, err := entry.summary()
		if err != nil {
			return nil, fmt.Errorf("read RCSB entry summary of %s: %w", entry.RCSBID, err)
		}
		summaries[summary.PDBID] = summary
	}
	return summaries, nil
}

type entrySummaryResponse struct {
	Data struct {
		Entries []*graphQLEntry `json:"entries"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type graphQLEntry struct {
	RCSBID        string `json:"rcsb_id"`
	AccessionInfo *struct {
		InitialReleaseDate          string `json:"initial_release_date"`
		HasReleasedExperimentalData string `json:"has_released_experimental_data"`
		StatusCode                  string `json:"status_code"`
	} `json:"rcsb_accession_info"`
	Experiments []struct {
		Method string `json:"method"`
	} `json:"exptl"`
	Info *struct {
		CombinedResolution []float64 `json:"resolution_combined"`
	} `json:"rcsb_entry_info"`
	Related []EntryRelatedEntry `json:"pdbx_database_related"`
}

func (entry graphQLEntry) summary() (EntrySummary, error) {
	summary := EntrySummary{
		PDBID:   strings.ToUpper(strings.TrimSpace(entry.RCSBID)),
		Related: entry.Related,
	}
	if summary.PDBID == "" {
		return EntrySummary{}, errors.New("entry has no rcsb_id")
	}
	if info := entry.AccessionInfo; info != nil {
		summary.StatusCode = strings.TrimSpace(info.StatusCode)
		summary.HasExperimentalData = strings.EqualFold(strings.TrimSpace(info.HasReleasedExperimentalData), "Y")
		if released := strings.TrimSpace(info.InitialReleaseDate); released != "" {
			date, err := time.Parse(time.RFC3339, released)
			if err != nil {
				return EntrySummary{}, fmt.Errorf("initial release date %q: %w", released, err)
			}
			summary.ReleasedOn = new(date.UTC().Truncate(24 * time.Hour))
		}
	}
	for _, experiment := range entry.Experiments {
		if method := strings.TrimSpace(experiment.Method); method != "" {
			summary.Methods = append(summary.Methods, method)
		}
	}
	if entry.Info != nil && len(entry.Info.CombinedResolution) > 0 {
		summary.Resolution = new(entry.Info.CombinedResolution[0])
	}
	return summary, nil
}

// post sends body as JSON and returns the response body, retrying as get does. A 204 (the Search
// API's answer when nothing matches) returns no contents.
func (c *SearchClient) post(ctx context.Context, url string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return retryGet(ctx, func() ([]byte, error) {
		return c.postOnce(ctx, url, payload)
	})
}

func (c *SearchClient) postOnce(ctx context.Context, url string, payload []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", searchUserAgent)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	contents, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		if err := errors.Join(readErr, closeErr); err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}
		return contents, nil
	case http.StatusNoContent:
		return nil, nil
	default:
		return nil, statusError{status: response.StatusCode}
	}
}
