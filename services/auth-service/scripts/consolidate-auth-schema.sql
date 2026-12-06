BEGIN;

CREATE SCHEMA IF NOT EXISTS auth;

DO $$
DECLARE
    table_name text;
    conflicting_tables text[];
    tables_to_move text[] := ARRAY[
        'goose_db_version',
        'users',
        'roles',
        'permissions',
        'user_roles',
        'sessions',
        'api_keys',
        'oauth_connections',
        'otps',
        'encryption_keys',
        'cloudspaces',
        'apps',
        'app_users'
    ];
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM information_schema.schemata
        WHERE schema_name = 'auth_service'
    ) THEN
        RAISE NOTICE 'Schema auth_service does not exist; nothing to consolidate.';
        RETURN;
    END IF;

    SELECT ARRAY_AGG(t)
    INTO conflicting_tables
    FROM UNNEST(tables_to_move) AS t
    WHERE EXISTS (
        SELECT 1 FROM pg_tables WHERE schemaname = 'auth_service' AND tablename = t
    )
      AND EXISTS (
        SELECT 1 FROM pg_tables WHERE schemaname = 'auth' AND tablename = t
    );

    IF conflicting_tables IS NOT NULL THEN
        RAISE EXCEPTION 'Both auth_service and auth contain these tables: %. Resolve data duplication before consolidation.', conflicting_tables;
    END IF;

    FOREACH table_name IN ARRAY tables_to_move
    LOOP
        IF EXISTS (
            SELECT 1 FROM pg_tables WHERE schemaname = 'auth_service' AND tablename = table_name
        ) THEN
            EXECUTE format('ALTER TABLE auth_service.%I SET SCHEMA auth', table_name);
        END IF;
    END LOOP;
END $$;

COMMIT;