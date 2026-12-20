package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/zph/mup/pkg/mongo"
)

const (
	customBundleCachePrefix = "custom"
	customBundleDigestLen   = 12
)

// InstallLocalBundle installs a local custom MongoDB binary bundle into the
// package cache and returns the resolved bin/ directory path.
//
// Accepted bundle formats (matching MongoDB's release layout):
//   - .tgz / .tar.gz archive containing <root>/bin/mongod (or bin/mongod)
//   - .zip archive containing <root>/bin/mongod (or bin/mongod)
//   - extracted MongoDB root directory (<dir>/bin/mongod)
//   - direct bin directory (<dir>/mongod)
//
// BUNDLE-001, BUNDLE-002, BUNDLE-003, BUNDLE-004
func (bm *BinaryManager) InstallLocalBundle(bundlePath, version string, platform Platform) (string, error) {
	if strings.TrimSpace(bundlePath) == "" {
		return "", fmt.Errorf("binary bundle path cannot be empty")
	}

	absPath, err := filepath.Abs(bundlePath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve binary bundle path %q: %w", bundlePath, err)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return "", fmt.Errorf("binary bundle %q not accessible: %w", absPath, err)
	}

	var (
		digest       string
		sourceBinDir string
		cleanupDir   string
	)
	defer func() {
		if cleanupDir != "" {
			_ = os.RemoveAll(cleanupDir)
		}
	}()

	if info.IsDir() {
		sourceBinDir, err = findLocalBundleBinDir(absPath, platform)
		if err != nil {
			return "", fmt.Errorf("invalid binary bundle directory %q: %w", absPath, err)
		}
		digest, err = hashBinDirectory(sourceBinDir)
		if err != nil {
			return "", fmt.Errorf("failed to fingerprint binary bundle directory %q: %w", sourceBinDir, err)
		}
	} else {
		digest, err = hashFileSHA256(absPath)
		if err != nil {
			return "", fmt.Errorf("failed to fingerprint binary bundle archive %q: %w", absPath, err)
		}
	}

	shortDigest := digest
	if len(shortDigest) > customBundleDigestLen {
		shortDigest = shortDigest[:customBundleDigestLen]
	}

	platformKey := platform.Key()
	cacheKey := fmt.Sprintf("%s-%s-%s-%s", customBundleCachePrefix, version, shortDigest, platformKey)
	cacheDir := filepath.Join(bm.cacheDir, cacheKey)
	binPath := filepath.Join(cacheDir, cacheBinDirName)

	bm.mu.Lock()
	if cached, ok := bm.binPaths[cacheKey]; ok && cacheIsComplete(filepath.Dir(cached)) {
		bm.mu.Unlock()
		return cached, nil
	}
	bm.mu.Unlock()

	// BUNDLE-004: reuse identical cached bundle idempotently without touching running binaries.
	if cacheIsComplete(cacheDir) {
		if err := bm.ensureShellForBundle(version, platform, binPath); err != nil {
			return "", fmt.Errorf("failed to ensure compatible shell for custom bundle: %w", err)
		}
		fmt.Printf("  ✓ Custom MongoDB %s bundle (%s) cached at %s\n", version, shortDigest, binPath)
		bm.mu.Lock()
		if bm.binPaths == nil {
			bm.binPaths = make(map[string]string)
		}
		bm.binPaths[cacheKey] = binPath
		bm.mu.Unlock()
		return binPath, nil
	}

	if !info.IsDir() {
		extractDir, err := os.MkdirTemp("", fmt.Sprintf("mup-bundle-%s-*", shortDigest))
		if err != nil {
			return "", fmt.Errorf("failed to create temp directory for bundle extraction: %w", err)
		}
		cleanupDir = extractDir

		archiveFile, err := os.Open(absPath)
		if err != nil {
			return "", fmt.Errorf("failed to open binary bundle %q: %w", absPath, err)
		}
		extractErr := bm.extractLocalBundleArchive(archiveFile, absPath, extractDir)
		_ = archiveFile.Close()
		if extractErr != nil {
			return "", fmt.Errorf("failed to extract binary bundle %q: %w", absPath, extractErr)
		}

		sourceBinDir, err = findLocalBundleBinDir(extractDir, platform)
		if err != nil {
			return "", fmt.Errorf("invalid binary bundle archive %q: %w", absPath, err)
		}
	}

	// BUNDLE-002: validate mongod exists before creating any cache slot.
	if err := verifyExecutableBinary(sourceBinDir, serverBinaryName(platform)); err != nil {
		return "", fmt.Errorf("invalid binary bundle %q: %w", absPath, err)
	}

	stagingDir, err := newCacheStaging(cacheDir)
	if err != nil {
		return "", err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	stagingBin := filepath.Join(stagingDir, cacheBinDirName)
	if err := os.MkdirAll(stagingBin, 0o755); err != nil {
		return "", fmt.Errorf("failed to create bundle staging bin directory: %w", err)
	}

	if err := bm.copyBinaries(sourceBinDir, stagingBin); err != nil {
		return "", fmt.Errorf("failed to copy custom bundle binaries: %w", err)
	}
	if err := verifyExecutableBinary(stagingBin, serverBinaryName(platform)); err != nil {
		return "", fmt.Errorf("staged bundle missing executable %s: %w", serverBinaryName(platform), err)
	}

	// BUNDLE-003: keep bundled shell if present; download pinned mongosh only when omitted.
	if err := bm.ensureShellForBundle(version, platform, stagingBin); err != nil {
		return "", fmt.Errorf("failed to ensure compatible shell for custom bundle: %w", err)
	}

	if err := publishStagedCache(stagingDir, cacheDir); err != nil {
		return "", err
	}
	published = true

	fmt.Printf("  ✓ Installed custom MongoDB %s bundle (%s) at %s\n", version, shortDigest, binPath)

	bm.mu.Lock()
	if bm.binPaths == nil {
		bm.binPaths = make(map[string]string)
	}
	bm.binPaths[cacheKey] = binPath
	bm.mu.Unlock()
	return binPath, nil
}

// ensureShellForBundle preserves a shell binary already provided inside a custom bundle
// and falls back to ensureShell only when no compatible shell was bundled (BUNDLE-003).
func (bm *BinaryManager) ensureShellForBundle(version string, platform Platform, binPath string) error {
	compat, err := mongo.ResolveShellCompatibility(version)
	if err != nil {
		return err
	}
	shellName := compat.Binary
	if platform.OS == "windows" {
		shellName += ".exe"
	}
	if err := verifyExecutableBinary(binPath, shellName); err == nil {
		return nil
	}
	return bm.ensureShell(version, platform, binPath)
}

func (bm *BinaryManager) extractLocalBundleArchive(archive *os.File, archivePath, targetDir string) error {
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return bm.extractZipArchive(archive, targetDir)
	case strings.HasSuffix(lower, ".tgz"), strings.HasSuffix(lower, ".tar.gz"):
		return bm.extractArchive(archive, targetDir)
	default:
		return fmt.Errorf("unsupported archive format %q (expected .tgz, .tar.gz, .zip, or directory)", filepath.Base(archivePath))
	}
}

