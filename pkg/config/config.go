// Copyright Contributors to the Open Cluster Management project

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

const COMPONENT_VERSION = "2.15.0"

var DEVELOPMENT_MODE = false // Do not change this. See config_development.go to enable.
var Cfg = new()

// Supported PostgreSQL sslmode values. Modes that allow a plaintext
// connection (disable, allow, prefer) are intentionally not supported.
const (
	SSLModeRequire    = "require"
	SSLModeVerifyCA   = "verify-ca"
	SSLModeVerifyFull = "verify-full"
)

// Struct to hold our configuration
type Config struct {
	DBBatchSize            int // Batch size used to write to DB. Default: 2500
	DBHealthCkeckPeriod    int // Overrides pgxpool.Config{ HealthCheckPeriod } Default: 1 min
	DBHost                 string
	DBMaxConnIdleTime      int   // Overrides pgxpool.Config{ MaxConnIdleTime } Default: 5 min
	DBMaxConnLifeJitter    int   // Overrides pgxpool.Config{ MaxConnLifetimeJitter } Default: 1 min
	DBMaxConnLifeTime      int   // Overrides pgxpool.Config{ MaxConnLifetime } Default: 5 min
	DBMaxConns             int32 // Overrides pgxpool.Config{ MaxConns } Default: 10
	DBMinConns             int32 // Overrides pgxpool.Config{ MinConns } Default: 2
	DBName                 string
	DBPass                 string
	DBPort                 int
	DBSSLMode              string // PostgreSQL sslmode: require, verify-ca, or verify-full. Default: require
	DBSSLRootCert          string // Path to the PostgreSQL CA certificate. Default: system trust store
	DBUser                 string
	DetailedMetrics        bool // Enable detailed metrics. Default: false
	DevelopmentMode        bool
	HTTPTimeout            int // Timeout for http server connections. Default: 5 min
	KubeClient             *kubernetes.Clientset
	KubeConfigPath         string
	LargeRequestLimit      int // Max number of large concurrent requests. Used to help control memory spikes
	LargeRequestSize       int // Size defining a large request. Used by large request limiter middleware to control large requests
	MaxBackoffMS           int // Maximum backoff in ms to wait after db connection error
	PodName                string
	PodNamespace           string
	RediscoverRateMS       int    // Time in MS we should check on cluster resource type
	RequestLimit           int    // Max number of concurrent sync requests. Used to prevent from overloading the database
	ResyncPeriodMS         int    // Time in MS for the clusters informer. Default: 15 min.
	ServerAddress          string // Web server address
	SlowLog                int    // Log operations slower than the specified time in ms. Default: 1 sec
	ValidationRequestLimit int    // Max number of concurrent validation requests
	Version                string
}

