package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/viper"

	"dynamic-pdb/backend/internal/auth"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/services/analytics"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/backend/internal/validation"
)

type Config struct {
	Server     ServerConfig        `mapstructure:"server"`
	Auth       auth.Config         `mapstructure:"auth"`
	DB         db.Config           `mapstructure:"db"`
	CDN        cdn.Config          `mapstructure:"cdn"`
	Analytics  analytics.Config    `mapstructure:"analytics"`
	Validation validation.Config   `mapstructure:"validation"`
	DataSync   jobs.DataSyncConfig `mapstructure:"data_sync"`
	Entries    EntriesConfig       `mapstructure:"entries"`
	Revisions  RevisionsConfig     `mapstructure:"revisions"`
	// ArtifactExtraction holds the switch for extracting uploaded files before they are saved.
	ArtifactExtraction ArtifactExtractionConfig `mapstructure:"artifact_extraction"`
	// ModelSearch holds the switch and limits of the search filters on GET /v1/models.
	ModelSearch ModelSearchConfig `mapstructure:"model_search"`
	// Selections holds the switch and limits of frozen selections (/v1/selections).
	Selections SelectionsConfig `mapstructure:"selections"`
	// Downloads holds the switch and limits of bulk-download archives (/v1/downloads). The archive
	// worker reads the same section.
	Downloads DownloadsConfig `mapstructure:"downloads"`
	// ResidueData holds the switch for the residue rows derived from model files.
	ResidueData ResidueDataConfig `mapstructure:"residue_data"`
}

type ServerConfig struct {
	Addr string `mapstructure:"addr"`
	// PublicBaseURL is the API's external base URL, including any path prefix the
	// ingress strips (for example https://dynamicpdb.com/api). Pagination links start with it.
	PublicBaseURL string          `mapstructure:"public_base_url"`
	RateLimit     RateLimitConfig `mapstructure:"rate_limit"`
}

// EntriesConfig holds the switches for changing entries.
type EntriesConfig struct {
	// DeleteEnabled lets reviewers soft-delete entries with DELETE /v1/entries/{entry_id}. It is
	// on only on dev, so researchers can delete their test entries and retest the deposition forms.
	DeleteEnabled bool `mapstructure:"delete_enabled"`
	// RelatedDatasetRelationEnabled accepts relation and link_evidence on an entry's related
	// datasets. Merged dark: on locally, off on dev and production until their switch-on PRs,
	// dev first. Off, a request that sends either field gets 422.
	RelatedDatasetRelationEnabled bool `mapstructure:"related_dataset_relation_enabled"`
}

// ArtifactExtractionConfig holds the switches for reading values from structure files.
type ArtifactExtractionConfig struct {
	// UploadsEnabled turns on POST /v1/files/extract, which the deposition forms call to show the
	// values of an uploaded mmCIF before the entry or model is saved. Off, the forms keep their
	// own browser preview of the file.
	UploadsEnabled bool `mapstructure:"uploads_enabled"`
}

// ResidueDataConfig holds the switches for a model revision's residue data.
type ResidueDataConfig struct {
	// SourcesEnabled returns, on the model detail and model revision endpoints, the residue rows the
	// coordinate-index job derives from a model file when the revision has none of its own, and
	// residue_data_sources beside residue_data. Merged dark: off everywhere until the switch-on PR.
	// Off, residue_data is the revision's own rows, as before.
	SourcesEnabled bool `mapstructure:"sources_enabled"`
}

// RevisionsConfig holds the switches for reviewing revisions.
type RevisionsConfig struct {
	// SelfApprovalEnabled lets a reviewer approve entry and model revisions they created. It is on
	// only on dev, so a researcher can publish their own test entries; elsewhere a second
	// reviewer must approve them.
	SelfApprovalEnabled bool `mapstructure:"self_approval_enabled"`
}

