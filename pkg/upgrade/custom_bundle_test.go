package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/deploy"
)

// BUNDLE-006: LocalNodeOperations.PrepareBinaries installs from BinaryBundle without network access.
func TestLocalNodeOperations_PrepareBinaries_CustomBundle(t *testing.T) {
	t.Setenv("MUP_STORAGE_DIR", t.TempDir())

	bundleRoot := filepath.Join(t.TempDir(), "mongodb-custom-8.0.38")
	bundleBin := filepath.Join(bundleRoot, "bin")
	require.NoError(t, os.MkdirAll(bundleBin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleBin, "mongod"), []byte("#!/bin/sh\necho custom-d\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleBin, "mongos"), []byte("#!/bin/sh\necho custom-s\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleBin, "mongosh"), []byte("#!/bin/sh\necho custom-sh\n"), 0o755))

	bm, err := deploy.NewBinaryManager()
	require.NoError(t, err)
	defer func() { _ = bm.Close() }()

	ops := NewLocalNodeOperations(nil, bm, UpgradeConfig{
		ClusterName:  "test-cluster",
		FromVersion:  "8.0.0",
		ToVersion:    "8.0.38",
		BinaryBundle: bundleRoot,
	}, nil, t.TempDir())

	require.NoError(t, ops.PrepareBinaries(context.Background(), "8.0.38", deploy.VariantMongo))
	assert.FileExists(t, filepath.Join(ops.newBinPath, "mongod"))
	assert.FileExists(t, filepath.Join(ops.newBinPath, "mongos"))
	assert.FileExists(t, filepath.Join(ops.newBinPath, "mongosh"))
}
