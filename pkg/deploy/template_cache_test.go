package deploy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zph/mup/pkg/executor"
	"github.com/zph/mup/pkg/plan"
	"github.com/zph/mup/pkg/simulation"
	"github.com/zph/mup/pkg/topology"
)

// LOCAL-062: template key is deterministic, independent of cluster name,
// and sensitive to version, ports, replica sets, and storage runtime_config.
func TestTemplateCache_KeyDeterminism(t *testing.T) {
	baseTopo := func() *topology.Topology {
		return &topology.Topology{
			Mongod: []topology.MongodNode{
				{Host: "localhost", Port: 30001, ReplicaSet: "rs0"},
				{Host: "localhost", Port: 30002, ReplicaSet: "rs0"},
			},
		}
	}

	k1, err := ComputeTemplateKey(VariantMongo, "8.0.40", "/cache/mongo-8.0.40/bin", baseTopo())
	require.NoError(t, err)
	k2, err := ComputeTemplateKey(VariantMongo, "8.0.40", "/cache/mongo-8.0.40/bin", baseTopo())
	require.NoError(t, err)
	assert.Equal(t, k1, k2)
	assert.Len(t, k1, 24)

	diffPort := baseTopo()
	diffPort.Mongod[1].Port = 30099
	kPort, err := ComputeTemplateKey(VariantMongo, "8.0.40", "/cache/mongo-8.0.40/bin", diffPort)
	require.NoError(t, err)
	assert.NotEqual(t, k1, kPort)

	kVer, err := ComputeTemplateKey(VariantMongo, "7.0.48", "/cache/mongo-7.0.48/bin", baseTopo())
	require.NoError(t, err)
	assert.NotEqual(t, k1, kVer)

	diffCfg := baseTopo()
	diffCfg.Mongod[0].RuntimeConfig = map[string]any{"replication": map[string]any{"oplogSizeMB": 256}}
	kCfg, err := ComputeTemplateKey(VariantMongo, "8.0.40", "/cache/mongo-8.0.40/bin", diffCfg)
	require.NoError(t, err)
	assert.NotEqual(t, k1, kCfg)
}