// ModelSearchConfig holds the search filters of GET /v1/models.
type ModelSearchConfig struct {
	// FiltersEnabled turns on the filters, the capped total, and the entry and review warnings in
	// each result. Off, a filter parameter gets 400 and the list answers as before.
	FiltersEnabled bool `mapstructure:"filters_enabled"`
	// ChainFiltersEnabled also turns on the protein chain filters (S2), which read what the
	// coordinate-index job stored: on only once its fill is done, so they never miss models whose
	// files are not read yet. Off, a chain parameter gets 400.
	ChainFiltersEnabled bool `mapstructure:"chain_filters_enabled"`
	// ResidueFiltersEnabled also turns on the residue filters (S4), which read the conformer counts
	// the coordinate-index job stored (S3): on only once its conformer fill is done, so they never
	// miss models whose files are not counted yet. Off, a residue parameter gets 400.
	ResidueFiltersEnabled bool `mapstructure:"residue_filters_enabled"`
	// RelatedDatasetFiltersEnabled also turns on has_related_datasets and related_dataset_relation.
	// Merged dark: on locally, off on dev and production until their switch-on PRs, dev first.
	// Off, either parameter gets 400.
	RelatedDatasetFiltersEnabled bool `mapstructure:"related_dataset_filters_enabled"`
	// MetadataFiltersEnabled also turns on the filters over stored entry and model metadata:
	// space_group, collection_temperature, growth_ph, altloc_fraction, refinement_software and
	// author. Merged dark: on locally, off on dev and production until their switch-on PRs, dev
	// first. Off, any of them gets 400.
	MetadataFiltersEnabled bool `mapstructure:"metadata_filters_enabled"`
	// ArchiveAnnotationFiltersEnabled also turns on the filters over what the PDB archive annotates
	// an entry and its polymer entities with: release_date, classification, polymer_entity_types,
	// oligomeric_state, molecular_weight, host_organism, taxon_id, pfam and enzyme_class. They read
	// what archive sync and the archive-annotations job store, so until that job has reached every
	// entry they miss the rest. Merged dark: on locally, off on dev and production until the fill
	// is done there. Off, any of them gets 400.
	ArchiveAnnotationFiltersEnabled bool `mapstructure:"archive_annotation_filters_enabled"`
	// CountCap is where the total stops counting: above it the total is "CountCap+".
	CountCap int `mapstructure:"count_cap"`
	// RateLimit caps searches that count their results (requests without a cursor), per client
	// and server instance.
	RateLimit RouteRateLimitConfig `mapstructure:"rate_limit"`
}

// SelectionsConfig holds frozen selections: POST /v1/selections saves the models a request
// matches with their current revisions, and GET /v1/selections/{id} and its models read them.
type SelectionsConfig struct {
	// Enabled turns the selections routes on. Off, they answer 404.
	Enabled bool `mapstructure:"enabled"`
	// MaxModels is the most models one selection may hold. It sits above the catalog's size, so
	// "every result of a search" fits; it bounds the time and space of one save.
	MaxModels int `mapstructure:"max_models"`
	// MaxStoredModels caps the rows of all stored selections together (about 120 bytes each); a
	// selection's stored request counts as rows of the same size. Selections are public,
	// anonymous and kept indefinitely; at the cap, saves answer 503 until it is raised or the
	// database gets more space.
	MaxStoredModels int `mapstructure:"max_stored_models"`
	// FreezeTimeout is the statement timeout of one save, in place of db.statement_timeout. The
	// server refuses to start unless it ends at least 30 s before the server's 3-minute write
	// timeout (httpapi.CheckSelectionFreezeTimeout).
	FreezeTimeout time.Duration `mapstructure:"freeze_timeout"`
	// MaxInFlight caps the saves running at once on each server instance.
	MaxInFlight int `mapstructure:"max_in_flight"`
	// RateLimit caps saves per client and server instance.
	RateLimit RouteRateLimitConfig `mapstructure:"rate_limit"`
}

// DownloadsConfig holds bulk-download archives: POST /v1/downloads asks for a zip of a frozen
// selection's files, the archive worker builds it into the data bucket, and GET /v1/downloads/{id}
// reports it. The API and the archive worker read this section.
type DownloadsConfig struct {
	// Enabled turns the downloads routes on. Off, they answer 404. It needs selections.enabled.
	Enabled bool `mapstructure:"enabled"`
	// MaxArchiveBytes caps the bytes of the files one archive includes, before compression. The
	// worker blocks a larger archive before it reads any file. 10 GB until the researchers say
	// whether they mean GB or GiB.
	MaxArchiveBytes int64 `mapstructure:"max_archive_bytes"`
	// ArchiveTTL is how long a ready archive is offered. The bucket's lifecycle rule deletes it a
	// day later; the job and its selection stay.
	ArchiveTTL time.Duration `mapstructure:"archive_ttl"`
	// MaxUnfinished caps the queued and running archives of all selections together, counting a
	// planned one only once it is asked for (a preview waits for a person, not the worker); above
	// it a request answers 503.
	MaxUnfinished int `mapstructure:"max_unfinished"`
	// MaxUnfinishedPerSelection caps them for one selection; above it a request answers 429.
	MaxUnfinishedPerSelection int `mapstructure:"max_unfinished_per_selection"`
	// RateLimit caps archive requests per client and server instance.
	RateLimit RouteRateLimitConfig `mapstructure:"rate_limit"`
	// CC0Depositors are Prism's accounts (user IDs): an archive lists the files they added as CC0
	// 1.0, and files other accounts added as "Reuse terms not yet confirmed by the depositor"
	// (researchers' Q7). Empty: no deposited file is called CC0. PDB archive files are CC0 either
	// way.
	CC0Depositors []string `mapstructure:"cc0_depositors"`
}

