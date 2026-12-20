package deploy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/executor"
	"github.com/zph/mup/pkg/plan"
	"github.com/zph/mup/pkg/simulation"
	"github.com/zph/mup/pkg/topology"
)

// BUNDLE-005, BUNDLE-008: DeployPlanner records binary_bundle on OpDownloadBinary and validates mongos for sharded topologies.
func TestDeployPlanner_CustomBinaryBundlePlanAndMongosValidation(t *testing.T) {
	bundleRoot := filepath.Join(t.TempDir(), "mongodb-custom-8.0")
	binDir := filepath.Join(bundleRoot, "bin")
	writeBinary(t, binDir, "mongod", "#!/bin/sh\n")
	writeBinary(t, binDir, "mongosh", "#!/bin/sh\n")

	shardedTopo := &topology.Topology{
		Global: topology.GlobalConfig{
			DeployDir: filepath.Join(t.TempDir(), "deploy"),
		},
		ConfigSvr: []topology.ConfigNode{
			{Host: "localhost", Port: 31001, ReplicaSet: "cfg"},
		},
		Mongod: []topology.MongodNode{
			{Host: "localhost", Port: 31002, ReplicaSet: "shard0"},
		},
		Mongos: []topology.MongosNode{
			{Host: "localhost", Port: 31003},
		},
	}

	simCfg := simulation.NewConfig()
	simCfg.AllowRealFileReads = true
	execs := map[string]executor.Executor{"localhost": simulation.NewExecutor(simCfg)}

	// Missing mongos must fail validation (BUNDLE-008).
	plannerNoMongos, err := NewDeployPlanner(&PlannerConfig{
		ClusterName:  "custom-sharded-nomongos",
		Version:      "8.0",
		Variant:      VariantMongo,
		BinaryBundle: bundleRoot,
		Topology:     shardedTopo,
		Executors:    execs,
		MetaDir:      t.TempDir(),
		IsLocal:      true,
		BinPath:      binDir,
		DryRun:       true,
	})
	require.NoError(t, err)
	pFail, err := plannerNoMongos.GeneratePlan(context.Background())
	require.NoError(t, err)
	assert.False(t, pFail.Validation.Valid, "sharded deploy without mongos in custom bundle must fail validation")

	// Adding mongos makes validation pass and records binary_bundle in OpDownloadBinary (BUNDLE-005).
	writeBinary(t, binDir, "mongos", "#!/bin/sh\n")
	plannerOK, err := NewDeployPlanner(&PlannerConfig{
		ClusterName:  "custom-sharded-ok",
		Version:      "8.0",
		Variant:      VariantMongo,
		BinaryBundle: bundleRoot,
		Topology:     shardedTopo,
		Executors:    execs,
		MetaDir:      t.TempDir(),
		IsLocal:      true,
		BinPath:      binDir,
		DryRun:       true,
	})
	require.NoError(t, err)
	pOK, err := plannerOK.GeneratePlan(context.Background())
	require.NoError(t, err)
	assert.True(t, pOK.Validation.Valid, "validation should pass when mongos is present: %+v", pOK.Validation.Errors)

	foundDownloadOp := false
	for _, phase := range pOK.Phases {
		for _, op := range phase.Operations {
			if op.Type == plan.OpDownloadBinary {
				foundDownloadOp = true
				assert.Equal(t, bundleRoot, op.Target.Params["binary_bundle"])
			}
		}
	}
	assert.True(t, foundDownloadOp, "expected OpDownloadBinary in prepare phase")
}
