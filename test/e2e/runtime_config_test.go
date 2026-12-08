//go:build e2e
// +build e2e

package e2e

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zph/mup/test/e2e/testutil"
)

const (
	runtimeConfigE2EVersion  = "7.0.0"
	runtimeConfigE2EBasePort = 37117
	runtimeConfigPortTimeout = 30 * time.Second
)

// LOCAL-046: a server parameter set through runtime_config is in effect on the
// deployed node.
func TestLocalDeployment_RuntimeConfigSetParameter(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping actual deployment test in short mode")
	}

	ports, err := testutil.FindAvailablePorts(runtimeConfigE2EBasePort, 1)
	if err != nil {
		t.Fatalf("Failed to find available port: %v", err)
	}
	port := ports[0]
	clusterName := fmt.Sprintf("e2e-runtime-config-%d", port)
	defer testutil.CleanupCluster(t, clusterName)

	tmpDir := testutil.TempDir(t)
	storageDir := filepath.Join(tmpDir, "storage")
	topologyFile := testutil.WriteFile(t, tmpDir, "topology.yaml", fmt.Sprintf(`global:
  runtime_config:
    setParameter:
      enableTestCommands: 1

mongod_servers:
  - host: localhost
    port: %d
    replica_set: rs0
`, port))
	env := map[string]string{"MUP_STORAGE_DIR": storageDir}

	deployResult := testutil.RunCommandWithEnv(t, env,
		"cluster", "deploy", clusterName, topologyFile,
		"--version", runtimeConfigE2EVersion,
		"--auto-approve",
	)
	if !deployResult.Success() {
		t.Fatalf("Deployment failed (exit %d):\nStdout:\n%s\nStderr:\n%s",
			deployResult.ExitCode, deployResult.Stdout, deployResult.Stderr)
	}

	if err := testutil.WaitForPort(t, "localhost", port, runtimeConfigPortTimeout); err != nil {
		t.Fatalf("MongoDB port %d not available: %v", port, err)
	}
	mongoshPath := filepath.Join(storageDir, "clusters", clusterName, "v"+runtimeConfigE2EVersion, "bin", "mongosh")
	connectionString := fmt.Sprintf("mongodb://localhost:%d/?directConnection=true", port)
	if err := testutil.WaitForMongoReady(t, mongoshPath, connectionString, testutil.MongoReadyTimeout); err != nil {
		t.Fatalf("MongoDB not ready: %v", err)
	}

	output, err := testutil.QueryMongo(t, mongoshPath, connectionString,
		`print("enableTestCommands=" + db.adminCommand({getParameter: 1, enableTestCommands: 1}).enableTestCommands)`)
	if err != nil {
		t.Fatalf("getParameter failed: %v", err)
	}
	if !strings.Contains(output, "enableTestCommands=true") {
		t.Errorf("enableTestCommands is not in effect, getParameter printed: %s", output)
	}
}