func serverBinaryName(platform Platform) string {
	if platform.OS == "windows" {
		return "mongod.exe"
	}
	return cacheServerBinary
}

// findLocalBundleBinDir locates the directory containing mongod in either:
//   - <dir>/bin/mongod (MongoDB release archive / extracted root layout)
//   - <dir>/mongod (direct bin directory)
//   - <dir>/<single-or-named-subdir>/bin/mongod (nested single root)
func findLocalBundleBinDir(rootDir string, platform Platform) (string, error) {
	serverBin := serverBinaryName(platform)

	directBin := filepath.Join(rootDir, cacheBinDirName)
	if verifyExecutableBinary(directBin, serverBin) == nil {
		return directBin, nil
	}
	if verifyExecutableBinary(rootDir, serverBin) == nil {
		return rootDir, nil
	}

	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(rootDir, entry.Name(), cacheBinDirName)
		if verifyExecutableBinary(candidate, serverBin) == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %s not found in bundle (expected <root>/bin/%s or <dir>/%s)", serverBin, serverBin, serverBin)
}

func verifyExecutableBinary(dir, name string) error {
	full := filepath.Join(dir, name)
	info, err := os.Stat(full)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", full)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable (mode %o)", full, info.Mode().Perm())
	}
	return nil
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashBinDirectory(binDir string) (string, error) {
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	h := sha256.New()
	for _, name := range names {
		full := filepath.Join(binDir, name)
		info, err := os.Stat(full)
		if err != nil {
			return "", err
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
			continue
		}
		_, _ = io.WriteString(h, name+"\x00")
		f, err := os.Open(full)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		_, _ = io.WriteString(h, "\x00")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
