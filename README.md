# QueryVia Agent

A secure local agent that connects your database to QueryVia without exposing credentials to the cloud.

## How It Works

1. The agent runs on your local machine or server
2. It connects outbound to QueryVia via secure WebSocket (TLS 1.3)
3. QueryVia sends SQL queries to the agent
4. The agent executes queries locally and returns results
5. Your database credentials never leave your network

## Installation

### Download Pre-built Binaries

Download the latest release for your platform:

- [Windows (64-bit)](https://github.com/ajownme/queryvia-agent/releases/latest/download/queryvia-agent-windows.exe)
- [macOS (Intel)](https://github.com/ajownme/queryvia-agent/releases/latest/download/queryvia-agent-darwin)
- [macOS (Apple Silicon)](https://github.com/ajownme/queryvia-agent/releases/latest/download/queryvia-agent-darwin-arm64)
- [Linux (64-bit)](https://github.com/ajownme/queryvia-agent/releases/latest/download/queryvia-agent-linux)

### Build from Source

```bash
go build -o queryvia-agent .
```

## Usage

```bash
# Using command-line flags
./queryvia-agent -key YOUR_AGENT_KEY -db "mysql://user:pass@localhost:3306/dbname"

# Using environment variables
export QUERYVIA_AGENT_KEY=your-agent-key
export QUERYVIA_DATABASE_URL=postgres://user:pass@localhost:5432/dbname
./queryvia-agent
```

## Configuration Options

| Flag | Environment Variable | Description |
|------|---------------------|-------------|
| `-key` | `QUERYVIA_AGENT_KEY` | Agent key from QueryVia dashboard (required) |
| `-db` | `QUERYVIA_DATABASE_URL` | Database connection URL (required) |
| `-type` | `QUERYVIA_DB_TYPE` | Database type: `mysql` or `postgresql` (auto-detected) |
| `-max-rows` | - | Maximum rows to return per query (default: 1000) |
| `-verbose` | - | Enable verbose logging |
| `-version` | - | Show version and exit |

## Database URL Formats

### MySQL
```
mysql://username:password@hostname:3306/database
```

### PostgreSQL
```
postgres://username:password@hostname:5432/database?sslmode=require
```

## Security Features

- **Read-only queries**: Only SELECT, SHOW, DESCRIBE, and EXPLAIN are allowed
- **SQL injection prevention**: Dangerous patterns are blocked
- **TLS 1.3 encryption**: All communication is encrypted
- **Outbound-only connections**: No inbound ports required
- **Credentials stay local**: Database password never sent to QueryVia

## Running as a Service

### Linux (systemd)

Create `/etc/systemd/system/queryvia-agent.service`:

```ini
[Unit]
Description=QueryVia Agent
After=network.target

[Service]
Type=simple
User=queryvia
Environment=QUERYVIA_AGENT_KEY=your-agent-key
Environment=QUERYVIA_DATABASE_URL=mysql://user:pass@localhost:3306/db
ExecStart=/usr/local/bin/queryvia-agent
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

Then enable and start:

```bash
sudo systemctl enable queryvia-agent
sudo systemctl start queryvia-agent
```

### Windows

Use NSSM (Non-Sucking Service Manager) or Task Scheduler.

### macOS

Create a LaunchAgent plist in `~/Library/LaunchAgents/`.

## Troubleshooting

### Connection refused
- Verify your database is running and accessible
- Check firewall rules allow the database port

### Authentication failed
- Double-check your database username and password
- Ensure the user has SELECT permissions

### WebSocket connection failed
- Check your network allows outbound connections to queryvia.com
- Verify the agent key is correct

## License

MIT License - see LICENSE file for details.
