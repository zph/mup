package operation

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/executor"
	"github.com/zph/mup/pkg/plan"
)

// BUNDLE-005: DownloadBinaryHandler installs from binary_bundle without network access.
func TestDownloadBinaryHandler_CustomBinaryBundle(t *testing.T) {
	t.Setenv("MUP_STORAGE_DIR", t.TempDir())

	bundleRoot := filepath.Join(t.TempDir(), "mongodb-custom-8.0")
	bundleBin := filepath.Join(bundleRoot, "bin")
	require.NoError(t, os.MkdirAll(bundleBin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleBin, "mongod"), []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleBin, "mongosh"), []byte("#!/bin/sh\n"), 0o755))

	h, err := NewDownloadBinaryHandler()
	require.NoError(t, err)
	defer func() { _ = h.Close() }()

	op := &plan.PlannedOperation{
		ID:   "prepare-0",
		Type: plan.OpDownloadBinary,
		Target: plan.OperationTarget{
			Type: "binary",
			Name: "mongodb-8.0",
			Params: map[string]string{
				"version":       "8.0",
				"variant":       "mongo",
				"binary_bundle": bundleRoot,
			},
		},
	}

	res, err := h.Execute(context.Background(), op, executor.NewLocalExecutor())
	require.NoError(t, err)
	assert.True(t, res.Success)
	binPath, ok := res.Metadata["bin_path"].(string)
	require.True(t, ok)
	assert.FileExists(t, filepath.Join(binPath, "mongod"))
	assert.FileExists(t, filepath.Join(binPath, "mongosh"))
}
