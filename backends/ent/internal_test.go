// --------------------------------------------------------------
// SPDX-FileCopyrightText: Copyright © 2024 The Protobom Authors
// SPDX-FileType: SOURCE
// SPDX-License-Identifier: Apache-2.0
// --------------------------------------------------------------

package ent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/protobom/storage/internal/backends/ent"
	"github.com/protobom/storage/internal/backends/ent/migrate"
)

func (backend *Backend) Context() context.Context {
	return backend.ctx
}

func NewBackendWithSQLVariableLimit(t *testing.T, limit int) *Backend {
	t.Helper()

	database, err := sql.Open("sqlite", ":memory:"+dsnParams)
	require.NoError(t, err)
	database.SetMaxOpenConns(1)

	driver := &limitedSQLDriver{Driver: entsql.OpenDB(dialect.SQLite, database), limit: limit}
	client := ent.NewClient(ent.Driver(driver))

	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx, migrate.WithGlobalUniqueID(true), migrate.WithDropIndex(true)))

	backend := NewBackend()
	backend.client = client
	backend.ctx = ent.NewContext(ctx, client)

	return backend
}

var errSQLVariableLimit = errors.New("SQL variable limit exceeded")

type limitedSQLDriver struct {
	dialect.Driver
	limit int
}

func (driver *limitedSQLDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	transaction, err := driver.Driver.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting limited transaction: %w", err)
	}

	return &limitedSQLTx{Tx: transaction, limit: driver.limit}, nil
}

type limitedSQLTx struct {
	dialect.Tx
	limit int
}

func (transaction *limitedSQLTx) checkVariables(args any) error {
	if values, ok := args.([]any); ok && len(values) > transaction.limit {
		return fmt.Errorf("%w: %d > %d", errSQLVariableLimit, len(values), transaction.limit)
	}

	return nil
}

func (transaction *limitedSQLTx) Exec(ctx context.Context, query string, args, result any) error {
	if err := transaction.checkVariables(args); err != nil {
		return err
	}

	if err := transaction.Tx.Exec(ctx, query, args, result); err != nil {
		return fmt.Errorf("executing limited statement: %w", err)
	}

	return nil
}

func (transaction *limitedSQLTx) Query(ctx context.Context, query string, args, result any) error {
	if err := transaction.checkVariables(args); err != nil {
		return err
	}

	if err := transaction.Tx.Query(ctx, query, args, result); err != nil {
		return fmt.Errorf("querying limited statement: %w", err)
	}

	return nil
}
