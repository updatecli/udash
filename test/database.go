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
		"postgres:17@sha256:00bac32e99d4924150fa2a55aa5ae7ef0cea493b04f9484af55219ca20152a57",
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
