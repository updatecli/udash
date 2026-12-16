package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// SetupDatabase starts PostgreSQL with a "udash" user.
//
// The running container will be terminated when the test is cleaned up.
func SetupDatabase(t *testing.T, ctx context.Context) (*postgres.PostgresContainer, error) {
	t.Helper()

	postgresContainer, err := postgres.Run(ctx,
		"postgres:17@sha256:2c8b5bd9fc09bfde001dd6a6f7cd19294a20be098d555b64c945a1de8a233a49",
		postgres.WithDatabase("udash"),
		postgres.WithUsername("udash"),
		postgres.WithPassword("password"),
		postgres.BasicWaitStrategies(),
	)
	t.Cleanup(func() {
		require.NoError(t, testcontainers.TerminateContainer(postgresContainer))
		testcontainers.CleanupContainer(t, postgresContainer)
	})
	t.Log("Postgres Container started")

	return postgresContainer, err
}
