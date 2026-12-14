package main

import (
	"io"
	"log/slog"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A bind failure must stop the background scheduler and reach main as an error.
func TestRunReturnsListenFailure(t *testing.T) {
	listener, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer listener.Close()
	t.Setenv("PORT", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	t.Setenv("DATABASE_URL", "")
	t.Setenv("KAFKA_BROKERS", "")
	t.Setenv("RATE_SOURCES", "mock")
	t.Setenv("RETRY_ATTEMPTS", "1")
	t.Setenv("SHUTDOWN_TIMEOUT", "1s")
	done := make(chan error, 1)
	go func() { done <- run(slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	select {
	case err := <-done:
		require.Error(t, err)
		var networkError *net.OpError
		require.ErrorAs(t, err, &networkError)
	case <-time.After(5 * time.Second):
		t.Fatal("server failed to stop after listener error")
	}
}
