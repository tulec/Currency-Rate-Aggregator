package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReplayRequiresExplicitCoordinates(t *testing.T) {
	for _, args := range [][]string{nil, {"-partition", "0"}, {"-offset", "0"}, {"-partition", "-1", "-offset", "0"}} {
		require.ErrorContains(t, run(args), "usage:")
	}
}

func TestReplayRejectsMissingCorrectionBeforeConnecting(t *testing.T) {
	require.ErrorContains(t, run([]string{"-partition", "0", "-offset", "0", "-payload", "missing-correction.json"}), "read corrected payload")
}
