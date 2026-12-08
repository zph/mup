# Local-Only Safety Requirements

mup manages MongoDB clusters on the local machine only. These requirements
cover destroy safety, deploy input validation, and simulation purity.

## Destroy

- **LOCAL-001**: WHEN a cluster is destroyed, the system SHALL remove only paths inside that cluster's directory and SHALL NOT use node paths recorded in metadata as deletion targets.
- **LOCAL-002**: WHEN a cluster is destroyed without `--keep-data`, the system SHALL remove the entire cluster directory.
- **LOCAL-003**: WHEN a cluster is destroyed with `--keep-data`, the system SHALL preserve the cluster's `data/` directory, SHALL remove every other entry in the cluster directory including `meta.yaml`, and SHALL print the preserved path.
- **LOCAL-004**: WHEN cluster metadata is saved after a deploy, the system SHALL record each node's resolved local data, log and config paths rather than the raw topology values.

## Deploy

- **LOCAL-005**: IF a topology contains a host other than `localhost`, `127.0.0.1` or `::1`, THEN the system SHALL reject it before generating a plan and SHALL name the offending hosts.
- **LOCAL-006**: WHEN generating a deploy plan, the system SHALL validate the topology after port allocation and SHALL reject an invalid topology before any operation is planned.
- **LOCAL-007**: The system SHALL NOT require `global.user` or `global.deploy_dir` in a topology.

## Simulation

- **LOCAL-008**: WHILE running with `--simulate`, the system SHALL NOT write cluster metadata, symlinks, supervisor configuration, plans, locks or apply state under the real storage directory, and SHALL NOT download MongoDB or supervisord binaries during apply.

## Deploy reliability

- **LOCAL-009**: WHEN selecting a configuration template for a MongoDB version with a release suffix (for example Percona `8.0.12-4`), the system SHALL select the template that matches the `X.Y.Z` core version.
- **LOCAL-010**: WHEN verifying cluster health, the system SHALL check that every node port in the topology is listening, and IF no ports are supplied THEN the system SHALL fail the check.
- **LOCAL-011**: The system SHALL interpret supervisor process states case-insensitively and independently of terminal colour codes.
- **LOCAL-012**: IF any node has not reached the RUNNING state after `cluster start`, THEN the system SHALL return an error naming each such node and SHALL NOT record the cluster as running.

## Resume

- **LOCAL-013**: WHEN an apply is resumed, the system SHALL load the plan from `<cluster-dir>/plans`, SHALL skip phases and operations that already completed, and SHALL continue from the first operation that did not.
- **LOCAL-014**: IF a resume cannot start or fails again, THEN the system SHALL leave the apply state resumable.
- **LOCAL-015**: WHEN an apply fails, the system SHALL return the apply state together with the error.
- **LOCAL-016**: WHEN an operation reads a topology from a plan loaded from disk, the system SHALL accept the JSON-decoded form as well as the in-memory form.

## Locking

- **LOCAL-017**: WHEN several processes try to lock the same cluster at once, the system SHALL grant the lock to exactly one of them.
- **LOCAL-018**: IF a lock has expired, or the process that took it on this host has exited, THEN the system SHALL treat the lock as stale and allow it to be taken over; `mup cluster unlock` SHALL remove a lock on request.
- **LOCAL-019**: IF a lock file exists but cannot be read, THEN the system SHALL refuse to acquire the lock and SHALL NOT overwrite the file.

## Storage location

- **LOCAL-020**: WHERE the `MUP_STORAGE_DIR` environment variable is set to an absolute path, the system SHALL keep all clusters, cached packages and helper binaries under that directory instead of `~/.mup/storage`.

## Lifecycle ordering

- **LOCAL-021**: WHEN starting a cluster, the system SHALL start config servers, then data-bearing members, then mongos, waiting for each group to be RUNNING before the next; WHEN stopping a cluster, the system SHALL use the reverse order.

## Replica set members

- **LOCAL-022**: WHEN initiating a replica set, the system SHALL apply each member's `priority`, `hidden` and `votes` settings from the topology, and SHALL plan replica sets in name order so the same topology yields the same plan.

## Binary cache

- **LOCAL-023**: WHEN extracting an archive, the system SHALL reject any entry that would be written outside the extraction directory.
- **LOCAL-024**: WHERE a checksum is published for a download, the system SHALL verify the downloaded archive against it and SHALL fail on a mismatch.
- **LOCAL-025**: WHEN caching a package, the system SHALL assemble it in a staging directory and publish it only when complete; the system SHALL replace an incomplete cache directory and SHALL NOT replace a complete one.

## Supervisor

- **LOCAL-026**: IF the supervisor control port derived for a cluster is already in use, THEN the system SHALL fail before starting supervisord and SHALL name the port and the cluster.

## Monitoring

- **LOCAL-027**: The system SHALL install Grafana dashboards from copies embedded in the binary, independent of the working directory.
- **LOCAL-028**: WHEN checking monitoring health, the system SHALL use the ports recorded in the cluster's monitoring URLs, falling back to the defaults only when a URL has no port.

## Process naming

- **LOCAL-029**: The system SHALL create each node's wrapper scripts under the directory of the program it is supervised as; config servers SHALL use `config-<port>`.

