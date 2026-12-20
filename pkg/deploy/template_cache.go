package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/zph/mup/pkg/paths"
	"github.com/zph/mup/pkg/supervisor"
	"github.com/zph/mup/pkg/topology"
)

const (
	templateCacheSchemaVersion = 1
	templateCompleteMarker     = ".complete"
	templateDataSubdir         = "data"
)

// TemplateKeyInput describes everything that determines the on-disk state of
// an initialized local MongoDB cluster data/ tree.
// LOCAL-062
type TemplateKeyInput struct {
	SchemaVersion int               `json:"schema_version"`
	Variant       string            `json:"variant"`
	Version       string            `json:"version"`
	BinIdentity   string            `json:"bin_identity"`
	ConfigSvr     []templateNodeKey `json:"config_servers,omitempty"`
	Mongod        []templateNodeKey `json:"mongod_servers,omitempty"`
	MongosCount   int               `json:"mongos_count,omitempty"`
}

type templateNodeKey struct {
	Host          string         `json:"host"`
	Port          int            `json:"port"`
	ReplicaSet    string         `json:"replica_set,omitempty"`
	Priority      *float64       `json:"priority,omitempty"`
	Hidden        *bool          `json:"hidden,omitempty"`
	Votes         *int           `json:"votes,omitempty"`
	RuntimeConfig map[string]any `json:"runtime_config,omitempty"`
}

// ComputeTemplateKey returns a deterministic SHA-256 hex digest (first 24 hex
// chars) representing the cluster's initialized data/ layout. It intentionally
// excludes cluster name, log paths, and supervisor ports so different clusters
// with identical topology and ports share the same template.
// LOCAL-062
func ComputeTemplateKey(variant Variant, version, binPath string, topo *topology.Topology) (string, error) {
	if topo == nil {
		return "", fmt.Errorf("topology is required to compute template key")
	}
	binID := filepath.Base(filepath.Dir(filepath.Clean(binPath)))
	if binID == "" || binID == "." {
		binID = binPath
	}

	input := TemplateKeyInput{
		SchemaVersion: templateCacheSchemaVersion,
		Variant:       variant.String(),
		Version:       version,
		BinIdentity:   binID,
		MongosCount:   len(topo.Mongos),
	}
	for _, cs := range topo.ConfigSvr {
		input.ConfigSvr = append(input.ConfigSvr, templateNodeKey{
			Host:          normalizeHost(cs.Host),
			Port:          cs.Port,
			ReplicaSet:    cs.ReplicaSet,
			RuntimeConfig: cs.RuntimeConfig,
		})
	}
	for _, m := range topo.Mongod {
		input.Mongod = append(input.Mongod, templateNodeKey{
			Host:          normalizeHost(m.Host),
			Port:          m.Port,
			ReplicaSet:    m.ReplicaSet,
			Priority:      m.Priority,
			Hidden:        m.Hidden,
			Votes:         m.Votes,
			RuntimeConfig: m.RuntimeConfig,
		})
	}
	sort.Slice(input.ConfigSvr, func(i, j int) bool {
		if input.ConfigSvr[i].Port != input.ConfigSvr[j].Port {
			return input.ConfigSvr[i].Port < input.ConfigSvr[j].Port
		}
		return input.ConfigSvr[i].Host < input.ConfigSvr[j].Host
	})
	sort.Slice(input.Mongod, func(i, j int) bool {
		if input.Mongod[i].Port != input.Mongod[j].Port {
			return input.Mongod[i].Port < input.Mongod[j].Port
		}
		return input.Mongod[i].Host < input.Mongod[j].Host
	})

	payload, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("marshal template key input: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])[:24], nil
}

// TemplateCache manages hash-keyed, CoW-cloned cluster data/ snapshots.
// LOCAL-062
type TemplateCache struct {
	rootDir string
}

// NewTemplateCache opens the template cache under <storage>/cache/templates.
func NewTemplateCache() (*TemplateCache, error) {
	dir, err := paths.TemplateCacheDir()
	if err != nil {
		return nil, err
	}
	return NewTemplateCacheAt(dir), nil
}

// NewTemplateCacheAt opens a template cache rooted at dir.
func NewTemplateCacheAt(dir string) *TemplateCache {
	return &TemplateCache{rootDir: dir}
}

// EntryDataDir returns the path to a completed cached data/ tree, and whether it exists.
func (c *TemplateCache) EntryDataDir(key string) (string, bool) {
	entryDir := filepath.Join(c.rootDir, key)
	if _, err := os.Stat(filepath.Join(entryDir, templateCompleteMarker)); err != nil {
		return "", false
	}
	dataDir := filepath.Join(entryDir, templateDataSubdir)
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		return "", false
	}
	return dataDir, true
}

