// Copyright Contributors to the Open Cluster Management project

package database

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/driftprogramming/pgxpoolmock"
	"github.com/jackc/pgconn"
	"github.com/jackc/pgconn/stmtcache"
	"github.com/jackc/pgx/v4"
	pgxpool "github.com/jackc/pgx/v4/pgxpool"
	"github.com/stolostron/search-indexer/pkg/config"
	"github.com/stolostron/search-v2-operator/controllers/postgres"
	"k8s.io/klog/v2"
)

// Database Access Object. Use a DAO instance so we can replace the pool object in the unit tests.
type DAO struct {
	pool      pgxpoolmock.PgxPool
	batchSize int
}

var poolSingleton pgxpoolmock.PgxPool

// preparedStatementCache wraps pgx's statement cache so dynamic SQL (especially DELETE ... IN (...))
// is not retained as named prepared statements. Caching those blows memory because each
// distinct IN-list length is a unique statement.
//
// For skipped statements we still Prepare with an empty name (unnamed). That is the pgx v4
// equivalent of pgx v5's QueryExecModeExec: extended protocol without filling the cache.
type preparedStatementCache struct {
	stmtcache.Cache
	conn           *pgconn.PgConn
	prepareUnnamed func(ctx context.Context, sql string) (*pgconn.StatementDescription, error)
}

func (c *preparedStatementCache) Get(ctx context.Context, sql string) (*pgconn.StatementDescription, error) {
	if shouldUseUnnamedPrepare(sql) {
		if c.prepareUnnamed != nil {
			return c.prepareUnnamed(ctx, sql)
		}
		return c.conn.Prepare(ctx, "", sql, nil)
	}
	return c.Cache.Get(ctx, sql)
}

// shouldUseUnnamedPrepare returns true for variable-shape statements that should
// bypass the named prepared statement cache.
func shouldUseUnnamedPrepare(sql string) bool {
	// Match both "DELETE FROM" and goqu/sync "DELETE from".
	// Only bypass cache for variable-shape IN-list deletes.
	normalized := strings.ToUpper(sql)
	return strings.Contains(normalized, "DELETE FROM") && strings.Contains(normalized, " IN (")
}

// Creates new DAO instance.
func NewDAO(p pgxpoolmock.PgxPool) DAO {
	// Crete DAO with default values.
	dao := DAO{
		batchSize: config.Cfg.DBBatchSize,
	}
	if p != nil {
		dao.pool = p
		return dao
	}

	if poolSingleton == nil {
		poolSingleton = initializePool()
	}
	dao.pool = poolSingleton
	return dao
}

// Checks new connection is healthy before using it.
func afterConnect(ctx context.Context, c *pgx.Conn) error {
	if err := c.Ping(ctx); err != nil {
		klog.V(7).Info("New DB connection from pool was unhealthy. ", err)
		return err
	}
	return nil
}

// Checks idle connection is healthy before using it.
func beforeAcquire(ctx context.Context, c *pgx.Conn) bool {
	if err := c.Ping(ctx); err != nil {
		klog.V(7).Info("Idle DB connection from pool is unhealthy, destroying it. ", err)
		return false
	}
	return true
}

// sslMode returns the configured sslmode. DB_SSL_MODE is validated at startup,
// so this only normalizes an unset or unrecognized value back to the default.
// Returning a known constant also keeps unvalidated input out of the DSN.
func sslMode(cfg *config.Config) string {
	switch cfg.DBSSLMode {
	case config.SSLModeVerifyCA, config.SSLModeVerifyFull:
		return cfg.DBSSLMode
	default:
		return config.SSLModeRequire
	}
}

// verifiesServer reports whether the selected sslmode authenticates the server
// and therefore must fail closed rather than connect without verification.
func verifiesServer(mode string) bool {
	return mode == config.SSLModeVerifyCA || mode == config.SSLModeVerifyFull
}

// verificationMode returns the guarantees the connection must actually meet.
// pgconn natively treats require with a root certificate as verify-ca, so that
// combination is validated as verify-ca. This only affects validation: the
// configured sslmode is still what gets sent, and the hostname stays unchecked.
func verificationMode(cfg *config.Config) string {
	mode := sslMode(cfg)
	if mode == config.SSLModeRequire && cfg.DBSSLRootCert != "" {
		return config.SSLModeVerifyCA
	}
	return mode
}

