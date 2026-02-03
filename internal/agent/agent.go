package agent

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ajownme/queryvia-agent/internal/config"
	"github.com/ajownme/queryvia-agent/internal/logger"
)

// Agent represents the QueryVia agent
type Agent struct {
	config     *config.Config
	log        *logger.Logger
	conn       *websocket.Conn
	connMu     sync.Mutex
	connectors map[string]DatabaseConnector
	validator  *QueryValidator
	rateLimiter *RateLimiter

	// State
	running    bool
	stopChan   chan struct{}
	startTime  time.Time
	queryCount int64

	// Health metrics
	metrics    Metrics
	metricsMu  sync.RWMutex
}

// Metrics holds agent metrics
type Metrics struct {
	QueriesExecuted int64     `json:"queries_executed"`
	QueriesBlocked  int64     `json:"queries_blocked"`
	QueriesErrored  int64     `json:"queries_errored"`
	LastQueryAt     time.Time `json:"last_query_at"`
	CloudConnected  bool      `json:"cloud_connected"`
	DBConnected     bool      `json:"db_connected"`
}

// Message types
type Message struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

type AuthRequest struct {
	Challenge string `json:"challenge"`
}

type AuthResponse struct {
	AgentToken        string   `json:"agent_token"`
	ChallengeResponse string   `json:"challenge_response"`
	AgentVersion      string   `json:"agent_version"`
	AgentID           string   `json:"agent_id"`
	Capabilities      []string `json:"capabilities"`
}

type QueryRequest struct {
	QueryID   string `json:"query_id"`
	SQL       string `json:"sql"`
	Database  string `json:"database"`
	TimeoutMs int    `json:"timeout_ms"`
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
}

type QueryResponse struct {
	QueryID       string        `json:"query_id"`
	Success       bool          `json:"success"`
	Columns       []Column      `json:"columns,omitempty"`
	Rows          [][]any       `json:"rows,omitempty"`
	RowCount      int           `json:"row_count"`
	ExecutionTime int64         `json:"execution_time_ms"`
	Truncated     bool          `json:"truncated"`
	ErrorCode     string        `json:"error_code,omitempty"`
	ErrorMessage  string        `json:"error_message,omitempty"`
}

type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

type SchemaRequest struct {
	Database          string `json:"database"`
	IncludeSampleData bool   `json:"include_sample_data"`
}

type SchemaResponse struct {
	Database string  `json:"database"`
	Tables   []Table `json:"tables"`
}

type Table struct {
	Name             string   `json:"name"`
	Columns          []Column `json:"columns"`
	RowCountEstimate int64    `json:"row_count_estimate"`
}

// New creates a new agent
func New(cfg *config.Config, log *logger.Logger) (*Agent, error) {
	// Validate config
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	// Setup audit logging
	if cfg.Logging.Audit.Enabled {
		if err := log.SetAuditLog(cfg.Logging.Audit.Path, cfg.Logging.Audit.Format); err != nil {
			return nil, fmt.Errorf("failed to setup audit log: %w", err)
		}
	}

	// Create database connectors
	connectors := make(map[string]DatabaseConnector)
	for name, dbCfg := range cfg.Databases {
		connector, err := CreateConnector(dbCfg)
		if err != nil {
			return nil, fmt.Errorf("failed to create connector for '%s': %w", name, err)
		}
		connectors[name] = connector
		log.Info("Connected to database '%s' (%s://%s:%d/%s)",
			name, dbCfg.Type, dbCfg.Host, dbCfg.Port, dbCfg.Database)
	}

	// Create validator
	validator := NewQueryValidator(cfg.Security.Validation)

	// Create rate limiter
	rateLimiter := NewRateLimiter(
		cfg.Security.RateLimit.PerMinute,
		cfg.Security.RateLimit.PerHour,
	)

	return &Agent{
		config:      cfg,
		log:         log,
		connectors:  connectors,
		validator:   validator,
		rateLimiter: rateLimiter,
		stopChan:    make(chan struct{}),
	}, nil
}

// Start starts the agent
func (a *Agent) Start() error {
	a.running = true
	a.startTime = time.Now()

	// Start health server if enabled
	if a.config.Health.Enabled {
		go a.startHealthServer()
	}

	// Connect and run
	return a.connectAndRun()
}

