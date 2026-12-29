package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func main() {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@127.0.0.1:5433/forgeflow_test?sslmode=disable"
	}
	u, err := url.Parse(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid TEST_DATABASE_URL: %v\n", err)
		os.Exit(1)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	lower := strings.ToLower(dbName)
	if lower != "test" && !strings.HasSuffix(lower, "_test") && !strings.HasPrefix(lower, "test_") {
		fmt.Fprintf(os.Stderr, "REFUSING to reset non-test database %q (must be 'test', 'test_*', or '*_test')\n", dbName)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect test db: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	tables := []string{
		"workflow_chat_messages",
		"workflow_step_events",
		"workflow_step_attempts",
		"workflow_step_runs",
		"worker_tasks",
		"worker_control_tasks",
		"workflow_runs",
		"workflows",
		"assistant_messages",
		"assistant_sessions",
		"assistant_config_skills",
		"assistant_config",
		"assistant_skills",
		"assistants",
		"agent_skills",
		"agents",
		"projects",
		"worker_enroll_tokens",
		"workers",
		"skills",
		"users",
	}
	for _, tbl := range tables {
		var exists bool
		if err := conn.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)",
			tbl,
		).Scan(&exists); err != nil {
			fmt.Fprintf(os.Stderr, "check table %s: %v\n", tbl, err)
			os.Exit(1)
		}
		if exists {
			if _, err := conn.Exec(ctx, "TRUNCATE TABLE "+tbl+" RESTART IDENTITY CASCADE"); err != nil {
				fmt.Fprintf(os.Stderr, "truncate %s: %v\n", tbl, err)
				os.Exit(1)
			}
		}
	}
	fmt.Printf("reset isolated test database %q completed\n", dbName)
}
