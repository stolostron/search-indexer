// Copyright Contributors to the Open Cluster Management project

package database

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/jackc/pgconn"
	"github.com/jackc/pgconn/stmtcache"
	pgxpool "github.com/jackc/pgx/v4/pgxpool"
	"github.com/pashagolub/pgxmock/v6"
	"github.com/stolostron/search-indexer/pkg/config"
	"github.com/stolostron/search-v2-operator/controllers/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	gomock.InOrder(
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq(postgres.SchemaSQL)).Return(nil, nil),
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq(postgres.FunctionsAndTriggersSQL)).Return(nil, nil),
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT USAGE ON SCHEMA search TO search_api_ro, search_mcp_ro")).Return(nil, nil),
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.resources TO search_api_ro, search_mcp_ro")).Return(nil, nil),
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("GRANT SELECT ON search.edges TO search_api_ro, search_mcp_ro")).Return(nil, nil),
		mockPool.EXPECT().Exec(gomock.Any(), gomock.Eq("ALTER DEFAULT PRIVILEGES IN SCHEMA search GRANT SELECT ON TABLES TO search_api_ro, search_mcp_ro")).Return(nil, nil),
	)

	dao.InitializeTables(context.Background())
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

// writeTestCA writes a self-signed CA certificate under the given file name
// and returns its path.
func writeTestCA(t *testing.T, name string) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "search-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating certificate: %v", err)
	}

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatalf("writing certificate: %v", err)
	}
	return path
}