// SaveDataDir atomically snapshots srcDataDir into cache slot key using CoW clone.
// LOCAL-062
func (c *TemplateCache) SaveDataDir(key, srcDataDir string) error {
	if err := os.MkdirAll(c.rootDir, 0755); err != nil {
		return fmt.Errorf("create template cache dir: %w", err)
	}
	entryDir := filepath.Join(c.rootDir, key)
	if _, ok := c.EntryDataDir(key); ok {
		return nil
	}
	stageDir, err := os.MkdirTemp(c.rootDir, ".stage-"+key+"-*")
	if err != nil {
		return fmt.Errorf("create template stage dir: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	stageData := filepath.Join(stageDir, templateDataSubdir)
	if err := CloneDirectory(srcDataDir, stageData); err != nil {
		return fmt.Errorf("clone data dir into template stage: %w", err)
	}
	// Strip transient lock/pid/diagnostic files so restored nodes boot cleanly.
	_ = cleanTransientDataFiles(stageData)

	if err := os.WriteFile(filepath.Join(stageDir, templateCompleteMarker), []byte("ok\n"), 0644); err != nil {
		return fmt.Errorf("write template complete marker: %w", err)
	}

	// Replace incomplete entry if any; keep existing complete entry on race.
	if _, err := os.Stat(entryDir); err == nil {
		if _, complete := c.EntryDataDir(key); complete {
			return nil
		}
		_ = os.RemoveAll(entryDir)
	}
	if err := os.Rename(stageDir, entryDir); err != nil {
		if _, complete := c.EntryDataDir(key); complete {
			return nil
		}
		return fmt.Errorf("publish template cache entry %s: %w", key, err)
	}
	cleanupStage = false
	return nil
}

// RestoreDataDir clones cached slot key into dstDataDir using CoW when available.
// LOCAL-062
func (c *TemplateCache) RestoreDataDir(key, dstDataDir string) error {
	srcData, ok := c.EntryDataDir(key)
	if !ok {
		return fmt.Errorf("template cache miss for key %s", key)
	}
	return CloneDirectory(srcData, dstDataDir)
}

// SnapshotLiveCluster flushes and fsync-locks every mongod/config server in
// parallel, CoW-clones data/ into the template cache, and immediately unlocks
// without stopping or restarting the cluster (~150ms). Falls back to a clean
// stop/snapshot/restart if fsyncLock fails.
// LOCAL-063
func (c *TemplateCache) SnapshotLiveCluster(ctx context.Context, key, clusterDir, clusterName string, topo *topology.Topology) error {
	dataDir := paths.NewClusterLayout(clusterDir).DataDir()
	if err := c.snapshotWithFsyncLock(ctx, key, dataDir, topo); err == nil {
		return nil
	}
	return c.snapshotWithStopRestart(ctx, key, clusterDir, clusterName, dataDir, topo)
}

func (c *TemplateCache) snapshotWithFsyncLock(ctx context.Context, key, dataDir string, topo *topology.Topology) error {
	var hosts []string
	for _, n := range topo.ConfigSvr {
		hosts = append(hosts, fmt.Sprintf("%s:%d", normalizeHost(n.Host), n.Port))
	}
	for _, n := range topo.Mongod {
		hosts = append(hosts, fmt.Sprintf("%s:%d", normalizeHost(n.Host), n.Port))
	}
	if len(hosts) == 0 {
		return c.SaveDataDir(key, dataDir)
	}

	lockCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	clients := make([]*mongo.Client, len(hosts))
	locked := make([]bool, len(hosts))
	errList := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		wg.Add(1)
		go func(idx int, h string) {
			defer wg.Done()
			cl, err := mongo.Connect(lockCtx, options.Client().ApplyURI("mongodb://"+h).SetDirect(true).SetServerSelectionTimeout(5*time.Second).SetConnectTimeout(5*time.Second))
			if err != nil {
				errList[idx] = err
				return
			}
			clients[idx] = cl
			if err := cl.Database("admin").RunCommand(lockCtx, bson.D{{Key: "fsync", Value: 1}, {Key: "lock", Value: true}}).Err(); err != nil {
				errList[idx] = err
				return
			}
			locked[idx] = true
		}(i, host)
	}
	wg.Wait()

	defer func() {
		unlockCtx, unlockCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer unlockCancel()
		var uwg sync.WaitGroup
		for i, cl := range clients {
			if cl == nil {
				continue
			}
			uwg.Add(1)
			go func(idx int, c *mongo.Client) {
				defer uwg.Done()
				if locked[idx] {
					_ = c.Database("admin").RunCommand(unlockCtx, bson.D{{Key: "fsyncUnlock", Value: 1}}).Err()
				}
				_ = c.Disconnect(unlockCtx)
			}(i, cl)
		}
		uwg.Wait()
	}()

	for i, err := range errList {
		if err != nil {
			return fmt.Errorf("fsyncLock %s: %w", hosts[i], err)
		}
	}
	return c.SaveDataDir(key, dataDir)
}

func (c *TemplateCache) snapshotWithStopRestart(ctx context.Context, key, clusterDir, clusterName, dataDir string, topo *topology.Topology) error {
	supMgr, err := supervisor.LoadManager(clusterDir, clusterName)
	if err != nil {
		return fmt.Errorf("load supervisor for template snapshot: %w", err)
	}

	var mongosProgs, mongodProgs, configProgs []string
	for _, n := range topo.Mongos {
		mongosProgs = append(mongosProgs, fmt.Sprintf("mongos-%d", n.Port))
	}
	for _, n := range topo.Mongod {
		mongodProgs = append(mongodProgs, fmt.Sprintf("mongod-%d", n.Port))
	}
	for _, n := range topo.ConfigSvr {
		configProgs = append(configProgs, fmt.Sprintf("config-%d", n.Port))
	}

	// Stop cleanly in reverse dependency order so WiredTiger checkpoints flush.
	for _, group := range [][]string{mongosProgs, mongodProgs, configProgs} {
		if len(group) > 0 {
			if err := supMgr.StopProcesses(group); err != nil {
				return fmt.Errorf("stop processes before snapshot: %w", err)
			}
		}
	}

	saveErr := c.SaveDataDir(key, dataDir)

	// Restart all processes in parallel so the cluster returns running.
	var allProgs []string
	allProgs = append(allProgs, configProgs...)
	allProgs = append(allProgs, mongodProgs...)
	allProgs = append(allProgs, mongosProgs...)
	if len(allProgs) > 0 {
		if startErr := supMgr.StartProcesses(allProgs); startErr != nil {
			return fmt.Errorf("restart processes after snapshot: %w (save err: %v)", startErr, saveErr)
		}
	}
	return saveErr
}

// CloneDirectory copies srcDir to dstDir using APFS CoW (cp -cR) on macOS,
// reflink (cp --reflink=auto -a) on Linux, and falls back to recursive Go copy.
// LOCAL-062
func CloneDirectory(srcDir, dstDir string) error {
	if err := os.RemoveAll(dstDir); err != nil {
		return fmt.Errorf("clear destination %s: %w", dstDir, err)
	}
	if err := os.MkdirAll(filepath.Dir(dstDir), 0755); err != nil {
		return fmt.Errorf("create destination parent %s: %w", filepath.Dir(dstDir), err)
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("cp", "-cR", srcDir, dstDir)
	case "linux":
		cmd = exec.Command("cp", "--reflink=auto", "-a", srcDir, dstDir)
	}
	if cmd != nil {
		if err := cmd.Run(); err == nil {
			return nil
		}
		// Clean partial dstDir before fallback copy.
		_ = os.RemoveAll(dstDir)
	}
	return copyDirRecursive(srcDir, dstDir)
}

func copyDirRecursive(srcDir, dstDir string) error {
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			return os.Symlink(link, target)
		}
		return copyFileMode(path, target, info.Mode().Perm())
	})
}

func copyFileMode(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func cleanTransientDataFiles(dataDir string) error {
	return filepath.Walk(dataDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() && info.Name() == "diagnostic.data" {
			_ = os.RemoveAll(path)
			return filepath.SkipDir
		}
		if !info.IsDir() && (info.Name() == "mongod.lock" || info.Name() == "process.pid") {
			_ = os.Remove(path)
		}
		return nil
	})
}