## Operation phases

- **LOCAL-030**: WHEN executing an operation, the system SHALL first ask its handler whether the operation is already complete and, IF it is, SHALL skip the operation and its pre-conditions; otherwise the system SHALL run the operation and then its post-execution verification, and IF verification fails THEN the system SHALL fail the operation. WHILE simulating, the system SHALL run every operation without consulting real state.
- **LOCAL-031**: The system SHALL treat a start-process operation as complete WHEN the cluster's supervisor reports the program RUNNING, and a start-supervisor operation as complete WHEN the supervisor answers on its control port.

## Plan integrity

- **LOCAL-032**: WHEN loading a saved plan to apply or resume it, the system SHALL verify the plan against the checksum recorded when it was saved, and IF they differ or no checksum exists THEN the system SHALL refuse the plan.
- **LOCAL-033**: `mup plan validate` SHALL report a plan as invalid IF it is malformed (no phases, no operations, an untyped operation or a duplicate operation ID), uses an operation type this build does not support, or its recorded validation did not pass.

## Download checksums

- **LOCAL-034**: WHEN installing mongosh, the system SHALL verify the downloaded archive against a checksum pinned for that release and platform, and IF none is pinned THEN the system SHALL refuse to install it.
- **LOCAL-035**: WHEN downloading a Percona tarball, the system SHALL fetch the `.sha256sum` file published beside it and verify the tarball against it; IF no such file exists THEN the system SHALL warn and continue.

## Monitoring isolation

- **LOCAL-036**: The system SHALL name monitoring containers per cluster (`mup-<cluster>-<component>`).
- **LOCAL-037**: The address metric exporters bind to SHALL be configurable, defaulting to all interfaces so the containerised scraper can reach them.

## Package repositories

- **LOCAL-038**: WHEN downloading Percona `.deb` packages, the system SHALL fetch them over HTTPS and SHALL verify each against the SHA-256 in the repository's `Packages` index; IF the index does not list a package or the checksum does not match, THEN the system SHALL refuse to install it.

## Replica set initiation

- **LOCAL-039**: WHEN initiating a replica set, the system SHALL first wait until every proposed member accepts connections and answers a command, and IF a member does not within the time limit THEN the system SHALL fail and name it.

## Partial deployments and package fallback

- **LOCAL-040**: WHEN `mup cluster destroy` is run on a cluster directory that has no metadata (a deployment that did not finish), the system SHALL shut down every supervisor running from that directory and then remove it; IF a supervisor cannot be stopped THEN the system SHALL NOT remove any files.
- **LOCAL-041**: WHEN falling back to Percona `.deb` packages, the system SHALL require the server and mongos packages, and SHALL require a shell package only for series before 5.0.

## Bounded commands

- **LOCAL-042**: The system SHALL bound every supervisor control command with a timeout and stop a command that exceeds it; IF a start command errors or times out but the supervisor reports the program RUNNING, THEN the system SHALL treat the start as successful.
- **LOCAL-043**: WHEN an exact MongoDB version is requested and its package is already cached, the system SHALL NOT contact the network; the version index fetch SHALL be bounded by a timeout, and IF it fails while an older copy is cached THEN the system SHALL use that copy.
- **LOCAL-044**: WHEN unpacking a `.deb` package, the system SHALL read the package without external archive tools for gzip, zstd and uncompressed payloads, and SHALL extract only the server executables located directly in `usr/bin`.
- **LOCAL-045**: WHEN verifying cluster health, the system SHALL wait up to a time limit for every node port to be listening before failing.

## Runtime config

- **LOCAL-046**: WHEN rendering the configuration file of a mongod, config server or mongos node, the system SHALL merge that node's `runtime_config` into the rendered configuration at every nesting level, so that a setting such as `setParameter.enableTestCommands` appears in the file.
- **LOCAL-047**: WHEN a topology sets `runtime_config` both under `global` and on a node, the system SHALL merge the two key by key at every nesting level, and WHERE both set the same key the node's value SHALL take precedence.
- **LOCAL-048**: IF a `runtime_config` names an unknown top-level section, sets a key that mup manages (`net.port`, `net.bindIp`, `net.bindIpAll`, `storage.dbPath`, `systemLog.path`, `systemLog.destination`, `processManagement.fork`, `processManagement.pidFilePath`, `replication.replSetName`, `sharding.clusterRole`, `sharding.configDB`), holds a section that is not a mapping with string keys, or holds a null value or a YAML merge key (`<<`), THEN the system SHALL reject the topology at validation and name the offending key; the system SHALL apply the same check again when rendering a configuration file and SHALL NOT write the file IF it fails.
- **LOCAL-049**: WHEN merging the global `runtime_config` into a mongos node, the system SHALL leave out the sections only mongod accepts (`storage`, `replication`, `snmp`); IF a mongos node's own `runtime_config` names such a section THEN the system SHALL reject it as in LOCAL-048.
- **LOCAL-050**: WHEN `mup cluster upgrade` validates its prerequisites, the system SHALL apply the LOCAL-048 and LOCAL-049 checks to the `runtime_config` stored in cluster metadata, and IF they fail THEN the system SHALL stop before changing the cluster.
