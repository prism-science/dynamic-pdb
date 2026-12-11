package config_test

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/config"
	"dynamic-pdb/backend/internal/validation"
)

const sampleYAML = `
server:
  public_base_url: https://api.example.com/api/
auth:
  allowed_orgs:
    - org-a
    - org-b
  github:
    client_id: file-client-id
    client_secret: file-client-secret
  jwt:
    secret: file-secret
    issuer: dynamic-pdb-test
    ttl: 24h
db:
  host: localhost
  port: 35432
  name: dynamic_pdb_local
  username: postgres
  password: password
  connection_params: sslmode=disable
cdn:
  s3:
    endpoint: http://localhost:9000
    region: us-west-2
    bucket: dynamic-pdb-test
    access_key_id: file-access-key
    secret_access_key: file-secret-key
    upload_max_file_size: 1073741824
    upload_url_ttl: 15m
  cloudfront:
    base_url: https://files.example.com
`

func writeSampleConfig(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.Mkdir(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "test.yml"), []byte(sampleYAML), 0o644))
	return tmpDir
}

func writeConfig(t *testing.T, name, content string) string {
	t.Helper()
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.Mkdir(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, name+".yml"), []byte(content), 0o644))
	return tmpDir
}

func Test_should_read_config_from_yaml_file(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, []string{"org-a", "org-b"}, cfg.Auth.AllowedOrgs)
	assert.Equal(t, "file-client-id", cfg.Auth.GitHub.ClientID)
	assert.Equal(t, "file-client-secret", cfg.Auth.GitHub.ClientSecret)
	assert.Equal(t, "file-secret", cfg.Auth.JWT.Secret)
	assert.Equal(t, "dynamic-pdb-test", cfg.Auth.JWT.Issuer)
	assert.Equal(t, 24*time.Hour, cfg.Auth.JWT.TTL)
	assert.Equal(t, "https://api.example.com/api", cfg.Server.PublicBaseURL, "trailing slash is trimmed")
	assert.Equal(t, "dynamic_pdb_local", cfg.DB.Name)
	assert.Equal(t, "http://localhost:9000", cfg.CDN.S3.Endpoint)
	assert.Equal(t, "us-west-2", cfg.CDN.S3.Region)
	assert.Equal(t, "dynamic-pdb-test", cfg.CDN.S3.Bucket)
	assert.Equal(t, int64(1073741824), cfg.CDN.S3.UploadMaxFileSize)
	assert.Equal(t, 15*time.Minute, cfg.CDN.S3.UploadURLTTL)
	assert.Equal(t, "https://files.example.com", cfg.CDN.CloudFront.BaseURL)
}

func Test_should_override_jwt_secret_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "env-secret")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-secret", cfg.Auth.JWT.Secret)
}

func Test_should_override_github_client_secret_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "env-github-secret")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-github-secret", cfg.Auth.GitHub.ClientSecret)
}

func Test_should_override_s3_bucket_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_CDN_S3_BUCKET", "env-bucket")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-bucket", cfg.CDN.S3.Bucket)
}

func Test_should_default_rate_limit_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, 100, cfg.Server.RateLimit.Requests)
	assert.Equal(t, 10*time.Second, cfg.Server.RateLimit.Window)
	assert.Equal(t, 1000, cfg.Server.RateLimit.InternalRequests)
	assert.Empty(t, cfg.Server.RateLimit.TrustedProxies)
}

func Test_should_default_validation_mode_to_log_only_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, validation.ModeLogOnly, cfg.Validation.Mode)
}

func Test_should_override_validation_mode_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_VALIDATION_MODE", "enforce")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.Mode)
}

func Test_should_leave_coordinate_revisions_off_when_config_does_not_set_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.DataSync.CoordinateRevisions)
}

func Test_should_turn_coordinate_revisions_on_when_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_DATA_SYNC_COORDINATE_REVISIONS", "true")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.DataSync.CoordinateRevisions)
}

func Test_should_leave_residue_data_fill_off_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.DataSync.FillMissingResidueData)
}

func Test_should_turn_residue_data_fill_on_when_env_var_sets_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_DATA_SYNC_FILL_MISSING_RESIDUE_DATA", "true")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.DataSync.FillMissingResidueData)
}

