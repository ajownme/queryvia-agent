package main

import (
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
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
	"github.com/gorilla/websocket"
	_ "github.com/lib/pq"
)

const (
	Version           = "1.0.0"
	DefaultServerURL  = "wss://queryvia.com/agent/ws"
	ReconnectDelay    = 5 * time.Second
	PingInterval      = 30 * time.Second
	MaxReconnectDelay = 5 * time.Minute
)

type Config struct {
	AgentKey    string
	DatabaseURL string
	ServerURL   string
	DBType      string // mysql or postgresql
	MaxRows     int
	Verbose     bool
}

type QueryRequest struct {
	ID    string `json:"id"`
	SQL   string `json:"sql"`
	Type  string `json:"type"` // "query" or "ping"
}

type QueryResponse struct {
	ID      string                   `json:"id"`
	Success bool                     `json:"success"`
	Columns []string                 `json:"columns,omitempty"`
	Rows    []map[string]interface{} `json:"rows,omitempty"`
	Error   string                   `json:"error,omitempty"`
	Type    string                   `json:"type"` // "result" or "pong"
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

func main() {
	config := parseFlags()

	if config.Verbose {
		log.Printf("QueryVia Agent v%s starting...", Version)
		log.Printf("Connecting to: %s", config.ServerURL)
	}

	// Validate database connection
	db, err := connectDatabase(config)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	if config.Verbose {
		log.Println("Database connection successful")
	}

	// Handle graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Println("Shutting down...")
		db.Close()
		os.Exit(0)
	}()

	// Connect to QueryVia server with reconnection logic
	runAgent(config, db)
}

func parseFlags() *Config {
	config := &Config{}

	flag.StringVar(&config.AgentKey, "key", os.Getenv("QUERYVIA_AGENT_KEY"), "Agent key from QueryVia dashboard")
	flag.StringVar(&config.DatabaseURL, "db", os.Getenv("QUERYVIA_DATABASE_URL"), "Database connection URL")
	flag.StringVar(&config.ServerURL, "server", getEnvOrDefault("QUERYVIA_SERVER_URL", DefaultServerURL), "QueryVia server WebSocket URL")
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
		// Convert URL format to DSN if needed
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

	// Configure connection pool
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	// Test connection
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

func runAgent(config *Config, db *sql.DB) {
	reconnectDelay := ReconnectDelay

	for {
		err := connectAndServe(config, db)
		if err != nil {
			log.Printf("Connection error: %v", err)
		}

		log.Printf("Reconnecting in %v...", reconnectDelay)
		time.Sleep(reconnectDelay)

		// Exponential backoff
		reconnectDelay = reconnectDelay * 2
		if reconnectDelay > MaxReconnectDelay {
			reconnectDelay = MaxReconnectDelay
		}
	}
}

func connectAndServe(config *Config, db *sql.DB) error {
	// Set up WebSocket connection with TLS
	dialer := websocket.Dialer{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		HandshakeTimeout: 10 * time.Second,
	}

	// Add agent key to headers
	headers := http.Header{}
	headers.Set("X-Agent-Key", config.AgentKey)
	headers.Set("X-Agent-Version", Version)

	conn, _, err := dialer.Dial(config.ServerURL, headers)
	if err != nil {
		return fmt.Errorf("websocket dial failed: %v", err)
	}
	defer conn.Close()

	if config.Verbose {
		log.Println("Connected to QueryVia server")
	}

	// Send schema information on connect
	schema, err := getSchemaInfo(db, config.DBType)
	if err != nil {
		log.Printf("Warning: Failed to get schema info: %v", err)
	} else {
		schemaMsg, _ := json.Marshal(map[string]interface{}{
			"type":   "schema",
			"schema": schema,
		})
		conn.WriteMessage(websocket.TextMessage, schemaMsg)
	}

	// Set up ping ticker
	pingTicker := time.NewTicker(PingInterval)
	defer pingTicker.Stop()

	// Handle incoming messages
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				if config.Verbose {
					log.Printf("Read error: %v", err)
				}
				return
			}

			var req QueryRequest
			if err := json.Unmarshal(message, &req); err != nil {
				log.Printf("Invalid message: %v", err)
				continue
			}

			if req.Type == "ping" {
				response := QueryResponse{
					ID:      req.ID,
					Success: true,
					Type:    "pong",
				}
				respBytes, _ := json.Marshal(response)
				conn.WriteMessage(websocket.TextMessage, respBytes)
				continue
			}

			// Process query
			go func(req QueryRequest) {
				response := processQuery(db, config, req)
				respBytes, _ := json.Marshal(response)
				conn.WriteMessage(websocket.TextMessage, respBytes)
			}(req)
		}
	}()

	// Keep connection alive
	for {
		select {
		case <-done:
			return fmt.Errorf("connection closed")
		case <-pingTicker.C:
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return fmt.Errorf("ping failed: %v", err)
			}
		}
	}
}

func processQuery(db *sql.DB, config *Config, req QueryRequest) QueryResponse {
	response := QueryResponse{
		ID:   req.ID,
		Type: "result",
	}

	// Validate SQL is read-only
	if !isReadOnlySQL(req.SQL) {
		response.Success = false
		response.Error = "Only SELECT queries are allowed"
		return response
	}

	if config.Verbose {
		log.Printf("Executing query: %s", req.SQL)
	}

	// Execute query with timeout
	rows, err := db.Query(req.SQL)
	if err != nil {
		response.Success = false
		response.Error = fmt.Sprintf("Query failed: %v", err)
		return response
	}
	defer rows.Close()

	// Get column names
	columns, err := rows.Columns()
	if err != nil {
		response.Success = false
		response.Error = fmt.Sprintf("Failed to get columns: %v", err)
		return response
	}
	response.Columns = columns

	// Fetch rows
	response.Rows = make([]map[string]interface{}, 0)
	rowCount := 0

	for rows.Next() && rowCount < config.MaxRows {
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))
		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			response.Success = false
			response.Error = fmt.Sprintf("Failed to scan row: %v", err)
			return response
		}

		row := make(map[string]interface{})
		for i, col := range columns {
			val := values[i]
			// Convert byte slices to strings
			if b, ok := val.([]byte); ok {
				row[col] = string(b)
			} else {
				row[col] = val
			}
		}
		response.Rows = append(response.Rows, row)
		rowCount++
	}

	response.Success = true
	return response
}

func isReadOnlySQL(sql string) bool {
	normalized := strings.TrimSpace(sql)

	// Check for dangerous patterns
	for _, pattern := range dangerousPatterns {
		if pattern.MatchString(normalized) {
			return false
		}
	}

	// Must start with SELECT, WITH, SHOW, DESCRIBE, or EXPLAIN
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
