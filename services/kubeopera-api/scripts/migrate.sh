#!/bin/bash
# Database migration script

set -e

DB_HOST=${DB_HOST:-localhost}
DB_PORT=${DB_PORT:-5432}
DB_USER=${DB_USER:-kubeopera}
DB_NAME=${DB_NAME:-kubeopera}

echo "Running database migrations..."
echo "Host: $DB_HOST:$DB_PORT"
echo "Database: $DB_NAME"

# Run migrations
for migration in internal/adapters/secondary/postgres/migrations/*.sql; do
    echo "Applying $(basename $migration)..."
    PGPASSWORD=$DB_PASSWORD psql -h $DB_HOST -p $DB_PORT -U $DB_USER -d $DB_NAME -f "$migration"
done

echo "✅ Migrations completed successfully"
