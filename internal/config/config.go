package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config represents the agent configuration
type Config struct {
	Version   string                    `yaml:"version"`
	Agent     AgentConfig               `yaml:"agent"`
	Cloud     CloudConfig               `yaml:"cloud"`
	Databases map[string]DatabaseConfig `yaml:"databases"`
	Security  SecurityConfig            `yaml:"security"`
	Logging   LoggingConfig             `yaml:"logging"`
	Health    HealthConfig              `yaml:"health"`
}

// AgentConfig contains agent identification settings
type AgentConfig struct {
	Token string `yaml:"token"`
	Name  string `yaml:"name"`
}

// CloudConfig contains cloud connection settings
type CloudConfig struct {
	Endpoint  string          `yaml:"endpoint"`
	Reconnect ReconnectConfig `yaml:"reconnect"`
}

// ReconnectConfig contains reconnection settings
type ReconnectConfig struct {
	InitialDelay time.Duration `yaml:"initial_delay"`
	MaxDelay     time.Duration `yaml:"max_delay"`
	MaxAttempts  int           `yaml:"max_attempts"`
}

// DatabaseConfig contains database connection settings
type DatabaseConfig struct {
	Type     string     `yaml:"type"` // postgresql, mysql
	Host     string     `yaml:"host"`
	Port     int        `yaml:"port"`
	Username string     `yaml:"username"`
	Password string     `yaml:"password"`
	Database string     `yaml:"database"`
	Pool     PoolConfig `yaml:"pool"`
	SSL      SSLConfig  `yaml:"ssl"`
}

// PoolConfig contains connection pool settings
type PoolConfig struct {
	MaxOpen     int           `yaml:"max_open"`
	MaxIdle     int           `yaml:"max_idle"`
	MaxLifetime time.Duration `yaml:"max_lifetime"`
}

// SSLConfig contains SSL/TLS settings
type SSLConfig struct {
	Mode       string `yaml:"mode"` // disable, require, verify-ca, verify-full
	CACert     string `yaml:"ca_cert"`
	ClientCert string `yaml:"client_cert"`
	ClientKey  string `yaml:"client_key"`
}

// SecurityConfig contains security settings
type SecurityConfig struct {
	Validation ValidationConfig `yaml:"validation"`
	RateLimit  RateLimitConfig  `yaml:"rate_limit"`
	Anomaly    AnomalyConfig    `yaml:"anomaly"`
}

// ValidationConfig contains query validation settings
type ValidationConfig struct {
	AllowedTables   []string `yaml:"allowed_tables"`
	BlockedColumns  []string `yaml:"blocked_columns"`
	BlockedPatterns []string `yaml:"blocked_patterns"`
	MaxRows         int      `yaml:"max_rows"`
}

// RateLimitConfig contains rate limiting settings
type RateLimitConfig struct {
	PerMinute int    `yaml:"per_minute"`
	PerHour   int    `yaml:"per_hour"`
	Action    string `yaml:"action"` // block, warn
}

// AnomalyConfig contains anomaly detection settings
type AnomalyConfig struct {
	Enabled        bool `yaml:"enabled"`
	AlertThreshold int  `yaml:"alert_threshold"`
	AutoPause      bool `yaml:"auto_pause"`
}

// LoggingConfig contains logging settings
type LoggingConfig struct {
	Level string      `yaml:"level"`
	Audit AuditConfig `yaml:"audit"`
}

