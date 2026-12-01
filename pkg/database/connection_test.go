// Copyright Contributors to the Open Cluster Management project

package database

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/driftprogramming/pgxpoolmock"
	"github.com/golang/mock/gomock"
	"github.com/jackc/pgconn"
	"github.com/jackc/pgconn/stmtcache"
	"github.com/pashagolub/pgxmock"
	"github.com/stolostron/search-indexer/pkg/config"
	"github.com/stretchr/testify/assert"
)

type fakeStmtCache struct {
	getFn func(ctx context.Context, sql string) (*pgconn.StatementDescription, error)
}

func (f *fakeStmtCache) Get(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
	if f.getFn != nil {
		return f.getFn(ctx, sql)
	}
	return nil, nil
}

func (f *fakeStmtCache) Clear(ctx context.Context) error { return nil }

func (f *fakeStmtCache) StatementErrored(sql string, err error) {}

func (f *fakeStmtCache) Len() int { return 0 }

func (f *fakeStmtCache) Cap() int { return 0 }

func (f *fakeStmtCache) Mode() int { return stmtcache.ModePrepare }

func Test_shouldUseUnnamedPrepare(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want bool
	}{
		{
			name: "resource delete with in list",
			sql:  "DELETE from search.resources WHERE cluster=$1 AND uid IN ($2,$3)",
			want: true,
		},
		{
			name: "edge delete with in list",
			sql:  "DELETE from search.edges WHERE cluster=$1 AND sourceid NOT IN ($2) OR destid NOT IN ($2)",
			want: true,
		},
		{
			name: "fixed shape edge delete",
			sql:  "DELETE from search.edges WHERE sourceid=$1 AND destid=$2 AND edgetype=$3 AND cluster=$4",
			want: false,
		},
		{
			name: "non delete statement",
			sql:  "INSERT into search.edges values($1,$2,$3,$4,$5,$6)",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shouldUseUnnamedPrepare(tt.sql))
		})
	}
}

func Test_preparedStatementCache_Get_usesUnnamedPrepareForVariableShapeDelete(t *testing.T) {
	calledUnnamed := false
	calledCache := false
	expected := &pgconn.StatementDescription{Name: "unnamed"}

	cache := &preparedStatementCache{
		Cache: &fakeStmtCache{getFn: func(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
			calledCache = true
			return nil, nil
		}},
		prepareUnnamed: func(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
			calledUnnamed = true
			return expected, nil
		},
	}

	got, err := cache.Get(context.Background(), "DELETE from search.resources WHERE cluster=$1 AND uid IN ($2,$3)")
	assert.NoError(t, err)
	assert.True(t, calledUnnamed)
	assert.False(t, calledCache)
	assert.Equal(t, expected, got)
}

func Test_preparedStatementCache_Get_usesCacheForFixedShapeDelete(t *testing.T) {
	calledUnnamed := false
	calledCache := false
	expected := &pgconn.StatementDescription{Name: "cached"}

	cache := &preparedStatementCache{
		Cache: &fakeStmtCache{getFn: func(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
			calledCache = true
			return expected, nil
		}},
		prepareUnnamed: func(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
			calledUnnamed = true
			return nil, nil
		},
	}

	got, err := cache.Get(context.Background(), "DELETE from search.edges WHERE sourceid=$1 AND destid=$2 AND edgetype=$3 AND cluster=$4")
	assert.NoError(t, err)
	assert.False(t, calledUnnamed)
	assert.True(t, calledCache)
	assert.Equal(t, expected, got)
}

func Test_initializeTables(t *testing.T) {
	// Prepare a mock DAO instance
	dao, mockPool := buildMockDAO(t)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE SCHEMA IF NOT EXISTS search")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE TABLE IF NOT EXISTS search.resources (uid TEXT PRIMARY KEY, cluster TEXT, data JSONB)")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE TABLE IF NOT EXISTS search.edges (sourceId TEXT, sourceKind TEXT,destId TEXT,destKind TEXT,edgeType TEXT,cluster TEXT, PRIMARY KEY(sourceId, destId, edgeType))")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_kind_idx ON search.resources USING GIN ((data -> 'kind'))")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_namespace_idx ON search.resources USING GIN ((data -> 'namespace'))")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_name_idx ON search.resources USING GIN ((data ->  'name'))")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_cluster_idx ON search.resources USING btree (cluster)")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_composite_idx ON search.resources USING GIN ((data -> '_hubClusterResource'::text), (data -> 'namespace'::text), (data -> 'apigroup'::text), (data -> 'kind_plural'::text))")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS data_hubCluster_idx ON search.resources USING GIN ((data ->  '_hubClusterResource')) WHERE data ? '_hubClusterResource'")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS edges_sourceid_idx ON search.edges USING btree (sourceid)")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS edges_destid_idx ON search.edges USING btree (destid)")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("CREATE INDEX IF NOT EXISTS edges_cluster_idx ON search.edges USING btree (cluster)")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT USAGE ON SCHEMA search TO search_api_ro, search_mcp_ro")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.resources TO search_api_ro, search_mcp_ro")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.edges TO search_api_ro, search_mcp_ro")).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("ALTER DEFAULT PRIVILEGES IN SCHEMA search GRANT SELECT ON TABLES TO search_api_ro, search_mcp_ro")).Return(nil, nil)

	// Failures on the built-in roles stay log-only, so this must not return an error.
	assert.NoError(t, dao.InitializeTables(context.Background()))

}

