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
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

const defaultHTTPTimeout = 5 * time.Minute
const defaultResponseCacheEntries = 2048
const getAttempts = 8
const retryBaseDelay = 500 * time.Millisecond
const retryMaxDelay = 10 * time.Second

var ErrNotFound = errors.New("RCSB resource not found")

type statusError struct {
	status int
}

func (e statusError) Error() string {
	return fmt.Sprintf("unexpected HTTP status %d", e.status)
}

const (
	defaultDataBaseURL  = "https://data.rcsb.org"
	defaultFilesBaseURL = "https://files.rcsb.org"
	defaultWWWBaseURL   = "https://www.rcsb.org"
	defaultCDNBaseURL   = "https://cdn.rcsb.org"

	dataBaseURLEnv  = "DYNAMIC_PDB_RCSB_DATA_URL"
	filesBaseURLEnv = "DYNAMIC_PDB_RCSB_FILES_URL"
	wwwBaseURLEnv   = "DYNAMIC_PDB_RCSB_WWW_URL"
	cdnBaseURLEnv   = "DYNAMIC_PDB_RCSB_CDN_URL"
)

type Client interface {
	GetEntry(ctx context.Context, pdbID string) (map[string]any, error)
	GetPolymerEntity(ctx context.Context, pdbID string, entityID string) (map[string]any, error)
	GetFile(ctx context.Context, pdbID string, file string) (Artifact, error)
	DownloadFile(ctx context.Context, pdbID string, file string) (Artifact, error)
	GetImage(ctx context.Context, pdbID string, file string) (Artifact, error)
	GetFASTA(ctx context.Context, pdbID string) (Artifact, error)
}

type RemoteClient struct {
	httpClient   *http.Client
	dataBaseURL  string
	filesBaseURL string
	wwwBaseURL   string
	cdnBaseURL   string
	cache        *lru.Cache[string, cachedResponse]
	cacheTTL     time.Duration
	now          func() time.Time
	cacheMutex   sync.Mutex
}

type cachedResponse struct {
	contents  []byte
	expiresAt time.Time
}

type Option func(*RemoteClient)

func WithHTTPClient(httpClient *http.Client) Option {
	return func(client *RemoteClient) {
		client.httpClient = httpClient
	}
}

func WithBaseURLs(dataBaseURL string, filesBaseURL string, wwwBaseURL string, cdnBaseURL string) Option {
	return func(client *RemoteClient) {
		client.dataBaseURL = cleanBaseURL(dataBaseURL, defaultDataBaseURL)
		client.filesBaseURL = cleanBaseURL(filesBaseURL, defaultFilesBaseURL)
		client.wwwBaseURL = cleanBaseURL(wwwBaseURL, defaultWWWBaseURL)
		client.cdnBaseURL = cleanBaseURL(cdnBaseURL, defaultCDNBaseURL)
	}
}

func WithCacheEntries(entries int) Option {
	return func(client *RemoteClient) {
		client.cache = newResponseCache(entries)
	}
}

// WithCacheTTL makes cached responses expire after ttl. Without it, responses stay
// cached until evicted.
func WithCacheTTL(ttl time.Duration) Option {
	return func(client *RemoteClient) {
		client.cacheTTL = ttl
	}
}

func withClock(now func() time.Time) Option {
	return func(client *RemoteClient) {
		client.now = now
	}
}

func NewClient(options ...Option) *RemoteClient {
	client := &RemoteClient{
		httpClient:   &http.Client{Timeout: defaultHTTPTimeout},
		dataBaseURL:  cleanBaseURL(os.Getenv(dataBaseURLEnv), defaultDataBaseURL),
		filesBaseURL: cleanBaseURL(os.Getenv(filesBaseURLEnv), defaultFilesBaseURL),
		wwwBaseURL:   cleanBaseURL(os.Getenv(wwwBaseURLEnv), defaultWWWBaseURL),
		cdnBaseURL:   cleanBaseURL(os.Getenv(cdnBaseURLEnv), defaultCDNBaseURL),
		cache:        newResponseCache(defaultResponseCacheEntries),
		now:          time.Now,
	}
	for _, option := range options {
		option(client)
	}
	return client
}

