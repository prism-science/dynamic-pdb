package e2etest

import (
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	chicors "github.com/go-chi/cors"
	"github.com/google/uuid"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"

	e2es3 "dynamic-pdb/backend/e2etest/s3"
	"dynamic-pdb/backend/internal/auth"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/httpapi"
	"dynamic-pdb/backend/internal/integrations/github"
	storage "dynamic-pdb/backend/internal/integrations/s3"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/analytics"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/backend/internal/types"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
	"dynamic-pdb/lib/sifts"
)

// testPublicBaseURL stands in for the ingress URL, whose /api prefix this server never sees.
const testPublicBaseURL = "https://dynamicpdb.example/api"

const (
	testJWTSecret = "test-secret"
	testJWTIssuer = "dynamic-pdb-test"
	testJWTTTL    = time.Hour
)

var (
	testServer *httptest.Server
	// logOnlyTestServer shares the database with testServer but only logs schema violations.
	logOnlyTestServer *httptest.Server
	// requestKeysLogOnlyServer shares the database with testServer, enforces the schema rules,
	// and only logs request keys outside the request type, as production does while that rule
	// rolls out.
	requestKeysLogOnlyServer *httptest.Server
	// limitedExtractionServer allows one extraction at a time and three per user per minute.
	limitedExtractionServer *httptest.Server
	// timeoutExtractionServer allows one extraction at a time and gives the parser no time at all.
	timeoutExtractionServer *httptest.Server
	// selfApprovalServer shares the database with testServer and lets reviewers approve
	// revisions they created, as on dev.
	selfApprovalServer *httptest.Server
	// entryDeletionServer shares the database with testServer and has entry deletion turned on.
	entryDeletionServer *httptest.Server
	// relatedDatasetRelationServer shares the database with testServer and accepts relation and
	// link_evidence on related datasets, as local does.
	relatedDatasetRelationServer *httptest.Server
	// modelSearchServer shares the database with testServer and has the model search filters on.
	modelSearchServer *httptest.Server
	// selectionsServer shares the database with testServer and has selections, downloads and the
	// model search filters on.
	selectionsServer *httptest.Server
	testDatabase     *db.DB
	githubClient     *MockGitHubClient
	s3Stub           *e2es3.StubServer
	adminToken       string
	// fileStorage finds the S3 stub's bucket in a URL; storedFileBase is the bucket's URL, ending in
	// "/", for files the tests put in our storage.
	fileStorage    *cdn.ObjectLocator
	storedFileBase string
)

// testAdminID is the admin's account ID.
var testAdminID = uuid.MustParse("8ca59596-c4b4-4f3f-94be-6dd73f76f050")

// testPrismAccountID is the account the selections server lists as Prism's (cc0_depositors). It
// is the account of GitHub user testPrismGitHubID, so a test signs in as it with
// issueEntryTokenForGitHubIDForTest.
var testPrismAccountID = uuid.MustParse("5b8670ac-0000-4000-8000-0000000e2e01")

const testPrismGitHubID = 8916

// enforceAllValidation enforces every validation rule, as dev and local configs do.
var enforceAllValidation = validation.Config{Mode: validation.ModeEnforce, RequestKeys: validation.ModeEnforce}

// testRouterOptions configures one of the test servers that TestMain starts.
type testRouterOptions struct {
	validation validation.Config
	// limitExtraction allows one extraction at a time and three per user per minute.
	limitExtraction bool
	// extractionTimeout, when set, replaces the time one extraction may spend parsing.
	extractionTimeout time.Duration
	// entryDeletion turns DELETE /v1/entries/{entry_id} on.
	entryDeletion bool
	// selfApproval lets reviewers approve revisions they created.
	selfApproval bool
	// relatedDatasetRelation accepts relation and link_evidence on related datasets.
	relatedDatasetRelation bool
	// modelSearch turns the search filters of GET /v1/models on, the protein chain filters included.
	modelSearch bool
	// selections turns the /v1/selections routes on.
	selections bool
	// downloads turns the /v1/downloads routes on.
	downloads bool
}

type MockGitHubClient struct {
	mock.Mock
}

func (m *MockGitHubClient) GetUser(ctx context.Context, accessToken string) (github.User, error) {
	args := m.Called(ctx, accessToken)
	return args.Get(0).(github.User), args.Error(1)
}

func (m *MockGitHubClient) ExchangeCode(ctx context.Context, code, redirectURI string) (string, error) {
	args := m.Called(ctx, code, redirectURI)
	return args.String(0), args.Error(1)
}

func (m *MockGitHubClient) ListOrgs(ctx context.Context, accessToken string) ([]github.Organization, error) {
	args := m.Called(ctx, accessToken)
	return args.Get(0).([]github.Organization), args.Error(1)
}

