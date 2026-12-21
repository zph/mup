# Implementation Details

## Folder Structure

### Per-Version Directory Layout

Mup uses a per-version directory structure to support MongoDB version upgrades with easy rollback capability. This design keeps data directories version-independent while isolating version-specific configuration, binaries, and logs.

#### Structure Overview

```
~/.mup/storage/clusters/<cluster-name>/
├── data/
│   ├── localhost-27017/          # Data dir (version-independent)
│   ├── localhost-27018/
│   └── localhost-27019/
├── v3.6.23/                       # Old version directory
│   ├── bin/
│   │   ├── mongod               # MongoDB binaries for this version
│   │   ├── mongos
│   │   ├── mongosh
│   │   └── supervisorctl        # Wrapper script for this cluster's supervisor
│   ├── conf/
│   │   ├── localhost-27017/
│   │   │   └── mongod.conf      # Version-specific config
│   │   ├── localhost-27018/
│   │   │   └── mongod.conf
│   │   └── localhost-27019/
│   │       └── mongod.conf
│   ├── logs/
│   │   ├── mongod-27017.log
│   │   ├── mongod-27018.log
│   │   └── mongod-27019.log
│   ├── supervisor.ini             # Supervisor config for this version
│   ├── supervisor.log
│   └── supervisor.pid
├── v4.0.28/                       # New version directory after upgrade
│   ├── bin/
│   │   ├── mongod
│   │   ├── mongos
│   │   ├── mongosh
│   │   └── supervisorctl
│   ├── conf/
│   │   ├── localhost-27017/
│   │   │   └── mongod.conf
│   │   ├── localhost-27018/
│   │   │   └── mongod.conf
│   │   └── localhost-27019/
│   │       └── mongod.conf
│   ├── logs/
│   │   ├── mongod-27017.log
│   │   ├── mongod-27018.log
│   │   └── mongod-27019.log
│   ├── supervisor.ini
│   ├── supervisor.log
│   └── supervisor.pid
├── current -> v4.0.28             # Symlink to active version
├── previous -> v3.6.23            # Symlink to previous version
└── meta.yaml                      # Cluster metadata
```

#### Design Rationale

1. **Data Directory (version-independent)**
   - Location: `<cluster-dir>/data/<host-port>/`
   - Shared across all versions
   - MongoDB handles data format compatibility within supported upgrade paths
   - Never modified during upgrade (except by MongoDB itself)

2. **Version-Specific Directories** (`v{version}/`)
   - Contains everything specific to that MongoDB version
   - Allows multiple versions to coexist
   - Enables instant rollback by switching supervisor configs

3. **Binaries** (`v{version}/bin/`)
   - MongoDB binaries copied into version directory
   - Not symlinked - actual copies for isolation
   - Includes: mongod, mongos, mongosh/mongo, supervisorctl (wrapper)
   - The `supervisorctl` wrapper automatically connects to this cluster's supervisor instance

   **Using the supervisorctl wrapper:**
   ```bash
   # Check status of all processes
   ~/.mup/storage/clusters/my-cluster/v7.0.0/bin/supervisorctl status

   # Start/stop a specific process
   ~/.mup/storage/clusters/my-cluster/v7.0.0/bin/supervisorctl start mongod-27017
   ~/.mup/storage/clusters/my-cluster/v7.0.0/bin/supervisorctl stop mongod-27017

   # View logs
   ~/.mup/storage/clusters/my-cluster/v7.0.0/bin/supervisorctl tail mongod-27017

   # The wrapper automatically handles:
   # - Correct supervisor config path
   # - Correct HTTP server URL for this cluster
   # - Version-specific supervisor instance
   ```

4. **Configuration** (`v{version}/conf/`)
   - Version-specific mongod.conf/mongos.conf files
   - May contain version-specific settings
   - Template rendering is version-aware

5. **Logs** (`v{version}/logs/`)
   - Each version has its own log files
   - Helps debug version-specific issues
   - Supervisor logs also kept per-version

6. **Supervisor** (`v{version}/supervisor.ini`)
   - Each version has its own supervisord configuration
   - Points to version-specific binaries, configs, and logs
   - Separate supervisor.pid and supervisor.log per version

7. **Symlinks** (`current` and `previous`)
   - `current` -> points to active version directory (e.g., `v4.0.28`)
   - `previous` -> points to last version directory (e.g., `v3.6.23`)
   - Allows version-agnostic references in code and scripts
   - Simplifies rollback: swap symlinks and restart supervisor

### Upgrade Process with Version Directories

The upgrade workflow handles the version directory transition:

1. **Pre-Upgrade State**
   - Cluster running with `v3.6.23/supervisor.ini`
   - Data in shared `data/` directories

2. **Upgrade Steps**
   - Create new version directory: `v4.0.28/`
   - Download and copy MongoDB 4.0.28 binaries to `v4.0.28/bin/`
   - Generate new configs in `v4.0.28/conf/` (pointing to shared data dirs)
   - Generate new `v4.0.28/supervisor.ini` with new paths
   - Stop old supervisord (v3.6.23)
   - Update `previous` symlink to point to `v3.6.23`
   - Update `current` symlink to point to `v4.0.28`
   - Start new supervisord with `v4.0.28/supervisor.ini`
   - MongoDB processes now run with 4.0.28 binaries using shared data
   - Update meta.yaml with new version

3. **Post-Upgrade State**
   - Cluster running with `v4.0.28/supervisor.ini`
   - Data still in shared `data/` directories
   - Old `v3.6.23/` directory preserved for rollback

4. **Rollback (if needed)**
   - Stop current supervisord (v4.0.28)
   - Start old supervisord with `v3.6.23/supervisor.ini`
   - Cluster reverted to old version (data unchanged)

### Metadata Tracking

The `meta.yaml` file tracks the current active version:

```yaml
name: my-cluster
version: "4.0.28"               # Updated after upgrade
variant: mongo
bin_path: /path/to/v4.0.28/bin  # Points to active version
supervisor_config_path: /path/to/v4.0.28/supervisor.ini
supervisor_pid_file: /path/to/v4.0.28/supervisor.pid
```

### Benefits

1. **Easy Rollback**: Switch supervisor configs to revert
2. **Version Isolation**: No conflicts between versions
3. **Data Safety**: Data directory never moved or modified
4. **Debugging**: Version-specific logs help troubleshoot
5. **Audit Trail**: All versions preserved for history

### Implementation Files

- `pkg/supervisor/config.go` - Supervisor config generation with version paths
- `pkg/upgrade/local.go` - Upgrade orchestration
- `pkg/meta/meta.go` - Metadata management
- `pkg/deploy/binary_manager.go` - Binary downloads and caching
- `pkg/deploy/deploy.go` - Deployment with per-version directories

### Binary Path Management Architecture

**CRITICAL DESIGN RULE**: All binary paths MUST be absolute paths, never relative. Never rely on shell PATH environment variable.

**Status**: ✅ **COMPLETE** - Centralized binary path construction with absolute path enforcement

#### Core Principles

1. **Single Source of Truth**: `BinaryManager.GetBinPathWithVariant()` is the ONLY place that constructs binary paths
2. **Absolute Paths Always**: All references to MongoDB binaries (mongod, mongos, mongosh, mongo) use full absolute paths
3. **Platform Detection**: Use `deploy.GetCurrentPlatform()` for consistent runtime platform info

#### Binary Path Format

All binary paths follow this format:
```
{storageDir}/packages/{variant}-{version}-{os}-{arch}/bin/{binary}
```

**Example:**
```
/Users/user/.mup/storage/packages/mongo-7.0.0-darwin-arm64/bin/mongod
/Users/user/.mup/storage/packages/mongo-7.0.0-darwin-arm64/bin/mongosh
/Users/user/.mup/storage/packages/percona-7.0.0-linux-amd64/bin/mongod
```

#### Implementation

**1. BinaryManager.GetBinPathWithVariant()** (`pkg/deploy/binary_manager.go:142-176`)
- Returns absolute path to MongoDB binaries for a specific version/variant/platform
- Handles automatic download if binaries not cached locally
- Used by all deployment, upgrade, and management operations

**2. GetCurrentPlatform()** (`pkg/deploy/binary_manager.go:34-40`)
```go
// GetCurrentPlatform returns the platform for the current runtime environment
func GetCurrentPlatform() Platform {
    return Platform{
        OS:   runtime.GOOS,
        Arch: runtime.GOARCH,
    }
}
```

**3. Cluster Deploy Integration** (`cmd/mup/cluster.go:165-172`)
- Deploy command uses BinaryManager to get versioned bin path
- Eliminates hardcoded path construction
- Ensures supervisor configs reference correct binaries

**Before (incorrect):**
```go
binPath := filepath.Join(storageDir, "packages")  // Wrong - not versioned!
```

**After (correct):**
```go
bm, err := deploy.NewBinaryManager()
platform := deploy.GetCurrentPlatform()
binPath, err := bm.GetBinPathWithVariant(version, variant, platform)
// Returns: ~/.mup/storage/packages/mongo-7.0.0-darwin-arm64/bin
```

**4. Connection Command Generation** (`pkg/operation/handlers.go:1498-1505`)
- Metadata includes absolute path to mongosh/mongo shell
- Users can directly execute connection commands without PATH setup

```go
// Determine which shell to use
shell := "mongosh"
if version < "4.0" {
    shell = "mongo"
}
// Use absolute path to shell binary
shellPath := filepath.Join(binPath, shell)
metadata.ConnectionCommand = fmt.Sprintf("%s mongodb://%s:%d", shellPath, node.Host, node.Port)
```

#### Files Modified (2025-11-27)

1. **pkg/deploy/binary_manager.go**
   - Added `GetCurrentPlatform()` helper function
   - Centralized platform detection logic

2. **cmd/mup/cluster.go**
   - Replaced hardcoded binary path with `BinaryManager.GetBinPathWithVariant()`
   - Fixed supervisor config generation to use versioned paths

3. **pkg/operation/handlers.go**
   - Modified `SaveMetadataHandler` to use absolute path for connection commands
   - Fixed mongosh/mongo command generation

#### Rationale

**Problem Solved**: Previously, binary paths were constructed inconsistently across the codebase:
- Deploy command hardcoded `~/.mup/storage/packages` (missing version!)
- Supervisor configs pointed to non-existent binaries
- Connection commands used relative paths ("mongosh") that failed when not in PATH

**Solution**: Centralize all path construction in BinaryManager with these guarantees:
- ✅ All paths include version/variant/platform (e.g., `mongo-7.0.0-darwin-arm64/bin`)
- ✅ All paths are absolute (never rely on shell PATH)
- ✅ Single source of truth eliminates duplication and bugs
- ✅ Automatic download handling when binaries not cached

#### Testing