// The parsed driver configuration is what actually decides whether the server
// certificate is verified, so assert on that rather than on the string.
func Test_dbConnStringTLS(t *testing.T) {
	baseCfg := func() *config.Config {
		return &config.Config{
			DBHost: "pg.example.com", DBPort: 5432, DBName: "search", DBUser: "u", DBPass: "p",
			DBSSLMode: config.SSLModeRequire,
		}
	}

	t.Run("default is unchanged", func(t *testing.T) {
		cfg := baseCfg()
		dsn := buildDBConnString(cfg)
		assert.Contains(t, dsn, " sslmode=require")
		assert.NotContains(t, dsn, "sslrootcert",
			"the default mode sends no sslrootcert unless one is configured")

		parsed, err := pgxpool.ParseConfig(dsn)
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		// sslmode=require encrypts without verifying. Preserved deliberately:
		// the internal certificate is issued by the OpenShift service CA.
		assert.True(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify)

		// An unset mode must normalize to the default, never to an empty
		// sslmode, which pgconn would read as "prefer" and allow plaintext.
		cfg.DBSSLMode = ""
		assert.Equal(t, " sslmode=require", tlsConnParams(cfg))
	})

	// pgconn natively treats require with a root certificate as verify-ca:
	// the chain is checked, the hostname is not. No implicit verify-full.
	t.Run("require with a custom CA behaves like verify-ca", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLRootCert = writeTestCA(t, "ca-only.crt")

		dsn := buildDBConnString(cfg)
		assert.Contains(t, dsn, " sslmode=require")
		assert.Contains(t, dsn, "sslrootcert='"+cfg.DBSSLRootCert+"'")

		parsed, err := pgxpool.ParseConfig(dsn)
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.RootCAs, "the custom CA must be trusted")
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.VerifyPeerCertificate,
			"pgconn verifies the chain through a callback")
		assert.Empty(t, parsed.ConnConfig.Fallbacks)
	})

	t.Run("verify-ca verifies the chain but not the hostname", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyCA

		dsn := buildDBConnString(cfg)
		assert.Contains(t, dsn, " sslmode=verify-ca")
		assert.Contains(t, dsn, "sslrootcert=''")

		parsed, err := pgxpool.ParseConfig(dsn)
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		// pgconn implements verify-ca with InsecureSkipVerify plus a callback
		// that verifies the chain and ignores the hostname.
		assert.True(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify)
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.VerifyPeerCertificate)
		assert.Nil(t, parsed.ConnConfig.TLSConfig.RootCAs,
			"no CA means the system trust store")
		assert.Empty(t, parsed.ConnConfig.Fallbacks,
			"verify-ca must leave no plaintext fallback")
	})

	t.Run("verify-ca trusts a custom CA", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyCA
		cfg.DBSSLRootCert = writeTestCA(t, "ca.crt")

		parsed, err := pgxpool.ParseConfig(buildDBConnString(cfg))
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.RootCAs, "the custom CA must be trusted")
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.VerifyPeerCertificate)
	})

	t.Run("verify-full verifies the server certificate", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyFull

		dsn := buildDBConnString(cfg)
		// pgx v4 has no "system" keyword; a name would be read as a file path.
		// An explicit empty value is what selects the system trust store, and
		// it also overrides any ambient sslrootcert setting.
		assert.Contains(t, dsn, "sslrootcert=''")

		parsed, err := pgxpool.ParseConfig(dsn)
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		assert.False(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify,
			"verify-full connections must verify the server certificate")
		assert.Equal(t, cfg.DBHost, parsed.ConnConfig.TLSConfig.ServerName,
			"verify-full requires hostname verification")
		assert.Nil(t, parsed.ConnConfig.TLSConfig.RootCAs,
			"no CA means the system trust store")
		assert.Empty(t, parsed.ConnConfig.Fallbacks,
			"verify-full must leave no plaintext fallback")
	})

	t.Run("verify-full trusts a custom CA", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyFull
		cfg.DBSSLRootCert = writeTestCA(t, "ca.crt")

		parsed, err := pgxpool.ParseConfig(buildDBConnString(cfg))
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		assert.False(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify)
		assert.Equal(t, cfg.DBHost, parsed.ConnConfig.TLSConfig.ServerName)
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.RootCAs, "the custom CA must be trusted")
		assert.Empty(t, parsed.ConnConfig.Fallbacks)
	})

	t.Run("verify-full trusts a CA path containing spaces", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyFull
		cfg.DBSSLRootCert = writeTestCA(t, "search ca.crt")

		dsn := buildDBConnString(cfg)
		assert.Contains(t, dsn, "sslrootcert='"+cfg.DBSSLRootCert+"'",
			"a path with spaces must be quoted to survive DSN parsing")

		parsed, err := pgxpool.ParseConfig(dsn)
		require.NoError(t, err)
		require.NotNil(t, parsed.ConnConfig.TLSConfig)
		assert.False(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify)
		assert.NotNil(t, parsed.ConnConfig.TLSConfig.RootCAs, "the custom CA must be trusted")
	})

	// Verify that the CA path cannot override TLS connection parameters.
	t.Run("an injected parameter cannot weaken TLS", func(t *testing.T) {
		for _, injected := range []string{
			"/x sslmode=disable",
			"/x sslmode=prefer",
			"/x sslrootcert=/etc/passwd",
			`/x' sslmode=disable`,
		} {
			t.Run(injected, func(t *testing.T) {
				cfg := baseCfg()
				cfg.DBSSLMode = config.SSLModeVerifyFull
				cfg.DBSSLRootCert = injected

				parsed, err := pgxpool.ParseConfig(buildDBConnString(cfg))
				if err != nil {
					return // Fails closed: the whole value is treated as one path.
				}
				require.NotNil(t, parsed.ConnConfig.TLSConfig,
					"TLS must never be disabled by a configuration value")
				assert.False(t, parsed.ConnConfig.TLSConfig.InsecureSkipVerify,
					"verification must never be skipped")
				assert.Empty(t, parsed.ConnConfig.Fallbacks,
					"no plaintext fallback may be introduced")
			})
		}
	})

	t.Run("a missing CA file fails closed", func(t *testing.T) {
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyFull
		cfg.DBSSLRootCert = filepath.Join(t.TempDir(), "absent.crt")

		_, err := pgxpool.ParseConfig(buildDBConnString(cfg))
		assert.Error(t, err, "an unreadable CA must not fall back to the system trust store")
	})

	t.Run("an unparseable CA file fails closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "bogus.crt")
		if err := os.WriteFile(path, []byte("not a certificate"), 0600); err != nil {
			t.Fatalf("writing file: %v", err)
		}
		cfg := baseCfg()
		cfg.DBSSLMode = config.SSLModeVerifyFull
		cfg.DBSSLRootCert = path

		_, err := pgxpool.ParseConfig(buildDBConnString(cfg))
		assert.Error(t, err, "an invalid CA must not fall back to the system trust store")
	})
}