// tlsConnParams selects the sslmode and trust settings for the connection.
// The default mode keeps its existing behavior and sends no sslrootcert.
// Verification modes always send one, because an explicitly empty value
// selects the system trust store and overrides any ambient PGSSLROOTCERT.
func tlsConnParams(cfg *config.Config) string {
	mode := sslMode(cfg)
	if mode == config.SSLModeRequire && cfg.DBSSLRootCert == "" {
		return " sslmode=" + mode
	}

	return " sslmode=" + mode + " sslrootcert=" + quoteDSNValue(cfg.DBSSLRootCert)
}

// validateTLS ensures the primary connection and all fallback targets
// authenticate the server as required by the selected sslmode.
func validateTLS(mode string, connConfig *pgx.ConnConfig) error {
	if err := validateTLSTarget(mode, connConfig.Host, connConfig.Port, connConfig.TLSConfig); err != nil {
		return err
	}
	for i, fallback := range connConfig.Fallbacks {
		if err := validateTLSTarget(mode, fallback.Host, fallback.Port, fallback.TLSConfig); err != nil {
			return fmt.Errorf("fallback host %d: %w", i+1, err)
		}
	}
	return nil
}

func validateTLSTarget(mode, host string, port uint16, tlsConfig *tls.Config) error {
	if host == "" {
		return errors.New("database host is empty")
	}
	// Reuse pgconn's own rule so this matches the branch that drops TLS.
	if network, _ := pgconn.NetworkAddress(host, port); network != "tcp" {
		return fmt.Errorf("host %q is a Unix socket, which cannot use TLS", host)
	}
	if tlsConfig == nil {
		return fmt.Errorf("host %q has no TLS configuration", host)
	}
	// pgconn implements verify-ca with InsecureSkipVerify plus a callback that
	// verifies the chain, and deliberately does not check the hostname.
	if mode == config.SSLModeVerifyCA {
		if tlsConfig.VerifyPeerCertificate == nil {
			return fmt.Errorf("host %q has no certificate chain verification", host)
		}
		return nil
	}
	if tlsConfig.InsecureSkipVerify {
		return fmt.Errorf("host %q would skip server certificate verification", host)
	}
	if tlsConfig.ServerName != host {
		return fmt.Errorf("host %q has an unexpected TLS server name %q", host, tlsConfig.ServerName)
	}
	return nil
}

var dsnValueEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// quoteDSNValue escapes and quotes a DSN value to prevent
// special characters from being interpreted as connection parameters.
func quoteDSNValue(value string) string {
	return "'" + dsnValueEscaper.Replace(value) + "'"
}

// buildDBConnString builds a credential-free DSN for the connection pool.
func buildDBConnString(cfg *config.Config) string {
	return fmt.Sprint(
		"host=", quoteDSNValue(strings.TrimSpace(cfg.DBHost)),
		" port=", cfg.DBPort,
		" application_name=search-indexer",
		// The indexer supplies DB_PASS directly, so don't use a password file.
		" passfile=''",
		tlsConnParams(cfg),
	)
}

// applyDBCredentials sets connection fields directly to preserve
// whitespace and special characters in credentials.
func applyDBCredentials(connConfig *pgx.ConnConfig, cfg *config.Config) {
	connConfig.User = cfg.DBUser
	connConfig.Password = cfg.DBPass
	connConfig.Database = cfg.DBName
}

// newPoolConfig builds the configuration for the connection pool.
func newPoolConfig(cfg *config.Config) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(buildDBConnString(cfg))
	if err != nil {
		return nil, err
	}
	if mode := verificationMode(cfg); verifiesServer(mode) {
		if err := validateTLS(mode, poolConfig.ConnConfig); err != nil {
			return nil, err
		}
	}
	applyDBCredentials(poolConfig.ConnConfig, cfg)
	return poolConfig, nil
}