Verified end-to-end deployment workflow:
```bash
# Deploy 3-node replica set
./bin/mup cluster deploy test-apply /tmp/test-apply-cluster.yaml --version 7.0.0 --auto-approve

# Result:
# ✅ Binary download: MongoDB 7.0.0
# ✅ Supervisor startup with correct binary path
# ✅ All 3 mongod processes running (ports 29000-29002)
# ✅ Replica set initialization
# ✅ Primary election successful

# Connect to cluster (using absolute path to mongosh)
./bin/mup cluster connect test-apply
# Executing: /Users/user/.mup/storage/packages/mongo-7.0.0-darwin-arm64/bin/mongosh mongodb://localhost:29000
# ✅ Connected successfully
```

#### Related Requirements

While not formally tracked in EARS specs (predates specification work), this implements critical requirements:
- Binary path construction must be centralized (single source of truth)
- All binary references must use absolute paths (no PATH dependency)
- Platform detection must be consistent across operations
- Path construction must match binary download format

### Path Management Architecture (pkg/paths)

**EARS Specification**: `docs/specs/path-management-requirements.md` (REQ-PM-001 through REQ-PM-028)

The `pkg/paths` package provides centralized, reusable abstractions for folder structure management across all operations (deploy, upgrade, import). This eliminates duplication and ensures consistency.

#### Core Components

**1. PathResolver Interface** (REQ-PM-001)

The PathResolver provides a unified interface for path resolution across deployment modes:

```go
type PathResolver interface {
    DataDir(host string, port int) (string, error)
    LogDir(nodeType, host string, port int) (string, error)
    ConfigDir(nodeType, host string, port int) (string, error)
    BinDir() (string, error)
}
```

**Implementations**:
- `LocalPathResolver` (REQ-PM-002): For local/playground deployments, resolves all paths relative to `~/.mup/storage/clusters/<name>/`

**2. ClusterLayout** (REQ-PM-009 to REQ-PM-015)

Manages version directories and symlinks for the cluster filesystem structure:

```go
layout := paths.NewClusterLayout(clusterDir)

// Version management
versionDir := layout.VersionDir("7.0.0")  // ~/.mup/.../v7.0.0
binDir := layout.BinDir("7.0.0")          // ~/.mup/.../v7.0.0/bin

// Data directories (version-independent)
dataDir := layout.DataDir()                           // ~/.mup/.../data
nodeDataDir := layout.NodeDataDir("localhost", 27017) // ~/.mup/.../data/localhost-27017

// Per-process directories (version-specific)
processDir := layout.ProcessDir("7.0.0", "mongod", 27017)  // ~/.mup/.../v7.0.0/mongod-27017
configDir := layout.ConfigDir("7.0.0", "mongod", 27017)    // ~/.mup/.../v7.0.0/mongod-27017/config
logDir := layout.LogDir("7.0.0", "mongod", 27017)          // ~/.mup/.../v7.0.0/mongod-27017/log

// Symlink management (REQ-PM-012 to REQ-PM-015)
currentLink := layout.CurrentLink()      // ~/.mup/.../current
nextLink := layout.NextLink()            // ~/.mup/.../next  (during upgrade)
previousLink := layout.PreviousLink()    // ~/.mup/.../previous (for rollback)
```

**3. TiUP Compliance** (REQ-PM-003 to REQ-PM-008) — withdrawn

`RemotePathResolver`, which implemented TiUP path conventions for remote hosts, was removed on 2026-11-20 along with remote deployment. Local clusters derive every path from the cluster directory.

**4. Test Simulation Harness** (REQ-PM-023)

The `PathSimulator` enables fast unit testing of path logic without filesystem I/O:

```go
sim := paths.NewPathSimulator()
sim.MkdirAll("/path/to/dir")
sim.Symlink("target", "/path/to/link")
sim.IsDir("/path/to/dir")        // true
sim.IsSymlink("/path/to/link")   // true
```

Tests execute in <100ms, validating path resolution logic independently from actual file operations.

#### Process Directory Naming (REQ-PM-018 to REQ-PM-020)

- **mongod**: `mongod-<port>` (e.g., `mongod-27017`)
- **mongos**: `mongos-<port>` (e.g., `mongos-27016`)
- **config**: `config-<port>` (e.g., `config-27019`)

#### Design Principles

1. **Single Source of Truth** (REQ-PM-021): All path logic centralized in `pkg/paths/`
2. **Version Independence**: Data directories shared across versions (REQ-PM-011, REQ-PM-016)
3. **Version Isolation**: Config/log/bin directories per-version (REQ-PM-010)
4. **TDD-First**: Comprehensive test coverage with EARS traceability (REQ-PM-024 to REQ-PM-026)
5. **Fast Testing**: Simulation harness enables sub-second test execution (REQ-PM-023)

#### Migration Status

- ✅ **pkg/deploy**: Migrated to use PathResolver and ClusterLayout (REQ-PM-022)
- 🔄 **pkg/upgrade**: Planned migration to use PathResolver and ClusterLayout

#### Files

- `pkg/paths/resolver.go` - PathResolver interface and implementations
- `pkg/paths/layout.go` - ClusterLayout for directory management
- `pkg/paths/simulator.go` - Test harness for path validation
- `pkg/paths/resolver_test.go` - PathResolver unit tests (REQ-PM-024)
- `pkg/paths/layout_test.go` - ClusterLayout integration tests (REQ-PM-025)
- `pkg/paths/tiup_compliance_test.go` - TiUP convention compliance tests (REQ-PM-026)
- `docs/specs/path-management-requirements.md` - EARS requirements specification

## Local-Only Safety (2026-11-20)

Spec: `docs/specs/local-only-safety-requirements.md` (LOCAL-001 to LOCAL-008).

- ✅ **Destroy** (`pkg/cluster/destroy.go`) - LOCAL-001 to LOCAL-003. Destroy only removes paths inside the cluster directory; `--keep-data` preserves `data/`.
- ✅ **Metadata paths** (`pkg/operation/handlers.go` `SaveMetadataHandler`) - LOCAL-004. Node paths are resolved through `paths.LocalPathResolver`.
- ✅ **Remote rejection and validation** (`pkg/deploy/planner.go`, `pkg/topology/topology.go`) - LOCAL-005 to LOCAL-007. `GeneratePlan` rejects non-local hosts and calls `Topology.Validate()` after port allocation.
- ✅ **Simulation purity** (`pkg/operation/simulation.go`, `cmd/mup/cluster.go` `runSimulatedDeploy`) - LOCAL-008. Handlers with side effects outside the `Executor` interface short-circuit under simulation; the CLI skips plan save and locking and keeps apply state in a temp directory.
- ✅ **Platform detection** - download and upgrade paths use `deploy.GetCurrentPlatform()` instead of a hardcoded `darwin/arm64`.
- ✅ **Percona template selection** (`pkg/template/manager.go`) - LOCAL-009.
- ✅ **Health verification** (`VerifyHealthHandler`, `pkg/deploy/planner.go`) - LOCAL-010. The planner passes every node port; an empty port list fails.
- ✅ **Supervisor state** (`pkg/supervisor/status.go`) - LOCAL-011. `ProcessState` enum with case-insensitive parsing; used by cluster, health and monitoring.
- ✅ **Start reporting** (`pkg/cluster/manager.go` `nodesNotRunning`) - LOCAL-012.
- ✅ **Resume** (`pkg/apply/applier.go`, `mup cluster resume`) - LOCAL-013 to LOCAL-016. The state manager is rooted at the cluster directory, so state lives in `<cluster>/state` and plans in `<cluster>/plans`.
- ✅ **Locking** (`pkg/apply/lock.go`, `mup cluster unlock`) - LOCAL-017 to LOCAL-019. Acquisition is serialized with `flock` on `cluster.lock.guard`; locks record hostname and PID for staleness checks.
- ✅ **Storage location** (`pkg/paths/storage.go`) - LOCAL-020. `MUP_STORAGE_DIR` overrides `~/.mup/storage`; the e2e suite uses it to isolate itself and links the real binary caches in.
- ✅ **Start/stop ordering** (`pkg/cluster/manager.go` `nodeGroupsForStart`) - LOCAL-021.
- ✅ **Member options** (`pkg/operation/replica_set_members.go`, `pkg/deploy/planner.go`) - LOCAL-022.
- ✅ **Binary cache** (`pkg/deploy/binary_cache.go`) - LOCAL-023 to LOCAL-025. Downloads verify the SHA-256 from MongoDB's `full.json`, extraction rejects path traversal, packages are staged and published by rename, and archive downloads have a 30 minute timeout. Percona and mongosh downloads have no published checksum wired in and are not verified.
- ✅ **Supervisor port check** (`pkg/operation/simulation.go` `ensureSupervisorPortFree`) - LOCAL-026. The port is still derived from a hash of the directory; a collision is now reported instead of failing obscurely.
- ✅ **Monitoring** (`pkg/monitoring/dashboards.go`, `pkg/cluster/health/health.go`) - LOCAL-027, LOCAL-028. Dashboards are embedded with `go:embed`; health checks read ports from metadata.
- ✅ Removed remaining remote-mode code: `RemotePathResolver` and its TiUP compliance tests, and the `"remote"` deploy-mode branches. `meta.DeployModeLocal` is the only mode. The `isLocal` flags in `pkg/deploy` and `pkg/upgrade` are now always true and remain to be folded away.
- ✅ **CLI** - `mup plan list|show` (`cmd/mup/plan.go`) and `mup lock list|show|cleanup|release|force-unlock` (`cmd/mup/lock.go`).
- ✅ **E2E isolation** - e2e tests set `MUP_STORAGE_DIR`, link the developer's binary caches in, use free ports, and clean up the cluster they deployed.
- ✅ Removed dead code: `pkg/playground`, root `test_supervisor_config.go`, the `ssh_port` topology field.
- ⏳ Known gap: `cluster deploy --simulate` still resolves (and may download) MongoDB binaries before planning.
- ❌ SSH executor, remote-mode CLI flags, `ssh_port` and `RemotePathResolver` removed.

## Runtime config (2026-12-07)

Spec: `docs/specs/local-only-safety-requirements.md` (LOCAL-046 to LOCAL-050).