func Test_buildDBConnString_omitsCredentials(t *testing.T) {
	cfg := &config.Config{
		DBHost: "pg.example.com", DBPort: 5432,
		DBName: "search", DBUser: "searchuser", DBPass: "s3cret pass",
	}

	dsn := buildDBConnString(cfg)
	assert.NotContains(t, dsn, cfg.DBPass, "the password must not appear in the DSN")
	assert.NotContains(t, dsn, "password=")
	assert.NotContains(t, dsn, "user=")
	assert.NotContains(t, dsn, "dbname=")
	assert.Contains(t, dsn, "application_name=search-indexer")
}

func Test_poolConfig_trimsDBHost(t *testing.T) {
	cfg := &config.Config{
		DBHost: " pg.example.com \r\n", DBPort: 5432,
		DBName: "search", DBUser: "indexer", DBPass: "test-password",
		DBSSLMode: config.SSLModeVerifyFull,
	}

	poolConfig, err := newPoolConfig(cfg)
	require.NoError(t, err)
	assert.Equal(t, "pg.example.com", poolConfig.ConnConfig.Host)
	assert.Equal(t, "pg.example.com", poolConfig.ConnConfig.TLSConfig.ServerName)
}

func Test_poolConfig_ignoresPasswordFile(t *testing.T) {
	passfile := filepath.Join(t.TempDir(), "pgpass")
	require.NoError(t, os.WriteFile(passfile, []byte("pg.example.com:5432:*:*:from-passfile\n"), 0600))
	t.Setenv("PGPASSFILE", passfile)
	t.Setenv("PGPASSWORD", "")
	cfg := &config.Config{
		DBHost: "pg.example.com", DBPort: 5432,
		DBName: "search", DBUser: "indexer", DBPass: "from-app-config",
	}

	parsed, err := pgxpool.ParseConfig(buildDBConnString(cfg))
	require.NoError(t, err)
	require.Empty(t, parsed.ConnConfig.Password, "parsing must not load the password file")

	poolConfig, err := newPoolConfig(cfg)
	require.NoError(t, err)
	assert.Equal(t, cfg.DBPass, poolConfig.ConnConfig.Password)
}

func Test_dbCredentials_preservedVerbatim(t *testing.T) {
	passwords := map[string]string{
		"embedded space":  "s3cret pass",
		"leading space":   " s3cret",
		"trailing space":  "s3cret ",
		"only whitespace": "   ",
		"tab and newline": "s3\tcret\npass",
		"single quote":    `s3'cret`,
		"backslash":       `s3\cret`,
		"equals sign":     "s3=cret",
		"url unsafe":      "p@ss/w%rd?#&+",
	}

	for name, password := range passwords {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{
				DBHost: "pg.example.com", DBPort: 5432,
				DBName: "search db", DBUser: "search user", DBPass: password,
			}

			poolConfig, err := newPoolConfig(cfg)
			require.NoError(t, err)

			connConfig := poolConfig.ConnConfig
			assert.Equal(t, cfg.DBPass, connConfig.Password, "the password must be unchanged")
			assert.Equal(t, cfg.DBUser, connConfig.User)
			assert.Equal(t, cfg.DBName, connConfig.Database)

			// Credentials must not disturb the rest of the connection.
			assert.Equal(t, cfg.DBHost, connConfig.Host)
			assert.Equal(t, uint16(cfg.DBPort), connConfig.Port)
			assert.Equal(t, "search-indexer", connConfig.RuntimeParams["application_name"])
			require.NotNil(t, connConfig.TLSConfig)
		})
	}
}

