package main

import (
	"errors"
	"log"
	"net/url"
	"os"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file"

	"opsdesk-agent/internal/config"
)

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "up" && os.Args[1] != "down") {
		log.Fatal("usage: migrate up|down")
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatal("cannot load migration config: ", err)
	}
	migrationURL, err := migrationDSN(cfg)
	if err != nil {
		log.Fatal("cannot build migration database URL")
	}
	// Keep the password out of the DSN and any error text; the pgx migration driver
	// reads PGPASSWORD from the environment, matching the previous local behavior.
	if err := os.Setenv("PGPASSWORD", cfg.DBPassword); err != nil {
		log.Fatal("cannot configure PostgreSQL")
	}
	m, err := migrate.New("file://db/migrations", migrationURL)
	if err != nil {
		log.Fatal("cannot open migration source or database: ", err)
	}
	if os.Args[1] == "up" {
		err = m.Up()
	} else {
		err = m.Steps(-1)
	}
	sourceErr, dbErr := m.Close()
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		log.Fatal(err)
	}
	if err := errors.Join(sourceErr, dbErr); err != nil {
		log.Fatal(err)
	}
}

// migrationDSN reuses Config.DatabaseURL's host/port/user/database encoding while
// stripping the password before it can appear in DSNs or driver errors. The
// golang-migrate pgx/v5 driver expects its registered pgx5 scheme.
func migrationDSN(cfg config.Config) (string, error) {
	cfg.DBPassword = ""
	u, err := url.Parse(cfg.DatabaseURL())
	if err != nil {
		return "", err
	}
	// DatabaseURL sets UserPassword even when the password is empty, which would
	// produce "user:@host"; drop the password component entirely so pgx falls back
	// to PGPASSWORD.
	u.User = url.User(cfg.DBUser)
	u.Scheme = "pgx5"
	return u.String(), nil
}