func Test_should_reject_config_when_validation_mode_is_unknown(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_VALIDATION_MODE", "warn")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "validation.mode: unknown validation mode: warn")
}

func Test_should_default_request_keys_mode_to_log_only_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, validation.ModeLogOnly, cfg.Validation.RequestKeys)
}

func Test_should_override_request_keys_mode_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_VALIDATION_REQUEST_KEYS", "enforce")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.RequestKeys)
	assert.Equal(t, validation.ModeLogOnly, cfg.Validation.Mode, "the schema mode keeps its own setting")
}

func Test_should_reject_config_when_request_keys_mode_is_unknown(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_VALIDATION_REQUEST_KEYS", "warn")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "validation.request_keys: unknown validation mode: warn")
}

func Test_should_override_rate_limit_from_env_vars(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SERVER_RATE_LIMIT_REQUESTS", "5000")
	t.Setenv("DYNAMIC_PDB_SERVER_RATE_LIMIT_WINDOW", "1m")
	t.Setenv("DYNAMIC_PDB_SERVER_RATE_LIMIT_INTERNAL_REQUESTS", "20000")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, 5000, cfg.Server.RateLimit.Requests)
	assert.Equal(t, time.Minute, cfg.Server.RateLimit.Window)
	assert.Equal(t, 20000, cfg.Server.RateLimit.InternalRequests)
}

func Test_should_reject_config_when_rate_limit_requests_is_not_positive(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SERVER_RATE_LIMIT_REQUESTS", "0")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "server.rate_limit.requests must be positive")
}

func Test_should_reject_config_when_rate_limit_internal_requests_is_not_positive(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SERVER_RATE_LIMIT_INTERNAL_REQUESTS", "0")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "server.rate_limit.internal_requests must be positive")
}

func Test_should_reject_config_when_trusted_proxy_is_not_cidr(t *testing.T) {
	for _, value := range []string{"10.42.0.1", "10.42.0.0/33", "ingress"} {
		t.Run(value, func(t *testing.T) {
			// given
			t.Chdir(writeConfig(t, "test", strings.Replace(sampleYAML, "server:\n", "server:\n  rate_limit:\n    trusted_proxies:\n      - "+value+"\n", 1)))

			// when
			_, err := config.ReadFromFile("test")

			// then
			require.Error(t, err)
			assert.ErrorContains(t, err, "server.rate_limit.trusted_proxies")
		})
	}
}

func Test_should_override_public_base_url_from_env_var(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SERVER_PUBLIC_BASE_URL", "https://dev.example.com/api")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "https://dev.example.com/api", cfg.Server.PublicBaseURL)
}

func Test_should_reject_config_when_public_base_url_is_not_absolute_http_url(t *testing.T) {
	for _, value := range []string{" ", "/api", "ftp://example.com/api", "https://example.com/api?x=1"} {
		t.Run(value, func(t *testing.T) {
			// given
			t.Chdir(writeSampleConfig(t))
			t.Setenv("DYNAMIC_PDB_SERVER_PUBLIC_BASE_URL", value)

			// when
			_, err := config.ReadFromFile("test")

			// then
			require.Error(t, err)
			assert.ErrorContains(t, err, "server.public_base_url")
		})
	}
}