// Stop stops the agent
func (a *Agent) Stop() {
	a.running = false
	close(a.stopChan)

	a.connMu.Lock()
	if a.conn != nil {
		a.conn.Close()
	}
	a.connMu.Unlock()

	// Close database connections
	for name, conn := range a.connectors {
		a.log.Info("Closing database connection '%s'", name)
		conn.Close()
	}

	a.log.Close()
}

// connectAndRun connects to the cloud and processes messages
func (a *Agent) connectAndRun() error {
	delay := a.config.Cloud.Reconnect.InitialDelay
	attempts := 0

	for a.running {
		err := a.connect()
		if err != nil {
			a.log.Error("Connection failed: %v", err)
			a.setCloudConnected(false)

			// Check max attempts
			if a.config.Cloud.Reconnect.MaxAttempts > 0 {
				attempts++
				if attempts >= a.config.Cloud.Reconnect.MaxAttempts {
					return fmt.Errorf("max reconnection attempts reached")
				}
			}

			// Wait before reconnecting
			select {
			case <-time.After(delay):
				// Exponential backoff
				delay = delay * 2
				if delay > a.config.Cloud.Reconnect.MaxDelay {
					delay = a.config.Cloud.Reconnect.MaxDelay
				}
			case <-a.stopChan:
				return nil
			}
			continue
		}

		// Reset backoff on successful connection
		delay = a.config.Cloud.Reconnect.InitialDelay
		attempts = 0
		a.setCloudConnected(true)

		// Process messages until disconnected
		if err := a.processMessages(); err != nil {
			a.log.Error("Message processing error: %v", err)
		}

		a.setCloudConnected(false)
	}

	return nil
}

// connect establishes WebSocket connection and authenticates
func (a *Agent) connect() error {
	a.log.Info("Connecting to %s", a.config.Cloud.Endpoint)

	// Create TLS config
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
	}

	dialer := websocket.Dialer{
		TLSClientConfig:  tlsConfig,
		HandshakeTimeout: 30 * time.Second,
	}

	// Connect
	headers := http.Header{}
	conn, _, err := dialer.Dial(a.config.Cloud.Endpoint, headers)
	if err != nil {
		return fmt.Errorf("websocket dial failed: %w", err)
	}

	a.connMu.Lock()
	a.conn = conn
	a.connMu.Unlock()

	a.log.Info("WebSocket connected, authenticating...")

	// Wait for auth challenge
	if err := a.authenticate(); err != nil {
		conn.Close()
		return fmt.Errorf("authentication failed: %w", err)
	}

	a.log.Info("Authentication successful")
	return nil
}

// authenticate handles the challenge-response authentication
func (a *Agent) authenticate() error {
	// Read auth request
	var msg Message
	if err := a.conn.ReadJSON(&msg); err != nil {
		return fmt.Errorf("failed to read auth request: %w", err)
	}

	if msg.Type != "auth_request" {
		return fmt.Errorf("expected auth_request, got %s", msg.Type)
	}

	var authReq AuthRequest
	if err := json.Unmarshal(msg.Payload, &authReq); err != nil {
		return fmt.Errorf("failed to parse auth request: %w", err)
	}

	// Compute challenge response
	challengeResponse := computeChallengeResponse(authReq.Challenge, a.config.Agent.Token)

	// Determine capabilities
	capabilities := []string{}
	for _, db := range a.config.Databases {
		if db.Type == "postgresql" && !contains(capabilities, "postgresql") {
			capabilities = append(capabilities, "postgresql")
		}
		if db.Type == "mysql" && !contains(capabilities, "mysql") {
			capabilities = append(capabilities, "mysql")
		}
	}

	// Send auth response
	response := Message{
		ID:        msg.ID,
		Type:      "auth_response",
		Timestamp: time.Now().UTC(),
	}

	authResp := AuthResponse{
		AgentToken:        a.config.Agent.Token,
		ChallengeResponse: challengeResponse,
		AgentVersion:      "1.0.0",
		AgentID:           a.config.Agent.Name,
		Capabilities:      capabilities,
	}

	payload, _ := json.Marshal(authResp)
	response.Payload = payload

	return a.conn.WriteJSON(response)
}

