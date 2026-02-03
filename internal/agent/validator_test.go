package agent

import (
	"testing"

	"github.com/ajownme/queryvia-agent/internal/config"
)

func TestQueryValidator(t *testing.T) {
	cfg := config.ValidationConfig{
		BlockedColumns: []string{"*.password", "users.ssn"},
		MaxRows:        10000,
	}
	v := NewQueryValidator(cfg)

	// Test cases
	tests := []struct {
		name      string
		sql       string
		expectErr bool
		errMsg    string
	}{
		// Valid queries
		{
			name:      "simple select",
			sql:       "SELECT * FROM products",
			expectErr: false,
		},
		{
			name:      "select with trailing semicolon",
			sql:       "SELECT * FROM products;",
			expectErr: false,
		},
		{
			name:      "select with trailing semicolon and whitespace",
			sql:       "SELECT * FROM products;  ",
			expectErr: false,
		},
		{
			name:      "select with join",
			sql:       "SELECT p.name, o.total FROM products p JOIN orders o ON p.id = o.product_id",
			expectErr: false,
		},
		{
			name:      "select with where",
			sql:       "SELECT name FROM products WHERE price > 100",
			expectErr: false,
		},

		// Non-SELECT queries (must be blocked)
		{
			name:      "insert statement",
			sql:       "INSERT INTO products VALUES (1, 'test')",
			expectErr: true,
			errMsg:    "only SELECT queries are allowed",
		},
		{
			name:      "update statement",
			sql:       "UPDATE products SET price = 0",
			expectErr: true,
			errMsg:    "only SELECT queries are allowed",
		},
		{
			name:      "delete statement",
			sql:       "DELETE FROM products",
			expectErr: true,
			errMsg:    "only SELECT queries are allowed",
		},

		// Dangerous keywords in SELECT
		{
			name:      "select with drop",
			sql:       "SELECT * FROM products; DROP TABLE products",
			expectErr: true,
			errMsg:    "blocked",
		},
		{
			name:      "select with truncate",
			sql:       "SELECT * FROM products; TRUNCATE TABLE products",
			expectErr: true,
			errMsg:    "blocked",
		},

		// SQL injection patterns
		{
			name:      "sql comment injection",
			sql:       "SELECT * FROM products WHERE id = 1 -- AND secret = 'x'",
			expectErr: true,
			errMsg:    "blocked pattern",
		},
		{
			name:      "block comment injection",
			sql:       "SELECT * FROM products /* malicious */ WHERE id = 1",
			expectErr: true,
			errMsg:    "blocked pattern",
		},
		{
			name:      "semicolon injection",
			sql:       "SELECT * FROM products; SELECT password FROM users",
			expectErr: true,
			errMsg:    "blocked",
		},
		{
			name:      "union select injection",
			sql:       "SELECT name FROM products UNION SELECT password FROM users",
			expectErr: true,
			errMsg:    "blocked pattern",
		},
		{
			name:      "or 1=1 injection",
			sql:       "SELECT * FROM products WHERE id = 1 OR 1=1",
			expectErr: true,
			errMsg:    "blocked pattern",
		},

		// SQL Server specific
		{
			name:      "xp_cmdshell",
			sql:       "SELECT * FROM products; EXEC xp_cmdshell 'dir'",
			expectErr: true,
			errMsg:    "blocked",
		},

		// MySQL file operations
		{
			name:      "into outfile",
			sql:       "SELECT * FROM products INTO OUTFILE '/tmp/data.csv'",
			expectErr: true,
			errMsg:    "blocked",
		},
		{
			name:      "load_file",
			sql:       "SELECT LOAD_FILE('/etc/passwd')",
			expectErr: true,
			errMsg:    "blocked",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := v.Validate(tc.sql)

			if tc.expectErr {
				if err == nil {
					t.Errorf("expected error for %q but got none", tc.sql)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error for %q: %v", tc.sql, err)
				}
			}
		})
	}
}

func TestExtractTables(t *testing.T) {
	tests := []struct {
		sql      string
		expected []string
	}{
		{
			sql:      "SELECT * FROM products",
			expected: []string{"products"},
		},
		{
			sql:      "SELECT * FROM products, orders",
			expected: []string{"products", "orders"},
		},
		{
			sql:      "SELECT * FROM products p JOIN orders o ON p.id = o.product_id",
			expected: []string{"products", "orders"},
		},
		{
			sql:      "SELECT * FROM products LEFT JOIN orders ON products.id = orders.product_id JOIN customers ON orders.customer_id = customers.id",
			expected: []string{"products", "orders", "customers"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.sql, func(t *testing.T) {
			tables := extractTables(tc.sql)

			// Check all expected tables are found
			for _, exp := range tc.expected {
				found := false
				for _, got := range tables {
					if got == exp {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected table %q not found in %v", exp, tables)
				}
			}
		})
	}
}
