// Copyright Contributors to the Open Cluster Management project

package config

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"k8s.io/klog/v2"
)

// Should use default value when environment variable does not exist.
func Test_getEnv_default(t *testing.T) {
	res := getEnv("ENV_VARIABLE_NOT_DEFINED", "default-value")

	if res != "default-value" {
		t.Errorf("Failed testing getEnv()  Expected: %s  Got: %s", "default-value", res)
	}
}

// Should load string value from environment.
func Test_getEnv(t *testing.T) {
	_ = os.Setenv("TEST_VARIABLE", "test-value")
	res := getEnv("TEST_VARIABLE", "default-value")

	if res != "test-value" {
		t.Errorf("Failed testing getEnv()  Expected: %s  Got: %s", "test-value", res)
	}
}

// Should use default value when environment variable does not exist.
func Test_getEnvAsInt_default(t *testing.T) {
	res := getEnvAsInt("ENV_VARIABLE_NOT_DEFINED", 99)

	if res != 99 {
		t.Errorf("Failed testing getEnvAsIInt() Expected: %d  Got: %d", 99, res)
	}
}

// Should load int value from environment.
func Test_getEnvAsInt(t *testing.T) {
	_ = os.Setenv("TEST_VARIABLE", "99")
	res := getEnvAsInt("TEST_VARIABLE", 0)

	if res != 99 {
		t.Errorf("Failed testing getEnv()  Expected: %d  Got: %d", 99, res)
	}
}

// Should use default value when environment variable does not exist.
func Test_getEnvAsBool_default(t *testing.T) {
	_ = os.Unsetenv("ENV_VARIABLE_NOT_DEFINED")
	res := getEnvAsBool("ENV_VARIABLE_NOT_DEFINED", true)

	if res != true {
		t.Errorf("Failed testing getEnvAsBool() Expected: %t  Got: %t", true, res)
	}
}

// Should load bool value from environment.
func Test_getEnvAsBool(t *testing.T) {
	tests := []struct {
		name       string
		envValue   string
		defaultVal bool
		want       bool
	}{
		{name: "true", envValue: "true", defaultVal: false, want: true},
		{name: "TRUE", envValue: "TRUE", defaultVal: false, want: true},
		{name: "1", envValue: "1", defaultVal: false, want: true},
		{name: "false", envValue: "false", defaultVal: true, want: false},
		{name: "FALSE", envValue: "FALSE", defaultVal: true, want: false},
		{name: "0", envValue: "0", defaultVal: true, want: false},
		{name: "invalid falls back to default true", envValue: "not-a-bool", defaultVal: true, want: true},
		{name: "invalid falls back to default false", envValue: "not-a-bool", defaultVal: false, want: false},
		{name: "empty falls back to default", envValue: "", defaultVal: true, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Setenv("TEST_BOOL_VARIABLE", tt.envValue)
			t.Cleanup(func() { _ = os.Unsetenv("TEST_BOOL_VARIABLE") })

			res := getEnvAsBool("TEST_BOOL_VARIABLE", tt.defaultVal)
			if res != tt.want {
				t.Errorf("Failed testing getEnvAsBool() Expected: %t  Got: %t", tt.want, res)
			}
		})
	}
}

func Test_DBSSLMode(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv("DB_SSL_MODE", "")
		_ = os.Unsetenv("DB_SSL_MODE")
		if got := new().DBSSLMode; got != SSLModeRequire {
			t.Errorf("Expected DBSSLMode to default to %q. Got: %s", SSLModeRequire, got)
		}
	})

	for _, mode := range []string{SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DB_SSL_MODE", mode)
			if got := new().DBSSLMode; got != mode {
				t.Errorf("Expected DBSSLMode to be %q. Got: %s", mode, got)
			}
		})
	}
}

func Test_DBSSLRootCert(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv("DB_SSLROOTCERT", "")
		_ = os.Unsetenv("DB_SSLROOTCERT")
		if got := new().DBSSLRootCert; got != "" {
			t.Errorf("Expected DBSSLRootCert to default to empty. Got: %s", got)
		}
	})

	t.Run("set", func(t *testing.T) {
		t.Setenv("DB_SSLROOTCERT", "/sslcert-ca/ca.crt")
		if got := new().DBSSLRootCert; got != "/sslcert-ca/ca.crt" {
			t.Errorf("Expected DBSSLRootCert to be read from the environment. Got: %s", got)
		}
	})
}