func (c *RemoteClient) GetEntry(ctx context.Context, pdbID string) (map[string]any, error) {
	url := c.entryURL(pdbID)
	contents, err := c.getEntry(ctx, url)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := c.decodeJSON(url, contents, &payload); err != nil {
		return nil, fmt.Errorf("decode RCSB entry: %w", err)
	}
	return payload, nil
}

func (c *RemoteClient) GetEntryDetails(ctx context.Context, pdbID string) (EntryDetails, error) {
	url := c.entryURL(pdbID)
	contents, err := c.getEntry(ctx, url)
	if err != nil {
		return EntryDetails{}, err
	}

	var details EntryDetails
	if err := c.decodeJSON(url, contents, &details); err != nil {
		return EntryDetails{}, fmt.Errorf("decode RCSB entry: %w", err)
	}
	return details, nil
}

func (c *RemoteClient) GetPolymerEntity(ctx context.Context, pdbID string, entityID string) (map[string]any, error) {
	url := c.polymerEntityURL(pdbID, entityID)
	contents, err := c.getPolymerEntity(ctx, url, pdbID, entityID)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := c.decodeJSON(url, contents, &payload); err != nil {
		return nil, fmt.Errorf("decode RCSB polymer entity %s_%s: %w", pdbID, entityID, err)
	}
	return payload, nil
}

func (c *RemoteClient) GetPolymerEntityDetails(
	ctx context.Context,
	pdbID string,
	entityID string,
) (PolymerEntityDetails, error) {
	url := c.polymerEntityURL(pdbID, entityID)
	contents, err := c.getPolymerEntity(ctx, url, pdbID, entityID)
	if err != nil {
		return PolymerEntityDetails{}, err
	}

	var details PolymerEntityDetails
	if err := c.decodeJSON(url, contents, &details); err != nil {
		return PolymerEntityDetails{}, fmt.Errorf("decode RCSB polymer entity %s_%s: %w", pdbID, entityID, err)
	}
	return details, nil
}

func (c *RemoteClient) GetPolymerEntityInstanceDetails(
	ctx context.Context,
	pdbID string,
	asymID string,
) (PolymerEntityInstanceDetails, error) {
	url := c.dataBaseURL + "/rest/v1/core/polymer_entity_instance/" +
		strings.ToUpper(strings.TrimSpace(pdbID)) + "/" + strings.TrimSpace(asymID)
	contents, err := c.get(ctx, url)
	if err != nil {
		return PolymerEntityInstanceDetails{}, fmt.Errorf(
			"get RCSB polymer entity instance %s.%s: %w",
			pdbID,
			asymID,
			err,
		)
	}

	var details PolymerEntityInstanceDetails
	if err := c.decodeJSON(url, contents, &details); err != nil {
		return PolymerEntityInstanceDetails{}, fmt.Errorf(
			"decode RCSB polymer entity instance %s.%s: %w",
			pdbID,
			asymID,
			err,
		)
	}
	return details, nil
}

// GetAssemblyDetails reads one assembly of an entry. ErrNotFound means RCSB has no assembly with
// that ID for the entry.
func (c *RemoteClient) GetAssemblyDetails(ctx context.Context, pdbID string, assemblyID string) (AssemblyDetails, error) {
	url := c.dataBaseURL + "/rest/v1/core/assembly/" +
		strings.ToUpper(strings.TrimSpace(pdbID)) + "/" + strings.TrimSpace(assemblyID)
	contents, err := c.get(ctx, url)
	if err != nil {
		return AssemblyDetails{}, fmt.Errorf("get RCSB assembly %s-%s: %w", pdbID, assemblyID, err)
	}

	var details AssemblyDetails
	if err := c.decodeJSON(url, contents, &details); err != nil {
		return AssemblyDetails{}, fmt.Errorf("decode RCSB assembly %s-%s: %w", pdbID, assemblyID, err)
	}
	return details, nil
}

func (c *RemoteClient) entryURL(pdbID string) string {
	return c.dataBaseURL + "/rest/v1/core/entry/" + strings.ToUpper(strings.TrimSpace(pdbID))
}

