## Database migrations

This service uses `goose` SQL migrations located in `./migrations`.

### Run via Docker (recommended)
Migrations run automatically on startup when:

- `RUN_MIGRATIONS=true`
- `MIGRATIONS_DIR=migrations`
- `DATABASE_URL` includes `search_path=security`

### Manual run (no goose binary needed)
```bash
go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations postgres "$DATABASE_URL" up
```