// AuditConfig contains audit logging settings
type AuditConfig struct {
	Enabled    bool   `yaml:"enabled"`
	Path       string `yaml:"path"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxAgeDays int    `yaml:"max_age_days"`
	MaxBackups int    `yaml:"max_backups"`
	Format     string `yaml:"format"` // json, text
}

// HealthConfig contains health check settings
type HealthConfig struct {
	Enabled bool   `yaml:"enabled"`
	Port    int    `yaml:"port"`
	Path    string `yaml:"path"`
}

// Load loads configuration from file or defaults
func Load(configPath string) (*Config, error) {
	cfg := DefaultConfig()

	// Determine config path
	if configPath == "" {
		configPath = findConfigFile()
	}

	if configPath != "" {
		data, err := os.ReadFile(configPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read config file: %w", err)
		}

		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("failed to parse config file: %w", err)
		}
	}

	// Override with environment variables
	cfg.applyEnvOverrides()

	// Resolve password references
	if err := cfg.resolvePasswords(); err != nil {
		return nil, fmt.Errorf("failed to resolve passwords: %w", err)
	}

	return cfg, nil
}

// DefaultConfig returns a configuration with default values
func DefaultConfig() *Config {
	return &Config{
		Version: "1",
		Agent: AgentConfig{
			Name: "queryvia-agent",
		},
		Cloud: CloudConfig{
			Endpoint: "wss://agent.queryvia.com/v1/connect",
			Reconnect: ReconnectConfig{
				InitialDelay: 1 * time.Second,
				MaxDelay:     60 * time.Second,
				MaxAttempts:  0, // infinite
			},
		},
		Databases: make(map[string]DatabaseConfig),
		Security: SecurityConfig{
			Validation: ValidationConfig{
				BlockedColumns: []string{
					"*.password",
					"*.password_hash",
					"*.ssn",
					"*.social_security_number",
					"*.card_number",
					"*.cvv",
				},
				MaxRows: 10000,
			},
			RateLimit: RateLimitConfig{
				PerMinute: 60,
				PerHour:   1000,
				Action:    "block",
			},
			Anomaly: AnomalyConfig{
				Enabled:        true,
				AlertThreshold: 50,
				AutoPause:      false,
			},
		},
		Logging: LoggingConfig{
			Level: "info",
			Audit: AuditConfig{
				Enabled:    true,
				Path:       "~/.queryvia/audit.log",
				MaxSizeMB:  100,
				MaxAgeDays: 30,
				MaxBackups: 10,
				Format:     "json",
			},
		},
		Health: HealthConfig{
			Enabled: true,
			Port:    8080,
			Path:    "/health",
		},
	}
}

// Validate validates the configuration
func (c *Config) Validate() error {
	if c.Agent.Token == "" {
		return fmt.Errorf("agent token is required")
	}

	if len(c.Databases) == 0 {
		return fmt.Errorf("at least one database must be configured")
	}

	for name, db := range c.Databases {
		if db.Type != "postgresql" && db.Type != "mysql" {
			return fmt.Errorf("database '%s': unsupported type '%s'", name, db.Type)
		}
		if db.Host == "" {
			return fmt.Errorf("database '%s': host is required", name)
		}
		if db.Port == 0 {
			return fmt.Errorf("database '%s': port is required", name)
		}
		if db.Username == "" {
			return fmt.Errorf("database '%s': username is required", name)
		}
		if db.Database == "" {
			return fmt.Errorf("database '%s': database name is required", name)
		}
	}

	return nil
}

// findConfigFile looks for config file in standard locations
func findConfigFile() string {
	locations := []string{
		"agent.yaml",
		"agent.yml",
		filepath.Join(os.Getenv("HOME"), ".queryvia", "agent.yaml"),
		"/etc/queryvia/agent.yaml",
	}

	for _, loc := range locations {
		if _, err := os.Stat(loc); err == nil {
			return loc
		}
	}

	return ""
}

// applyEnvOverrides applies environment variable overrides
func (c *Config) applyEnvOverrides() {
	if token := os.Getenv("QUERYVIA_AGENT_TOKEN"); token != "" {
		c.Agent.Token = token
	}
	if endpoint := os.Getenv("QUERYVIA_CLOUD_ENDPOINT"); endpoint != "" {
		c.Cloud.Endpoint = endpoint
	}
	if level := os.Getenv("QUERYVIA_LOG_LEVEL"); level != "" {
		c.Logging.Level = level
	}
}

// resolvePasswords resolves password references (env://, keychain://, file://)
func (c *Config) resolvePasswords() error {
	for name, db := range c.Databases {
		resolved, err := resolveSecret(db.Password)
		if err != nil {
			return fmt.Errorf("database '%s': %w", name, err)
		}
		db.Password = resolved
		c.Databases[name] = db
	}
	return nil
}

// resolveSecret resolves a secret reference
func resolveSecret(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}

	// Environment variable: env://VAR_NAME
	if strings.HasPrefix(ref, "env://") {
		envVar := strings.TrimPrefix(ref, "env://")
		value := os.Getenv(envVar)
		if value == "" {
			return "", fmt.Errorf("environment variable '%s' not set", envVar)
		}
		return value, nil
	}

	// File: file:///path/to/secret
	if strings.HasPrefix(ref, "file://") {
		filePath := strings.TrimPrefix(ref, "file://")
		data, err := os.ReadFile(filePath)
		if err != nil {
			return "", fmt.Errorf("failed to read secret file: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}

	// Keychain: keychain://service/account
	if strings.HasPrefix(ref, "keychain://") {
		// For now, return error - keychain support requires platform-specific implementation
		return "", fmt.Errorf("keychain support not yet implemented, use env:// or file://")
	}

	// Plain text (not recommended but supported)
	return ref, nil
}

// InitializeConfig creates a new configuration file
func InitializeConfig(path string) error {
	if path == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		configDir := filepath.Join(homeDir, ".queryvia")
		if err := os.MkdirAll(configDir, 0700); err != nil {
			return err
		}
		path = filepath.Join(configDir, "agent.yaml")
	}

	template := `# QueryVia Agent Configuration
version: "1"

agent:
  # Token from QueryVia dashboard (or set QUERYVIA_AGENT_TOKEN env var)
  token: "qva_live_YOUR_TOKEN_HERE"
  name: "my-agent"

cloud:
  endpoint: "wss://agent.queryvia.com/v1/connect"

databases:
  default:
    type: "postgresql"  # postgresql or mysql
    host: "localhost"
    port: 5432
    username: "readonly_user"
    password: "env://DB_PASSWORD"  # Use env var, or file:///path/to/secret
    database: "myapp"
    pool:
      max_open: 10
      max_idle: 5
      max_lifetime: "5m"
    ssl:
      mode: "disable"  # disable, require, verify-ca, verify-full

security:
  validation:
    # allowed_tables: ["orders", "products", "customers"]  # Uncomment to restrict
    blocked_columns:
      - "*.password"
      - "*.password_hash"
      - "*.ssn"
      - "*.card_number"
    max_rows: 10000
  rate_limit:
    per_minute: 60
    per_hour: 1000
    action: "block"

logging:
  level: "info"
  audit:
    enabled: true
    path: "~/.queryvia/audit.log"
    format: "json"

health:
  enabled: true
  port: 8080
  path: "/health"
`

	return os.WriteFile(path, []byte(template), 0600)
}