func (c *RemoteClient) polymerEntityURL(pdbID string, entityID string) string {
	return c.dataBaseURL + "/rest/v1/core/polymer_entity/" + strings.ToUpper(strings.TrimSpace(pdbID)) + "/" + strings.TrimSpace(entityID)
}

func (c *RemoteClient) getEntry(ctx context.Context, url string) ([]byte, error) {
	contents, err := c.get(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("get RCSB entry: %w", err)
	}
	return contents, nil
}

func (c *RemoteClient) getPolymerEntity(ctx context.Context, url string, pdbID string, entityID string) ([]byte, error) {
	contents, err := c.get(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("get RCSB polymer entity %s_%s: %w", pdbID, entityID, err)
	}
	return contents, nil
}

// decodeJSON decodes a body fetched from url into target. get caches every 200
// answer before anyone reads it, so a body that does not decode is dropped from
// the cache here: the next request fetches it again instead of failing on the
// cached copy until it expires. A malformed RCSB answer can then be retried.
func (c *RemoteClient) decodeJSON(url string, contents []byte, target any) error {
	if err := json.Unmarshal(contents, target); err != nil {
		c.forget(url)
		return err
	}
	return nil
}

// forget drops url's cached answer, if there is one.
func (c *RemoteClient) forget(url string) {
	if c.cache == nil {
		return
	}
	c.cacheMutex.Lock()
	c.cache.Remove(url)
	c.cacheMutex.Unlock()
}

func (c *RemoteClient) GetFile(_ context.Context, pdbID string, file string) (Artifact, error) {
	filename := strings.TrimSpace(file)
	if filename == "" {
		return Artifact{}, errors.New("RCSB file is required")
	}
	url := c.filesBaseURL + "/download/" + rcsbDownloadFilename(pdbID, filename)
	return Artifact{
		Filename: filename,
		Format:   formatFromFilename(filename),
		URI:      url,
	}, nil
}

func (c *RemoteClient) DownloadFile(ctx context.Context, pdbID string, file string) (Artifact, error) {
	artifact, err := c.GetFile(ctx, pdbID, file)
	if err != nil {
		return Artifact{}, err
	}
	contents, err := c.get(ctx, artifact.URI)
	if err != nil {
		return Artifact{}, fmt.Errorf("download RCSB file %s: %w", artifact.Filename, err)
	}
	artifact.Contents = contents
	return artifact, nil
}

func (c *RemoteClient) GetImage(ctx context.Context, pdbID string, file string) (Artifact, error) {
	filename := strings.TrimSpace(file)
	if filename == "" {
		return Artifact{}, errors.New("RCSB image is required")
	}
	url := c.rcsbImageURL(pdbID, filename)
	contents, err := c.get(ctx, url)
	if err != nil {
		return Artifact{}, fmt.Errorf("get RCSB image %s: %w", filename, err)
	}
	return Artifact{
		Filename: filename,
		Format:   formatFromFilename(filename),
		URI:      url,
		Contents: contents,
	}, nil
}

func (c *RemoteClient) GetFASTA(ctx context.Context, pdbID string) (Artifact, error) {
	contents, err := c.get(ctx, c.wwwBaseURL+"/fasta/entry/"+strings.ToUpper(pdbID))
	if err != nil {
		return Artifact{}, fmt.Errorf("get RCSB FASTA: %w", err)
	}
	return Artifact{
		Filename: strings.ToLower(pdbID) + ".fasta",
		Format:   "fasta",
		URI:      c.wwwBaseURL + "/fasta/entry/" + strings.ToUpper(pdbID),
		Contents: contents,
	}, nil
}

func (c *RemoteClient) rcsbImageURL(pdbID string, filename string) string {
	pdbID = strings.ToLower(strings.TrimSpace(pdbID))
	filename = strings.ToLower(strings.TrimSpace(filename))
	if len(pdbID) != 4 {
		return c.cdnBaseURL + "/images/structures/" + filename
	}
	if strings.HasPrefix(filename, pdbID) {
		filename = pdbID + filename[4:]
	}
	return c.cdnBaseURL + "/images/structures/" + pdbID[1:3] + "/" + pdbID + "/" + filename
}

