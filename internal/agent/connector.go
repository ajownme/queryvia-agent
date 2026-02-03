package agent

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"github.com/ajownme/queryvia-agent/internal/config"
)

// DatabaseConnector defines the interface for database connectors
type DatabaseConnector interface {
	// Execute runs a query and returns results
	Execute(ctx context.Context, sql string) (*QueryResult, error)

	// GetSchema returns database schema
	GetSchema(ctx context.Context) (*Schema, error)

	// Ping checks connection health
	Ping() error

	// Close closes the connection
	Close() error
}

// QueryResult represents the result of a query
type QueryResult struct {
	Columns   []Column
	Rows      [][]any
	RowCount  int
	Truncated bool
}

// Schema represents database schema
type Schema struct {
	Tables []Table
}

// CreateConnector creates a database connector based on config
func CreateConnector(cfg config.DatabaseConfig) (DatabaseConnector, error) {
	switch cfg.Type {
	case "postgresql":
		return NewPostgresConnector(cfg)
	case "mysql":
		return NewMySQLConnector(cfg)
	default:
		return nil, fmt.Errorf("unsupported database type: %s", cfg.Type)
	}
}

// PostgresConnector implements DatabaseConnector for PostgreSQL
type PostgresConnector struct {
	db     *sql.DB
	config config.DatabaseConfig
}

// NewPostgresConnector creates a new PostgreSQL connector
func NewPostgresConnector(cfg config.DatabaseConfig) (*PostgresConnector, error) {
	sslMode := cfg.SSL.Mode
	if sslMode == "" {
		sslMode = "disable"
	}

	dsn := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		cfg.Host, cfg.Port, cfg.Username, cfg.Password, cfg.Database, sslMode,
	)

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open connection: %w", err)
	}

	// Configure pool
	if cfg.Pool.MaxOpen > 0 {
		db.SetMaxOpenConns(cfg.Pool.MaxOpen)
	}
	if cfg.Pool.MaxIdle > 0 {
		db.SetMaxIdleConns(cfg.Pool.MaxIdle)
	}
	if cfg.Pool.MaxLifetime > 0 {
		db.SetConnMaxLifetime(cfg.Pool.MaxLifetime)
	}

	// Test connection
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	return &PostgresConnector{
		db:     db,
		config: cfg,
	}, nil
}

// Execute runs a query on PostgreSQL
func (c *PostgresConnector) Execute(ctx context.Context, sqlQuery string) (*QueryResult, error) {
	rows, err := c.db.QueryContext(ctx, sqlQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return processRows(rows)
}

// GetSchema returns PostgreSQL schema
func (c *PostgresConnector) GetSchema(ctx context.Context) (*Schema, error) {
	query := `
		SELECT
			t.table_name,
			c.column_name,
			c.data_type,
			CASE WHEN c.is_nullable = 'YES' THEN true ELSE false END as nullable
		FROM information_schema.tables t
		JOIN information_schema.columns c
			ON t.table_name = c.table_name
			AND t.table_schema = c.table_schema
		WHERE t.table_schema = 'public'
			AND t.table_type = 'BASE TABLE'
		ORDER BY t.table_name, c.ordinal_position
	`

	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return processSchemaRows(rows)
}

// Ping checks PostgreSQL connection
func (c *PostgresConnector) Ping() error {
	return c.db.Ping()
}

// Close closes PostgreSQL connection
func (c *PostgresConnector) Close() error {
	return c.db.Close()
}

// MySQLConnector implements DatabaseConnector for MySQL
type MySQLConnector struct {
	db     *sql.DB
	config config.DatabaseConfig
}

// NewMySQLConnector creates a new MySQL connector
func NewMySQLConnector(cfg config.DatabaseConfig) (*MySQLConnector, error) {
	dsn := fmt.Sprintf(
		"%s:%s@tcp(%s:%d)/%s?parseTime=true",
		cfg.Username, cfg.Password, cfg.Host, cfg.Port, cfg.Database,
	)

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open connection: %w", err)
	}

	// Configure pool
	if cfg.Pool.MaxOpen > 0 {
		db.SetMaxOpenConns(cfg.Pool.MaxOpen)
	}
	if cfg.Pool.MaxIdle > 0 {
		db.SetMaxIdleConns(cfg.Pool.MaxIdle)
	}
	if cfg.Pool.MaxLifetime > 0 {
		db.SetConnMaxLifetime(cfg.Pool.MaxLifetime)
	}

	// Test connection
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	return &MySQLConnector{
		db:     db,
		config: cfg,
	}, nil
}

// Execute runs a query on MySQL
func (c *MySQLConnector) Execute(ctx context.Context, sqlQuery string) (*QueryResult, error) {
	rows, err := c.db.QueryContext(ctx, sqlQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return processRows(rows)
}

// GetSchema returns MySQL schema
func (c *MySQLConnector) GetSchema(ctx context.Context) (*Schema, error) {
	query := fmt.Sprintf(`
		SELECT
			TABLE_NAME,
			COLUMN_NAME,
			DATA_TYPE,
			CASE WHEN IS_NULLABLE = 'YES' THEN true ELSE false END as nullable
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = '%s'
		ORDER BY TABLE_NAME, ORDINAL_POSITION
	`, c.config.Database)

	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return processSchemaRows(rows)
}

// Ping checks MySQL connection
func (c *MySQLConnector) Ping() error {
	return c.db.Ping()
}

// Close closes MySQL connection
func (c *MySQLConnector) Close() error {
	return c.db.Close()
}

// processRows processes query result rows
func processRows(rows *sql.Rows) (*QueryResult, error) {
	// Get column info
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, fmt.Errorf("failed to get column types: %w", err)
	}

	columns := make([]Column, len(colTypes))
	for i, ct := range colTypes {
		nullable, _ := ct.Nullable()
		columns[i] = Column{
			Name:     ct.Name(),
			Type:     ct.DatabaseTypeName(),
			Nullable: nullable,
		}
	}

	// Fetch rows
	var resultRows [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		valuePtrs := make([]any, len(columns))
		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}

		// Convert values to JSON-safe types
		jsonValues := make([]any, len(values))
		for i, v := range values {
			jsonValues[i] = toJSONSafe(v)
		}
		resultRows = append(resultRows, jsonValues)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("row iteration error: %w", err)
	}

	return &QueryResult{
		Columns:   columns,
		Rows:      resultRows,
		RowCount:  len(resultRows),
		Truncated: false,
	}, nil
}

// processSchemaRows processes schema query results
func processSchemaRows(rows *sql.Rows) (*Schema, error) {
	tableMap := make(map[string][]Column)

	for rows.Next() {
		var tableName, columnName, dataType string
		var nullable bool

		if err := rows.Scan(&tableName, &columnName, &dataType, &nullable); err != nil {
			return nil, err
		}

		tableMap[tableName] = append(tableMap[tableName], Column{
			Name:     columnName,
			Type:     dataType,
			Nullable: nullable,
		})
	}

	var tables []Table
	for name, columns := range tableMap {
		tables = append(tables, Table{
			Name:    name,
			Columns: columns,
		})
	}

	return &Schema{Tables: tables}, nil
}

// toJSONSafe converts a value to a JSON-safe type
func toJSONSafe(v any) any {
	if v == nil {
		return nil
	}

	switch val := v.(type) {
	case []byte:
		return string(val)
	case time.Time:
		return val.Format(time.RFC3339)
	default:
		return val
	}
}
