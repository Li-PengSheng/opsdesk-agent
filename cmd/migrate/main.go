package main

import (
	"errors"
	"log"
	"os"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file"
)

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "up" && os.Args[1] != "down") {
		log.Fatal("usage: migrate up|down")
	}
	password := os.Getenv("POSTGRES_PASSWORD")
	if password == "" {
		log.Fatal("missing POSTGRES_PASSWORD")
	}
	// Keep the password out of the DSN; the pgx migration driver reads PGPASSWORD from the environment.
	if err := os.Setenv("PGPASSWORD", password); err != nil {
		log.Fatal("cannot configure PostgreSQL")
	}
	m, err := migrate.New("file://db/migrations", "pgx5://opsdesk@127.0.0.1:5432/opsdesk?sslmode=disable")
	if err != nil {
		log.Fatal("cannot open local migration source or database: ", err)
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
