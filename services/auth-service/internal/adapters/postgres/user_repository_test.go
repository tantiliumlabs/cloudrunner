package postgres_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

func TestUserRepository_Create(t *testing.T) {
	db := setupTestDB(t)
	defer teardownTestDB(t, db)

	repo := postgres.NewUserRepository(db)

	userEntity := &user.User{
		Email:     "test@example.com",
		Username:  "testuser",
		FirstName: "Test",
		LastName:  "User",
	}
	require.NoError(t, userEntity.SetPassword("password123"))

	createdUser, err := repo.Create(context.Background(), userEntity)
	require.NoError(t, err)
	assert.NotEmpty(t, createdUser.ID)

	// Verify user was created
	found, err := repo.GetByEmail(context.Background(), userEntity.Email)
	require.NoError(t, err)
	assert.Equal(t, createdUser.Email, found.Email)
	assert.Equal(t, createdUser.Username, found.Username)
}

func TestUserRepository_GetByEmail(t *testing.T) {
	db := setupTestDB(t)
	defer teardownTestDB(t, db)

	repo := postgres.NewUserRepository(db)

	// Create test user
	userEntity := &user.User{
		Email:    "test@example.com",
		Username: "testuser",
	}
	require.NoError(t, userEntity.SetPassword("password123"))
	_, err := repo.Create(context.Background(), userEntity)
	require.NoError(t, err)

	// Test retrieval
	found, err := repo.GetByEmail(context.Background(), userEntity.Email)
	require.NoError(t, err)
	assert.Equal(t, userEntity.Email, found.Email)

	// Test not found
	_, err = repo.GetByEmail(context.Background(), "nonexistent@example.com")
	assert.Error(t, err)
}

func TestUserRepository_Update(t *testing.T) {
	db := setupTestDB(t)
	defer teardownTestDB(t, db)

	repo := postgres.NewUserRepository(db)

	userEntity := &user.User{
		Email:    "test@example.com",
		Username: "testuser",
	}
	require.NoError(t, userEntity.SetPassword("password123"))
	_, err := repo.Create(context.Background(), userEntity)
	require.NoError(t, err)

	// Update user
	userEntity.FirstName = "Updated"
	userEntity.LastName = "Name"
	err = repo.Update(context.Background(), userEntity)
	require.NoError(t, err)

	// Verify update
	found, err := repo.GetByID(context.Background(), userEntity.ID)
	require.NoError(t, err)
	assert.Equal(t, "Updated", found.FirstName)
	assert.Equal(t, "Name", found.LastName)
}

func setupTestDB(t *testing.T) *bun.DB {
	dsn := os.Getenv("TEST_DATABASE_URL")
	fromEnv := dsn != ""
	if dsn == "" {
		dsn = "postgres://test:test@localhost:5432/testdb?sslmode=disable"
	}
	// Ensure public schema is used
	if !strings.Contains(dsn, "search_path=") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn = dsn + sep + "search_path=public"
	}

	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	db := bun.NewDB(sqldb, pgdialect.New())

	// Register many-to-many models (required because User has m2m Roles).
	db.RegisterModel((*user.UserRole)(nil))
	db.RegisterModel((*app.AppUser)(nil))

	ctx := context.Background()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		if !fromEnv {
			t.Skipf("skipping postgres repository tests: cannot connect using default DSN (%v). Set TEST_DATABASE_URL to run these tests", err)
		}
		require.NoError(t, err)
	}

	// Run migrations from the repo's migrations folder.
	migrationsDir := findMigrationsDir(t)
	entries, err := os.ReadDir(migrationsDir)
	require.NoError(t, err)

	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".sql") {
			files = append(files, filepath.Join(migrationsDir, name))
		}
	}
	sort.Strings(files)

	for _, path := range files {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		sqlText := strings.TrimSpace(string(b))
		if sqlText == "" {
			continue
		}
		_, err = db.ExecContext(ctx, sqlText)
		require.NoError(t, err)
	}

	return db
}

func findMigrationsDir(t *testing.T) string {
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)
	// this file: .../auth-service/internal/adapters/postgres/user_repository_test.go
	// project root: .../auth-service
	root := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", ".."))
	dir := filepath.Join(root, "migrations")
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir
	}
	// fallback: walk up a few levels
	cur := filepath.Dir(thisFile)
	for searchDepth := 0; searchDepth < 8; searchDepth++ {
		candidate := filepath.Join(cur, "migrations")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		cur = filepath.Dir(cur)
	}
	t.Fatalf("could not locate migrations directory starting from %s", thisFile)
	return ""
}

func teardownTestDB(t *testing.T, db *bun.DB) {
	db.Close()
}