// Verification modes must reject Unix sockets and insecure fallback targets.
func Test_TLSValidation_failsClosed(t *testing.T) {
	for _, mode := range []string{config.SSLModeVerifyCA, config.SSLModeVerifyFull} {
		t.Run(mode, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				host    string
				wantErr string
			}{
				{"unix socket host", "/var/run/postgresql", "Unix socket"},
				{"unix socket fallback", "pg.example.com,/var/run/postgresql", "fallback host 1"},
				{"empty host", "", "empty"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					cfg := &config.Config{
						DBHost: tc.host, DBPort: 5432, DBName: "search", DBUser: "u", DBPass: "p",
						DBSSLMode: mode,
					}

					_, err := newPoolConfig(cfg)
					require.Error(t, err, "the pool must not connect without verified TLS")
					assert.Contains(t, err.Error(), tc.wantErr)
				})
			}
		})
	}
}

// pgconn treats require with a root certificate as verify-ca, so that
// combination must fail closed the same way, while still sending
// sslmode=require and without demanding hostname verification.
func Test_TLSValidation_requireWithRootCert(t *testing.T) {
	ca := writeTestCA(t, "ca.crt")
	cfgFor := func(host string) *config.Config {
		return &config.Config{
			DBHost: host, DBPort: 5432, DBName: "search", DBUser: "u", DBPass: "p",
			DBSSLMode: config.SSLModeRequire, DBSSLRootCert: ca,
		}
	}

	t.Run("unix socket fails closed", func(t *testing.T) {
		_, err := newPoolConfig(cfgFor("/var/run/postgresql"))
		require.Error(t, err, "the pool must not connect without chain verification")
		assert.Contains(t, err.Error(), "Unix socket")
	})

	t.Run("tcp host keeps sslmode=require", func(t *testing.T) {
		cfg := cfgFor("pg.example.com")
		assert.Contains(t, tlsConnParams(cfg), " sslmode=require",
			"validation must not change the configured mode")

		poolConfig, err := newPoolConfig(cfg)
		require.NoError(t, err)
		assert.NotNil(t, poolConfig.ConnConfig.TLSConfig.VerifyPeerCertificate)
	})

	// An IP host gets no SNI server name, so acceptance here proves the
	// hostname is not being verified.
	t.Run("ip host is accepted without a server name", func(t *testing.T) {
		poolConfig, err := newPoolConfig(cfgFor("10.0.0.5"))
		require.NoError(t, err)
		assert.Empty(t, poolConfig.ConnConfig.TLSConfig.ServerName)
		assert.NotNil(t, poolConfig.ConnConfig.TLSConfig.VerifyPeerCertificate)
	})
}

// Every TCP host in a multi-host DB_HOST must satisfy the selected mode, so a
// valid list is still accepted for both the primary and the fallback target.
func Test_TLSValidation_allowsMultipleTCPHosts(t *testing.T) {
	for _, mode := range []string{config.SSLModeVerifyCA, config.SSLModeVerifyFull} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{
				DBHost: "a.example.com,b.example.com", DBPort: 5432,
				DBName: "search", DBUser: "u", DBPass: "p", DBSSLMode: mode,
			}

			poolConfig, err := newPoolConfig(cfg)
			require.NoError(t, err)
			require.Len(t, poolConfig.ConnConfig.Fallbacks, 1)
			assert.Equal(t, "search-indexer", poolConfig.ConnConfig.RuntimeParams["application_name"])

			if mode == config.SSLModeVerifyFull {
				assert.Equal(t, "a.example.com", poolConfig.ConnConfig.TLSConfig.ServerName)
				assert.Equal(t, "b.example.com", poolConfig.ConnConfig.Fallbacks[0].TLSConfig.ServerName)
			}
		})
	}
}

