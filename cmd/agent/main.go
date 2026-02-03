package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ajownme/queryvia-agent/internal/agent"
	"github.com/ajownme/queryvia-agent/internal/config"
	"github.com/ajownme/queryvia-agent/internal/logger"
)

var (
	Version   = "1.0.0"
	BuildTime = "unknown"
)

func main() {
	// Command line flags
	configPath := flag.String("config", "", "Path to configuration file")
	validate := flag.Bool("validate", false, "Validate configuration and exit")
	version := flag.Bool("version", false, "Show version information")
	initConfig := flag.Bool("init", false, "Initialize a new configuration file")
	testConn := flag.Bool("test-connection", false, "Test database connection and exit")
	dbName := flag.String("database", "default", "Database name for test-connection")

	flag.Parse()

	// Version flag
	if *version {
		fmt.Printf("QueryVia Agent v%s (built %s)\n", Version, BuildTime)
		os.Exit(0)
	}

	// Initialize config
	if *initConfig {
		if err := config.InitializeConfig(*configPath); err != nil {
			fmt.Fprintf(os.Stderr, "Error initializing config: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("Configuration file created successfully")
		os.Exit(0)
	}

	// Load configuration
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading configuration: %v\n", err)
		os.Exit(1)
	}

	// Initialize logger
	log := logger.New(cfg.Logging.Level)

	// Validate only
	if *validate {
		if err := cfg.Validate(); err != nil {
			log.Error("Configuration validation failed: %v", err)
			os.Exit(1)
		}
		log.Info("Configuration is valid")
		os.Exit(0)
	}

	// Test connection
	if *testConn {
		if err := testConnection(cfg, *dbName, log); err != nil {
			log.Error("Connection test failed: %v", err)
			os.Exit(1)
		}
		log.Info("Connection test successful")
		os.Exit(0)
	}

	// Create and start agent
	log.Info("Starting QueryVia Agent v%s", Version)

	a, err := agent.New(cfg, log)
	if err != nil {
		log.Error("Failed to create agent: %v", err)
		os.Exit(1)
	}

	// Handle graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Info("Received shutdown signal, stopping agent...")
		a.Stop()
	}()

	// Start the agent
	if err := a.Start(); err != nil {
		log.Error("Agent stopped with error: %v", err)
		os.Exit(1)
	}

	log.Info("Agent stopped gracefully")
}

func testConnection(cfg *config.Config, dbName string, log *logger.Logger) error {
	dbCfg, ok := cfg.Databases[dbName]
	if !ok {
		return fmt.Errorf("database '%s' not found in configuration", dbName)
	}

	log.Info("Testing connection to database '%s' (%s://%s:%d/%s)",
		dbName, dbCfg.Type, dbCfg.Host, dbCfg.Port, dbCfg.Database)

	// Create connector and test
	connector, err := agent.CreateConnector(dbCfg)
	if err != nil {
		return fmt.Errorf("failed to create connector: %w", err)
	}
	defer connector.Close()

	if err := connector.Ping(); err != nil {
		return fmt.Errorf("ping failed: %w", err)
	}

	return nil
}
