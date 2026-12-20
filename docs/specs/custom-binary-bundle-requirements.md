# Custom Binary Bundle Specification

Status: Active

## Requirements

- **BUNDLE-001**: WHEN a user supplies a local custom MongoDB binary bundle path (`--binary-bundle`) pointing to a MongoDB-formatted `.tgz`/`.tar.gz` archive, `.zip` archive, extracted MongoDB directory (`<root>/bin/mongod`), or direct `bin/` directory containing `mongod`, THEN `BinaryManager.InstallLocalBundle` SHALL validate that `mongod` exists and is executable, stage the binaries into a content-addressed cache slot under `<packages>/custom-<version>-<sha256[:12]>-<os>-<arch>/bin`, and return that `bin` path without making any server download requests.
- **BUNDLE-002**: WHEN a custom binary bundle archive contains path-traversal entries (`../`, absolute paths), non-existent paths, or lacks a `mongod` binary, THEN `BinaryManager.InstallLocalBundle` SHALL reject it with an explicit error and leave no partial cache directory behind.
- **BUNDLE-003**: WHEN a custom binary bundle already includes a compatible shell binary (`mongosh` or `mongo` for MongoDB 3.6), THEN `BinaryManager.InstallLocalBundle` SHALL preserve the bundled shell binary without attempting a network download; WHEN the bundle omits `mongosh` for MongoDB 4.0+, THEN it SHALL acquire the pinned compatible `mongosh` via `ensureShell`.
- **BUNDLE-004**: WHEN a custom binary bundle is installed for a second time with identical content, THEN `BinaryManager.InstallLocalBundle` SHALL reuse the existing content-addressed cache slot idempotently without re-extracting or overwriting binaries a running cluster may be executing.
- **BUNDLE-005**: WHEN `mup cluster deploy` is invoked with `--binary-bundle <path>`, THEN the generated deployment plan SHALL record the resolved `binary_bundle` path in `OpDownloadBinary` parameters, `DownloadBinaryHandler` SHALL install/reuse the bundle via `InstallLocalBundle` instead of downloading upstream binaries, and the deployed cluster SHALL run using the bundled binaries.
- **BUNDLE-006**: WHEN `mup cluster upgrade` is invoked with `--binary-bundle <path>`, THEN `LocalUpgrader` and `LocalNodeOperations` SHALL source target binaries from `InstallLocalBundle` for the upgrade version instead of downloading upstream binaries.
- **BUNDLE-007**: WHEN `mup playground start` is invoked with `--binary-bundle <path>`, THEN `Deployer` SHALL deploy the local playground using the custom binary bundle without downloading upstream MongoDB server binaries.
- **BUNDLE-008**: WHEN `mup cluster deploy` is invoked with `--binary-bundle <path>` and a sharded topology (containing `mongos` routers), THEN pre-flight validation SHALL verify that `mongos` exists in the resolved binary directory.
