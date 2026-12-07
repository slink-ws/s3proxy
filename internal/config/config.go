// Package config loads s3proxy settings from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const (
	defaultListen       = ":9000"
	defaultRegion       = "default"
	defaultPayloadMode  = ModeUnsigned
	defaultMaxObjectMB  = 128
	defaultLogLevel     = "info"
	bytesPerMegabyte    = 1 << 20
	payloadModeUnsigned = "unsigned"
	payloadModeHash     = "hash"
)

// PayloadMode selects how the outgoing body is signed.
type PayloadMode string

const (
	// ModeUnsigned signs requests with UNSIGNED-PAYLOAD (TLS only).
	ModeUnsigned PayloadMode = payloadModeUnsigned
	// ModeHash spools the body, signs the sha256 and sends a normal signature.
	ModeHash PayloadMode = payloadModeHash
)

// Config is the runtime configuration.
type Config struct {
	Listen   string
	Bucket   string
	Endpoint *url.URL
	Region   string

	AccessKey string
	SecretKey string

	ClientAccessKey string
	ClientSecretKey string

	PayloadMode    PayloadMode
	MaxObjectBytes int64
	LogLevel       string
}

// Load builds the configuration from getenv (normally os.Getenv).
// Missing or malformed values are fatal and never include secret values.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Listen:          getenv("PROXY_LISTEN"),
		Bucket:          getenv("PROXY_BUCKET"),
		Region:          getenv("PROXY_REGION"),
		AccessKey:       getenv("PROXY_ACCESS_KEY"),
		SecretKey:       getenv("PROXY_SECRET_KEY"),
		ClientAccessKey: getenv("PROXY_CLIENT_ACCESS_KEY"),
		ClientSecretKey: getenv("PROXY_CLIENT_SECRET_KEY"),
		LogLevel:        getenv("PROXY_LOG_LEVEL"),
	}
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	if _, port, err := net.SplitHostPort(cfg.Listen); err != nil {
		return Config{}, fmt.Errorf("PROXY_LISTEN: %w", err)
	} else if port == "" {
		return Config{}, errors.New("PROXY_LISTEN must include a port")
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = defaultLogLevel
	}

	var missing []string
	for _, field := range []struct {
		name  string
		value string
	}{
		{"PROXY_BUCKET", cfg.Bucket},
		{"PROXY_ENDPOINT", getenv("PROXY_ENDPOINT")},
		{"PROXY_ACCESS_KEY", cfg.AccessKey},
		{"PROXY_SECRET_KEY", cfg.SecretKey},
		{"PROXY_CLIENT_ACCESS_KEY", cfg.ClientAccessKey},
		{"PROXY_CLIENT_SECRET_KEY", cfg.ClientSecretKey},
	} {
		if field.value == "" {
			missing = append(missing, field.name)
		}
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required environment: %s", strings.Join(missing, ", "))
	}

	endpoint, err := parseEndpoint(getenv("PROXY_ENDPOINT"))
	if err != nil {
		return Config{}, err
	}
	cfg.Endpoint = endpoint

	mode := strings.ToLower(strings.TrimSpace(getenv("PROXY_PAYLOAD_MODE")))
	switch mode {
	case "", payloadModeUnsigned:
		cfg.PayloadMode = ModeUnsigned
	case payloadModeHash:
		cfg.PayloadMode = ModeHash
	default:
		return Config{}, fmt.Errorf("PROXY_PAYLOAD_MODE must be %q or %q, got %q",
			payloadModeUnsigned, payloadModeHash, mode)
	}
	if cfg.PayloadMode == ModeUnsigned && endpoint.Scheme != "https" {
		return Config{}, errors.New("PROXY_PAYLOAD_MODE=unsigned requires an https PROXY_ENDPOINT")
	}

	maxMB := defaultMaxObjectMB
	if raw := getenv("PROXY_MAX_OBJECT_MB"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("PROXY_MAX_OBJECT_MB: %w", err)
		}
		if parsed <= 0 {
			return Config{}, fmt.Errorf("PROXY_MAX_OBJECT_MB must be positive, got %d", parsed)
		}
		maxMB = parsed
	}
	cfg.MaxObjectBytes = int64(maxMB) * bytesPerMegabyte

	if _, err := cfg.SlogLevel(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// SlogLevel maps PROXY_LOG_LEVEL to a slog level.
func (c Config) SlogLevel() (slog.Level, error) {
	switch strings.ToLower(c.LogLevel) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("PROXY_LOG_LEVEL must be debug, info, warn or error, got %q", c.LogLevel)
	}
}

func parseEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("PROXY_ENDPOINT: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("PROXY_ENDPOINT must start with http:// or https://")
	}
	if u.Host == "" {
		return nil, errors.New("PROXY_ENDPOINT must include a host")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("PROXY_ENDPOINT must not contain a query or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("PROXY_ENDPOINT must not contain a path")
	}
	u.Path = ""
	u.RawPath = ""
	return u, nil
}
