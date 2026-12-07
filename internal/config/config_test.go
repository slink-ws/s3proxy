package config

import (
	"strings"
	"testing"
)

func baseEnv() map[string]string {
	return map[string]string{
		"PROXY_BUCKET":            "media",
		"PROXY_ENDPOINT":          "https://s3.example.com",
		"PROXY_ACCESS_KEY":        "admin",
		"PROXY_SECRET_KEY":        "admin-secret",
		"PROXY_CLIENT_ACCESS_KEY": "gateway-client",
		"PROXY_CLIENT_SECRET_KEY": "gateway-secret",
	}
}

func with(env map[string]string, key, value string) map[string]string {
	out := without(env, key)
	out[key] = value
	return out
}

func without(env map[string]string, key string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if k != key {
			out[k] = v
		}
	}
	return out
}

func TestLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
		check   func(t *testing.T, cfg Config)
	}{
		{
			name: "defaults",
			env:  baseEnv(),
			check: func(t *testing.T, cfg Config) {
				t.Helper()
				if cfg.Listen != ":9000" {
					t.Errorf("Listen = %q", cfg.Listen)
				}
				if cfg.Region != "default" {
					t.Errorf("Region = %q", cfg.Region)
				}
				if cfg.PayloadMode != ModeUnsigned {
					t.Errorf("PayloadMode = %q", cfg.PayloadMode)
				}
				if cfg.MaxObjectBytes != 128<<20 {
					t.Errorf("MaxObjectBytes = %d", cfg.MaxObjectBytes)
				}
				if cfg.LogLevel != "info" {
					t.Errorf("LogLevel = %q", cfg.LogLevel)
				}
				if cfg.Endpoint.String() != "https://s3.example.com" {
					t.Errorf("Endpoint = %q", cfg.Endpoint)
				}
			},
		},
		{
			name: "overrides",
			env: map[string]string{
				"PROXY_LISTEN":            "127.0.0.1:9100",
				"PROXY_BUCKET":            "media",
				"PROXY_ENDPOINT":          "http://localhost:7480/",
				"PROXY_REGION":            "us-east-1",
				"PROXY_ACCESS_KEY":        "admin",
				"PROXY_SECRET_KEY":        "admin-secret",
				"PROXY_CLIENT_ACCESS_KEY": "gw",
				"PROXY_CLIENT_SECRET_KEY": "gw-secret",
				"PROXY_PAYLOAD_MODE":      "hash",
				"PROXY_MAX_OBJECT_MB":     "8",
				"PROXY_LOG_LEVEL":         "debug",
			},
			check: func(t *testing.T, cfg Config) {
				t.Helper()
				if cfg.Listen != "127.0.0.1:9100" || cfg.Region != "us-east-1" || cfg.Bucket != "media" {
					t.Errorf("unexpected config: %+v", cfg)
				}
				if cfg.PayloadMode != ModeHash {
					t.Errorf("PayloadMode = %q", cfg.PayloadMode)
				}
				if cfg.MaxObjectBytes != 8<<20 {
					t.Errorf("MaxObjectBytes = %d", cfg.MaxObjectBytes)
				}
				if cfg.Endpoint.String() != "http://localhost:7480" {
					t.Errorf("Endpoint = %q", cfg.Endpoint)
				}
			},
		},
		{
			name:    "missing bucket",
			env:     without(baseEnv(), "PROXY_BUCKET"),
			wantErr: "PROXY_BUCKET",
		},
		{
			name:    "missing endpoint",
			env:     without(baseEnv(), "PROXY_ENDPOINT"),
			wantErr: "PROXY_ENDPOINT",
		},
		{
			name:    "missing admin secret",
			env:     without(baseEnv(), "PROXY_SECRET_KEY"),
			wantErr: "PROXY_SECRET_KEY",
		},
		{
			name:    "missing client key",
			env:     without(baseEnv(), "PROXY_CLIENT_ACCESS_KEY"),
			wantErr: "PROXY_CLIENT_ACCESS_KEY",
		},
		{
			name:    "missing client secret",
			env:     without(baseEnv(), "PROXY_CLIENT_SECRET_KEY"),
			wantErr: "PROXY_CLIENT_SECRET_KEY",
		},
		{
			name:    "endpoint without scheme",
			env:     with(baseEnv(), "PROXY_ENDPOINT", "s3.example.com"),
			wantErr: "PROXY_ENDPOINT",
		},
		{
			name:    "endpoint with path",
			env:     with(baseEnv(), "PROXY_ENDPOINT", "https://s3.example.com/s3"),
			wantErr: "PROXY_ENDPOINT",
		},
		{
			name:    "unsigned over http",
			env:     with(baseEnv(), "PROXY_ENDPOINT", "http://localhost:7480"),
			wantErr: "requires an https",
		},
		{
			name:    "unknown payload mode",
			env:     with(baseEnv(), "PROXY_PAYLOAD_MODE", "magic"),
			wantErr: "PROXY_PAYLOAD_MODE",
		},
		{
			name:    "zero max object",
			env:     with(baseEnv(), "PROXY_MAX_OBJECT_MB", "0"),
			wantErr: "PROXY_MAX_OBJECT_MB",
		},
		{
			name:    "non numeric max object",
			env:     with(baseEnv(), "PROXY_MAX_OBJECT_MB", "lots"),
			wantErr: "PROXY_MAX_OBJECT_MB",
		},
		{
			name:    "listen without port",
			env:     with(baseEnv(), "PROXY_LISTEN", "localhost"),
			wantErr: "PROXY_LISTEN",
		},
		{
			name:    "unknown log level",
			env:     with(baseEnv(), "PROXY_LOG_LEVEL", "verbose"),
			wantErr: "PROXY_LOG_LEVEL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Load(func(key string) string { return tt.env[key] })
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() error = %v, want containing %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "admin-secret") || strings.Contains(err.Error(), "gateway-secret") {
					t.Fatalf("error leaks a secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load(): %v", err)
			}
			tt.check(t, cfg)
		})
	}
}

func TestSlogLevel(t *testing.T) {
	t.Parallel()

	for _, level := range []string{"debug", "info", "warn", "error"} {
		cfg := Config{LogLevel: level}
		if _, err := cfg.SlogLevel(); err != nil {
			t.Errorf("SlogLevel(%q) = %v", level, err)
		}
	}
}
