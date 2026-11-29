package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type passwordAccount struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type settings struct {
	DatabaseDSN string          `json:"database_dsn"`
	Listen      string          `json:"listen"`
	Operator    passwordAccount `json:"operator"`
}

func components() []schema.Component {
	return []schema.Component{identity.SchemaV1(), staff.SchemaV1(), scoreboards.SchemaV1()}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output io.Writer) error {
	if len(args) == 0 || args[0] != "init" && args[0] != "serve" && args[0] != "record" {
		return errors.New("usage: timetrial init|serve|record -config <settings.json>")
	}
	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	file := flags.String("config", "", "JSON settings file")
	var runResult resultInput
	if command == "record" {
		flags.StringVar(&runResult.board, "board", "", "board instance ID from init")
		flags.StringVar(&runResult.account, "account", "", "participant's account ID")
		flags.StringVar(&runResult.key, "request", "", "unique result key")
		flags.Int64Var(&runResult.ms, "milliseconds", 0, "verified elapsed time in milliseconds")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" || flags.NArg() != 0 {
		return errors.New("supply a settings file with -config")
	}
	config, err := readSettings(*file)
	if err != nil {
		return err
	}
	db, err := openDatabase(ctx, config.DatabaseDSN)
	if err != nil {
		return err
	}
	defer db.Close()
	if command == "init" {
		board, err := initialize(ctx, db, credentials.NewPasswords(), config.Operator)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(board)
	}
	if err := schema.Check(ctx, db, components()...); err != nil {
		return err
	}
	if command == "record" {
		result, err := recordResult(ctx, scoreboards.New(db), runResult)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(result)
	}
	routes, err := newRoutes(db, credentials.NewPasswords())
	if err != nil {
		return err
	}
	return serve(ctx, config.Listen, routes, output)
}

func readSettings(path string) (settings, error) {
	file, err := os.Open(path)
	if err != nil {
		return settings{}, err
	}
	defer file.Close()
	config := settings{Listen: "127.0.0.1:7081"}
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&config); err != nil {
		return settings{}, fmt.Errorf("read time trial settings: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return settings{}, errors.New("expected one settings object")
	}
	return config, nil
}

func openDatabase(ctx context.Context, dsn string) (*sql.DB, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil || dsn == "" || config.Database == "" {
		return nil, errors.New("provide a PostgreSQL database DSN")
	}
	config.RuntimeParams["timezone"] = "UTC"
	config.RuntimeParams["search_path"] = "public"
	config.ConnectTimeout = 5 * time.Second
	db := stdlib.OpenDB(*config)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return db, nil
}

func raceBoard() scoreboards.Definition {
	return scoreboards.Definition{Key: "sprint", Name: "Sprint times (ms)", Order: scoring.Ascending, Rule: scoring.Best}
}

func initialize(ctx context.Context, db *sql.DB, passwords *credentials.Passwords, operator passwordAccount) (scoreboards.Board, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return scoreboards.Board{}, err
	}
	defer tx.Rollback()
	if err := schema.InstallTx(ctx, tx, components()...); err != nil {
		return scoreboards.Board{}, err
	}
	if err := identity.EnsurePasswordAdminTx(ctx, tx, passwords, operator.Email, operator.DisplayName, operator.Password); err != nil {
		return scoreboards.Board{}, err
	}
	board, err := scoreboards.CreateTx(ctx, tx, raceBoard())
	if err != nil {
		return scoreboards.Board{}, err
	}
	return board, tx.Commit()
}

type resultInput struct {
	board, account, key string
	ms                  int64
}

func recordResult(ctx context.Context, boards scoreboards.Repository, result resultInput) (scoreboards.Submission, error) {
	if result.ms < 1 || !scoring.Valid(result.ms) {
		return scoreboards.Submission{}, scoreboards.ErrInvalid
	}
	definitions, err := boards.LookupDefinitions(ctx, []string{result.board})
	if err != nil {
		return scoreboards.Submission{}, err
	}
	if len(definitions) != 1 || definitions[0].Definition != raceBoard() {
		return scoreboards.Submission{}, scoreboards.ErrNotFound
	}
	return boards.Submit(ctx, result.board, result.account, result.key, result.ms, 0)
}

func serve(ctx context.Context, address string, routes http.Handler, output io.Writer) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: routes, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	defer server.Close()
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	fmt.Fprintln(output, "Time trial listening at", listener.Addr())
	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return err
		}
		if err := <-finished; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