func Test_should_reject_config_when_auth_secrets_are_missing(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", `
auth:
  allowed_orgs:
    - org-a
  github:
    client_id: file-client-id
    client_secret: ""
  jwt:
    secret: ""
    issuer: dynamic-pdb-backend
    ttl: 24h
`))

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "auth.github.client_secret is required")
}

func Test_should_reject_config_when_jwt_secret_is_missing(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", `
auth:
  allowed_orgs:
    - org-a
  github:
    client_id: file-client-id
    client_secret: ""
  jwt:
    secret: ""
    issuer: dynamic-pdb-backend
    ttl: 24h
`))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "env-github-secret")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "auth.jwt.secret is required")
}

func Test_should_accept_auth_secrets_from_env_vars(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", `
server:
  public_base_url: https://api.example.com/api/
auth:
  allowed_orgs:
    - org-a
  github:
    client_id: file-client-id
    client_secret: ""
  jwt:
    secret: ""
    issuer: dynamic-pdb-backend
    ttl: 24h
`))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "env-github-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "env-jwt-secret")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-github-secret", cfg.Auth.GitHub.ClientSecret)
	assert.Equal(t, "env-jwt-secret", cfg.Auth.JWT.Secret)
}

func Test_should_read_local_config_profile(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "local", `
server:
  public_base_url: https://api.example.com/api/
auth:
  allowed_orgs:
    - Astera-org
  github:
    client_id: local-github-client-id
    client_secret: local-github-client-secret
  jwt:
    secret: sample-secret
    issuer: dynamic-pdb-backend
    ttl: 24h
db:
  host: localhost
  port: 5432
  name: dynamic_pdb_local
  username: postgres
  password: password
  connection_params: sslmode=disable
cdn:
  s3:
    endpoint: http://localhost:9000
    region: us-west-2
    bucket: dynamic-pdb
    access_key_id: local-access-key
    secret_access_key: local-secret-key
    upload_max_file_size: 1073741824
    upload_url_ttl: 15m
`))

	// when
	cfg, err := config.ReadFromFile("local")

	// then
	require.NoError(t, err)
	assert.Equal(t, "local-github-client-id", cfg.Auth.GitHub.ClientID)
	assert.Equal(t, "local-github-client-secret", cfg.Auth.GitHub.ClientSecret)
	assert.Equal(t, "sample-secret", cfg.Auth.JWT.Secret)
	assert.Equal(t, "dynamic_pdb_local", cfg.DB.Name)
	assert.Equal(t, "dynamic-pdb", cfg.CDN.S3.Bucket)
	assert.Equal(t, int64(1073741824), cfg.CDN.S3.UploadMaxFileSize)
	assert.Equal(t, 15*time.Minute, cfg.CDN.S3.UploadURLTTL)
}

func Test_should_reject_repository_production_config_without_auth_secret_env_vars(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "")

	// when
	_, err := config.ReadFromFile("production")

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "auth.github.client_secret is required")
}

func Test_should_read_repository_production_config_with_auth_secrets_from_env_vars(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "env-github-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "env-jwt-secret")

	// when
	cfg, err := config.ReadFromFile("production")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-github-secret", cfg.Auth.GitHub.ClientSecret)
	assert.Equal(t, "env-jwt-secret", cfg.Auth.JWT.Secret)
	assert.Equal(t, "https://dynamicpdb.com/api", cfg.Server.PublicBaseURL)
	assert.Equal(t, "us-west-1", cfg.CDN.S3.Region)
	assert.Equal(t, "dynamic-pdb-n-data", cfg.CDN.S3.Bucket)
	assert.Equal(t, int64(1073741824), cfg.CDN.S3.UploadMaxFileSize)
	assert.Equal(t, 15*time.Minute, cfg.CDN.S3.UploadURLTTL)
	assert.Equal(t, "https://files.dynamicpdb.com", cfg.CDN.CloudFront.BaseURL)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.Mode)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.RequestKeys, "prod rejects unknown and reserved request keys, as dev does")
	assert.True(t, cfg.DataSync.CoordinateRevisions)
	assert.True(t, cfg.DataSync.FillMissingResidueData, "on after dev")
	assertClusterTrustedProxies(t, cfg.Server.RateLimit)
}

func Test_should_read_repository_dev_config_with_auth_secrets_from_env_vars(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "env-github-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "env-jwt-secret")

	// when
	cfg, err := config.ReadFromFile("dev")

	// then
	require.NoError(t, err)
	assert.Equal(t, "env-github-secret", cfg.Auth.GitHub.ClientSecret)
	assert.Equal(t, "env-jwt-secret", cfg.Auth.JWT.Secret)
	assert.Equal(t, "https://dev.dynamicpdb.com/api", cfg.Server.PublicBaseURL)
	assert.Equal(t, "us-west-1", cfg.CDN.S3.Region)
	assert.Equal(t, "dev-dynamic-pdb-n-data", cfg.CDN.S3.Bucket)
	assert.Equal(t, int64(1073741824), cfg.CDN.S3.UploadMaxFileSize)
	assert.Equal(t, 15*time.Minute, cfg.CDN.S3.UploadURLTTL)
	assert.Equal(t, "https://dev-files.dynamicpdb.com", cfg.CDN.CloudFront.BaseURL)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.Mode)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.RequestKeys)
	assert.True(t, cfg.DataSync.CoordinateRevisions)
	assert.True(t, cfg.DataSync.FillMissingResidueData)
	assertClusterTrustedProxies(t, cfg.Server.RateLimit)
}

// assertClusterTrustedProxies checks that a deployed profile trusts the pod network and the
// AWS VPC, the two networks between the load balancer and the server.
func assertClusterTrustedProxies(t *testing.T, rateLimit config.RateLimitConfig) {
	t.Helper()
	prefixes, err := rateLimit.TrustedProxyPrefixes()
	require.NoError(t, err)
	assert.Equal(t, []netip.Prefix{
		netip.MustParsePrefix("10.42.0.0/16"),
		netip.MustParsePrefix("10.9.0.0/16"),
	}, prefixes)
}

func Test_should_enforce_schema_validation_when_repository_local_config_is_read(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))

	// when
	cfg, err := config.ReadFromFile("local")

	// then
	require.NoError(t, err)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.Mode)
	assert.Equal(t, validation.ModeEnforce, cfg.Validation.RequestKeys)
}

func Test_should_leave_entry_deletion_off_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.Entries.DeleteEnabled)
}

func Test_should_turn_entry_deletion_on_only_in_dev_and_local_configs(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": false}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.Entries.DeleteEnabled, name)
	}
}

func Test_should_leave_related_dataset_relation_off_unless_config_or_env_var_sets_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_ENTRIES_RELATED_DATASET_RELATION_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.Entries.RelatedDatasetRelationEnabled)
	assert.True(t, withEnv.Entries.RelatedDatasetRelationEnabled)
}

func Test_should_turn_related_dataset_relation_on_in_every_environment_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": true}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then: on everywhere since the production switch-on, after dev (#210).
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.Entries.RelatedDatasetRelationEnabled, name)
	}
}

func Test_should_leave_self_approval_off_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.Revisions.SelfApprovalEnabled)
}

func Test_should_turn_self_approval_on_only_in_dev_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": false, "dev": true, "production": false}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.Revisions.SelfApprovalEnabled, name)
	}
}

func Test_should_leave_model_search_off_with_default_limits_when_config_does_not_set_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.ModelSearch.FiltersEnabled)
	assert.Equal(t, 10000, cfg.ModelSearch.CountCap)
	assert.Equal(t, 30, cfg.ModelSearch.RateLimit.Requests)
	assert.Equal(t, 300, cfg.ModelSearch.RateLimit.InternalRequests)
	assert.Equal(t, 10*time.Second, cfg.ModelSearch.RateLimit.Window)
}

func Test_should_turn_model_search_on_when_env_var_sets_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_FILTERS_ENABLED", "true")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.ModelSearch.FiltersEnabled)
}

func Test_should_leave_chain_filters_off_unless_config_or_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_CHAIN_FILTERS_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ModelSearch.ChainFiltersEnabled)
	assert.True(t, withEnv.ModelSearch.ChainFiltersEnabled)
}

func Test_should_turn_chain_filters_on_in_every_environment_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": true}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then: on everywhere since their switch-on, after the coordinate-index fill.
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ModelSearch.ChainFiltersEnabled, name)
	}
}

func Test_should_leave_residue_filters_off_unless_config_or_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_RESIDUE_FILTERS_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ModelSearch.ResidueFiltersEnabled)
	assert.True(t, withEnv.ModelSearch.ResidueFiltersEnabled)
}

func Test_should_turn_residue_filters_on_in_every_environment_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": true}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then: on everywhere since the switch-on PR, after the conformer fill counted every model file.
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ModelSearch.ResidueFiltersEnabled, name)
	}
}

func Test_should_leave_related_dataset_filters_off_unless_config_or_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_RELATED_DATASET_FILTERS_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ModelSearch.RelatedDatasetFiltersEnabled)
	assert.True(t, withEnv.ModelSearch.RelatedDatasetFiltersEnabled)
}

func Test_should_turn_related_dataset_filters_on_in_every_environment_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": true}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then: on everywhere since the production switch-on, after dev (#210).
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ModelSearch.RelatedDatasetFiltersEnabled, name)
	}
}

func Test_should_leave_metadata_filters_off_unless_config_or_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_METADATA_FILTERS_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ModelSearch.MetadataFiltersEnabled)
	assert.True(t, withEnv.ModelSearch.MetadataFiltersEnabled)
}

func Test_should_turn_metadata_filters_on_locally_and_on_dev_and_keep_them_off_on_production(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": true, "production": false}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ModelSearch.MetadataFiltersEnabled, name)
	}
}

func Test_should_leave_archive_annotation_filters_off_unless_config_or_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_ARCHIVE_ANNOTATION_FILTERS_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ModelSearch.ArchiveAnnotationFiltersEnabled)
	assert.True(t, withEnv.ModelSearch.ArchiveAnnotationFiltersEnabled)
}

func Test_should_turn_archive_annotation_filters_on_locally_only(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": true, "dev": false, "production": false}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ModelSearch.ArchiveAnnotationFiltersEnabled, name)
	}
}

func Test_should_reject_config_when_model_search_count_cap_is_not_positive(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_MODEL_SEARCH_COUNT_CAP", "0")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.ErrorContains(t, err, "model_search.count_cap must be positive")
}

func Test_should_leave_selections_off_with_default_limits_when_config_does_not_set_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, config.SelectionsConfig{
		Enabled:         false,
		MaxModels:       250000,
		MaxStoredModels: 10000000,
		FreezeTimeout:   time.Minute,
		MaxInFlight:     2,
		RateLimit:       config.RouteRateLimitConfig{Requests: 10, InternalRequests: 100, Window: time.Minute},
	}, cfg.Selections)
}

func Test_should_turn_selections_on_in_every_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")

	for _, name := range []string{"local", "dev", "production"} {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.True(t, cfg.Selections.Enabled, name)
	}
}

func Test_should_turn_selections_on_when_env_var_sets_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SELECTIONS_ENABLED", "true")

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.Selections.Enabled)
}

func Test_should_reject_config_when_a_selections_limit_is_invalid(t *testing.T) {
	cases := []struct {
		env  string
		want string
	}{
		{env: "DYNAMIC_PDB_SELECTIONS_MAX_MODELS", want: "selections.max_models must be positive"},
		{env: "DYNAMIC_PDB_SELECTIONS_FREEZE_TIMEOUT", want: "selections.freeze_timeout must be positive"},
		{env: "DYNAMIC_PDB_SELECTIONS_MAX_IN_FLIGHT", want: "selections.max_in_flight must be positive"},
		{env: "DYNAMIC_PDB_SELECTIONS_RATE_LIMIT_REQUESTS", want: "selections.rate_limit.requests must be positive"},
		{env: "DYNAMIC_PDB_SELECTIONS_RATE_LIMIT_INTERNAL_REQUESTS", want: "selections.rate_limit.internal_requests must be positive"},
		{env: "DYNAMIC_PDB_SELECTIONS_RATE_LIMIT_WINDOW", want: "selections.rate_limit.window must be positive"},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			// given
			t.Chdir(writeSampleConfig(t))
			t.Setenv(tc.env, "0")

			// when
			_, err := config.ReadFromFile("test")

			// then
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func Test_should_reject_config_when_the_selections_budget_is_below_one_selection(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))
	t.Setenv("DYNAMIC_PDB_SELECTIONS_MAX_MODELS", "1000")
	t.Setenv("DYNAMIC_PDB_SELECTIONS_MAX_STORED_MODELS", "999")

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.ErrorContains(t, err, "selections.max_stored_models must be at least max_models")
}

func Test_should_leave_downloads_off_with_their_default_limits_when_config_does_not_set_them(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, config.DownloadsConfig{
		Enabled:                   false,
		MaxArchiveBytes:           10_000_000_000,
		ArchiveTTL:                7 * 24 * time.Hour,
		MaxUnfinished:             20,
		MaxUnfinishedPerSelection: 3,
		RateLimit:                 config.RouteRateLimitConfig{Requests: 10, InternalRequests: 100, Window: time.Minute},
		CC0Depositors:             []string{},
	}, cfg.Downloads, "no deposited file is called CC0 unless an account is listed")
}

func Test_should_reject_config_when_downloads_are_on_and_selections_off(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", sampleYAML+"downloads:\n  enabled: true\n"))

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.ErrorContains(t, err, "downloads.enabled needs selections.enabled")
}

func Test_should_turn_downloads_on_with_selections_when_config_sets_both(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", sampleYAML+"selections:\n  enabled: true\ndownloads:\n  enabled: true\n  max_archive_bytes: 2000000000\n"))

	// when
	cfg, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.Downloads.Enabled)
	assert.Equal(t, int64(2_000_000_000), cfg.Downloads.MaxArchiveBytes)
}

func Test_should_turn_downloads_on_in_every_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")

	for _, name := range []string{"local", "dev", "production"} {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		assert.True(t, cfg.Downloads.Enabled, name)
	}
}

func Test_should_reject_config_when_a_downloads_limit_is_not_positive(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", sampleYAML+"downloads:\n  max_unfinished: 0\n"))

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.ErrorContains(t, err, "downloads.max_unfinished must be positive")
}

func Test_should_refuse_the_config_when_a_cc0_depositor_is_not_an_account_id(t *testing.T) {
	// given
	t.Chdir(writeConfig(t, "test", sampleYAML+"downloads:\n  cc0_depositors:\n    - prism\n"))

	// when
	_, err := config.ReadFromFile("test")

	// then
	require.ErrorContains(t, err, `cc0_depositors: "prism" is not an account ID`)
}

func Test_should_list_prisms_accounts_as_cc0_depositors_only_in_production_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string][]string{
		"local": {},
		"dev":   {},
		"production": {
			"5b8670ac-41c9-4e1d-a436-da6daa2a8c22", // Denis Zaitsev
			"62f467d0-bf25-433b-a84e-d7a3227f9c89", // aburnim
			"181d687d-fd3f-4fe2-bbd7-59e1012d3078", // levon-h-ast
		},
	}

	for name, depositors := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then
		require.NoError(t, err, name)
		ids, err := cfg.Downloads.CC0DepositorIDs()
		require.NoError(t, err, name)
		got := make([]string, 0, len(ids))
		for _, id := range ids {
			got = append(got, id.String())
		}
		assert.Equal(t, depositors, got, name)
	}
}

func Test_should_turn_residue_data_sources_on_only_when_the_config_or_env_var_sets_it(t *testing.T) {
	// given
	t.Chdir(writeSampleConfig(t))

	// when
	defaults, err := config.ReadFromFile("test")
	require.NoError(t, err)
	t.Setenv("DYNAMIC_PDB_RESIDUE_DATA_SOURCES_ENABLED", "true")
	withEnv, err := config.ReadFromFile("test")

	// then
	require.NoError(t, err)
	assert.False(t, defaults.ResidueData.SourcesEnabled)
	assert.True(t, withEnv.ResidueData.SourcesEnabled)
}

func Test_should_turn_residue_data_sources_on_in_dev_only_when_reading_each_environment_config(t *testing.T) {
	// given
	t.Chdir(filepath.Join("..", ".."))
	t.Setenv("DYNAMIC_PDB_AUTH_GITHUB_CLIENT_SECRET", "test-client-secret")
	t.Setenv("DYNAMIC_PDB_AUTH_JWT_SECRET", "test-jwt-secret")
	expected := map[string]bool{"local": false, "dev": true, "production": false}

	for name, enabled := range expected {
		// when
		cfg, err := config.ReadFromFile(name)

		// then: on for dev since its switch-on PR (S12), with the residue-rows fill; production with
		// its own PR.
		require.NoError(t, err, name)
		assert.Equal(t, enabled, cfg.ResidueData.SourcesEnabled, name)
	}
}
