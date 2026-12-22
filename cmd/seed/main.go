package main

import (
	"context"

	"log/slog"
	"os"

	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/middleware"
)

func main() {
	ctx := context.Background()

	aliceKey := os.Getenv("SEED_API_KEY_ALICE")
	bobKey := os.Getenv("SEED_API_KEY_BOB")

	if aliceKey == "" || bobKey == "" {
		slog.Error("missing env: SEED_API_KEY_ALICE and/or SEED_API_KEY_BOB")
		os.Exit(1)
	}
	if aliceKey == bobKey {
		slog.Error("SEED_API_KEY_ALICE and SEED_API_KEY_BOB must not be the same")
		os.Exit(1)
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("config.Load failed", "err", err)
		os.Exit(1)
	}
	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		slog.Error("db.NewPool failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	// Store only one-way hashes. The username conflict policy makes reruns safe and never rotates a key.
	users := []struct {
		username string
		apiKey   string
	}{
		{"alice", aliceKey},
		{"bob", bobKey},
	}

	for _, u := range users {
		// The plaintext key is used only in memory for hashing and is never sent to SQL or logs.
		hash := middleware.HashAPIKey(u.apiKey)
		_, err := pool.Exec(ctx,
			`INSERT INTO users (username, api_key_hash) VALUES ($1, $2) ON CONFLICT (username) DO NOTHING`,
			u.username, hash)
		if err != nil {
			slog.Error("insert user failed", "user", u.username, "err", err)
			os.Exit(1)
		}
		slog.Info("Seeded user", "user", u.username)
	}
}
