package deploy

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failRoundTripper struct {
	t *testing.T
}

func (f failRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Fatalf("unexpected network request to %s during local bundle installation", req.URL.String())
	return nil, nil
}

func writeTarGzBundle(t *testing.T, archivePath string, entries map[string]struct {
	body string
	mode int64
}) {
	t.Helper()
	f, err := os.Create(archivePath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	gz := gzip.NewWriter(f)
	defer func() { _ = gz.Close() }()

	tw := tar.NewWriter(gz)
	defer func() { _ = tw.Close() }()

	for name, spec := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: spec.mode,
			Size: int64(len(spec.body)),
		}
		require.NoError(t, tw.WriteHeader(hdr))
		_, err := tw.Write([]byte(spec.body))
		require.NoError(t, err)
	}
}

func writeZipBundle(t *testing.T, archivePath string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(archivePath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	zw := zip.NewWriter(f)
	defer func() { _ = zw.Close() }()

	for name, body := range entries {
		hdr := &zip.FileHeader{Name: name}
		hdr.SetMode(0o755)
		w, err := zw.CreateHeader(hdr)
		require.NoError(t, err)
		_, err = w.Write([]byte(body))
		require.NoError(t, err)
	}
}

// BUNDLE-001, BUNDLE-003, BUNDLE-004
func TestInstallLocalBundle_TarGzMongoLayout(t *testing.T) {
	storageDir := t.TempDir()
	cacheDir := filepath.Join(storageDir, "packages")
	bm := &BinaryManager{
		cacheDir:   cacheDir,
		storageDir: storageDir,
		binPaths:   make(map[string]string),
		httpClient: &http.Client{Transport: failRoundTripper{t: t}},
	}

	archivePath := filepath.Join(t.TempDir(), "mongodb-linux-aarch64-8.0.38-custom.tgz")
	writeTarGzBundle(t, archivePath, map[string]struct {
		body string
		mode int64
	}{
		"mongodb-linux-aarch64-8.0.38-custom/bin/mongod":  {body: "#!/bin/sh\necho mongod-custom\n", mode: 0o755},
		"mongodb-linux-aarch64-8.0.38-custom/bin/mongos":  {body: "#!/bin/sh\necho mongos-custom\n", mode: 0o755},
		"mongodb-linux-aarch64-8.0.38-custom/bin/mongosh": {body: "#!/bin/sh\necho mongosh-custom\n", mode: 0o755},
	})

	platform := Platform{OS: "darwin", Arch: "arm64"}
	binPath, err := bm.InstallLocalBundle(archivePath, "8.0.38", platform)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(binPath, cacheDir), "expected binPath under cacheDir, got %s", binPath)
	assert.FileExists(t, filepath.Join(binPath, "mongod"))
	assert.FileExists(t, filepath.Join(binPath, "mongos"))
	assert.FileExists(t, filepath.Join(binPath, "mongosh"))

	// BUNDLE-004: second call with identical bundle reuses the same cache slot idempotently.
	binPath2, err := bm.InstallLocalBundle(archivePath, "8.0.38", platform)
	require.NoError(t, err)
	assert.Equal(t, binPath, binPath2)
}