// The validator must reject a weakened configuration even if pgconn produced
// it, which the DSN alone cannot express. What counts as weakened depends on
// the mode: verify-ca legitimately sets InsecureSkipVerify and no server name.
func Test_validateTLSTarget(t *testing.T) {
	verifyChain := func(_ [][]byte, _ [][]*x509.Certificate) error { return nil }

	for _, tc := range []struct {
		name      string
		mode      string
		tlsConfig *tls.Config
		wantErr   string
	}{
		{"verify-full: nil TLS configuration", config.SSLModeVerifyFull, nil, "no TLS configuration"},
		{"verify-full: skipped verification", config.SSLModeVerifyFull, // #nosec G402
			&tls.Config{InsecureSkipVerify: true, ServerName: "pg.example.com"},
			"skip server certificate verification"},
		{"verify-full: missing server name", config.SSLModeVerifyFull,
			&tls.Config{MinVersion: tls.VersionTLS12}, "unexpected TLS server name"},
		{"verify-full: mismatched server name", config.SSLModeVerifyFull,
			&tls.Config{ServerName: "attacker.example.com", MinVersion: tls.VersionTLS12},
			"unexpected TLS server name"},
		{"verify-full: verifying configuration is accepted", config.SSLModeVerifyFull,
			&tls.Config{ServerName: "pg.example.com", MinVersion: tls.VersionTLS12}, ""},
		{"verify-ca: nil TLS configuration", config.SSLModeVerifyCA, nil, "no TLS configuration"},
		{"verify-ca: no chain verification", config.SSLModeVerifyCA, // #nosec G402
			&tls.Config{InsecureSkipVerify: true, ServerName: "pg.example.com"},
			"no certificate chain verification"},
		{"verify-ca: native configuration is accepted", config.SSLModeVerifyCA, // #nosec G402
			&tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: verifyChain}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateTLSTarget(tc.mode, "pg.example.com", 5432, tc.tlsConfig)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// Ambient PGSSLROOTCERT must not override the configured trust settings.
func Test_TLSValidation_ignoresAmbientRootCert(t *testing.T) {
	t.Setenv("PGSSLROOTCERT", filepath.Join(t.TempDir(), "missing.crt"))

	cfg := &config.Config{
		DBHost: "pg.example.com", DBPort: 5432, DBName: "search", DBUser: "u", DBPass: "p",
		DBSSLMode: config.SSLModeVerifyFull,
	}

	poolConfig, err := newPoolConfig(cfg)
	require.NoError(t, err)
	assert.Nil(t, poolConfig.ConnConfig.TLSConfig.RootCAs,
		"PGSSLROOTCERT must not replace the system trust store")

	// A configured CA is still honored.
	cfg.DBSSLRootCert = writeTestCA(t, "configured.crt")
	poolConfig, err = newPoolConfig(cfg)
	require.NoError(t, err)
	assert.NotNil(t, poolConfig.ConnConfig.TLSConfig.RootCAs,
		"DB_SSLROOTCERT must still be trusted")
}

// In the default mode connections keep their existing behavior: no sslrootcert
// is sent, verification stays off, and a Unix socket host is still allowed
// because the fail-closed validation applies to verification modes only.
func Test_defaultTLS_unchanged(t *testing.T) {
	cfg := &config.Config{
		DBHost: "pg.example.com", DBPort: 5432, DBName: "search", DBUser: "u", DBPass: "p",
		DBSSLMode: config.SSLModeRequire,
	}

	assert.Equal(t, " sslmode=require", tlsConnParams(cfg))

	poolConfig, err := newPoolConfig(cfg)
	require.NoError(t, err)
	require.NotNil(t, poolConfig.ConnConfig.TLSConfig)
	assert.True(t, poolConfig.ConnConfig.TLSConfig.InsecureSkipVerify)
	assert.Equal(t, "search-indexer", poolConfig.ConnConfig.RuntimeParams["application_name"])

	cfg.DBHost = "/var/run/postgresql"
	_, err = newPoolConfig(cfg)
	assert.NoError(t, err, "default TLS configuration still allows Unix sockets")
}