// Reads config from environment.
func new() *Config {
	conf := &Config{
		DBBatchSize: getEnvAsInt("DB_BATCH_SIZE", 2500),
		DBHost:      getEnv("DB_HOST", "localhost"),
		// DB connection pool configuration.
		// Use shorter connections to ensure memory and cpu resources are released often.
		DBMaxConnIdleTime:   getEnvAsInt("DB_MAX_CONN_IDLE_TIME", 30*1000),   // 30 sec, Keeps pgxpool default (30)
		DBMaxConnLifeJitter: getEnvAsInt("DB_MAX_CONN_LIFE_JITTER", 10*1000), // 10 sec, Overrides pgxpool default
		DBMaxConnLifeTime:   getEnvAsInt("DB_MAX_CONN_LIFE_TIME", 1*60*1000), // 60 sec, Keeps pgxpool default (60)
		DBMaxConns:          getEnvAsInt32("DB_MAX_CONNS", int32(10)),        // 10      Overrides pgxpool default (4)
		DBMinConns:          getEnvAsInt32("DB_MIN_CONNS", int32(1)),         // 1       Overrides pgxpool default (0)
		DBName:              getEnv("DB_NAME", ""),
		DBPass:              getEnv("DB_PASS", ""),
		DBPort:              getEnvAsInt("DB_PORT", 5432),
		DBSSLMode:           getEnv("DB_SSL_MODE", SSLModeRequire),
		DBSSLRootCert:       getEnv("DB_SSLROOTCERT", ""),
		DBUser:              getEnv("DB_USER", ""),
		DetailedMetrics:     getEnvAsBool("ENABLE_DETAILED_METRICS", false),
		DevelopmentMode:     DEVELOPMENT_MODE,                       // Don't read ENV. See config_development.go to enable.
		HTTPTimeout:         getEnvAsInt("HTTP_TIMEOUT", 5*60*1000), // 5 min
		KubeConfigPath:      getKubeConfigPath(),
		LargeRequestLimit:   getEnvAsInt("LARGE_REQUEST_LIMIT", 5),
		LargeRequestSize:    getEnvAsInt("LARGE_REQUEST_SIZE", 1024*1024*20), // 20 MB
		// Use 5 min for delete cluster activities and 30 seconds for db reconnect retry
		MaxBackoffMS:           getEnvAsInt("MAX_BACKOFF_MS", 5*60*1000), // 5 min
		PodName:                getEnv("POD_NAME", "local-dev"),
		PodNamespace:           getEnv("POD_NAMESPACE", "open-cluster-management"),
		RediscoverRateMS:       getEnvAsInt("REDISCOVER_RATE_MS", 5*60*1000), // 5 min
		RequestLimit:           getEnvAsInt("REQUEST_LIMIT", 25),             // Set to 25 to prevent memory issues.
		ResyncPeriodMS:         getEnvAsInt("RESYNC_PERIOD_MS", 15*60*1000),  // 15 min - cluster resync period
		ServerAddress:          getEnv("AGGREGATOR_ADDRESS", ":3010"),
		SlowLog:                getEnvAsInt("SLOW_LOG", 1000), // 1 second
		ValidationRequestLimit: getEnvAsInt("VALIDATION_REQUEST_LIMIT", 15),
		Version:                COMPONENT_VERSION,
	}

	// Initialize Kube Client
	conf.KubeClient = getKubeClient()

	return conf
}

// Format and print environment to logger.
func (cfg *Config) PrintConfig() {
	// Make a copy to redact secrets and sensitive information.
	tmp := *cfg
	tmp.DBPass = "[REDACTED]"

	// Convert to JSON for nicer formatting.
	cfgJSON, err := json.MarshalIndent(tmp, "", "\t")
	if err != nil {
		klog.Warning("Encountered a problem formatting configuration. ", err)
		klog.Infof("Configuration %#v\n", tmp)
	}
	klog.Infof("Using configuration:\n%s\n", string(cfgJSON))
}

// Helper function to read an environment or return a default value
func getEnv(key string, defaultVal string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultVal
}

// Helper function to read an environment variable into boolean or return a default value
func getEnvAsBool(name string, defaultVal bool) bool {
	valueStr := getEnv(name, "")
	if value, err := strconv.ParseBool(valueStr); err == nil {
		return value
	}
	return defaultVal
}

// Helper function to read an environment variable into integer or return a default value
func getEnvAsInt(name string, defaultVal int) int {
	valueStr := getEnv(name, "")
	if value, err := strconv.Atoi(valueStr); err == nil {
		return value
	}
	return defaultVal
}

// Helper function to read an environment variable into integer32 or return a default value
func getEnvAsInt32(name string, defaultVal int32) int32 {
	valueStr := getEnv(name, "")
	if value, err := strconv.ParseInt(valueStr, 10, 32); err == nil {
		return int32(value)
	}
	return defaultVal
}

// Validate required configuration.
func (cfg *Config) Validate() error {
	if cfg.DBName == "" {
		return errors.New("required environment DB_NAME is not set")
	}
	if cfg.DBUser == "" {
		return errors.New("required environment DB_USER is not set")
	}
	if cfg.DBPass == "" {
		return errors.New("required environment DB_PASS is not set")
	}

	// Reject unsupported values to prevent silently weakening TLS.
	switch cfg.DBSSLMode {
	case SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull:
	default:
		return fmt.Errorf("invalid DB_SSL_MODE=%q, must be one of %q, %q, or %q",
			cfg.DBSSLMode, SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull)
	}
	return nil
}