// processMessages handles incoming messages
func (a *Agent) processMessages() error {
	for {
		select {
		case <-a.stopChan:
			return nil
		default:
		}

		var msg Message
		if err := a.conn.ReadJSON(&msg); err != nil {
			return fmt.Errorf("failed to read message: %w", err)
		}

		switch msg.Type {
		case "ping":
			a.handlePing(msg)
		case "query_request":
			a.handleQueryRequest(msg)
		case "schema_request":
			a.handleSchemaRequest(msg)
		case "disconnect":
			a.log.Info("Received disconnect from cloud")
			return nil
		default:
			a.log.Warn("Unknown message type: %s", msg.Type)
		}
	}
}

// handlePing responds to ping messages
func (a *Agent) handlePing(msg Message) {
	response := Message{
		ID:        msg.ID,
		Type:      "pong",
		Timestamp: time.Now().UTC(),
	}

	pong := map[string]any{
		"uptime_seconds":    int64(time.Since(a.startTime).Seconds()),
		"queries_executed":  a.metrics.QueriesExecuted,
		"memory_mb":         25, // TODO: actual memory usage
	}

	payload, _ := json.Marshal(pong)
	response.Payload = payload

	a.connMu.Lock()
	a.conn.WriteJSON(response)
	a.connMu.Unlock()
}

// handleQueryRequest handles query execution requests
func (a *Agent) handleQueryRequest(msg Message) {
	var req QueryRequest
	if err := json.Unmarshal(msg.Payload, &req); err != nil {
		a.sendQueryError(msg.ID, req.QueryID, "INTERNAL_ERROR", "Failed to parse request")
		return
	}

	a.log.Info("Received query %s from %s", req.QueryID, req.UserEmail)
	a.log.Debug("SQL: %s", req.SQL)

	// Rate limiting
	if !a.rateLimiter.Allow() {
		a.log.Warn("Rate limit exceeded for query %s", req.QueryID)
		a.sendQueryError(msg.ID, req.QueryID, "RATE_LIMITED", "Rate limit exceeded")
		a.logAudit(req, "blocked", 0, 0, "Rate limit exceeded")
		a.incrementBlocked()
		return
	}

	// Validate query
	if err := a.validator.Validate(req.SQL); err != nil {
		a.log.Warn("Query validation failed: %v", err)
		a.sendQueryError(msg.ID, req.QueryID, "QUERY_VALIDATION_FAILED", err.Error())
		a.logAudit(req, "blocked", 0, 0, err.Error())
		a.incrementBlocked()
		return
	}

	a.log.Info("Query validation passed")

	// Get connector
	dbName := req.Database
	if dbName == "" {
		dbName = "default"
	}

	connector, ok := a.connectors[dbName]
	if !ok {
		a.sendQueryError(msg.ID, req.QueryID, "DATABASE_NOT_FOUND", fmt.Sprintf("Database '%s' not configured", dbName))
		return
	}

	// Execute query
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	start := time.Now()
	result, err := connector.Execute(ctx, req.SQL)
	execTime := time.Since(start).Milliseconds()

	if err != nil {
		a.log.Error("Query execution failed: %v", err)
		a.sendQueryError(msg.ID, req.QueryID, "QUERY_EXECUTION_ERROR", sanitizeError(err))
		a.logAudit(req, "error", 0, execTime, err.Error())
		a.incrementErrored()
		return
	}

	a.log.Info("Query completed: %d rows, %dms", result.RowCount, execTime)

	// Send response
	response := Message{
		ID:        msg.ID,
		Type:      "query_response",
		Timestamp: time.Now().UTC(),
	}

	queryResp := QueryResponse{
		QueryID:       req.QueryID,
		Success:       true,
		Columns:       result.Columns,
		Rows:          result.Rows,
		RowCount:      result.RowCount,
		ExecutionTime: execTime,
		Truncated:     result.Truncated,
	}

	payload, _ := json.Marshal(queryResp)
	response.Payload = payload

	a.connMu.Lock()
	a.conn.WriteJSON(response)
	a.connMu.Unlock()

	a.logAudit(req, "success", result.RowCount, execTime, "")
	a.incrementExecuted()
}

