package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
)

const (
	Version          = "1.1.0"
	DefaultServerURL = "https://queryvia.com"
	PollInterval     = 2 * time.Second
)

type Config struct {
	AgentKey    string
	DatabaseURL string
	ServerURL   string
	DBType      string // mysql or postgresql
	MaxRows     int
	Verbose     bool
}

type PollResponse struct {
	Queries []QueryRequest `json:"queries"`
}

type QueryRequest struct {
	ID  string `json:"id"`
	SQL string `json:"sql"`
}

type QueryResult struct {
	ID      string                   `json:"id"`
	Success bool                     `json:"success"`
	Columns []string                 `json:"columns,omitempty"`
	Rows    []map[string]interface{} `json:"rows,omitempty"`
	Error   string                   `json:"error,omitempty"`
}

type SchemaInfo struct {
	Tables []TableInfo `json:"tables"`
}

type TableInfo struct {
	Name    string       `json:"name"`
	Columns []ColumnInfo `json:"columns"`
}

type ColumnInfo struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

var dangerousPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^\s*(INSERT|UPDATE|DELETE|DROP|CREATE|ALTER|TRUNCATE|GRANT|REVOKE|EXEC|EXECUTE)\s`),
	regexp.MustCompile(`(?i);\s*(INSERT|UPDATE|DELETE|DROP|CREATE|ALTER|TRUNCATE|GRANT|REVOKE|EXEC|EXECUTE)\s`),
	regexp.MustCompile(`(?i)(INTO\s+OUTFILE|INTO\s+DUMPFILE)`),
	regexp.MustCompile(`(?i)LOAD\s+DATA`),
}

var httpClient = &http.Client{
	Timeout: 30 * time.Second,
}

func main() {
	config := parseFlags()

	log.Printf("QueryVia Agent v%s starting...", Version)

	// Validate database connection
	db, err := connectDatabase(config)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	log.Println("Database connection successful")

	// Get schema info
	schema, err := getSchemaInfo(db, config.DBType)
	if err != nil {
		log.Printf("Warning: Failed to get schema info: %v", err)
	}

	// Register with server
	if err := registerAgent(config, schema); err != nil {
		log.Printf("Warning: Failed to register with server: %v", err)
	} else {
		log.Println("Registered with QueryVia server")
	}

	// Handle graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	stopChan := make(chan struct{})

	go func() {
		<-sigChan
		log.Println("Shutting down...")
		close(stopChan)
	}()

	// Start polling loop
	log.Println("Connected to QueryVia - waiting for queries...")
	runPollingLoop(config, db, stopChan)

	db.Close()
	log.Println("Agent stopped")
}

func parseFlags() *Config {
	config := &Config{}

	flag.StringVar(&config.AgentKey, "key", os.Getenv("QUERYVIA_AGENT_KEY"), "Agent key from QueryVia dashboard")
	flag.StringVar(&config.DatabaseURL, "db", os.Getenv("QUERYVIA_DATABASE_URL"), "Database connection URL")
	flag.StringVar(&config.ServerURL, "server", getEnvOrDefault("QUERYVIA_SERVER_URL", DefaultServerURL), "QueryVia server URL")
	flag.StringVar(&config.DBType, "type", os.Getenv("QUERYVIA_DB_TYPE"), "Database type: mysql or postgresql")
	flag.IntVar(&config.MaxRows, "max-rows", 1000, "Maximum rows to return per query")
	flag.BoolVar(&config.Verbose, "verbose", false, "Enable verbose logging")

	showVersion := flag.Bool("version", false, "Show version and exit")

	flag.Parse()

	if *showVersion {
		fmt.Printf("QueryVia Agent v%s\n", Version)
		os.Exit(0)
	}

	if config.AgentKey == "" {
		log.Fatal("Agent key is required. Use -key flag or QUERYVIA_AGENT_KEY environment variable")
	}

	if config.DatabaseURL == "" {
		log.Fatal("Database URL is required. Use -db flag or QUERYVIA_DATABASE_URL environment variable")
	}

	// Auto-detect database type from URL if not specified
	if config.DBType == "" {
		if strings.HasPrefix(config.DatabaseURL, "postgres") {
			config.DBType = "postgresql"
		} else if strings.HasPrefix(config.DatabaseURL, "mysql") || strings.Contains(config.DatabaseURL, "@tcp(") {
			config.DBType = "mysql"
		} else {
			log.Fatal("Could not detect database type. Use -type flag or QUERYVIA_DB_TYPE environment variable")
		}
	}

	return config
}

func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func connectDatabase(config *Config) (*sql.DB, error) {
	var db *sql.DB
	var err error

	switch config.DBType {
	case "mysql":
		dsn := config.DatabaseURL
		if strings.HasPrefix(dsn, "mysql://") {
			dsn, err = mysqlURLToDSN(dsn)
			if err != nil {
				return nil, fmt.Errorf("invalid MySQL URL: %v", err)
			}
		}
		db, err = sql.Open("mysql", dsn)
	case "postgresql", "postgres":
		db, err = sql.Open("postgres", config.DatabaseURL)
	default:
		return nil, fmt.Errorf("unsupported database type: %s", config.DBType)
	}

	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("database ping failed: %v", err)
	}

	return db, nil
}

func mysqlURLToDSN(mysqlURL string) (string, error) {
	u, err := url.Parse(mysqlURL)
	if err != nil {
		return "", err
	}

	password, _ := u.User.Password()
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "3306"
	}
	database := strings.TrimPrefix(u.Path, "/")

	return fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?parseTime=true", u.User.Username(), password, host, port, database), nil
}

func registerAgent(config *Config, schema *SchemaInfo) error {
	body := map[string]interface{}{}
	if schema != nil {
		body["schema"] = schema
	}

	jsonBody, _ := json.Marshal(body)

	req, err := http.NewRequest("POST", config.ServerURL+"/api/agent/register", bytes.NewBuffer(jsonBody))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Key", config.AgentKey)
	req.Header.Set("X-Agent-Version", Version)

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("registration failed: %s", string(body))
	}

	return nil
}

func runPollingLoop(config *Config, db *sql.DB, stopChan chan struct{}) {
	ticker := time.NewTicker(PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopChan:
			return
		case <-ticker.C:
			queries, err := pollForQueries(config)
			if err != nil {
				if config.Verbose {
					log.Printf("Poll error: %v", err)
				}
				continue
			}

			for _, query := range queries {
				result := executeQuery(db, config, query)
				if err := submitResult(config, result); err != nil {
					log.Printf("Failed to submit result: %v", err)
				} else if config.Verbose {
					log.Printf("Executed query %s", query.ID)
				}
			}
		}
	}
}

func pollForQueries(config *Config) ([]QueryRequest, error) {
	req, err := http.NewRequest("GET", config.ServerURL+"/api/agent/poll", nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("X-Agent-Key", config.AgentKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("poll failed with status %d", resp.StatusCode)
	}

	var pollResp PollResponse
	if err := json.NewDecoder(resp.Body).Decode(&pollResp); err != nil {
		return nil, err
	}

	return pollResp.Queries, nil
}

func executeQuery(db *sql.DB, config *Config, query QueryRequest) QueryResult {
	result := QueryResult{
		ID: query.ID,
	}

	// Validate SQL is read-only
	if !isReadOnlySQL(query.SQL) {
		result.Success = false
		result.Error = "Only SELECT queries are allowed"
		return result
	}

	if config.Verbose {
		log.Printf("Executing: %s", query.SQL)
	}

	rows, err := db.Query(query.SQL)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("Query failed: %v", err)
		return result
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("Failed to get columns: %v", err)
		return result
	}
	result.Columns = columns

	result.Rows = make([]map[string]interface{}, 0)
	rowCount := 0

	for rows.Next() && rowCount < config.MaxRows {
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))
		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("Failed to scan row: %v", err)
			return result
		}

		row := make(map[string]interface{})
		for i, col := range columns {
			val := values[i]
			if b, ok := val.([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = val
			}
		}
		result.Rows = append(result.Rows, row)
		rowCount++
	}

	result.Success = true
	return result
}

func submitResult(config *Config, result QueryResult) error {
	jsonBody, _ := json.Marshal(result)

	req, err := http.NewRequest("POST", config.ServerURL+"/api/agent/result", bytes.NewBuffer(jsonBody))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Key", config.AgentKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("submit failed: %s", string(body))
	}

	return nil
}

func isReadOnlySQL(sql string) bool {
	normalized := strings.TrimSpace(sql)

	for _, pattern := range dangerousPatterns {
		if pattern.MatchString(normalized) {
			return false
		}
	}

	upperSQL := strings.ToUpper(normalized)
	validStarts := []string{"SELECT ", "WITH ", "SHOW ", "DESCRIBE ", "EXPLAIN ", "DESC "}
	for _, start := range validStarts {
		if strings.HasPrefix(upperSQL, start) {
			return true
		}
	}

	return false
}

func getSchemaInfo(db *sql.DB, dbType string) (*SchemaInfo, error) {
	schema := &SchemaInfo{Tables: make([]TableInfo, 0)}

	var tablesQuery string
	switch dbType {
	case "mysql":
		tablesQuery = "SHOW TABLES"
	case "postgresql", "postgres":
		tablesQuery = "SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'"
	default:
		return nil, fmt.Errorf("unsupported database type: %s", dbType)
	}

	rows, err := db.Query(tablesQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var tableName string
		if err := rows.Scan(&tableName); err != nil {
			continue
		}
		tables = append(tables, tableName)
	}

	for _, tableName := range tables {
		tableInfo := TableInfo{Name: tableName, Columns: make([]ColumnInfo, 0)}

		var columnsQuery string
		switch dbType {
		case "mysql":
			columnsQuery = fmt.Sprintf("DESCRIBE `%s`", tableName)
		case "postgresql", "postgres":
			columnsQuery = fmt.Sprintf(`
				SELECT column_name, data_type, is_nullable
				FROM information_schema.columns
				WHERE table_name = '%s' AND table_schema = 'public'
			`, tableName)
		}

		colRows, err := db.Query(columnsQuery)
		if err != nil {
			continue
		}

		switch dbType {
		case "mysql":
			for colRows.Next() {
				var field, colType, null, key, extra string
				var defaultVal *string
				if err := colRows.Scan(&field, &colType, &null, &key, &defaultVal, &extra); err != nil {
					continue
				}
				tableInfo.Columns = append(tableInfo.Columns, ColumnInfo{
					Name:     field,
					Type:     colType,
					Nullable: null == "YES",
				})
			}
		case "postgresql", "postgres":
			for colRows.Next() {
				var name, dataType, nullable string
				if err := colRows.Scan(&name, &dataType, &nullable); err != nil {
					continue
				}
				tableInfo.Columns = append(tableInfo.Columns, ColumnInfo{
					Name:     name,
					Type:     dataType,
					Nullable: nullable == "YES",
				})
			}
		}
		colRows.Close()

		schema.Tables = append(schema.Tables, tableInfo)
	}

	return schema, nil
}
