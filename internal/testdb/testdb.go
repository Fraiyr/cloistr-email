// Package testdb gives each database-backed test a Postgres database of its own.
//
// It needs TEST_PG_ADMIN_URL, a role that may create databases:
//
//	docker run -d -e POSTGRES_PASSWORD=test -p 55432:5432 postgres:17-alpine
//	TEST_PG_ADMIN_URL='postgres://postgres:test@localhost:55432/postgres?sslmode=disable' go test ./...
//
// Without it those tests skip, so `go test ./...` works anywhere. In CI
// (CI=true, which GitLab sets) they fail instead: a skip there leaves the job
// green without having tested the database at all. DATABASE_URL is not read on
// purpose: no test may run against an application's database.
package testdb

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	_ "github.com/lib/pq" // postgres driver
)

// Empty creates a database, dropped when the test ends, and returns its URL.
func Empty(t testing.TB) string {
	t.Helper()
	dbURL, _, _ := create(t)
	return dbURL
}

// Fresh is Empty with the search_path the service runs with. The caller
// migrates it.
func Fresh(t testing.TB) string {
	t.Helper()
	dbURL, admin, name := create(t)
	if admin == nil {
		return ""
	}
	if _, err := admin.Exec("ALTER DATABASE " + name + " SET search_path = email, public"); err != nil {
		t.Fatalf("set search_path: %v", err)
	}
	return dbURL
}

func create(t testing.TB) (dbURL string, admin *sql.DB, name string) {
	t.Helper()
	adminURL := os.Getenv("TEST_PG_ADMIN_URL")
	if adminURL == "" {
		unavailable(t, "TEST_PG_ADMIN_URL is not set")
		return "", nil, ""
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("TEST_PG_ADMIN_URL is not a URL") // the error would print the password
		return "", nil, ""
	}
	admin, err = sql.Open("postgres", adminURL)
	if err == nil {
		err = admin.Ping()
	}
	if err != nil {
		unavailable(t, "cannot reach the test Postgres: %v", err)
		return "", nil, ""
	}
	t.Cleanup(func() { _ = admin.Close() })

	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name = "test_" + hex.EncodeToString(b)
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })
	u.Path = "/" + name
	return u.String(), admin, name
}

func unavailable(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatalf(format+" (CI=true: database tests must run here, not skip)", args...)
		return
	}
	t.Skipf(format, args...)
}
