package agent

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ajownme/queryvia-agent/internal/config"
)

// QueryValidator validates SQL queries before execution
type QueryValidator struct {
	allowedTables   []string
	blockedColumns  []string
	blockedPatterns []string
	maxRows         int
}

// NewQueryValidator creates a new query validator
func NewQueryValidator(cfg config.ValidationConfig) *QueryValidator {
	return &QueryValidator{
		allowedTables:   cfg.AllowedTables,
		blockedColumns:  cfg.BlockedColumns,
		blockedPatterns: cfg.BlockedPatterns,
		maxRows:         cfg.MaxRows,
	}
}

// Validate validates a SQL query
func (v *QueryValidator) Validate(sql string) error {
	// Remove trailing semicolon if present (valid for single statements)
	trimmed := strings.TrimSpace(sql)
	if strings.HasSuffix(trimmed, ";") {
		trimmed = strings.TrimSuffix(trimmed, ";")
		trimmed = strings.TrimSpace(trimmed)
	}
	normalized := strings.ToUpper(trimmed)

	// 1. Must start with SELECT
	if !strings.HasPrefix(normalized, "SELECT") {
		return fmt.Errorf("only SELECT queries are allowed")
	}

	// 2. Block dangerous keywords
	dangerous := []string{
		"DROP", "DELETE", "INSERT", "UPDATE", "TRUNCATE",
		"ALTER", "CREATE", "GRANT", "REVOKE",
		"EXEC", "EXECUTE", "XP_", "SP_",
		"INTO OUTFILE", "INTO DUMPFILE", "LOAD_FILE",
	}

	for _, keyword := range dangerous {
		if strings.Contains(normalized, keyword) {
			return fmt.Errorf("blocked keyword: %s", keyword)
		}
	}

	// 3. Block SQL injection patterns
	injectionPatterns := []string{
		"--",           // SQL comment
		"/*",           // Block comment start
		"*/",           // Block comment end
		";",            // Statement terminator in middle of query (allows statement chaining)
		"UNION SELECT", // UNION injection
		"OR 1=1",       // Always true condition
		"OR '1'='1'",
		"' OR '",
		"\" OR \"",
	}

	for _, pattern := range injectionPatterns {
		if strings.Contains(normalized, pattern) {
			return fmt.Errorf("blocked pattern: %s", pattern)
		}
	}

	// 4. Check custom blocked patterns
	for _, pattern := range v.blockedPatterns {
		if strings.Contains(normalized, strings.ToUpper(pattern)) {
			return fmt.Errorf("blocked pattern: %s", pattern)
		}
	}

	// 5. Check table allowlist (if configured)
	if len(v.allowedTables) > 0 {
		tables := extractTables(sql)
		for _, table := range tables {
			if !v.isTableAllowed(table) {
				return fmt.Errorf("table not allowed: %s", table)
			}
		}
	}

	// 6. Check column blocklist
	if len(v.blockedColumns) > 0 {
		// Check if any blocked column patterns appear in the query
		for _, pattern := range v.blockedColumns {
			if v.matchesColumnPattern(sql, pattern) {
				return fmt.Errorf("blocked column: %s", pattern)
			}
		}
	}

	return nil
}

// isTableAllowed checks if a table is in the allowlist
func (v *QueryValidator) isTableAllowed(table string) bool {
	tableLower := strings.ToLower(table)
	for _, allowed := range v.allowedTables {
		if strings.ToLower(allowed) == tableLower {
			return true
		}
	}
	return false
}

// matchesColumnPattern checks if a column pattern matches anything in the query
func (v *QueryValidator) matchesColumnPattern(sql, pattern string) bool {
	// Pattern format: "table.column" or "*.column"
	parts := strings.Split(pattern, ".")
	if len(parts) != 2 {
		return false
	}

	tablePart := strings.ToLower(parts[0])
	columnPart := strings.ToLower(parts[1])

	sqlLower := strings.ToLower(sql)

	if tablePart == "*" {
		// Match any table with this column
		// Check if the column name appears in the query
		// This is a simple check - could be improved with SQL parsing
		return strings.Contains(sqlLower, columnPart)
	}

	// Match specific table.column
	fullPattern := strings.ToLower(pattern)
	return strings.Contains(sqlLower, fullPattern)
}

// extractTables extracts table names from a SQL query
func extractTables(sql string) []string {
	var tables []string

	// Simple regex-based extraction
	// This handles basic FROM and JOIN clauses
	sqlLower := strings.ToLower(sql)

	// Extract FROM tables
	fromRegex := regexp.MustCompile(`(?i)\bfrom\s+([a-z_][a-z0-9_]*(?:\s*,\s*[a-z_][a-z0-9_]*)*)`)
	fromMatches := fromRegex.FindAllStringSubmatch(sqlLower, -1)
	for _, match := range fromMatches {
		if len(match) > 1 {
			// Split by comma for multiple tables
			parts := strings.Split(match[1], ",")
			for _, part := range parts {
				table := strings.TrimSpace(part)
				// Remove alias if present
				if idx := strings.Index(table, " "); idx > 0 {
					table = table[:idx]
				}
				if table != "" && !containsString(tables, table) {
					tables = append(tables, table)
				}
			}
		}
	}

	// Extract JOIN tables
	joinRegex := regexp.MustCompile(`(?i)\bjoin\s+([a-z_][a-z0-9_]*)`)
	joinMatches := joinRegex.FindAllStringSubmatch(sqlLower, -1)
	for _, match := range joinMatches {
		if len(match) > 1 {
			table := strings.TrimSpace(match[1])
			if table != "" && !containsString(tables, table) {
				tables = append(tables, table)
			}
		}
	}

	return tables
}

func containsString(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}