- ✅ **Render** (`pkg/template/runtime_config.go`) - LOCAL-046. `ApplyRuntimeConfig` deep-merges a node's `runtime_config` into the rendered config file. Called by the plan/apply `generate_config` handler (`pkg/operation/handlers.go`, parameter `runtime_config` set by `pkg/deploy/planner.go`) and by `Deployer.Generate*Config` (`pkg/deploy/deploy.go`; playground and upgrade regeneration). Nodes without `runtime_config` get the template output unchanged; for nodes with it, settings the overrides do not touch keep the template's text and comments.
- ✅ **Precedence** (`pkg/topology/runtime_config.go`) - LOCAL-047. Global and node `runtime_config` merge at every level when the topology file is parsed; the node wins.
- ✅ **Validation** (`pkg/topology/runtime_config.go`) - LOCAL-048. `Topology.Validate` rejects unknown top-level sections, sections that are not string-keyed mappings, and keys mup manages. `deploy.ApplyRuntimeConfig` repeats the check at render time, because upgrade reads the topology from cluster metadata without validating it.
- ✅ **Mongos** (`pkg/topology/runtime_config.go`) - LOCAL-049. `storage`, `replication` and `snmp` from the global `runtime_config` are not handed to mongos nodes; a mongos node naming one is rejected. Null values and `<<` keys are rejected everywhere (LOCAL-048).
- ✅ **Upgrade preflight** (`pkg/upgrade/local.go`) - LOCAL-050. `ValidatePrerequisites` checks the `runtime_config` stored in `meta.yaml` before anything changes.
- ⏳ Known gap: `meta.yaml` written before this change holds a `runtime_config` that was never applied, merged the old shallow way (a node's section replaced the global one, and mongos nodes inherited every global section). An upgrade of such a cluster applies it for the first time, or stops at the preflight if it is invalid (for example a mongos node that inherited `storage`). Every generate-config operation now carries a `runtime_config` parameter, `null` when unset.
- Tests: `pkg/template/runtime_config_test.go`, `pkg/topology/runtime_config_test.go`, `pkg/operation/runtime_config_test.go`, `pkg/deploy/runtime_config_test.go`, `pkg/upgrade/runtime_config_test.go`, e2e `test/e2e/runtime_config_test.go` (deploys a single-node replica set and reads `getParameter`).
- Example: `runtime_config: {setParameter: {enableTestCommands: 1}}` under `global` or a node enables failpoints and test commands.

## Follow-up work (2026-11-20)

- ✅ **Handler phases** (`pkg/operation/executor.go`) - LOCAL-030, LOCAL-031. `IsComplete` and `PostHook` are now called. Config generators always regenerate; `start_process` and `start_supervisor` check the supervisor, so a resume no longer trips `port_available` on its own processes.
- ✅ **Plan integrity** (`pkg/plan/integrity.go`) - LOCAL-032, LOCAL-033. `mup cluster resume` and `mup plan apply` load plans through `LoadVerifiedPlan`.
- ✅ **CLI** - `mup plan validate|apply` (`cmd/mup/plan.go`), `mup state show|logs|checkpoints` (`cmd/mup/state.go`), `mup cluster upgrade --rollback`.
- ✅ **Rollback** (`pkg/upgrade/rollback.go`) - UPGSAFE-014.
- ✅ **Replication lag gate** (`pkg/upgrade/safety.go` `checkReplicationLag`) - UPGSAFE-013.
- ✅ **Config server directories** (`pkg/upgrade/local.go` `createProcessLogDirs`, `pkg/supervisor/config.go`) - UPGSAFE-012, LOCAL-029. Found by a live sharded upgrade: the new version's config servers went FATAL because their log directory was created as `mongod-<port>`.
- ✅ **Download checksums** (`pkg/mongo/shell_checksums.go`, `pkg/deploy/binary_manager.go`) - LOCAL-034, LOCAL-035, LOCAL-038. Percona `.deb` packages are fetched over HTTPS and must match the SHA-256 in the apt `Packages` index; an unlisted package is refused. (Every package in the pool is listed: 217 of 217 checked across the 3.6 to 8.0 series.)
- ✅ **Member readiness** (`pkg/operation/member_readiness.go`) - LOCAL-039. Replica set initiation waits for every member to answer instead of relying on a fixed sleep; found as an intermittent e2e failure under load.
- ✅ **Monitoring** (`pkg/monitoring/container_names.go`, `pkg/monitoring/exporters`) - LOCAL-036, LOCAL-037.
- ✅ **Bounded supervisor calls** (`pkg/executor/local.go` `ExecuteContext`, `pkg/operation/simulation.go`) - LOCAL-042. Added as a safeguard. The e2e stall that prompted it turned out to be the version index download (below): the deploy command spent most of its five-minute test budget fetching the index before it started any process.
- ✅ **Version index** (`pkg/deploy/binary_manager.go` `getMongoDBVersions`) - LOCAL-043. A cached exact version no longer triggers the 51 MB `full.json` download; the fetch has a timeout and falls back to a stale copy. This was the cause of intermittent multi-minute stalls: every run against fresh storage fetched the index with no timeout.
- ✅ **`.deb` unpacking** (`pkg/deploy/deb_archive.go`) - LOCAL-044. Reads the ar container in Go instead of calling `ar` (absent on a stock Ubuntu image) and takes only `usr/bin` executables; packages also ship `/etc/init.d/mongod` and similar, which previously overwrote one another by file name. Verified by `TestPerconaDebFallback_RealRepository` (build tag `integration`) run in an Ubuntu 22.04 container against the live repository.
- ✅ **mongosh 2.5.1 checksums** verified against the publisher (PGP signature for Linux archives, Apple Developer ID signature for macOS binaries); see `pkg/mongo/shell_checksums.go`.
- ✅ **Health check waits** (`pkg/operation/handlers.go` `waitForPortsListening`) - LOCAL-045. The final health check polls for up to two minutes instead of looking once; a node can be RUNNING under its supervisor shortly before it opens its port.
- ✅ **Partial deployments** (`pkg/cluster/destroy.go`) - LOCAL-040. `cluster destroy` works on a cluster whose deploy failed before metadata was saved, stopping its supervisors first.
- ✅ **E2E coverage** (`test/e2e/plan_apply_rollback_test.go`) - `TestPlanApply` and `TestUpgradeRollback` run against real clusters.
- ✅ **Percona `.deb` fallback** (`pkg/deploy/binary_manager.go` `usesLegacyShellPackage`) - LOCAL-041. It no longer demands a mongosh package that does not exist in the server package directory for 5.0+. Covered by unit tests against a fake repository and by the real-repository integration test.

## Upgrade Safety (2026-11-20)

Spec: `docs/specs/upgrade-safety-requirements.md` (UPGSAFE-001 to UPGSAFE-014).

- ✅ **Replica set upgrade loop** (`pkg/upgrade/replica_set_upgrade.go`) - UPGSAFE-005, UPGSAFE-006. `replicaSetUpgrade.execute` waits for the set to settle and re-reads roles before every node. Live state is reached through the `replicaSetProbe` interface so ordering is unit-tested with a fake.
- ✅ **Health evaluation** (`pkg/upgrade/safety.go`) - UPGSAFE-001. Arbiters count as healthy; shared by preflight and the upgrade loop.
- ✅ **Version verification** (`pkg/upgrade/verify_version.go`) - UPGSAFE-007. `VerifyNodeVersion` runs `buildInfo` against the restarted node.
- ✅ **Balancer** (`pkg/upgrade/balancer.go`) - UPGSAFE-008. `balancerGuard` pauses and restores; the flag lives in `upgrade-state.yaml`.
- ✅ **Prompts** - UPGSAFE-002, UPGSAFE-003. Failover and resume confirmations honour `--prompt-level none`; "pause" at the FCV prompt pauses.
- ✅ **Skipped nodes** - UPGSAFE-004. `PostUpgradeTasks` refuses to finish.
- ✅ **Resume** (`pkg/upgrade/resume.go`) - UPGSAFE-009, UPGSAFE-010. Failed upgrades are recorded and resumable; binaries are installed by rename.
- ✅ **Failure hook** (`pkg/upgrade/upgrade.go` `handleUpgradeFailure`) - UPGSAFE-011. Fires for any failed phase, not only pre-flight.
- ✅ **Config server program names** - config servers are upgraded as `config-<port>`, matching their supervisor program (was `mongod-<port>`, which failed at the first stop).
- ✅ `mup cluster upgrade --timeout` (default 12h) replaces the reused 30m deploy timeout.
- ⏳ Not addressed: the `next` symlink is still removed when an upgrade stops (a resume recreates it); upgrade orchestration has no automated test against a live cluster.

## Import Command (removed)

`mup cluster import` and `pkg/import` were removed on 2026-11-20: mup is local-only and no longer takes over existing systemd-managed clusters. The IMP-* requirements are withdrawn.

## Plan-Only Testing Framework

**EARS Specification**: `docs/specs/simulation-testing-requirements.md` (REQ-SIM-001 through REQ-SIM-050)

**Status**: ✅ **PHASE 1 COMPLETE** - Core plan-only framework implemented and tested

### Overview

The Plan-Only Testing Framework enables fast, token-efficient testing and preview of CLI commands without modifying the filesystem, starting processes, or making network calls. It serves dual purposes:

1. **User-Facing Plan Preview**: `--plan-only` flag for comprehensive operation preview without execution
2. **Developer Testing Harness**: Enable TDD with instant feedback and deterministic results

### Key Benefits

- **100x Faster**: Millisecond execution vs minutes for actual operations
- **40x Token Reduction**: Concise output vs verbose actual execution logs
- **Zero Side Effects**: No filesystem changes, process starts, or network calls
- **Deterministic**: Same input always produces same output
- **Complete Coverage**: All cluster operations supported (deploy, upgrade, scale-out, etc.)

### Architecture

```
┌─────────────────────┐
│   CLI Command       │
│   with --plan-only  │
└──────────┬──────────┘
           │
           ▼
┌─────────────────────────────────────┐
│     Executor Factory                │
│  if planOnly:                       │
│    return PlanOnlyExecutor          │
│  else:                              │
│    return LocalExecutor/SSHExecutor │
└──────────┬──────────────────────────┘
           │
           ▼
┌─────────────────────────────────────┐
│   PlanOnlyExecutor                  │
│   implements Executor interface     │
└──────────┬──────────────────────────┘
           │
           ├──→ FilesystemSimulator (in-memory filesystem)
           ├──→ ProcessSimulator (simulated process state)
           ├──→ NetworkSimulator (simulated SSH/HTTP)
           └──→ PlanOnlyState (operation tracking)
```

### Core Components

#### 1. PlanOnlyExecutor (REQ-SIM-016, REQ-SIM-017)

Implements the `Executor` interface transparently:

```go
type PlanOnlyExecutor struct {
    fs      *FilesystemSimulator   // REQ-SIM-004 to REQ-SIM-007
    proc    *ProcessSimulator      // REQ-SIM-008 to REQ-SIM-011
    net     *NetworkSimulator      // REQ-SIM-012 to REQ-SIM-015
    state   *PlanOnlyState         // REQ-SIM-002
    config  *PlanOnlyConfig        // REQ-SIM-018, REQ-SIM-041 to REQ-SIM-043
}

// All Executor interface methods record operations without side effects
func (e *PlanOnlyExecutor) Execute(ctx context.Context, host, command string) (string, error)
func (e *PlanOnlyExecutor) CreateDirectory(ctx context.Context, host, path string, mode os.FileMode) error
func (e *PlanOnlyExecutor) UploadFile(ctx context.Context, host, local, remote string) error
// ... etc
```

#### 2. FilesystemSimulator (REQ-SIM-004 to REQ-SIM-007)

In-memory filesystem supporting:
- Directory creation/deletion
- File read/write/delete
- Symlink creation
- Permission tracking
- Existence checks based on plan-only state
- Real file reads (for input files like topology.yaml)

```go
type FilesystemSimulator struct {
    files       map[string]*SimulatedFile
    directories map[string]*SimulatedDirectory
    symlinks    map[string]string
    operations  []FilesystemOperation
}
```

#### 3. ProcessSimulator (REQ-SIM-008 to REQ-SIM-011)

Simulated process lifecycle:
- Start/stop/restart/kill operations recorded
- Process state tracking (running, stopped, failed)
- Instant readiness checks (no actual waiting)
- Status queries based on plan-only state

```go
type ProcessSimulator struct {
    processes   map[string]*SimulatedProcess
    operations  []ProcessOperation
}

type SimulatedProcess struct {
    PID         int
    Command     string
    Args        []string
    State       ProcessState  // running, stopped, failed
    StartTime   time.Time
    Host        string
}
```

#### 4. NetworkSimulator (REQ-SIM-012 to REQ-SIM-015)

Simulated network operations:
- SSH connections always succeed
- SSH commands return configurable responses
- File transfers recorded without actual transfer
- HTTP requests return mock responses

```go
type NetworkSimulator struct {
    connections map[string]*SimulatedConnection
    operations  []NetworkOperation
    responses   map[string]string  // command -> response mapping
}
```

#### 5. PlanOnlyConfig (REQ-SIM-041 to REQ-SIM-043)

Configuration for plan-only scenarios:

```yaml
# plan-only-scenario.yaml
planOnly:
  # Preconfigured responses for commands
  responses:
    "mongod --version": "db version v7.0.5"
    "systemctl status mongod": "active (running)"

  # Preconfigured failures
  failures:
    - operation: "upload_file"
      target: "/etc/mongod.conf"
      error: "permission denied"

  # Preconfigured filesystem state
  filesystem:
    existing_files:
      - /var/lib/mongodb/data
      - /etc/systemd/system/mongod.service

  # Preconfigured process state
  processes:
    running:
      - command: mongod
        port: 27017
        host: localhost
```

### Integration with Plan/Apply

Plan-only mode integrates seamlessly with plan/apply system:

```go
// REQ-SIM-019, REQ-SIM-020, REQ-SIM-021
func DeployCommand(cmd *cobra.Command, args []string) error {
    var executor executor.Executor

    if planOnlyFlag {
        // Use plan-only executor
        config := planonly.LoadConfig(planOnlyScenario)
        executor = planonly.NewExecutor(config)
    } else {
        // Use real executor
        if sshHost != "" {
            executor = ssh.NewExecutor(sshHost, sshPort, sshKey)
        } else {
            executor = local.NewExecutor()
        }
    }

    // Rest of command logic unchanged - works with any Executor
    planner := deploy.NewPlanner(executor)
    plan, err := planner.GeneratePlan(topology)

    if planOnlyFlag {
        // Skip infrastructure validation in plan-only mode
        plan.SkipInfrastructureChecks = true
    }

    applier := apply.NewApplier(plan, executor)
    state, err := applier.Apply(ctx)

    if planOnlyFlag {
        // Output plan-only report
        planonly.PrintReport(executor.(*planonly.PlanOnlyExecutor))
    }

    return err
}
```

### Command Usage

#### User-Facing Plan Preview

```bash
# Preview deploy operation
mup cluster deploy prod-cluster topology.yaml --version 7.0 --plan-only

# Preview upgrade operation
mup cluster upgrade prod-cluster --version 8.0 --plan-only


# Output:
# [PLAN-ONLY] Planning deployment for cluster: prod-cluster
# [PLAN-ONLY] Phase 1/4: Prepare
# [PLAN-ONLY]   Would create directories on 3 hosts
# [PLAN-ONLY]   Would download MongoDB 7.0.5 (120MB)
# [PLAN-ONLY]   Would upload 3 configuration files
# [PLAN-ONLY] Phase 2/4: Deploy
# [PLAN-ONLY]   Would start 3 mongod processes
# [PLAN-ONLY]   Would wait for processes ready
# [PLAN-ONLY] Summary: 8 operations would be executed
# [PLAN-ONLY] Estimated time: 2m 30s
```

#### Developer Testing Harness

```go
// REQ-SIM-023, REQ-SIM-024, REQ-SIM-025
func TestDeployReplicaSet(t *testing.T) {
    // Create plan-only executor
    planConfig := planonly.NewConfig()
    planConfig.SetResponse("mongod --version", "db version v7.0.5")
    executor := planonly.NewExecutor(planConfig)

    // Test deploy logic
    planner := deploy.NewPlanner(executor)
    plan, err := planner.GeneratePlan(topology)
    require.NoError(t, err)

    applier := apply.NewApplier(plan, executor)
    state, err := applier.Apply(context.Background())
    require.NoError(t, err)

    // Verify operations
    ops := executor.GetOperations()
    assert.Len(t, ops, 10)
    assert.Equal(t, "create_directory", ops[0].Type)
    assert.Equal(t, "start_process", ops[5].Type)

    // Test completes in milliseconds vs minutes
}
```

#### Scenario-Based Testing

```bash
# Test failure scenario
mup cluster deploy test-cluster topology.yaml --version 7.0 \
  --plan-only \
  --plan-scenario ./test-scenarios/port-conflict.yaml

# port-conflict.yaml
planOnly:
  failures:
    - operation: start_process
      port: 27018
      error: "port already in use"
```

### Output Formats

#### Concise Output (REQ-SIM-028, REQ-SIM-037)

```
[PLAN-ONLY] Deploy Plan for cluster: test-cluster
[PLAN-ONLY] MongoDB Version: 7.0.5
[PLAN-ONLY] Topology: 3-node replica set

[PLAN-ONLY] Operations Summary:
[PLAN-ONLY]   Create directories: 9
[PLAN-ONLY]   Upload files: 6
[PLAN-ONLY]   Start processes: 3
[PLAN-ONLY]   Initialize replica set: 1
[PLAN-ONLY]   Total: 19 operations

[PLAN-ONLY] Resource Requirements:
[PLAN-ONLY]   Hosts: 3
[PLAN-ONLY]   Ports: 27017-27019
[PLAN-ONLY]   Disk: 10GB per host
[PLAN-ONLY]   Download: 120MB

[PLAN-ONLY] Estimated Duration: 2m 45s
```

#### Verbose Output (REQ-SIM-049)

```bash
mup cluster deploy test-cluster topology.yaml --plan-only --plan-verbose

# Output includes every operation:
[PLAN-ONLY] [00:00.001] create_directory(host=node1, path=/data/mongodb, mode=0755)
[PLAN-ONLY] [00:00.002] create_directory(host=node1, path=/var/log/mongodb, mode=0755)
[PLAN-ONLY] [00:00.003] upload_file(host=node1, local=mongod, remote=/opt/mongodb/bin/mongod)
[PLAN-ONLY] [00:00.004] generate_config(host=node1, template=mongod.conf.tmpl, output=/etc/mongod.conf)
# ... etc
```

#### Detailed Report (REQ-SIM-022)

```bash
mup cluster deploy test-cluster topology.yaml --plan-only --plan-output report.json

# report.json contains:
{
  "plan_only_id": "plan-abc123",
  "command": "deploy",
  "cluster_name": "test-cluster",
  "duration_ms": 145,
  "operations": [
    {
      "id": "op-001",
      "type": "create_directory",
      "target": {"host": "node1", "path": "/data/mongodb"},
      "result": "success",
      "timestamp": "2025-11-25T10:30:00Z"
    },
    // ... all operations
  ],
  "filesystem_changes": {
    "directories_created": 9,
    "files_written": 6,
    "symlinks_created": 2
  },
  "process_changes": {
    "processes_started": 3
  },
  "network_operations": {
    "ssh_connections": 3,
    "ssh_commands": 15,
    "file_transfers": 6
  }
}
```

### Performance Characteristics

| Metric | Actual Execution | Plan-Only Mode | Improvement |
|--------|------------------|----------------|-------------|
| Deploy Time | 2-5 minutes | 50-200ms | 600-6000x |
| Upgrade Time | 5-15 minutes | 100-500ms | 1800-9000x |
| Import Time | 1-3 minutes | 30-100ms | 1800-6000x |
| Memory Usage | Variable | <100MB | Constant |
| Output Tokens | 2000-5000 | 50-100 | 40x reduction |
| Network Calls | 50-200 | 0 | N/A |
| File I/O Ops | 100-500 | 0-10 | Near zero |

### Design Decisions

1. **Executor Interface Reuse** (REQ-SIM-045): PlanOnlyExecutor implements same interface as real executors, enabling transparent substitution with zero code changes in commands.

2. **In-Memory State** (REQ-SIM-006): All plan-only state kept in memory for speed (<5 second execution), with optional JSON export for debugging (REQ-SIM-022).

3. **Real Input Files** (REQ-SIM-007): Plan-only mode can read actual files (topology.yaml, configs) but never writes output, enabling realistic testing with real configurations.

4. **Configurable Behaviors** (REQ-SIM-018, REQ-SIM-042): Scenarios allow customizing responses and failures to test edge cases.

5. **Dry-Run Deprecation** (REQ-SIM-046-COMPAT, REQ-SIM-047-COMPAT): `--dry-run` becomes alias for `--plan-only` with deprecation warning, maintaining backwards compatibility.

6. **Fail-Slow Default** (REQ-SIM-029): Plan-only mode continues after errors to report all issues, but tests can opt into fail-fast.

7. **Default Responses** (REQ-SIM-043): Sensible defaults for common operations (mongod --version, systemctl status) enable zero-config plan-only mode.

### Package Structure

```
pkg/planonly/
  executor.go        - PlanOnlyExecutor implementation (REQ-SIM-016)
  filesystem.go      - FilesystemSimulator (REQ-SIM-004 to REQ-SIM-007)
  process.go         - ProcessSimulator (REQ-SIM-008 to REQ-SIM-011)
  network.go         - NetworkSimulator (REQ-SIM-012 to REQ-SIM-015)
  state.go           - PlanOnlyState tracking (REQ-SIM-002)
  config.go          - PlanOnlyConfig loading (REQ-SIM-041 to REQ-SIM-043)
  reporter.go        - Output formatting (REQ-SIM-028, REQ-SIM-030)
  scenario.go        - Scenario file parsing
  executor_test.go   - Unit tests for executor
  integration_test.go - Full command plan-only tests

pkg/executor/
  interface.go       - Executor interface (unchanged)
  factory.go         - Factory supporting plan-only mode
```

### Testing Workflow

```bash
# 1. Write failing test
func TestDeployReplicaSet(t *testing.T) {
    executor := planonly.NewExecutor(planonly.NewConfig())
    // ... test logic
}

# 2. Run test (instant feedback)
go test -v ./pkg/deploy/...
# PASS: TestDeployReplicaSet (0.05s)

# 3. Preview with real topology
mup cluster deploy test topology.yaml --plan-only

# 4. Execute actual deployment
mup cluster deploy test topology.yaml --auto-approve
```

### Future Enhancements

**Phase 2**:
- Time travel: Rewind and replay simulation from any point
- Chaos engineering: Inject random failures to test resilience
- Performance modeling: Predict actual execution time

**Phase 3**:
- Interactive mode: Step through operations one at a time
- Visual state inspector: GUI showing simulated filesystem/process state
- Diff viewer: Compare simulation results across versions

### Implementation Status

**Phase 1: COMPLETE** ✅
- ✅ Core PlanOnlyExecutor implementing Executor interface (REQ-SIM-016, REQ-SIM-017)
- ✅ FilesystemSimulator with in-memory state (REQ-SIM-004 to REQ-SIM-007)
- ✅ ProcessSimulator with lifecycle tracking (REQ-SIM-008 to REQ-SIM-011)
- ✅ NetworkSimulator with configurable responses (REQ-SIM-012 to REQ-SIM-015)
- ✅ PlanOnlyConfig with default responses (REQ-SIM-041 to REQ-SIM-043)
- ✅ Operation tracking and state management (REQ-SIM-002)
- ✅ Configurable failure injection (REQ-SIM-018, REQ-SIM-042)
- ✅ Plan-only reporter with summary output (REQ-SIM-028, REQ-SIM-030, REQ-SIM-037)
- ✅ --plan-only flag on deploy command (REQ-SIM-001)
- ✅ Comprehensive test suite (13/13 tests passing in 0.442s)
- ✅ Deterministic execution (REQ-SIM-023)
- ✅ Memory-efficient (REQ-SIM-035)

**Files Implemented:**
```
pkg/planonly/
  types.go         - Core types (PlanOnlyState, Operation, Process, etc.)
  config.go        - Configuration with defaults and failure injection
  executor.go      - PlanOnlyExecutor implementing Executor interface
  reporter.go      - Output formatting and summary reports
  executor_test.go - Comprehensive test suite (13 tests, all passing)

cmd/mup/cluster.go - Integration with deploy command
```

**Usage:**
```bash
# Preview deploy without changes
mup cluster deploy test-cluster topology.yaml --version 7.0 --plan-only

# Output:
# [PLAN-ONLY] Running in plan-only mode - no actual changes will be made
# [PLAN-ONLY] Summary Report
# [PLAN-ONLY] Operations: 19 operations would be executed
# [PLAN-ONLY] No actual changes were made to the system.
```

### Implementation Status - Phase 2

**Phase 2: COMPLETE** ✅
- ✅ YAML scenario file support (REQ-SIM-041, REQ-SIM-042)
- ✅ Scenario loading and parsing with error handling
- ✅ Scenario templates for common cases (port-conflict, permission-denied, disk-full, network-failure, existing-cluster)
- ✅ `--simulate-scenario` CLI flag for scenario files
- ✅ `--simulate-verbose` flag for detailed output (REQ-SIM-049)
- ✅ Verbose mode with operation-by-operation logging
- ✅ 5 example scenario files in `test-scenarios/`
- ✅ Scenario documentation and usage guide
- ✅ 19/19 tests passing (executor + scenario tests)

**Files Added:**
```
pkg/simulation/
  scenario.go      - Scenario loading, parsing, and templates
  scenario_test.go - Comprehensive scenario tests

test-scenarios/
  port-conflict.yaml       - Port already in use
  permission-denied.yaml   - Insufficient permissions
  disk-full.yaml           - No space left on device
  network-failure.yaml     - Connection failures
  existing-cluster.yaml    - Running cluster state
  README.md                - Scenario documentation
```

**New CLI Flags:**
```bash
--plan-scenario FILE  # Load test scenario from YAML
--plan-verbose        # Show detailed operation log
```

**Usage:**
```bash
# Use scenario for testing
mup cluster deploy test topology.yaml --version 7.0 \
  --plan-only \
  --plan-scenario test-scenarios/port-conflict.yaml

# Verbose mode for debugging
mup cluster deploy test topology.yaml --version 7.0 \
  --plan-only --plan-verbose
```

### MongoDB Driver Integration

**Status**: ✅ **COMPLETE** - MongoDB operation handlers now use MongoDB driver instead of mongosh

**Overview**: The `InitReplicaSetHandler` and `AddShardHandler` operation handlers have been updated to use the official MongoDB Go driver (`go.mongodb.org/mongo-driver`) for executing MongoDB commands. This provides:

1. **Native MongoDB Commands**: Uses `replSetInitiate` and `addShard` driver commands instead of mongosh shell
2. **Plan-Only Mode Support**: Automatically detects plan-only mode and returns simulated results without attempting MongoDB connections
3. **Idempotency**: Checks if operations are already completed before executing
4. **Error Handling**: Robust error handling for connection failures and race conditions

**Implementation Details:**

**InitReplicaSetHandler** (`pkg/operation/handlers.go:569-717`)
- Uses `client.Database("admin").RunCommand()` with `replSetInitiate` command
- Checks if replica set is already initialized via `replSetGetStatus`
- Connects directly to first member with `SetDirect(true)`
- In plan-only mode: Returns simulated success without connecting

```go
// Real execution
cmd := bson.D{
    {Key: "replSetInitiate", Value: bson.M{
        "_id":     rsName,
        "version": 1,
        "members": memberDocs,
    }},
}
err = client.Database("admin").RunCommand(initCtx, cmd).Err()

// Plan-only mode detection
execType := fmt.Sprintf("%T", exec)
isPlanOnly := strings.Contains(execType, "PlanOnly")
if isPlanOnly {
    return &apply.OperationResult{Success: true, ...}
}
```

**AddShardHandler** (`pkg/operation/handlers.go:730-867`)
- Uses `client.Database("admin").RunCommand()` with `addShard` command
- Checks if shard already exists via `listShards` command
- Connects to mongos (not direct connection)
- Requires `mongos_host` parameter for mongos connection
- In plan-only mode: Returns simulated success without connecting

```go
// Real execution
addShardCmd := bson.M{
    "addShard": connectionString,
}
err = client.Database("admin").RunCommand(initCtx, addShardCmd).Err()
```

**Files Modified:**
```
pkg/operation/handlers.go - Updated InitReplicaSetHandler and AddShardHandler
  - Added MongoDB driver imports (bson, mongo, options)
  - Added plan-only mode detection via executor type checking
  - Replaced TODO placeholders with actual MongoDB driver code
  - Added idempotency checks (replSetGetStatus, listShards)
```

**Files Added:**
```
pkg/operation/mongodb_handlers_test.go - Comprehensive test suite
  - TestInitReplicaSetHandler_Simulation
  - TestInitReplicaSetHandler_Validation
  - TestInitReplicaSetHandler_EmptyMembers
  - TestAddShardHandler_Simulation
  - TestAddShardHandler_Validation
  - All 5 tests passing (0.456s)
```

**Test Results:**
```bash
$ go test ./pkg/operation -v -run "MongoDB|InitReplicaSet|AddShard"
=== RUN   TestInitReplicaSetHandler_Simulation
  [SIMULATION] Would initialize replica set 'rs0' with 3 member(s)
--- PASS: TestInitReplicaSetHandler_Simulation (0.00s)
=== RUN   TestInitReplicaSetHandler_Validation
--- PASS: TestInitReplicaSetHandler_Validation (0.00s)
=== RUN   TestAddShardHandler_Simulation
  [SIMULATION] Would add shard 'shard1' to cluster via mongos localhost:27016
--- PASS: TestAddShardHandler_Simulation (0.00s)
=== RUN   TestAddShardHandler_Validation
--- PASS: TestAddShardHandler_Validation (0.00s)
=== RUN   TestInitReplicaSetHandler_EmptyMembers
--- PASS: TestInitReplicaSetHandler_EmptyMembers (0.00s)
PASS
ok  	github.com/zph/mup/pkg/operation	0.456s
```

**Plan-Only Integration:**
- Handlers detect plan-only mode by checking executor type name
- No actual MongoDB connection attempted in plan-only mode
- Plan-only executor still records operations implicitly through stdout
- Default responses configured in `pkg/planonly/config.go` for MongoDB commands

**Documentation:**
- See `docs/PLANONLY_MONGODB_OPERATIONS.md` for complete MongoDB operation plan-only flow
- See `test-scenarios/sharded-cluster-init.yaml` for example sharded cluster plan-only test

### Migration Path

1. **Phase 1**: ✅ COMPLETE - Core simulation framework (REQ-SIM-001 to REQ-SIM-026)
2. **Phase 2**: ✅ COMPLETE - Scenario files and verbose mode (REQ-SIM-027, REQ-SIM-041 to REQ-SIM-043, REQ-SIM-049)
3. **Phase 3**: PLANNED - Extend to upgrade command (REQ-SIM-038 to REQ-SIM-040)
4. **Phase 4**: PLANNED - Deprecate --dry-run, migrate all tests (REQ-SIM-044 to REQ-SIM-050)

### Files to Create

```
pkg/planonly/executor.go        - Core executor implementation
pkg/planonly/filesystem.go      - Filesystem simulation
pkg/planonly/process.go         - Process simulation
pkg/planonly/network.go         - Network simulation
pkg/planonly/state.go           - State tracking
pkg/planonly/config.go          - Configuration
pkg/planonly/reporter.go        - Output formatting
pkg/planonly/scenario.go        - Scenario loading
pkg/planonly/executor_test.go   - Unit tests
test-scenarios/                 - Example scenarios
  port-conflict.yaml
  permission-denied.yaml
  network-failure.yaml
```

### Integration Points

All commands updated to support plan-only mode:
- `cmd/mup/cluster.go` - Add --plan-only flag to all cluster commands
- `pkg/deploy/deploy.go` - Use executor factory
- `pkg/upgrade/upgrade.go` - Use executor factory
- All tests - Use PlanOnlyExecutor for fast, deterministic testing

---

## Plan/Apply Architecture

Mup implements a Terraform-inspired plan/apply workflow for all cluster-changing operations. This ensures predictability, recoverability, and auditability of all changes to MongoDB clusters.

### Design Principles

1. **Action-Oriented**: Plans describe operations to perform, not desired end state
2. **Runtime Flexibility**: Apply can adapt to conditions, not locked to static plan
3. **Loose Coupling**: Plan is guidance with safety checks at apply time
4. **Checkpoint Recovery**: Save progress after each major step for resumability
5. **Security First**: State files NEVER contain sensitive information (passwords, keys, tokens)

### Core Concepts

#### Plan
A plan is a detailed, ordered list of operations with validation results:
- **Pre-flight validation**: Connectivity, disk space, port availability, etc.
- **Ordered operations**: Exact sequence of what will be executed
- **Resource estimates**: Hosts, processes, ports, disk space, download size
- **Safety checks**: Pre-conditions that must be true before each operation
- **Hooks**: User-defined scripts at lifecycle events

#### Apply
Apply executes a plan with runtime safety checks:
- **Validates pre-conditions** before each operation (ports still available, etc.)
- **Saves checkpoints** after each phase for recovery
- **Tracks progress** with detailed state persistence
- **Executes hooks** at defined lifecycle events
- **Handles failures** gracefully with detailed error tracking

#### State
Apply state tracks execution progress:
- **Phase tracking**: Current phase, completed phases, failed phases
- **Operation tracking**: Status of each operation (pending/running/completed/failed)
- **Checkpoints**: Snapshots after each major step
- **Execution log**: Timeline of all actions with timestamps
- **Error tracking**: Detailed error information for debugging

### Applicability

All cluster-changing operations MUST use plan/apply:

**Currently Implemented:**
- `mup cluster deploy` - Deploy new clusters

**Planned:**
- `mup cluster upgrade` - Upgrade MongoDB versions
- `mup cluster scale-out` - Add nodes to cluster
- `mup cluster scale-in` - Remove nodes from cluster
- `mup cluster config-change` - Modify cluster configuration

### Directory Structure

```
~/.mup/storage/clusters/<cluster-name>/
├── plans/
│   ├── plan-abc123.json          # Saved deployment plan
│   └── plan-def456.json          # Saved upgrade plan
├── state/
│   ├── apply-xyz789.json         # Apply state
│   ├── apply-xyz789-checkpoints/ # Checkpoints for this apply
│   │   ├── checkpoint-001.json
│   │   └── checkpoint-002.json
│   └── current-apply.json -> apply-xyz789.json
└── meta.yaml                     # Current cluster metadata
```

### Command Workflow

#### 1. Generate Plan
```bash
# Generate plan with validation
mup cluster deploy my-cluster topology.yaml --version 7.0 --plan-only

# Save plan to file for review
mup cluster deploy my-cluster topology.yaml --version 7.0 --plan-file plan.json

# View plan details
mup plan show my-cluster
```

#### 2. Apply Plan
```bash
# Interactive apply (shows plan, prompts for confirmation)
mup cluster deploy my-cluster topology.yaml --version 7.0

# Auto-approve (skip confirmation)
mup cluster deploy my-cluster topology.yaml --version 7.0 --auto-approve

# Apply saved plan
mup plan apply plan.json
```

#### 3. Monitor Progress
```bash
# Show current state
mup state show my-cluster

# Show execution logs
mup state logs my-cluster

# List checkpoints
mup state checkpoints my-cluster
```

#### 4. Handle Failures
```bash
# Resume from last checkpoint
mup plan resume my-cluster

# Rollback to specific checkpoint
mup state rollback my-cluster --checkpoint checkpoint-002
```

### Package Structure

```
pkg/plan/          # Plan structures and interfaces
  plan.go          # Plan, PlannedPhase, PlannedOperation types
  planner.go       # Planner interface for generating plans
  validator.go     # Pre-flight validation framework

pkg/apply/         # Apply engine and state management
  applier.go       # Applier interface and execution engine
  state.go         # ApplyState, StateManager for progress tracking
  checkpoint.go    # Checkpoint creation and recovery
  hooks.go         # Lifecycle hook execution

pkg/operation/     # Operation execution
  executor.go      # OperationExecutor interface
  handlers.go      # Handlers for each operation type

pkg/deploy/        # Deploy-specific implementations
  planner.go       # DeployPlanner implements plan.Planner
  
cmd/mup/
  plan.go          # Plan subcommands (show, validate, list, apply)
  state.go         # State subcommands (show, list, checkpoints, resume)
```

### Operation Types

All operations implement the `OperationHandler` interface:

```go
type OperationHandler interface {
    Execute(ctx context.Context, op *PlannedOperation, exec executor.Executor) (*OperationResult, error)
    Validate(ctx context.Context, op *PlannedOperation, exec executor.Executor) error
}
```

**Supported Operations:**
- `download_binary` - Download MongoDB binaries
- `create_directory` - Create directory structure
- `upload_file` - Upload files to hosts
- `generate_config` - Generate configuration files
- `start_process` - Start MongoDB processes
- `wait_for_process` - Wait for process to be ready
- `init_replica_set` - Initialize replica set
- `add_shard` - Add shard to cluster
- `verify_health` - Verify cluster health
- `save_metadata` - Save cluster metadata
- `stop_process` - Stop processes
- `remove_directory` - Remove directories

### Safety Checks

Each operation can specify pre-conditions validated at runtime:

```go
PreConditions: []SafetyCheck{
    {
        ID:          "port_available",
        Description: "Port 27017 must be available",
        CheckType:   "port_available",
        Params:      map[string]interface{}{"port": 27017},
        Required:    true,
    },
}
```

**Supported Checks:**
- `port_available` - Verify port is not in use
- `disk_space` - Verify sufficient disk space
- `process_not_running` - Verify process is not running
- `file_exists` - Verify file exists
- `directory_exists` - Verify directory exists

### Lifecycle Hooks

Users can define hooks for lifecycle events:

```yaml
hooks:
  before_apply:
    command: "./scripts/notify-team.sh"
  after_phase:
    command: "./scripts/checkpoint-slack.sh"
  on_error:
    command: "./scripts/alert-oncall.sh"
    continue_on_error: true
```

**Hook Events:**
- `before_plan` - Before generating plan
- `after_plan` - After generating plan
- `before_apply` - Before starting apply
- `after_apply` - After apply completes
- `before_phase` - Before each phase
- `after_phase` - After each phase
- `before_operation` - Before each operation
- `after_operation` - After each operation
- `on_error` - On any error
- `on_success` - On successful completion

**Hook Environment:**
Hooks receive context via environment variables:
- `MUP_CLUSTER_NAME` - Cluster name
- `MUP_OPERATION` - Operation type (deploy, upgrade, etc.)
- `MUP_PLAN_ID` - Plan ID being executed
- `MUP_STATE_ID` - Apply state ID
- `MUP_CURRENT_PHASE` - Current phase name
- `MUP_STATUS` - Current status
- `MUP_VERSION` - MongoDB version
- `MUP_VARIANT` - MongoDB variant

### Checkpointing

Checkpoints are created after each phase:

```
~/.mup/storage/clusters/my-cluster/state/apply-xyz789-checkpoints/
├── checkpoint-001.json  # After prepare phase
├── checkpoint-002.json  # After deploy phase
├── checkpoint-003.json  # After initialize phase
└── checkpoint-004.json  # After finalize phase
```

Each checkpoint contains:
- Complete apply state at that point in time
- Phase completed
- Operations completed
- Any errors encountered
- Timestamp

### State Transitions

```
PLAN → PENDING → RUNNING → COMPLETED
                    ↓           ↓
                  PAUSED    SUCCESS
                    ↓
                  FAILED
                    ↓
              ROLLED_BACK
```

### Testing Benefits

Plan/apply separation enables excellent testing:

#### Unit Testing Operations
```go
func TestCreateDirectoryOperation(t *testing.T) {
    op := &PlannedOperation{Type: OpCreateDirectory, ...}
    result := ExecuteOperation(mockExecutor, op)
    assert.True(t, result.Success)
}
```

#### Integration Testing Plans
```go
func TestDeployPlanGeneration(t *testing.T) {
    planner := NewPlanner(...)
    plan, err := planner.GeneratePlan(topology)
    require.NoError(t, err)
    assert.Len(t, plan.Phases, 4)
    assert.True(t, plan.Validation.Valid)
}
```

#### Mock Apply
```go
func TestApplyWithMockExecutor(t *testing.T) {
    mockExec := &MockExecutor{SimulateFailure: "op-015"}
    applier := NewApplier(plan, mockExec)
    state, err := applier.Apply(ctx)
    assert.Error(t, err)
    assert.Len(t, state.Checkpoints, 2)
}
```

### Design Decisions

1. **Action-Oriented vs. Declarative**: Unlike Terraform's declarative approach, mup uses action-oriented plans because cluster operations are inherently sequential and stateful (e.g., initialize config servers before shards).

2. **Runtime Safety Checks**: While the plan validates pre-conditions upfront, apply re-validates immediately before each operation to handle changing conditions (e.g., ports taken between plan and apply).

3. **Loose Plan Coupling**: Plans are guidance, not contracts. Apply can adapt to runtime conditions (e.g., skip operations that are already complete) while still maintaining safety.

4. **JSON Serialization**: Plans and states use JSON (not YAML) for:
   - Strict schema validation
   - Better tooling support (jq, etc.)
   - Easier programmatic manipulation
   - Consistent with industry standards (Terraform, Kubernetes)

5. **Checkpoint After Phases**: Checkpoints are created after phases (not individual operations) to balance recovery granularity with state file size. Operations within a phase are typically quick.

6. **No Sensitive Data in State**: State files NEVER contain sensitive information:
   - No passwords, keys, or tokens
   - No connection strings with credentials
   - No certificate private keys
   - State files are safe to share, commit to git, or use in CI/CD
   - Sensitive data is only read from secure sources at execution time

7. **Hooks for Extensibility**: Rather than building specific integrations (Slack, PagerDuty, etc.), hooks provide a universal extension mechanism.

8. **Separate Plan/State Storage**: Plans (what to do) and states (what happened) are stored separately to enable:
   - Plan reuse across multiple clusters
   - Historical analysis of what was intended vs. what occurred
   - Easier auditing and compliance

### Future Enhancements

**Phase 1 (Complete):**
- ✅ Core plan/apply infrastructure
- ✅ Deploy operation support
- ✅ Plan/state CLI commands
- ✅ Checkpoint system

**Phase 2 (Planned):**
- Apply plan/apply to upgrade operations
- Parallel operation execution optimization
- Progress streaming via websocket

**Phase 3 (Future):**
- Apply to scale-out/scale-in operations
- State locking for concurrent operations
- Plan diff/comparison tools
- GitOps integration (store plans in git, apply via CD)
- CI/CD pipeline templates
- Plan approval workflows
- Cost estimation for cloud deployments
- Performance modeling

## End-to-End Testing Framework

**Status**: ✅ **COMPLETE** (2025-11-27)

### Overview

The E2E testing framework builds and executes the actual `mup` binary to verify real-world behavior, catching issues that unit tests might miss.

### Framework Architecture

**Test Structure:**
```
test/e2e/
├── README.md              # Comprehensive framework documentation
├── testutil/              # Test utilities and helpers
│   ├── binary.go         # Binary building and execution
│   └── fixtures.go       # Fixture management
├── fixtures/              # Test data and configuration files
│   ├── simple-replica-set.yaml
│   └── standalone.yaml
├── help_test.go          # Help command tests
├── deploy_test.go        # Deploy command tests
└── ...more test files...
```

**Key Features:**
- Binary build caching (sync.Once pattern) - build once per test package
- Structured command results with helper methods
- Test isolation via temp directories
- Go build tags (`// +build e2e`) for selective execution
- Comprehensive assertion helpers
- Fixture management utilities

### Implementation Details

**Binary Building** (`test/e2e/testutil/binary.go:68-123`):
```go
func BuildBinary(t *testing.T) string {
    buildOnce.Do(func() {
        // Get path to this file using runtime.Caller
        _, filename, _, ok := runtime.Caller(0)
        // Navigate to project root (3 levels up)
        projectRoot := filepath.Join(filepath.Dir(filename), "..", "..", "..")
        // Build binary to test/bin/mup
        cmd := exec.Command("go", "build", "-o", binaryPath, "./cmd/mup")
        cmd.Dir = projectRoot
        cmd.Run()
    })
}
```

**Command Execution** (`test/e2e/testutil/binary.go:125-191`):
- 5-minute default timeout
- Environment variable support
- Structured CommandResult with exit code, stdout, stderr
- Duration tracking

**Assertion Helpers** (`test/e2e/testutil/binary.go:240-292`):
- `AssertSuccess(t, result)` - Exit code 0
- `AssertFailure(t, result)` - Exit code != 0
- `AssertContains(t, result, "text")` - Stdout contains
- `AssertStderrContains(t, result, "text")` - Stderr contains

### Usage Example

```go
// +build e2e

package e2e

func TestDeployPlanOnly(t *testing.T) {
    // Create temp directory
    tmpDir := testutil.TempDir(t)

    // Create topology file
    topology := `global:
  user: testuser
  deploy_dir: ` + tmpDir + `/deploy

mongod_servers:
  - host: localhost
    port: 27017
`
    topologyFile := testutil.WriteFile(t, tmpDir, "topology.yaml", topology)

    // Run deploy in plan-only mode
    result := testutil.RunCommand(t,
        "cluster", "deploy",
        "test-cluster",
        topologyFile,
        "--version", "7.0.0",
        "--plan-only",
    )

    // Verify success
    testutil.AssertSuccess(t, result)
    testutil.AssertContains(t, result, "Generating deployment plan")
}
```

### Running E2E Tests

```bash
# Run all E2E tests
make test-e2e

# Run with verbose output
make test-e2e-verbose

# Run specific E2E test
go test -v -tags=e2e ./test/e2e/ -run TestHelpCommand

# Run all tests (unit + integration + E2E)
make test-complete
```

### Test Coverage

**Current Tests** (23 tests, all passing):
- Help command tests (6 tests)
- Version flag behavior (1 test)
- Invalid command handling (3 tests)
- Deploy plan-only mode (1 test)
- Deploy validation (4 tests)
- Plan generation (1 test)
- Lock commands (1 test)
- Fixture topologies (2 tests)

### Build Integration

**Makefile Targets:**
```makefile
test-e2e: build
    @mkdir -p test/bin
    $(GOBUILD) -o test/bin/$(BINARY_NAME) ./cmd/mup
    $(GOTEST) -v -tags=e2e ./test/e2e/...

test-e2e-verbose: build
    $(GOTEST) -v -tags=e2e ./test/e2e/... -test.v

test-complete: test-integration test-e2e
    @echo "✓ All test suites passed"
```

**Binary Caching:**
- First test builds binary (once per package)
- Subsequent tests reuse cached binary
- Significantly faster test execution

### Design Decisions

1. **Runtime.Caller Pattern**: Use `runtime.Caller()` to determine project root, not `filepath.Abs(".")`, ensuring correct path resolution regardless of working directory.

2. **Go-Only Implementation**: Pure Go solution using native testing framework and `exec.Command`, no external dependencies (Deno, etc).

3. **Build Tag Isolation**: `// +build e2e` allows selective execution:
   - `go test -tags=e2e ./test/e2e/...` - Run E2E tests only
   - `go test ./...` - Skip E2E tests

4. **Binary Caching**: sync.Once pattern ensures binary built only once, improving performance.

5. **Test Isolation**: Each test gets temp directory with automatic cleanup via `t.Cleanup()`.

6. **Plan-Only Focus**: E2E tests primarily use `--plan-only` to avoid actual deployments.

### Documentation

Complete framework documentation available at `test/e2e/README.md` including:
- Writing E2E tests
- Best practices
- Debugging failed tests
- CI/CD integration
- Troubleshooting guide

### References

- **Specification**: `docs/specs/PLAN_APPLY_SYSTEM.md` - Complete technical specification
- **Terraform Plan**: https://developer.hashicorp.com/terraform/cli/commands/plan
- **Kubernetes Apply**: https://kubernetes.io/docs/reference/kubectl/apply/
- **EARS Design**: User instructions in CLAUDE.md mandate EARS-based requirements tracing
- **E2E Framework**: `test/e2e/README.md` - Complete E2E testing guide

## E2E Testing: Full Cluster Deployment with Local Executor

**Status**: ✅ **COMPLETE** (2025-11-28)

### Overview

Extended E2E testing framework from plan-only mode to test actual full cluster deployments using the local executor. These tests deploy real MongoDB clusters, validate their health, test connection, and verify full lifecycle (deploy, start, stop, destroy).

### Implementation

**Test Files Created:**
```
test/e2e/
├── local_deploy_test.go      # Full deployment tests with real MongoDB
└── testutil/
    └── cluster.go             # Cluster validation utilities
```

**Test Coverage:**

1. **Standalone Deployment** (`test/e2e/local_deploy_test.go:18-110`)
   - Deploy single-node MongoDB cluster
   - Wait for MongoDB port to become available
   - Connect using mongosh and validate cluster
   - Verify deployment artifacts (config, logs, binaries)
   - Full lifecycle testing

2. **Replica Set Deployment** (`test/e2e/local_deploy_test.go:112-226`)
   - Deploy 3-node replica set
   - Wait for all MongoDB ports
   - Initialize replica set
   - Wait for PRIMARY election
   - Connect and validate replication status
   - Test replica set commands (`rs.status()`, `rs.isMaster()`)

**Cluster Validation Utilities** (`test/e2e/testutil/cluster.go`):
- `WaitForPort()` - Wait for MongoDB port with timeout
- `FindAvailablePorts()` - Find N available ports starting from base
- `ValidateClusterHealth()` - Verify cluster health via mongosh
- Port availability testing with 60-second timeout
- Dynamic port allocation to avoid conflicts

### Bugs Discovered and Fixed

E2E testing exposed three critical production bugs that weren't caught by unit tests:

#### Bug 1: IPv4/IPv6 Binding Issue

**Problem**: MongoDB was binding only to IPv4 (`127.0.0.1`) but Go MongoDB driver was trying to connect via IPv6 (`::1`), causing connection refused errors.

**Error**:
```
dial tcp [::1]:29000: connect: connection refused
```

**Root Cause**: Default bindIP in `pkg/operation/handlers.go:553` was hardcoded to `"127.0.0.1"`.

**Fix**: Changed default bindIP to `"127.0.0.1,::1"` to support both IPv4 and IPv6 (`pkg/operation/handlers.go:553`).

**Files Modified**:
- `pkg/operation/handlers.go` - Updated `StartProcessHandler.Execute()` default bindIP

#### Bug 2: Incorrect Cluster Role Assignment

**Problem**: All mongod nodes were hardcoded with `role: "shardsvr"`, causing standalone and replica set clusters to fail with:
```
BadValue: Cannot start a shardsvr as a standalone server.
Please use the option --replSet to start the node as a replica set.
```

**Root Cause**: In `pkg/deploy/planner.go:380`, cluster role was unconditionally set to `"shardsvr"` for all mongod nodes.

**Fix**: Added conditional logic to determine role based on topology (`pkg/deploy/planner.go:368-373`):
```go
role := "standalone"
if len(p.topology.ConfigSvr) > 0 || len(p.topology.Mongos) > 0 {
    role = "shardsvr"
}
```

**Files Modified**:
- `pkg/deploy/planner.go` - Fixed role assignment to be topology-aware

#### Bug 3: Missing Version-Aware Binary Handling

**Problem**: System always tried to copy `mongosh` for all MongoDB versions, but supported MongoDB 3.6 deployments use the legacy `mongo` shell. This caused deployment failures for older versions:
```
failed to copy mongosh: failed to read source file:
open /Users/user/.mup/storage/packages/mongo-3.6.23-darwin-amd64/bin/mongosh:
no such file or directory
```

**Root Cause**: Binary copy logic didn't account for version differences.

**Fix**: Created a shared wire-protocol compatibility policy and updated all relevant code.

The policy selects both the shell binary and how Mup acquires it:

| MongoDB server | Compatibility floor | Selected shell | Acquisition |
|---|---:|---|---|
| 3.6 | Wire version 6 | `mongo` | Bundled in the server archive |
| 4.0 | Wire version 7 | `mongosh` 2.5.1 (Node.js driver 6.16.0) | Separate download |
| 4.2+ | Wire version 8 or newer | `mongosh` 2.5.9 (Node.js driver 6.19.0) | Separate download |

The wire versions are compatibility floors used for shell selection. Newer
servers can report higher `maxWireVersion` values while using the same policy
row.

**New Module Created**: `pkg/mongo/version.go`
```go
type ShellCompatibility struct {
    Binary             string
    Source             ShellSource
    ShellVersion       string
    NodeDriverVersion  string
    MinimumWireVersion int
}

func ResolveShellCompatibility(version string) (ShellCompatibility, error)
```

**Files Modified**:
- `pkg/mongo/version.go` - Defines the shared shell compatibility and acquisition policy
- `pkg/deploy/binary_manager.go` - Acquires the selected bundled or separately downloaded shell
- `pkg/operation/handlers.go` - Updated `CopyBinaryHandler` to use version-aware binary selection
- `pkg/deploy/finalize.go` - Updated connection display to show correct shell binary
- `pkg/cluster/display.go` - Updated cluster display to show correct shell binary

### Binary Isolation Architecture

**Design Change**: Each cluster now gets its own copy of MongoDB binaries in versioned bin directory, instead of referencing global storage.

**Directory Structure**:
```
~/.mup/storage/clusters/<cluster-name>/
├── v7.0.0/
│   ├── bin/
│   │   ├── mongod           # Cluster-local copy
│   │   ├── mongos           # Cluster-local copy
│   │   └── mongosh          # Cluster-local copy (or mongo for MongoDB 3.6)
│   ├── conf/
│   └── logs/
└── meta.yaml
```

**Implementation**:

1. **New Operation Type**: `OpCopyBinary` (`pkg/plan/plan.go:70`)

2. **CopyBinaryHandler**: Copies binaries from global storage to cluster-local bin directory (`pkg/operation/handlers.go:173-235`)
   - Wire-compatible: copies bundled `mongo` for MongoDB 3.6 and a pinned `mongosh` for MongoDB 4.0+
   - Copies mongod, mongos, and shell binary
   - Sets executable permissions
   - Works with both local and remote executors

3. **Deploy Integration**: Binary copy operation added to prepare phase (`pkg/deploy/planner.go:302-337`)
   - Copies binaries before starting any MongoDB processes
   - Uses cluster layout's versioned bin directory

4. **Test Updates**: E2E tests reference cluster-local binaries (`test/e2e/local_deploy_test.go:79-81`)
   - Changed test port from 27017 to 37017 to avoid conflicts
   - Use cluster-local mongosh: `<storage>/clusters/<name>/v<version>/bin/mongosh`

### Connection Command Improvements

**Problem**: Connection commands and displays weren't using:
1. Correct shell binary for MongoDB version (mongo vs mongosh)
2. Full MongoDB URIs with all hosts and replicaSet parameter
3. Cluster-local binary paths

**Fixes**:

1. **Connection Command Generation** (`pkg/deploy/finalize.go:330-341`):
   - Uses `mongo.GetShellBinary()` for version-aware shell selection
   - Uses cluster-local versioned bin directory
   - Removed hashicorp/go-version dependency (simpler implementation)

```go
func (d *Deployer) getConnectionCommand(connectionString string) (string, error) {
    shellBinary, err := mongo.GetShellBinary(d.version)
    if err != nil {
        return "", err
    }
    clusterBinDir := filepath.Join(d.metaDir, fmt.Sprintf("v%s", d.version), "bin")
    shellPath := filepath.Join(clusterBinDir, shellBinary)
    return fmt.Sprintf("%s \"%s\"", shellPath, connectionString), nil
}
```

2. **Connection String Building** (`pkg/deploy/finalize.go:294-328` and `pkg/cluster/display.go:302-349`):
   - Already builds full URIs with all hosts and replicaSet parameter
   - For replica sets: `mongodb://host1:port1,host2:port2,host3:port3/?replicaSet=rsName`
   - For sharded clusters: connects via mongos
   - For standalone: single host connection

3. **Display Updates**:
   - `pkg/deploy/finalize.go:269-272` - Shows correct shell command during deployment
   - `pkg/cluster/display.go:123-125` - Shows correct shell command in cluster display

**Example Output**:
```
MongoDB 7.0:
  To connect:
    /path/to/v7.0.0/bin/mongosh "mongodb://localhost:27017,localhost:27018,localhost:27019/?replicaSet=rs0"

MongoDB 3.6:
  To connect:
    /path/to/v3.6.23/bin/mongo "mongodb://localhost:27017,localhost:27018,localhost:27019/?replicaSet=rs0"
```

### Test Execution

**Running E2E Tests**:
```bash
# Run all E2E tests
make test-e2e

# Run specific test
go test -v -tags=e2e ./test/e2e/ -run TestLocalDeployStandalone
```

**Test Results** (2025-11-28):
```
=== RUN   TestLocalDeployStandalone
--- PASS: TestLocalDeployStandalone (45.23s)
=== RUN   TestLocalDeployReplicaSet
--- PASS: TestLocalDeployReplicaSet (92.15s)
PASS
ok  	github.com/zph/mup/test/e2e	137.380s
```

### Design Decisions

1. **Binary Isolation**: Each cluster gets its own copy of binaries for:
   - Version isolation (multiple versions can coexist)
   - Simpler upgrades (no symlink juggling)
   - Easier debugging (self-contained cluster directories)
   - Consistent with per-version directory layout

2. **Dynamic Port Allocation**: Tests start from port 37017 to avoid conflicts with default MongoDB port 27017

3. **Version Utility Module**: Centralized version logic in `pkg/mongo/version.go` prevents duplication and ensures consistency

4. **Full Connection URIs**: Using full MongoDB URIs with all hosts and parameters provides better connection resilience and follows MongoDB best practices

5. **Real Deployments in E2E**: Testing actual MongoDB deployments (not just plan generation) catches integration issues that unit tests miss

### Files Modified/Created

**Created**:
- `pkg/mongo/version.go` - Version utility module
- `test/e2e/local_deploy_test.go` - Full deployment E2E tests
- `test/e2e/testutil/cluster.go` - Cluster validation utilities

**Modified**:
- `pkg/plan/plan.go` - Added `OpCopyBinary` operation type
- `pkg/operation/handlers.go` - Added `CopyBinaryHandler`, fixed IPv4/IPv6 binding
- `pkg/operation/executor.go` - Registered `CopyBinaryHandler`
- `pkg/deploy/planner.go` - Fixed cluster role assignment, added binary copy operation
- `pkg/deploy/finalize.go` - Updated connection command generation
- `pkg/cluster/display.go` - Updated display to show correct shell binary

### Key Takeaways

1. **E2E Tests Are Essential**: Unit tests didn't catch three critical production bugs that E2E tests immediately exposed

2. **Real Deployments Surface Integration Issues**: Testing with actual MongoDB processes reveals problems with binding, roles, and binary paths

3. **Version Handling Is Complex**: Supporting multiple MongoDB versions (3.x, 4.x, 5.x+) requires careful version-aware logic throughout the codebase

4. **Centralized Utilities Prevent Duplication**: Creating `pkg/mongo/version.go` ensures consistent version handling across deploy, display, and connection commands

5. **IPv6 Support Is Critical**: Modern systems often prefer IPv6; MongoDB must bind to both IPv4 and IPv6 for universal connectivity

## Custom Binary Bundles (`BUNDLE-001..008`)

- Spec: `docs/specs/custom-binary-bundle-requirements.md`.
- `BinaryManager.InstallLocalBundle` (`pkg/deploy/custom_bundle.go`) accepts a local MongoDB-formatted `.tgz`/`.tar.gz` archive, `.zip` archive, extracted root directory (`<root>/bin/mongod`), or direct `bin/` directory (`<dir>/mongod`), validates executable `mongod` and archive path safety, preserves any bundled shell (`mongosh`/`mongo`) or installs the pinned shell via `ensureShell`, and publishes into a content-addressed cache slot `<packages>/custom-<version>-<sha256[:12]>-<os>-<arch>/bin`.
- `--binary-bundle <path>` is wired through `mup cluster deploy` (including plan `OpDownloadBinary` `binary_bundle` parameter, `DownloadBinaryHandler`, and sharded `mongos` validation), `mup cluster upgrade` (`LocalUpgrader` and `LocalNodeOperations`), and `mup playground start` (`Deployer.prepareBinaries`).

## Fast Local Startup (`LOCAL-051..053`)

- Spec: `docs/specs/local-only-safety-requirements.md`.
- `pkg/supervisor/config.go` configures `startsecs = 1` for `mongod`, `config`, and `mongos` programs so `supervisorctl start` does not stall 5 seconds per process.
- `pkg/deploy/planner.go` sets `Parallel: true` on `OpStartProcess` and `OpInitReplicaSet` operations and omits the redundant `OpWaitForReady` sleep step after replica set initiation.
- `pkg/operation/handlers.go`, `pkg/operation/member_readiness.go`, and `pkg/deploy/initialize.go` remove unconditional multi-second sleeps, poll at 200ms intervals for member reachability, primary election, and port readiness, and start `mongos` processes in parallel via `StartProcesses`.

## Embedded Process Supervisor (`LOCAL-054..056`)

- Spec: `docs/specs/local-only-safety-requirements.md`.
- `pkg/supervisor/ini.go` parses `supervisor.ini`, `[include]` globs/relative files, `[program:*]`, and `[group:*]` in-process.
- `pkg/supervisor/daemon.go` supervises child process groups concurrently with a 25ms immediate-launch check (instead of blocking on multi-second `startsecs`), 10ms exit polling, unexpected-exit autorestart bounded by `startretries`, rotating log writers, live `reload`, and clean `shutdown`.
- `pkg/supervisor/server.go`, `pkg/supervisor/manager.go`, and `cmd/mup/supervisor.go` (`mup _supervisor serve` / `mup _supervisor ctl`) serve the JSON control API over `<versionDir>/supervisor.sock` (plus the configured localhost HTTP port) and poll daemon readiness every 10ms; `pkg/supervisor/binary.go` (external `supervisord` download) is removed.

## Fast Fresh Deploys (`LOCAL-057..060`)

- Spec: `docs/specs/local-only-safety-requirements.md`.
- `CopyBinaryHandler` (`pkg/operation/handlers.go`) and `Deployer.setupVersionBinaries` (`pkg/deploy/deploy.go`) symlink `mongod`, `mongos`, and the shell binary from the immutable package cache instead of copying ~300 MB per deploy.
- `InitReplicaSetHandler` (`pkg/operation/handlers.go`) and `Deployer.initializeReplicaSet` (`pkg/deploy/initialize.go`) pass `settings: { electionTimeoutMillis: 1000, heartbeatTimeoutSecs: 2 }` to `replSetInitiate`.
- `DeployPlanner` (`pkg/deploy/planner.go`) starts `mongos` routers in the `initialize` phase after `init_replica_set` and runs `add_shard` in parallel; `DefaultApplier.groupOperationsByParallelization` (`pkg/apply/applier.go`) preserves stage barriers between different parallel operation types.
- Local default `mongod`/config configs use `cacheSizeGB: 0.25` and `oplogSizeMB: 64` (overridable via `runtime_config`).
- `LOCAL-061`: `InitReplicaSetHandler` / `Deployer.initializeReplicaSet` use `electionTimeoutMillis: 500`, `heartbeatTimeoutSecs: 2`, and `applyDefaultPrimaryBias` (`priority: 2` on member 0 when no user priorities are set); `waitForMembersReachable` probes pending members concurrently at 50ms intervals; `DeployPlanner` passes all shard members in `addShard` seed strings.
- `LOCAL-062..063`: `pkg/deploy/template_cache.go`, `RestoreDataHandler` (`plan.OpRestoreData`), and `mup cluster deploy --cache-template` cache initialized cluster `data/` trees under `<storage>/cache/templates/<sha256>/` using APFS/reflink CoW cloning (`cp -cR` / `cp --reflink=auto -a`), restoring in milliseconds and skipping `replSetInitiate`/`add_shard` on cache hit.

## Local Lifecycle and Cache Safety (`LOCAL-064..067`)

- `LOCAL-064`: Supervisor restart generations invalidate stale backoff retries; starts reject STOPPING processes and shutdown gates new launches.
- `LOCAL-065`: Snapshot cleanup attempts every eligible unlock and disconnect. Cleanup errors remain visible and block stop/restart fallback, even when saving succeeded; a completed cache entry may remain valid after cleanup fails.
- `LOCAL-066`: Template cache schema 2 preserves config-server and mongod member order in cache keys while keeping map serialization deterministic.
- `LOCAL-067`: Percona archive and repository probes use the configured HTTP client and roots, allowing isolated local HTTP tests.

`make test` runs short unit tests; `make build` writes `bin/mup`;
`make test-compile-tags` compiles integration and E2E tests without running test cases
and prints its full-output log path. CI also builds, compiles both tag sets, runs
short unit tests with race detection, and cancels superseded workflow runs.
`make lint` and `make check` propagate linter failures; both require golangci-lint v2.