func rcsbDownloadFilename(pdbID string, filename string) string {
	pdbID = strings.TrimSpace(pdbID)
	if len(pdbID) != 4 || len(filename) < 4 {
		return filename
	}
	if !strings.EqualFold(filename[:4], pdbID) {
		return filename
	}
	return strings.ToUpper(pdbID) + filename[4:]
}

func formatFromFilename(filename string) string {
	filename = strings.ToLower(strings.TrimSpace(filename))
	switch {
	case strings.HasSuffix(filename, "-sf.cif"):
		return "structure_factors_cif"
	case strings.HasSuffix(filename, ".cif"):
		return "cif"
	case strings.HasSuffix(filename, ".pdb"):
		return "pdb"
	case strings.HasSuffix(filename, ".mtz"):
		return "mtz"
	case strings.HasSuffix(filename, ".jpeg") || strings.HasSuffix(filename, ".jpg") || strings.HasSuffix(filename, ".png"):
		return "image"
	default:
		extension := strings.TrimPrefix(filename[strings.LastIndex(filename, ".")+1:], ".")
		if extension == filename {
			return ""
		}
		return extension
	}
}

func cleanBaseURL(value string, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = fallback
	}
	return strings.TrimRight(value, "/")
}

func newResponseCache(entries int) *lru.Cache[string, cachedResponse] {
	if entries <= 0 {
		return nil
	}
	cache, err := lru.New[string, cachedResponse](entries)
	if err != nil {
		panic(fmt.Sprintf("create RCSB response cache: %v", err))
	}
	return cache
}

func (c *RemoteClient) get(ctx context.Context, url string) ([]byte, error) {
	if c.cache != nil {
		c.cacheMutex.Lock()
		cached, ok := c.cache.Get(url)
		if ok && c.cacheTTL > 0 && !c.now().Before(cached.expiresAt) {
			c.cache.Remove(url)
			ok = false
		}
		c.cacheMutex.Unlock()
		if ok {
			return bytes.Clone(cached.contents), nil
		}
	}
	contents, err := retryGet(ctx, func() ([]byte, error) {
		return c.getOnce(ctx, url)
	})
	if err != nil {
		return nil, err
	}
	if c.cache != nil {
		c.cacheMutex.Lock()
		c.cache.Add(url, cachedResponse{
			contents:  bytes.Clone(contents),
			expiresAt: c.now().Add(c.cacheTTL),
		})
		c.cacheMutex.Unlock()
	}
	return contents, nil
}

// retryGet calls getOnce until it succeeds, fails for good, or runs out of attempts.
func retryGet(ctx context.Context, getOnce func() ([]byte, error)) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= getAttempts; attempt++ {
		contents, err := getOnce()
		if err == nil {
			return contents, nil
		}
		lastErr = err
		if !shouldRetryGet(ctx, err, attempt) {
			return nil, err
		}
		if err := waitBeforeRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *RemoteClient) getOnce(ctx context.Context, url string) ([]byte, error) {
	body, err := c.openOnce(ctx, url)
	if err != nil {
		return nil, err
	}
	contents, err := io.ReadAll(body)
	closeErr := body.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return contents, nil
}

// openOnce sends one GET and returns the body of a 200 answer, which the caller closes. Any other
// answer is an error: ErrNotFound for 404, a statusError otherwise.
func (c *RemoteClient) openOnce(ctx context.Context, url string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		closeErr := response.Body.Close()
		if response.StatusCode == http.StatusNotFound {
			if closeErr != nil {
				return nil, fmt.Errorf("%w: close response: %w", ErrNotFound, closeErr)
			}
			return nil, ErrNotFound
		}
		if closeErr != nil {
			return nil, fmt.Errorf("unexpected HTTP status %d and close response: %w", response.StatusCode, closeErr)
		}
		return nil, statusError{status: response.StatusCode}
	}
	return response.Body, nil
}

func shouldRetryGet(ctx context.Context, err error, attempt int) bool {
	if err == nil || attempt >= getAttempts || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return false
	}
	var status statusError
	if errors.As(err, &status) {
		return status.status == http.StatusTooManyRequests || status.status >= http.StatusInternalServerError
	}
	return true
}

func waitBeforeRetry(ctx context.Context, attempt int) error {
	delay := retryBaseDelay << (attempt - 1)
	if delay > retryMaxDelay {
		delay = retryMaxDelay
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