// notAGrantStatement matches the schema, table and index SQL that Test_initializeTables
// already covers, so that any GRANT a test did not explicitly expect is reported by
// gomock as an unexpected call.
type notAGrantStatement struct{}

func (notAGrantStatement) Matches(x interface{}) bool {
	sql, ok := x.(string)
	return ok && !strings.HasPrefix(sql, "GRANT ") && !strings.HasPrefix(sql, "ALTER DEFAULT PRIVILEGES")
}

func (notAGrantStatement) String() string { return "a non-GRANT statement" }

// buildStrictMockDAO is buildMockDAO without its premature ctrl.Finish(), which marks the
// controller finished before any expectation is set and so suppresses "missing call"
// reporting. These tests need expected-but-never-made calls to fail.
func buildStrictMockDAO(t *testing.T) (DAO, *pgxpoolmock.MockPgxPool) {
	t.Helper()
	mockPool := pgxpoolmock.NewMockPgxPool(gomock.NewController(t))
	return NewDAO(mockPool), mockPool
}

// Verify that external grants quote the configured reader role and skip built-in grants.
func Test_initializeTables_externalReaderRole(t *testing.T) {
	original := config.Cfg.ExternalDBReaderUser
	config.Cfg.ExternalDBReaderUser = `search-reader"; DROP SCHEMA search CASCADE --`
	defer func() { config.Cfg.ExternalDBReaderUser = original }()

	// pgx.Identifier escapes the embedded quote and wraps the whole name, so the injected
	// statement stays inside the identifier instead of terminating it.
	quoted := `"search-reader""; DROP SCHEMA search CASCADE --"`

	dao, mockPool := buildStrictMockDAO(t)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT USAGE ON SCHEMA search TO "+quoted)).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.resources TO "+quoted)).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.edges TO "+quoted)).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(),
		gomock.Eq("ALTER DEFAULT PRIVILEGES IN SCHEMA search GRANT SELECT ON TABLES TO "+quoted),
	).Return(nil, nil)
	mockPool.EXPECT().Exec(gomock.Any(), notAGrantStatement{}).Return(nil, nil).AnyTimes()

	assert.NoError(t, dao.InitializeTables(context.Background()))
}

// A failing external GRANT must stop initialization and surface, rather than only be logged.
func Test_initializeTables_externalReaderGrantErrorSurfaces(t *testing.T) {
	original := config.Cfg.ExternalDBReaderUser
	config.Cfg.ExternalDBReaderUser = "search_reader_ro"
	defer func() { config.Cfg.ExternalDBReaderUser = original }()

	grantErr := errors.New(`ERROR: role "search_reader_ro" does not exist (SQLSTATE 42704)`)

	dao, mockPool := buildStrictMockDAO(t)
	// Only the first GRANT is expected, so continuing past the failure fails the test.
	mockPool.EXPECT().
		Exec(gomock.Any(), gomock.Eq(`GRANT USAGE ON SCHEMA search TO "search_reader_ro"`)).
		Return(nil, grantErr)
	mockPool.EXPECT().Exec(gomock.Any(), notAGrantStatement{}).Return(nil, nil).AnyTimes()

	err := dao.InitializeTables(context.Background())

	assert.ErrorIs(t, err, grantErr)
	assert.ErrorContains(t, err, "search_reader_ro")
}

func Test_checkErrorAndRollback(t *testing.T) {
	mockConn, err := pgxmock.NewConn()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer func(mockConn pgxmock.PgxConnIface, ctx context.Context) {
		_ = mockConn.Close(ctx)
	}(mockConn, context.Background())
	mockConn.ExpectRollback()
	e := errors.New("table resources not found")
	logMessage := "Error commiting delete cluster transaction for cluster: cluster_foo"
	// Execute function test.
	checkErrorAndRollback(e, logMessage, mockConn, context.Background())

}
func Test_checkErrorAndRollbackError(t *testing.T) {
	mockConn, err := pgxmock.NewConn()
	if err != nil {
		t.Fatalf("an error '%s' was not expected when opening a stub database connection", err)
	}
	defer func(mockConn pgxmock.PgxConnIface, ctx context.Context) {
		_ = mockConn.Close(ctx)
	}(mockConn, context.Background())
	e := errors.New("table resources not found")

	mockConn.ExpectRollback().WillReturnError(e) // Rollback returns error
	logMessage := "Error commiting delete cluster transaction for cluster: cluster_foo"
	// Execute function test.
	checkErrorAndRollback(e, logMessage, mockConn, context.Background())

}

/* TODO: These tests are disabled because I can't find the correct way to mock the Ping
		function in the pgx.Conn{} object.

func Test_afterConnect(t *testing.T) {
	mockConn := &pgx.Conn{}
	result := afterConnect(context.Background(), mockConn)

	assert.Nil(t, result)
}

func Test_beforeAcquire(t *testing.T) {
	mockConn := &pgx.Conn{}
	result := beforeAcquire(context.Background(), mockConn)

	assert.True(t, result)
}
*/