func TestMain(m *testing.M) {
	githubClient = &MockGitHubClient{}
	s3Stub = e2es3.NewStubServer()

	schema, dropTestSchema, err := createTestSchema(context.Background())
	if err != nil {
		log.Fatalf("e2etest: %v", err)
	}
	testSchemaConnectionParams = "sslmode=disable search_path=" + schema
	rawTestDatabaseDSN = localDatabaseDSN + " search_path=" + schema

	testDatabase, err = db.NewDB(db.Config{
		Host:             "localhost",
		Port:             35432,
		Name:             "dynamic_pdb_local",
		Username:         "postgres",
		Password:         "password",
		ConnectionParams: testSchemaConnectionParams,
	})
	if err != nil {
		log.Fatalf("e2etest: connect db: %v", err)
	}

	now := time.Now().UTC()
	admin, err := testDatabase.Users.Create(context.Background(), models.User{
		ID: testAdminID,
		ExternalRef: types.ExternalRef{
			Source: "e2etest",
			Value:  "admin",
		},
		DisplayName: "E2E Admin",
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if err != nil {
		log.Fatalf("e2etest: create admin: %v", err)
	}
	if _, err := testDatabase.Users.Create(context.Background(), models.User{
		ID:          testPrismAccountID,
		ExternalRef: types.ExternalRef{Source: "github", Value: strconv.Itoa(testPrismGitHubID)},
		DisplayName: "E2E Prism account",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		log.Fatalf("e2etest: create Prism account: %v", err)
	}
	adminRoles, err := testDatabase.Roles.List(context.Background(), db.RoleFilters{
		Keys: []models.RoleKey{models.RoleKeyAdmin, models.RoleKeyReviewer},
	})
	if err != nil {
		log.Fatalf("e2etest: list admin roles: %v", err)
	}
	if len(adminRoles) != 2 {
		log.Fatalf("e2etest: expected admin and reviewer roles, got %d", len(adminRoles))
	}
	for _, role := range adminRoles {
		if err := testDatabase.Roles.AssignToUser(context.Background(), admin.ID, role.ID, nil); err != nil {
			log.Fatalf("e2etest: assign %s role: %v", role.Key, err)
		}
	}

	authConfig := auth.Config{
		AllowedOrgs: []string{"Astera-org", "prism-science"},
		JWT: auth.JWTConfig{
			Secret: testJWTSecret,
			Issuer: testJWTIssuer,
			TTL:    testJWTTTL,
		},
	}

	jwt := auth.NewJWT(testJWTSecret, testJWTIssuer, testJWTTTL)
	adminToken, _, err = jwt.Issue(admin.ID)
	if err != nil {
		log.Fatalf("e2etest: issue admin token: %v", err)
	}
	storageConfig := storage.BucketConfig{
		Endpoint:          s3Stub.URL(),
		Region:            "us-east-1",
		Bucket:            "dynamic-pdb",
		AccessKeyID:       "AKIAEXAMPLE",
		SecretAccessKey:   "secret",
		UploadMaxFileSize: 1 << 30,
		UploadURLTTL:      15 * time.Minute,
	}
	fileUploadBucket, err := storage.NewBucket(context.Background(), storageConfig)
	if err != nil {
		log.Fatalf("e2etest: create s3 bucket: %v", err)
	}
	fileCDN, err := cdn.NewService(fileUploadBucket, cdn.Config{S3: storageConfig})
	if err != nil {
		log.Fatalf("e2etest: create CDN service: %v", err)
	}
	fileStorage, err = cdn.NewObjectLocator(cdn.Config{S3: storageConfig})
	if err != nil {
		log.Fatalf("e2etest: create file storage locator: %v", err)
	}
	storedFileBase = s3Stub.URL() + "/" + storageConfig.Bucket + "/"
	rcsbStub := httptest.NewServer(http.HandlerFunc(serveArchiveFixture))
	archiveLookup := archive.NewLookup(
		rcsb.NewClient(rcsb.WithBaseURLs(rcsbStub.URL, rcsbStub.URL, rcsbStub.URL, rcsbStub.URL)),
		sifts.NewClient(sifts.WithBaseURL(rcsbStub.URL)),
	)
	newTestRouter := func(options testRouterOptions) http.Handler {
		server := httpapi.NewServer(
			githubClient, fileCDN, authConfig, jwt, testDatabase, analytics.New(analytics.Config{}), testPublicBaseURL,
			options.validation,
		).WithArchiveLookup(archiveLookup).WithEntryDeletion(options.entryDeletion).WithSelfApproval(options.selfApproval).
			WithUploadExtraction(true).WithRelatedDatasetRelation(options.relatedDatasetRelation)
		if options.limitExtraction {
			server.WithExtractionLimits(1, 3, time.Minute)
		}
		if options.extractionTimeout > 0 {
			server.WithExtractionLimits(1, 100, time.Minute).WithExtractionTimeout(options.extractionTimeout)
		}
		server.WithModelSearch(httpapi.ModelSearchPolicy{
			FiltersEnabled:                  options.modelSearch,
			ChainFiltersEnabled:             options.modelSearch,
			ResidueFiltersEnabled:           options.modelSearch,
			RelatedDatasetFiltersEnabled:    options.modelSearch,
			MetadataFiltersEnabled:          options.modelSearch,
			ArchiveAnnotationFiltersEnabled: options.modelSearch,
			CountCap:                        10000,
			Requests:                        1000,
			InternalRequests:                1000,
			Window:                          time.Minute,
		})
		server.WithSelections(httpapi.SelectionsPolicy{
			Enabled:          options.selections,
			MaxModels:        100000,
			MaxStoredModels:  100000000,
			FreezeTimeout:    time.Minute,
			MaxInFlight:      4,
			Requests:         1000,
			InternalRequests: 1000,
			Window:           time.Minute,
			FileStorage:      fileStorage,
			CC0Depositors:    []uuid.UUID{testPrismAccountID},
		})
		server.WithDownloads(httpapi.DownloadsPolicy{
			Enabled:                   options.downloads,
			MaxArchiveBytes:           10_000_000_000,
			MaxUnfinished:             1000,
			MaxUnfinishedPerSelection: 3,
			Requests:                  1000,
			InternalRequests:          1000,
			Window:                    time.Minute,
		})
		router := chi.NewRouter()
		router.Use(corsMiddleware())
		router.Use(httpapi.MediaTypeMiddleware())
		httpapi.HandlerWithOptions(server, httpapi.ChiServerOptions{
			BaseRouter:       router,
			ErrorHandlerFunc: httpapi.RouteErrorHandler,
			Middlewares: []httpapi.MiddlewareFunc{
				httpapi.AuthMiddleware(jwt, testDatabase),
			},
		})
		return router
	}
	testServer = httptest.NewServer(newTestRouter(testRouterOptions{validation: enforceAllValidation}))
	logOnlyTestServer = httptest.NewServer(newTestRouter(testRouterOptions{validation: validation.Config{
		Mode:        validation.ModeLogOnly,
		RequestKeys: validation.ModeLogOnly,
	}}))
	requestKeysLogOnlyServer = httptest.NewServer(newTestRouter(testRouterOptions{validation: validation.Config{
		Mode:        validation.ModeEnforce,
		RequestKeys: validation.ModeLogOnly,
	}}))
	limitedExtractionServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:      enforceAllValidation,
		limitExtraction: true,
	}))
	timeoutExtractionServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:        enforceAllValidation,
		extractionTimeout: time.Nanosecond,
	}))
	entryDeletionServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:    enforceAllValidation,
		entryDeletion: true,
	}))
	relatedDatasetRelationServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:             enforceAllValidation,
		relatedDatasetRelation: true,
	}))
	selfApprovalServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:   enforceAllValidation,
		selfApproval: true,
	}))
	modelSearchServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:  enforceAllValidation,
		modelSearch: true,
	}))
	selectionsServer = httptest.NewServer(newTestRouter(testRouterOptions{
		validation:  enforceAllValidation,
		modelSearch: true,
		selections:  true,
		downloads:   true,
	}))

	code := m.Run()

	testServer.Close()
	logOnlyTestServer.Close()
	requestKeysLogOnlyServer.Close()
	limitedExtractionServer.Close()
	timeoutExtractionServer.Close()
	entryDeletionServer.Close()
	relatedDatasetRelationServer.Close()
	selfApprovalServer.Close()
	modelSearchServer.Close()
	selectionsServer.Close()
	s3Stub.Close()
	rcsbStub.Close()
	if err := testDatabase.Close(); err != nil {
		log.Printf("e2etest: close database: %v", err)
	}
	if err := dropTestSchema(); err != nil {
		log.Printf("e2etest: %v", err)
	}
	os.Exit(code)
}

func corsMiddleware() func(http.Handler) http.Handler {
	return chicors.Handler(chicors.Options{
		AllowedOrigins: []string{
			"https://unrevealable-fleshily-brigitte.ngrok-free.dev",
			"http://localhost:3000",
			"http://127.0.0.1:3000",
			"https://*.ngrok-free.dev",
			"https://*.ngrok-free.app",
			"https://*.ngrok.io",
			"https://*.ngrok.app",
		},
		AllowedMethods: []string{
			http.MethodGet,
			http.MethodHead,
			http.MethodPost,
			http.MethodPut,
			http.MethodDelete,
			http.MethodPatch,
			http.MethodOptions,
		},
		AllowedHeaders: []string{
			"Authorization",
			"Content-Type",
			"Accept",
		},
		MaxAge: 300,
	})
}

type baseSuite struct {
	suite.Suite
}

func (s *baseSuite) SetupTest() {
	githubClient.ExpectedCalls = nil
	githubClient.Calls = nil
	s3Stub.Reset()
}

func (s *baseSuite) TearDownTest() {
	githubClient.AssertExpectations(s.T())
}