// CC0DepositorIDs is CC0Depositors parsed. ValidateDownloads checks they parse.
func (downloads DownloadsConfig) CC0DepositorIDs() ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, 0, len(downloads.CC0Depositors))
	for _, value := range downloads.CC0Depositors {
		id, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("cc0_depositors: %q is not an account ID: %w", value, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// RouteRateLimitConfig caps one route's requests per client, on top of the server's global
// limit. Clients are told apart as for server.rate_limit.
type RouteRateLimitConfig struct {
	// Requests caps each client that reaches the server through the load balancer and ingress.
	Requests int `mapstructure:"requests"`
	// InternalRequests caps each in-cluster caller, such as a website pod.
	InternalRequests int           `mapstructure:"internal_requests"`
	Window           time.Duration `mapstructure:"window"`
}

// RateLimitConfig caps how many requests one client may send per window on each server instance.
type RateLimitConfig struct {
	// Requests caps each client that reaches the server through the load balancer and ingress.
	Requests int           `mapstructure:"requests"`
	Window   time.Duration `mapstructure:"window"`
	// InternalRequests caps each in-cluster caller, such as a website pod, that calls the
	// server directly instead of through the ingress.
	InternalRequests int `mapstructure:"internal_requests"`
	// TrustedProxies are the CIDRs of the load balancer, ingress and node addresses in front of
	// the server. Only X-Forwarded-For entries added by them are believed. Empty trusts none.
	TrustedProxies []string `mapstructure:"trusted_proxies"`
}

// TrustedProxyPrefixes parses TrustedProxies.
func (c RateLimitConfig) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(c.TrustedProxies))
	for _, value := range c.TrustedProxies {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("parse trusted proxy CIDR: %w", err)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

const (
	defaultRateLimitRequests         = 100
	defaultRateLimitWindow           = 10 * time.Second
	defaultRateLimitInternalRequests = 1000

	defaultModelSearchCountCap                  = 10000
	defaultModelSearchRateLimitRequests         = 30
	defaultModelSearchRateLimitInternalRequests = 300
	defaultModelSearchRateLimitWindow           = 10 * time.Second

	defaultSelectionsMaxModels                 = 250000
	defaultSelectionsMaxStoredModels           = 10000000
	defaultSelectionsFreezeTimeout             = time.Minute
	defaultSelectionsMaxInFlight               = 2
	defaultSelectionsRateLimitRequests         = 10
	defaultSelectionsRateLimitInternalRequests = 100
	defaultSelectionsRateLimitWindow           = time.Minute

	defaultDownloadsMaxArchiveBytes           = int64(10_000_000_000)
	defaultDownloadsArchiveTTL                = 7 * 24 * time.Hour
	defaultDownloadsMaxUnfinished             = 20
	defaultDownloadsMaxUnfinishedPerSelection = 3
	defaultDownloadsRateLimitRequests         = 10
	defaultDownloadsRateLimitInternalRequests = 100
	defaultDownloadsRateLimitWindow           = time.Minute
)

// SetDownloadsDefaults gives the downloads section its defaults. The server and the archive
// worker both call it, so they read the same limits.
func SetDownloadsDefaults(v *viper.Viper) {
	v.SetDefault("downloads::enabled", false)
	v.SetDefault("downloads::max_archive_bytes", defaultDownloadsMaxArchiveBytes)
	v.SetDefault("downloads::archive_ttl", defaultDownloadsArchiveTTL)
	v.SetDefault("downloads::max_unfinished", defaultDownloadsMaxUnfinished)
	v.SetDefault("downloads::max_unfinished_per_selection", defaultDownloadsMaxUnfinishedPerSelection)
	v.SetDefault("downloads::rate_limit::requests", defaultDownloadsRateLimitRequests)
	v.SetDefault("downloads::rate_limit::internal_requests", defaultDownloadsRateLimitInternalRequests)
	v.SetDefault("downloads::rate_limit::window", defaultDownloadsRateLimitWindow)
	v.SetDefault("downloads::cc0_depositors", []string{})
}

func ReadFromFile(filename string) (Config, error) {
	v := viper.NewWithOptions(viper.KeyDelimiter("::"))
	v.SetEnvPrefix("DYNAMIC_PDB")
	v.SetEnvKeyReplacer(strings.NewReplacer("::", "_"))
	v.AutomaticEnv()
	v.SetDefault("server::rate_limit::requests", defaultRateLimitRequests)
	v.SetDefault("server::rate_limit::window", defaultRateLimitWindow)
	v.SetDefault("server::rate_limit::internal_requests", defaultRateLimitInternalRequests)
	v.SetDefault("validation::mode", string(validation.ModeLogOnly))
	v.SetDefault("validation::request_keys", string(validation.ModeLogOnly))
	v.SetDefault("data_sync::coordinate_revisions", false)
	v.SetDefault("data_sync::fill_missing_residue_data", false)
	v.SetDefault("entries::delete_enabled", false)
	v.SetDefault("entries::related_dataset_relation_enabled", false)
	v.SetDefault("revisions::self_approval_enabled", false)
	v.SetDefault("artifact_extraction::uploads_enabled", false)
	v.SetDefault("residue_data::sources_enabled", false)
	v.SetDefault("model_search::filters_enabled", false)
	v.SetDefault("model_search::chain_filters_enabled", false)
	v.SetDefault("model_search::residue_filters_enabled", false)
	v.SetDefault("model_search::related_dataset_filters_enabled", false)
	v.SetDefault("model_search::metadata_filters_enabled", false)
	v.SetDefault("model_search::archive_annotation_filters_enabled", false)
	v.SetDefault("model_search::count_cap", defaultModelSearchCountCap)
	v.SetDefault("model_search::rate_limit::requests", defaultModelSearchRateLimitRequests)
	v.SetDefault("model_search::rate_limit::internal_requests", defaultModelSearchRateLimitInternalRequests)
	v.SetDefault("model_search::rate_limit::window", defaultModelSearchRateLimitWindow)
	v.SetDefault("selections::enabled", false)
	v.SetDefault("selections::max_models", defaultSelectionsMaxModels)
	v.SetDefault("selections::max_stored_models", defaultSelectionsMaxStoredModels)
	v.SetDefault("selections::freeze_timeout", defaultSelectionsFreezeTimeout)
	v.SetDefault("selections::max_in_flight", defaultSelectionsMaxInFlight)
	v.SetDefault("selections::rate_limit::requests", defaultSelectionsRateLimitRequests)
	v.SetDefault("selections::rate_limit::internal_requests", defaultSelectionsRateLimitInternalRequests)
	v.SetDefault("selections::rate_limit::window", defaultSelectionsRateLimitWindow)
	SetDownloadsDefaults(v)
	v.SetConfigType("yaml")
	v.AddConfigPath("config")
	v.SetConfigName(filename)

	if err := v.ReadInConfig(); err != nil {
		return Config{}, fmt.Errorf("config: read: %w", err)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("config: unmarshal: %w", err)
	}
	cfg.Server.PublicBaseURL = strings.TrimRight(strings.TrimSpace(cfg.Server.PublicBaseURL), "/")
	if err := validate(cfg); err != nil {
		return Config{}, fmt.Errorf("config: validate: %w", err)
	}
	return cfg, nil
}

func validate(cfg Config) error {
	if len(cfg.Auth.AllowedOrgs) == 0 {
		return fmt.Errorf("auth.allowed_orgs is required")
	}
	if strings.TrimSpace(cfg.Auth.GitHub.ClientID) == "" {
		return fmt.Errorf("auth.github.client_id is required")
	}
	if strings.TrimSpace(cfg.Auth.GitHub.ClientSecret) == "" {
		return fmt.Errorf("auth.github.client_secret is required")
	}
	if strings.TrimSpace(cfg.Auth.JWT.Secret) == "" {
		return fmt.Errorf("auth.jwt.secret is required")
	}
	if strings.TrimSpace(cfg.Auth.JWT.Issuer) == "" {
		return fmt.Errorf("auth.jwt.issuer is required")
	}
	if cfg.Auth.JWT.TTL <= 0 {
		return fmt.Errorf("auth.jwt.ttl must be positive")
	}
	if cfg.Server.RateLimit.Requests <= 0 {
		return fmt.Errorf("server.rate_limit.requests must be positive")
	}
	if cfg.Server.RateLimit.Window <= 0 {
		return fmt.Errorf("server.rate_limit.window must be positive")
	}
	if cfg.Server.RateLimit.InternalRequests <= 0 {
		return fmt.Errorf("server.rate_limit.internal_requests must be positive")
	}
	if _, err := cfg.Server.RateLimit.TrustedProxyPrefixes(); err != nil {
		return fmt.Errorf("server.rate_limit.trusted_proxies: %w", err)
	}
	if cfg.ModelSearch.CountCap <= 0 {
		return fmt.Errorf("model_search.count_cap must be positive")
	}
	if cfg.ModelSearch.RateLimit.Requests <= 0 {
		return fmt.Errorf("model_search.rate_limit.requests must be positive")
	}
	if cfg.ModelSearch.RateLimit.InternalRequests <= 0 {
		return fmt.Errorf("model_search.rate_limit.internal_requests must be positive")
	}
	if cfg.ModelSearch.RateLimit.Window <= 0 {
		return fmt.Errorf("model_search.rate_limit.window must be positive")
	}
	if err := validateSelections(cfg.Selections); err != nil {
		return fmt.Errorf("selections.%w", err)
	}
	if err := ValidateDownloads(cfg.Downloads); err != nil {
		return fmt.Errorf("downloads.%w", err)
	}
	if cfg.Downloads.Enabled && !cfg.Selections.Enabled {
		return fmt.Errorf("downloads.enabled needs selections.enabled: archives are built from saved selections")
	}
	if err := validatePublicBaseURL(cfg.Server.PublicBaseURL); err != nil {
		return fmt.Errorf("server.public_base_url: %w", err)
	}
	if err := cfg.Validation.Mode.Validate(); err != nil {
		return fmt.Errorf("validation.mode: %w", err)
	}
	if err := cfg.Validation.RequestKeys.Validate(); err != nil {
		return fmt.Errorf("validation.request_keys: %w", err)
	}
	return nil
}

func validateSelections(selections SelectionsConfig) error {
	if selections.MaxModels <= 0 {
		return fmt.Errorf("max_models must be positive")
	}
	if selections.MaxStoredModels < selections.MaxModels {
		return fmt.Errorf("max_stored_models must be at least max_models")
	}
	if selections.FreezeTimeout <= 0 {
		return fmt.Errorf("freeze_timeout must be positive")
	}
	if selections.MaxInFlight <= 0 {
		return fmt.Errorf("max_in_flight must be positive")
	}
	if selections.RateLimit.Requests <= 0 {
		return fmt.Errorf("rate_limit.requests must be positive")
	}
	if selections.RateLimit.InternalRequests <= 0 {
		return fmt.Errorf("rate_limit.internal_requests must be positive")
	}
	if selections.RateLimit.Window <= 0 {
		return fmt.Errorf("rate_limit.window must be positive")
	}
	return nil
}

// ValidateDownloads checks the downloads section; the archive worker checks it too.
func ValidateDownloads(downloads DownloadsConfig) error {
	if downloads.MaxArchiveBytes <= 0 {
		return fmt.Errorf("max_archive_bytes must be positive")
	}
	if downloads.ArchiveTTL <= 0 {
		return fmt.Errorf("archive_ttl must be positive")
	}
	if downloads.MaxUnfinished <= 0 {
		return fmt.Errorf("max_unfinished must be positive")
	}
	if downloads.MaxUnfinishedPerSelection <= 0 {
		return fmt.Errorf("max_unfinished_per_selection must be positive")
	}
	if downloads.RateLimit.Requests <= 0 {
		return fmt.Errorf("rate_limit.requests must be positive")
	}
	if downloads.RateLimit.InternalRequests <= 0 {
		return fmt.Errorf("rate_limit.internal_requests must be positive")
	}
	if downloads.RateLimit.Window <= 0 {
		return fmt.Errorf("rate_limit.window must be positive")
	}
	if _, err := downloads.CC0DepositorIDs(); err != nil {
		return err
	}
	return nil
}

func validatePublicBaseURL(value string) error {
	if value == "" {
		return fmt.Errorf("is required")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("scheme must be http or https, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("host is required")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("must not have a query or fragment")
	}
	return nil
}
