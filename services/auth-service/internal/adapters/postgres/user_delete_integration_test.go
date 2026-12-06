package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/app"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/user"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// openUserDB registers the join models the way cmd/server/main.go does.
func openUserDB(t *testing.T) (*bun.DB, *sql.DB) {
	db, sqlDB := openTestDB(t)
	db.RegisterModel((*user.UserRole)(nil), (*app.AppUser)(nil))
	return db, sqlDB
}

func countWhere(t *testing.T, db *sql.DB, table string, userID uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM `+table+` WHERE user_id = $1`, userID).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// A deleted user's email and username must be free to sign up again, and
// nothing the user owned may survive the delete.
func TestDeleteUserFreesEmailAndRemovesEverything(t *testing.T) {
	db, sqlDB := openUserDB(t)
	ctx := context.Background()
	repo := NewUserRepository(db)

	u := &user.User{Email: "gone@example.com", Username: "gone@example.com", FirstName: "Gone"}
	if err := u.SetPassword("Password123@"); err != nil {
		t.Fatal(err)
	}
	created, err := repo.Create(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	roleID := uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO roles (id, name) VALUES ($1, 'delete-test-role')`, []any{roleID}},
		{`INSERT INTO user_roles (user_id, role_id) VALUES ($1, $2)`, []any{created.ID, roleID}},
		{`INSERT INTO sessions (user_id, token, refresh_token, expires_at) VALUES ($1, 'access', 'refresh', $2)`,
			[]any{created.ID, time.Now().Add(time.Hour)}},
		{`INSERT INTO oauth_connections (user_id, provider, provider_id) VALUES ($1, 'google', 'g-123')`, []any{created.ID}},
	} {
		if _, err := sqlDB.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	if err := repo.Delete(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	var rows int
	if err := sqlDB.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id = $1`, created.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("user row still present (soft delete?)")
	}
	for _, table := range []string{"user_roles", "sessions", "oauth_connections"} {
		if n := countWhere(t, sqlDB, table, created.ID); n != 0 {
			t.Fatalf("%s: %d rows left for the deleted user", table, n)
		}
	}

	again := &user.User{Email: "gone@example.com", Username: "gone@example.com"}
	if err := again.SetPassword("Password123@"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, again); err != nil {
		t.Fatalf("re-register with the deleted email: %v", err)
	}

	if err := repo.Delete(ctx, created.ID); !errors.Is(err, ports.ErrUserNotFound) {
		t.Fatalf("second delete: got %v, want ErrUserNotFound", err)
	}
}

// Users soft-deleted before the fix are purged by migration 034, so their
// addresses can sign up again; live users are untouched.
func TestMigration034PurgesSoftDeletedUsers(t *testing.T) {
	db, sqlDB := openUserDB(t)
	ctx := context.Background()
	if err := goose.DownToContext(ctx, sqlDB, migrationsDir, 33); err != nil {
		t.Fatalf("down to 033: %v", err)
	}
	deleted, live := uuid.New(), uuid.New()
	if _, err := sqlDB.ExecContext(ctx, `
		INSERT INTO users (id, email, username, password_hash, deleted_at) VALUES
		  ($1, 'old@example.com', 'old@example.com', 'x', now()),
		  ($2, 'live@example.com', 'live@example.com', 'x', NULL)`, deleted, live); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO sessions (user_id, token, refresh_token, expires_at) VALUES ($1, 'a', 'r', now())`, deleted); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	if err := goose.UpContext(ctx, sqlDB, migrationsDir); err != nil {
		t.Fatalf("up: %v", err)
	}

	var ids []uuid.UUID
	rows, err := sqlDB.QueryContext(ctx, `SELECT id FROM users ORDER BY email`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if len(ids) != 1 || ids[0] != live {
		t.Fatalf("users after 034 = %v, want only the live user %v", ids, live)
	}
	if n := countWhere(t, sqlDB, "sessions", deleted); n != 0 {
		t.Fatalf("sessions of the purged user survived: %d", n)
	}

	u := &user.User{Email: "old@example.com", Username: "old@example.com"}
	if err := u.SetPassword("Password123@"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewUserRepository(db).Create(ctx, u); err != nil {
		t.Fatalf("re-register purged email: %v", err)
	}
}