// LOCAL-062: SaveDataDir publishes atomically, strips transient lock/pid/FTDC files,
// and RestoreDataDir clones an independent copy.
func TestTemplateCache_SaveAndRestore(t *testing.T) {
	srcData := filepath.Join(t.TempDir(), "data")
	nodeDir := filepath.Join(srcData, "localhost-30001")
	require.NoError(t, os.MkdirAll(filepath.Join(nodeDir, "diagnostic.data"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(nodeDir, "WiredTiger.wt"), []byte("wt-data"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(nodeDir, "mongod.lock"), []byte("123"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(nodeDir, "process.pid"), []byte("123"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(nodeDir, "diagnostic.data", "metrics.1"), []byte("m"), 0644))

	cache := NewTemplateCacheAt(filepath.Join(t.TempDir(), "templates"))
	_, ok := cache.EntryDataDir("abc123")
	assert.False(t, ok)

	require.NoError(t, cache.SaveDataDir("abc123", srcData))
	entryData, ok := cache.EntryDataDir("abc123")
	require.True(t, ok)
	assert.FileExists(t, filepath.Join(entryData, "localhost-30001", "WiredTiger.wt"))
	assert.NoFileExists(t, filepath.Join(entryData, "localhost-30001", "mongod.lock"))
	assert.NoFileExists(t, filepath.Join(entryData, "localhost-30001", "process.pid"))
	assert.NoDirExists(t, filepath.Join(entryData, "localhost-30001", "diagnostic.data"))

	dstData := filepath.Join(t.TempDir(), "new-cluster", "data")
	require.NoError(t, cache.RestoreDataDir("abc123", dstData))
	got, err := os.ReadFile(filepath.Join(dstData, "localhost-30001", "WiredTiger.wt"))
	require.NoError(t, err)
	assert.Equal(t, "wt-data", string(got))

	// Mutating restored data does not mutate the cached template (independent CoW copy).
	require.NoError(t, os.WriteFile(filepath.Join(dstData, "localhost-30001", "WiredTiger.wt"), []byte("mutated"), 0644))
	cachedAfter, err := os.ReadFile(filepath.Join(entryData, "localhost-30001", "WiredTiger.wt"))
	require.NoError(t, err)
	assert.Equal(t, "wt-data", string(cachedAfter))
}

// LOCAL-063: on template cache hit, planner emits restore_data in prepare,
// starts mongos in deploy, and skips add_shard.
func TestGeneratePlan_TemplateCacheHitSkipsAddShard(t *testing.T) {
	topo := &topology.Topology{
		ConfigSvr: []topology.ConfigNode{{Host: "localhost", Port: 39101, ReplicaSet: "cfg"}},
		Mongod:    []topology.MongodNode{{Host: "localhost", Port: 39102, ReplicaSet: "shard1"}},
		Mongos:    []topology.MongosNode{{Host: "localhost", Port: 39103}},
	}
	binPath := "/cache/mongo-8.0.40/bin"
	key, err := ComputeTemplateKey(VariantMongo, "8.0.40", binPath, topo)
	require.NoError(t, err)

	cacheRoot := filepath.Join(t.TempDir(), "templates")
	srcData := filepath.Join(t.TempDir(), "src-data")
	require.NoError(t, os.MkdirAll(filepath.Join(srcData, "localhost-39101"), 0755))
	cache := NewTemplateCacheAt(cacheRoot)
	require.NoError(t, cache.SaveDataDir(key, srcData))

	planner, err := NewDeployPlanner(&PlannerConfig{
		ClusterName:      "cached-sharded",
		Version:          "8.0.40",
		Variant:          VariantMongo,
		Topology:         topo,
		Executors:        map[string]executor.Executor{"localhost": simulation.NewExecutor(simulation.NewConfig())},
		MetaDir:          t.TempDir(),
		IsLocal:          true,
		BinPath:          binPath,
		CacheTemplate:    true,
		TemplateCacheDir: cacheRoot,
	})
	require.NoError(t, err)
	p, err := planner.GeneratePlan(context.Background())
	require.NoError(t, err)
	assert.True(t, planner.TemplateCacheHit())
	assert.Equal(t, key, planner.TemplateKey())

	foundRestore := false
	foundMongosInDeploy := false
	foundAddShard := false
	for _, ph := range p.Phases {
		for _, op := range ph.Operations {
			if ph.Name == "prepare" && op.Type == plan.OpRestoreData {
				foundRestore = true
			}
			if ph.Name == "deploy" && op.Type == plan.OpStartProcess && op.Target.Type == "mongos" {
				foundMongosInDeploy = true
			}
			if op.Type == plan.OpAddShard {
				foundAddShard = true
			}
		}
	}
	assert.True(t, foundRestore, "prepare should restore cached template data")
	assert.True(t, foundMongosInDeploy, "deploy should start mongos alongside mongods on cache hit")
	assert.False(t, foundAddShard, "initialize should skip add_shard on cache hit")
}

// LOCAL-065 exercises orchestration and the actual production fallback policy.
type fakeFsyncClient struct {
	lockErr, unlockErr, disconnectErr error
	locks, unlocks, disconnects       int
	cleanupCanceled                   bool
}

func (f *fakeFsyncClient) Lock(context.Context) error { f.locks++; return f.lockErr }

func (f *fakeFsyncClient) Unlock(ctx context.Context) error {
	f.unlocks++
	f.cleanupCanceled = ctx.Err() != nil
	return f.unlockErr
}

func (f *fakeFsyncClient) Disconnect(ctx context.Context) error {
	f.disconnects++
	f.cleanupCanceled = f.cleanupCanceled || ctx.Err() != nil
	return f.disconnectErr
}

func TestTemplateCache_FsyncUnlockErrorPropagates(t *testing.T) {
	for _, scenario := range []string{"unlock_failure", "partial_lock_and_unlock_failure", "save_and_unlock_failure", "disconnect_failure", "canceled_context", "success"} {
		t.Run("LOCAL-065/"+scenario, func(t *testing.T) {
			sentinel := errors.New("cleanup failed")
			lockErr := errors.New("lock failed")
			saveErr := errors.New("save failed")
			a, b := &fakeFsyncClient{}, &fakeFsyncClient{}
			if scenario != "success" && scenario != "disconnect_failure" {
				a.unlockErr = sentinel
			}
			if scenario == "disconnect_failure" {
				a.disconnectErr = sentinel
			}
			if scenario == "partial_lock_and_unlock_failure" {
				b.lockErr = lockErr
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "canceled_context" {
				cancel()
			}
			saves, fallbacks := 0, 0
			err := snapshotWithFallback(func() error {
				return snapshotFsync(ctx, []string{"a", "b"}, func(_ context.Context, h string) (fsyncClient, error) {
					if h == "a" {
						return a, nil
					}
					return b, nil
				}, func() error {
					saves++
					if scenario == "save_and_unlock_failure" {
						return saveErr
					}
					return nil
				})
			}, func() error { fallbacks++; return nil })
			if scenario == "success" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, sentinel)
				require.True(t, strings.Contains(err.Error(), "a"))
			}
			if scenario == "partial_lock_and_unlock_failure" {
				require.ErrorIs(t, err, lockErr)
				require.Zero(t, saves)
				require.Zero(t, b.unlocks)
			} else {
				require.Equal(t, 1, saves)
				require.Equal(t, 1, b.unlocks)
			}
			if scenario == "save_and_unlock_failure" {
				require.ErrorIs(t, err, saveErr)
			}
			require.Zero(t, fallbacks)
			require.Equal(t, 1, a.unlocks)
			require.Equal(t, 1, a.disconnects)
			require.Equal(t, 1, b.disconnects)
			require.False(t, a.cleanupCanceled)
			require.False(t, b.cleanupCanceled)
		})
	}
}

func TestTemplateCache_FsyncFallback(t *testing.T) {
	t.Run("LOCAL-065", func(t *testing.T) {
		lockErr := errors.New("lock")
		fallbackErr := errors.New("fallback")
		calls := 0
		client := &fakeFsyncClient{lockErr: lockErr}
		require.NoError(t, snapshotWithFallback(func() error {
			return snapshotFsync(context.Background(), []string{"host"}, func(context.Context, string) (fsyncClient, error) { return client, nil }, func() error { t.Error("save after lock failure"); return nil })
		}, func() error { require.Equal(t, 1, client.disconnects); calls++; return nil }))
		require.Equal(t, 1, calls)
		err := snapshotWithFallback(func() error { return lockErr }, func() error { return fallbackErr })
		require.ErrorIs(t, err, lockErr)
		require.ErrorIs(t, err, fallbackErr)
	})
}

func TestTemplateCache_KeyPreservesMemberOrder(t *testing.T) {
	t.Run("LOCAL-066", func(t *testing.T) {
		require.Equal(t, 2, templateCacheSchemaVersion)
		for _, config := range []bool{false, true} {
			topo := &topology.Topology{}
			if config {
				topo.ConfigSvr = []topology.ConfigNode{{Port: 30001}, {Port: 30002}}
			} else {
				topo.Mongod = []topology.MongodNode{{Port: 30001}, {Port: 30002}}
			}
			firstMap := map[string]any{}
			firstMap["z"] = 1
			firstMap["a"] = 2
			secondMap := map[string]any{}
			secondMap["a"] = 2
			secondMap["z"] = 1
			if config {
				topo.ConfigSvr[0].RuntimeConfig = firstMap
			} else {
				topo.Mongod[0].RuntimeConfig = firstMap
			}
			key, err := ComputeTemplateKey(VariantMongo, "8.0", "/bin", topo)
			require.NoError(t, err)
			if config {
				topo.ConfigSvr[0].RuntimeConfig = secondMap
			} else {
				topo.Mongod[0].RuntimeConfig = secondMap
			}
			again, err := ComputeTemplateKey(VariantMongo, "8.0", "/bin", topo)
			require.NoError(t, err)
			require.Equal(t, key, again)
			if config {
				require.Equal(t, 30001, topo.ConfigSvr[0].Port)
				topo.ConfigSvr[0], topo.ConfigSvr[1] = topo.ConfigSvr[1], topo.ConfigSvr[0]
			} else {
				require.Equal(t, 30001, topo.Mongod[0].Port)
				topo.Mongod[0], topo.Mongod[1] = topo.Mongod[1], topo.Mongod[0]
			}
			swapped, err := ComputeTemplateKey(VariantMongo, "8.0", "/bin", topo)
			require.NoError(t, err)
			require.NotEqual(t, key, swapped)
		}
	})
}
