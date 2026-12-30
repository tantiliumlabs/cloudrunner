# Auth Service

A comprehensive authentication and authorization service built with Go, featuring MFA, OAuth, API keys, and role-based access control.

## Features

- 🔐 User Authentication (Register, Login, Logout)
- 🔑 JWT-based Access & Refresh Tokens
- 📱 Multi-Factor Authentication (TOTP)
- 🔗 OAuth2 Integration (Google, GitHub, Keycloak)
- 🎫 API Key Management
- 👥 Role-Based Access Control (RBAC)
- 🔒 Session Management
- 🛡️ mTLS Support
- 📧 Email OTP
- 🔐 Field-level Encryption

## Quick Start

### Prerequisites

- Go 1.24 or higher
- PostgreSQL 14+
- Redis (optional, for production caching)

### Installation

```bash
# Clone the repository
git clone https://github.com/tantiliumlabs/cloudrunner.git
cd cloudrunner/services/auth-service

# Install dependencies
make install

# Copy environment file
cp .env.example .env

# Update .env with your configuration
```

### Running the Service

```bash
# Generate Swagger docs and run
make dev

# Or run without swagger generation
make run

# Or build and run
make build
./bin/auth-service
```

The service will start on `http://localhost:8080` by default.

## API Documentation

### Swagger UI

Once the service is running, access the interactive API documentation at:

```
http://localhost:8082/swagger/index.html
```

### Generating Swagger Docs

```bash
make swagger
```

This will generate/update the Swagger documentation in the `docs/` directory.

### Available Endpoints

#### Authentication
- `POST /api/v1/auth/register` - Register new user
- `POST /api/v1/auth/login` - User login
- `POST /api/v1/auth/logout` - User logout (requires auth)
- `POST /api/v1/auth/refresh` - Refresh access token

#### Multi-Factor Authentication
- `POST /api/v1/auth/mfa/enable` - Enable MFA (requires auth)
- `POST /api/v1/auth/mfa/verify` - Verify MFA code (requires auth)
- `POST /api/v1/auth/mfa/disable` - Disable MFA (requires auth)

#### API Keys
- `POST /api/v1/apikeys` - Create API key (requires auth)
- `GET /api/v1/apikeys` - List API keys (requires auth)
- `DELETE /api/v1/apikeys/{id}` - Revoke API key (requires auth)

#### Users (Admin Only)
- `GET /api/v1/users` - List all users
- `GET /api/v1/users/{id}` - Get user details
- `PUT /api/v1/users/{id}` - Update user
- `DELETE /api/v1/users/{id}` - Delete user

#### Roles (Admin Only)
- `POST /api/v1/roles` - Create role
- `GET /api/v1/roles` - List roles
- `PUT /api/v1/roles/{id}` - Update role
- `DELETE /api/v1/roles/{id}` - Delete role

#### OAuth
- `GET /oauth/{provider}` - Initiate OAuth flow
- `GET /oauth/{provider}/callback` - OAuth callback

## Authentication Methods

### Bearer Token (JWT)

```bash
curl -H "Authorization: Bearer <access_token>" \
  http://localhost:8080/api/v1/auth/logout
```

### API Key

```bash
curl -H "X-API-Key: <api_key>" \
  http://localhost:8082/api/v1/users
```

## Development

### Project Structure

```
.
├── cmd/
│   └── server/          # Application entry point
├── internal/
│   ├── adapters/        # External adapters (HTTP, DB, Cache, etc.)
│   ├── application/     # Business logic services
│   ├── domain/          # Domain entities
│   └── ports/           # Interfaces
├── migrations/          # Database migrations
├── docs/                # Swagger documentation
└── pkg/                 # Shared utilities
```

### Available Make Commands

```bash
make help              # Show all available commands
make swagger           # Generate Swagger documentation
make run               # Run the application
make build             # Build the application
make test              # Run tests
make test-coverage     # Run tests with coverage
make clean             # Clean build artifacts
make dev               # Generate swagger and run
make install           # Install dependencies
```

### Running Tests

```bash
# Run all tests
make test

# Run with coverage
make test-coverage
```

## Configuration

Configuration is done via environment variables. Create a `.env` file:

```env
# Server
PORT=8080

# Database
DATABASE_URL=postgres://user:password@localhost:5432/authdb?sslmode=disable

# JWT
JWT_ACCESS_SECRET=your-access-secret-key
JWT_REFRESH_SECRET=your-refresh-secret-key

# Encryption
MASTER_KEY=your-32-byte-master-key-here!!!

# TLS (optional)
TLS_CERT_FILE=/path/to/cert.pem
TLS_KEY_FILE=/path/to/key.pem
ENABLE_MTLS=false
```

### Email

Email verification and password reset codes go out over SMTP. They are never part of an API response.

| Variable | Purpose |
|---|---|
| `SMTP_HOST` | Mail server. Required, with `SMTP_FROM`. |
| `SMTP_FROM` | Sender address. |
| `SMTP_PORT` | Default `587` (STARTTLS when the server offers it). `465` uses TLS from the start. |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | Sign-in, if the server needs it. |

Without `SMTP_HOST` and `SMTP_FROM`, the service starts and logs a warning. Users who register with a password can't verify their address, so they can't sign in, and nobody can reset a password. OAuth sign-in and the first administrator are not affected.

## Database Migrations

Migrations are located in the `migrations/` directory and numbered sequentially:

1. `001_create_users.sql` - Users table
2. `002_create_roles_and_permissions.sql` - Roles and permissions
3. `003_create_sessions.sql` - Sessions
4. `004_create_api_keys.sql` - API keys
5. `005_create_oauth_connections.sql` - OAuth connections
6. `006_create_otps.sql` - OTP codes
7. `007_create_encryption_keys.sql` - Encryption keys
8. `008_create_cloudspaces.sql` - Cloudspaces table
9. `009_create_apps.sql` - Apps table
10. `010_create_app_users.sql` - App/user join table
11. `011_seed_super_admin.sql` - Super Admin role and default admin user
12. `012_seed_default_space.sql` - The shared default cloudspace

### Production Migrations

For production databases that are only reachable inside the cluster/VPC, run migrations from inside that private network.

- Build/push the standard `auth-service` image; it now contains both `/app/auth-service` and `/app/auth-migrate`.
- Run the migration binary as a one-off job/container with the same `DATABASE_URL` secret used by the app.
- Keep schema changes in new numbered migration files; do not edit old migrations after they may have run in production.

Example Kubernetes job:

```bash
kubectl apply -f deploy/migration-job.yaml
kubectl logs job/auth-service-migrate
```

The job runs:

```bash
/app/auth-migrate -command=up -dir=/app/migrations
```

## License

Apache 2.0

## Support

For support, open an issue at https://github.com/tantiliumlabs/cloudrunner/issues.