// handleSchemaRequest handles schema discovery requests
func (a *Agent) handleSchemaRequest(msg Message) {
	var req SchemaRequest
	if err := json.Unmarshal(msg.Payload, &req); err != nil {
		a.log.Error("Failed to parse schema request: %v", err)
		return
	}

	dbName := req.Database
	if dbName == "" {
		dbName = "default"
	}

	connector, ok := a.connectors[dbName]
	if !ok {
		a.log.Error("Database '%s' not configured", dbName)
		return
	}

	schema, err := connector.GetSchema(context.Background())
	if err != nil {
		a.log.Error("Failed to get schema: %v", err)
		return
	}

	response := Message{
		ID:        msg.ID,
		Type:      "schema_response",
		Timestamp: time.Now().UTC(),
	}

	schemaResp := SchemaResponse{
		Database: dbName,
		Tables:   schema.Tables,
	}

	payload, _ := json.Marshal(schemaResp)
	response.Payload = payload

	a.connMu.Lock()
	a.conn.WriteJSON(response)
	a.connMu.Unlock()
}

// sendQueryError sends a query error response
func (a *Agent) sendQueryError(msgID, queryID, code, message string) {
	response := Message{
		ID:        msgID,
		Type:      "query_response",
		Timestamp: time.Now().UTC(),
	}

	queryResp := QueryResponse{
		QueryID:      queryID,
		Success:      false,
		ErrorCode:    code,
		ErrorMessage: message,
	}

	payload, _ := json.Marshal(queryResp)
	response.Payload = payload

	a.connMu.Lock()
	a.conn.WriteJSON(response)
	a.connMu.Unlock()
}

// logAudit writes an audit log entry
func (a *Agent) logAudit(req QueryRequest, status string, rows int, execMs int64, errMsg string) {
	a.log.Audit(logger.AuditEntry{
		QueryID:        req.QueryID,
		UserEmail:      req.UserEmail,
		SQL:            req.SQL,
		TablesAccessed: extractTables(req.SQL),
		RowsReturned:   rows,
		ExecutionMs:    execMs,
		Status:         status,
		ErrorMessage:   errMsg,
	})
}

// Metrics helpers
func (a *Agent) incrementExecuted() {
	a.metricsMu.Lock()
	a.metrics.QueriesExecuted++
	a.metrics.LastQueryAt = time.Now()
	a.metricsMu.Unlock()
}

func (a *Agent) incrementBlocked() {
	a.metricsMu.Lock()
	a.metrics.QueriesBlocked++
	a.metricsMu.Unlock()
}

func (a *Agent) incrementErrored() {
	a.metricsMu.Lock()
	a.metrics.QueriesErrored++
	a.metricsMu.Unlock()
}

func (a *Agent) setCloudConnected(connected bool) {
	a.metricsMu.Lock()
	a.metrics.CloudConnected = connected
	a.metricsMu.Unlock()
}

// Health server
func (a *Agent) startHealthServer() {
	http.HandleFunc(a.config.Health.Path, func(w http.ResponseWriter, r *http.Request) {
		a.metricsMu.RLock()
		metrics := a.metrics
		a.metricsMu.RUnlock()

		health := map[string]any{
			"status":            "healthy",
			"version":           "1.0.0",
			"uptime_seconds":    int64(time.Since(a.startTime).Seconds()),
			"cloud_connected":   metrics.CloudConnected,
			"queries_executed":  metrics.QueriesExecuted,
			"queries_blocked":   metrics.QueriesBlocked,
			"last_query_at":     metrics.LastQueryAt,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(health)
	})

	addr := fmt.Sprintf(":%d", a.config.Health.Port)
	a.log.Info("Starting health server on %s", addr)
	http.ListenAndServe(addr, nil)
}

// Helper functions
func computeChallengeResponse(challenge, token string) string {
	h := hmac.New(sha256.New, []byte(token))
	h.Write([]byte(challenge))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

func sanitizeError(err error) string {
	msg := err.Error()
	// Remove potentially sensitive information
	// This is a basic implementation - expand as needed
	return msg
}