func Test_DBPass(t *testing.T) {
	password := "my password@123+%"
	t.Setenv("DB_PASS", password)
	if got := new().DBPass; got != password {
		t.Error("Expected DBPass to preserve the original password")
	}
}

// Should print environment and redact the database password.
func Test_PrintConfig(t *testing.T) {
	// Redirect the logger output.
	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&buf)
	defer func() {
		klog.SetOutput(os.Stderr)
	}()

	// Call the function.
	c := new()
	c.PrintConfig()

	// Verify environment was logged as expected.
	logMsg := buf.String()
	if !strings.Contains(logMsg, "\"DBPass\": \"[REDACTED]\"") {
		t.Error("Expected password to be redacted when logging configuration")
	}

	// Verify that the config wasn't changed when redacting the password.
	if c.DBPass == "[REDACTED]" {
		t.Error("Expected config.DBPass to not be permanently changed when redacting password.")
	}
}

// Should validate that DB_NAME, DB_USER, and DB_PASS are required environment variables.
func Test_Validate(t *testing.T) {
	_ = os.Setenv("DB_NAME", "test")
	_ = os.Setenv("DB_USER", "test")
	_ = os.Setenv("DB_PASS", "test")
	conf := new()

	result := conf.Validate()
	if result != nil {
		t.Errorf("Expected %v Got: %+v", nil, result)
	}

	_ = os.Setenv("DB_PASS", "")
	conf = new()
	result = conf.Validate()
	if result.Error() != "required environment DB_PASS is not set" {
		t.Errorf("Expected %s Got: %s", "required environment DB_PASS is not set", result)
	}

	_ = os.Setenv("DB_USER", "")
	conf = new()
	result = conf.Validate()
	if result.Error() != "required environment DB_USER is not set" {
		t.Errorf("Expected %s Got: %s", "required environment DB_USER is not set", result)
	}

	_ = os.Setenv("DB_NAME", "")
	conf = new()
	result = conf.Validate()
	if result.Error() != "required environment DB_NAME is not set" {
		t.Errorf("Expected %s Got: %s", "required environment DB_NAME is not set", result)
	}
}

// Verify that only the supported DB_SSL_MODE values are accepted.
func Test_Validate_DBSSLMode(t *testing.T) {
	t.Setenv("DB_NAME", "test")
	t.Setenv("DB_USER", "test")
	t.Setenv("DB_PASS", "test")

	t.Run("unset defaults to require", func(t *testing.T) {
		t.Setenv("DB_SSL_MODE", "")
		_ = os.Unsetenv("DB_SSL_MODE")

		conf := new()
		if conf.DBSSLMode != SSLModeRequire {
			t.Errorf("Expected DBSSLMode to default to %q. Got: %s", SSLModeRequire, conf.DBSSLMode)
		}
		if err := conf.Validate(); err != nil {
			t.Errorf("Expected an unset value to be valid. Got: %v", err)
		}
	})

	for _, valid := range []string{SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull} {
		t.Run("accepts "+valid, func(t *testing.T) {
			t.Setenv("DB_SSL_MODE", valid)

			conf := new()
			if err := conf.Validate(); err != nil {
				t.Fatalf("Expected %q to be valid. Got: %v", valid, err)
			}
			if conf.DBSSLMode != valid {
				t.Errorf("Expected DBSSLMode=%q. Got: %s", valid, conf.DBSSLMode)
			}
		})
	}

	// An empty value is explicitly set, so it is malformed rather than unset.
	// The modes that permit a plaintext connection must never be accepted.
	for _, invalid := range []string{"", " ", "disable", "allow", "prefer", "Verify-Full", "yes"} {
		t.Run("rejects "+invalid, func(t *testing.T) {
			t.Setenv("DB_SSL_MODE", invalid)

			err := new().Validate()
			if err == nil {
				t.Fatalf("Expected %q to be rejected, got no error", invalid)
			}
			want := "invalid DB_SSL_MODE=" + strconv.Quote(invalid)
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Expected error to contain %q. Got: %v", want, err)
			}
		})
	}

	// Other settings keep their lenient behavior.
	t.Run("other booleans are unchanged", func(t *testing.T) {
		t.Setenv("DB_SSL_MODE", SSLModeRequire)
		t.Setenv("ENABLE_DETAILED_METRICS", "not-a-bool")

		conf := new()
		if conf.DetailedMetrics {
			t.Error("Expected ENABLE_DETAILED_METRICS to fall back to its default")
		}
		if err := conf.Validate(); err != nil {
			t.Errorf("Expected unrelated booleans to stay lenient. Got: %v", err)
		}
	})
}