// BUNDLE-001: zip archive, extracted root directory (<root>/bin/mongod), and direct bin directory (<dir>/mongod).
func TestInstallLocalBundle_ZipAndDirectoryLayouts(t *testing.T) {
	platform := Platform{OS: "darwin", Arch: "arm64"}

	t.Run("zip archive", func(t *testing.T) {
		storageDir := t.TempDir()
		bm := &BinaryManager{
			cacheDir:   filepath.Join(storageDir, "packages"),
			storageDir: storageDir,
			binPaths:   make(map[string]string),
			httpClient: &http.Client{Transport: failRoundTripper{t: t}},
		}
		zipPath := filepath.Join(t.TempDir(), "mongodb-macos-arm64-8.0.zip")
		writeZipBundle(t, zipPath, map[string]string{
			"mongodb-macos-arm64-8.0/bin/mongod":  "#!/bin/sh\necho d\n",
			"mongodb-macos-arm64-8.0/bin/mongosh": "#!/bin/sh\necho sh\n",
		})
		binPath, err := bm.InstallLocalBundle(zipPath, "8.0", platform)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(binPath, "mongod"))
		assert.FileExists(t, filepath.Join(binPath, "mongosh"))
	})

	t.Run("extracted mongodb root directory", func(t *testing.T) {
		storageDir := t.TempDir()
		bm := &BinaryManager{
			cacheDir:   filepath.Join(storageDir, "packages"),
			storageDir: storageDir,
			binPaths:   make(map[string]string),
			httpClient: &http.Client{Transport: failRoundTripper{t: t}},
		}
		rootDir := filepath.Join(t.TempDir(), "mongodb-custom-8.0")
		writeBinary(t, filepath.Join(rootDir, "bin"), "mongod", "#!/bin/sh\necho root-d\n")
		writeBinary(t, filepath.Join(rootDir, "bin"), "mongos", "#!/bin/sh\necho root-s\n")
		writeBinary(t, filepath.Join(rootDir, "bin"), "mongosh", "#!/bin/sh\necho root-sh\n")

		binPath, err := bm.InstallLocalBundle(rootDir, "8.0", platform)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(binPath, "mongod"))
		assert.FileExists(t, filepath.Join(binPath, "mongos"))
		assert.FileExists(t, filepath.Join(binPath, "mongosh"))
	})

	t.Run("direct bin directory", func(t *testing.T) {
		storageDir := t.TempDir()
		bm := &BinaryManager{
			cacheDir:   filepath.Join(storageDir, "packages"),
			storageDir: storageDir,
			binPaths:   make(map[string]string),
			httpClient: &http.Client{Transport: failRoundTripper{t: t}},
		}
		dir := filepath.Join(t.TempDir(), "custom-bin")
		writeBinary(t, dir, "mongod", "#!/bin/sh\necho direct-d\n")
		writeBinary(t, dir, "mongosh", "#!/bin/sh\necho direct-sh\n")

		binPath, err := bm.InstallLocalBundle(dir, "8.0", platform)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(binPath, "mongod"))
		assert.FileExists(t, filepath.Join(binPath, "mongosh"))
	})

	t.Run("different bundle contents get distinct cache slots", func(t *testing.T) {
		storageDir := t.TempDir()
		bm := &BinaryManager{
			cacheDir:   filepath.Join(storageDir, "packages"),
			storageDir: storageDir,
			binPaths:   make(map[string]string),
			httpClient: &http.Client{Transport: failRoundTripper{t: t}},
		}
		dir1 := filepath.Join(t.TempDir(), "b1")
		writeBinary(t, dir1, "mongod", "#!/bin/sh\necho v1\n")
		writeBinary(t, dir1, "mongosh", "#!/bin/sh\necho sh\n")

		dir2 := filepath.Join(t.TempDir(), "b2")
		writeBinary(t, dir2, "mongod", "#!/bin/sh\necho v2\n")
		writeBinary(t, dir2, "mongosh", "#!/bin/sh\necho sh\n")

		p1, err := bm.InstallLocalBundle(dir1, "8.0", platform)
		require.NoError(t, err)
		p2, err := bm.InstallLocalBundle(dir2, "8.0", platform)
		require.NoError(t, err)
		assert.NotEqual(t, p1, p2)
	})
}

// BUNDLE-002: rejects missing paths, missing mongod, and traversal archives without leaving partial cache dirs.
func TestInstallLocalBundle_ErrorsAndTraversalRejected(t *testing.T) {
	platform := Platform{OS: "darwin", Arch: "arm64"}

	t.Run("missing path", func(t *testing.T) {
		storageDir := t.TempDir()
		bm := &BinaryManager{
			cacheDir:   filepath.Join(storageDir, "packages"),
			storageDir: storageDir,
			binPaths:   make(map[string]string),
		}
		_, err := bm.InstallLocalBundle(filepath.Join(t.TempDir(), "does-not-exist.tgz"), "8.0", platform)
		require.Error(t, err)
	})

	t.Run("missing mongod", func(t *testing.T) {
		storageDir := t.TempDir()
		cacheDir := filepath.Join(storageDir, "packages")
		bm := &BinaryManager{
			cacheDir:   cacheDir,
			storageDir: storageDir,
			binPaths:   make(map[string]string),
		}
		dir := filepath.Join(t.TempDir(), "no-mongod")
		writeBinary(t, filepath.Join(dir, "bin"), "mongos", "#!/bin/sh\n")
		_, err := bm.InstallLocalBundle(dir, "8.0", platform)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mongod")
		entries, _ := os.ReadDir(cacheDir)
		assert.Empty(t, entries, "no partial cache directory should remain on failure")
	})

	t.Run("path traversal tar rejected", func(t *testing.T) {
		storageDir := t.TempDir()
		cacheDir := filepath.Join(storageDir, "packages")
		bm := &BinaryManager{
			cacheDir:   cacheDir,
			storageDir: storageDir,
			binPaths:   make(map[string]string),
		}
		badTar := filepath.Join(t.TempDir(), "evil.tgz")
		writeTarGzBundle(t, badTar, map[string]struct {
			body string
			mode int64
		}{
			"mongodb-custom/../../escaped": {body: "evil", mode: 0o755},
		})
		_, err := bm.InstallLocalBundle(badTar, "8.0", platform)
		require.Error(t, err)
		entries, _ := os.ReadDir(cacheDir)
		assert.Empty(t, entries)
	})
}
