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
		"postgres:17@sha256:aeac2e34763ea1a47606d94ebee87f87da534d7d0620b29590d63b1754877101",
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