func initializePool() pgxpoolmock.PgxPool {
	cfg := config.Cfg

	klog.Infof("Connecting to PostgreSQL using: %s", buildDBConnString(cfg))

	config, configErr := newPoolConfig(cfg)
	if configErr != nil {
		klog.Fatal("Error parsing database connection configuration. ", configErr)
	}

	// Keep a small LRU for stable statements (upserts). Skip caching dynamic DELETE/oversized SQL.
	// This is a workaround for pgx v4. We should migrate to pgx v5 and use the default behavior.
	config.ConnConfig.BuildStatementCache = func(conn *pgconn.PgConn) stmtcache.Cache {
		return &preparedStatementCache{
			Cache: stmtcache.New(conn, stmtcache.ModePrepare, 8),
			conn:  conn,
		}
	}

	config.AfterConnect = afterConnect   // Checks new connection health before using it.
	config.BeforeAcquire = beforeAcquire // Checks idle connection health before using it.
	// Add jitter to prevent all connections from being closed at same time.
	config.MaxConnLifetimeJitter = time.Duration(cfg.DBMaxConnLifeJitter) * time.Millisecond
	config.MaxConns = cfg.DBMaxConns
	config.MaxConnIdleTime = time.Duration(cfg.DBMaxConnIdleTime) * time.Millisecond
	config.MaxConnLifetime = time.Duration(cfg.DBMaxConnLifeTime) * time.Millisecond
	config.MinConns = cfg.DBMinConns

	klog.Infof("Using pgxpool.Config %+v", config)

	retry := 0
	var conn *pgxpool.Pool
	var err error
	for {
		conn, err = pgxpool.ConnectConfig(context.TODO(), config)
		if err != nil {
			// Max wait time is 30 sec
			waitMS := int(math.Min(float64(retry*500), float64(cfg.MaxBackoffMS/10)))
			timeToSleep := time.Duration(waitMS) * time.Millisecond
			retry++
			klog.Errorf("Unable to connect to database: %+v. Will retry in %s\n", err, timeToSleep)
			time.Sleep(timeToSleep)
		} else {
			klog.Info("Successfully connected to database!")
			break
		}
	}

	return conn
}

// InitializeTables initializes the Search database using shared SQL
// definitions from search-v2-operator and grants read access.
func (dao *DAO) InitializeTables(ctx context.Context) {
	if config.Cfg.DevelopmentMode {
		klog.Warning("Dropping search schema for development only. We must not see this message in production.")
		_, err := dao.pool.Exec(ctx, "DROP SCHEMA IF EXISTS search CASCADE")
		checkError(err, "Error dropping schema search.")
	}

	// Execute the entire SQL script using pgx's simple query protocol.
	_, err := dao.pool.Exec(ctx, postgres.SchemaSQL)
	checkError(err, "Error creating the Search schema, tables and indexes.")

	// Must follow the schema: the triggers are defined on search.resources.
	_, err = dao.pool.Exec(ctx, postgres.FunctionsAndTriggersSQL)
	checkError(err, "Error creating the Search functions and triggers.")

	//GRANT USAGE ON SCHEMA search TO search_api_ro, search_mcp_ro;
	_, err = dao.pool.Exec(ctx,
		"GRANT USAGE ON SCHEMA search TO search_api_ro, search_mcp_ro")
	checkError(err, "Error granting usage on schema search to search_api_ro, search_mcp_ro.")

	// GRANT SELECT ON search.resources TO search_api_ro, search_mcp_ro;
	_, err = dao.pool.Exec(ctx,
		"GRANT SELECT ON search.resources TO search_api_ro, search_mcp_ro")
	checkError(err, "Error granting select on search.resources to search_api_ro, search_mcp_ro.")
	_, err = dao.pool.Exec(ctx,
		"GRANT SELECT ON search.edges TO search_api_ro, search_mcp_ro")
	checkError(err, "Error granting select on search.edges to search_api_ro, search_mcp_ro.")

	// ALTER DEFAULT PRIVILEGES IN SCHEMA search GRANT SELECT ON TABLES TO search_api_ro, search_mcp_ro;
	_, err = dao.pool.Exec(ctx,
		"ALTER DEFAULT PRIVILEGES IN SCHEMA search GRANT SELECT ON TABLES TO search_api_ro, search_mcp_ro")
	checkError(err, "Error granting select on tables to search_api_ro, search_mcp_ro.")
}

func checkError(err error, logMessage string) {
	if err != nil {
		klog.Error(logMessage, " ", err)
	}
}

func checkErrorAndRollback(err error, logMessage string, tx pgx.Tx, ctx context.Context) {
	checkError(err, logMessage)
	if err := tx.Rollback(ctx); err != nil {
		checkError(err, "Encountered error while rolling back cluster delete transaction command")
	}
}
