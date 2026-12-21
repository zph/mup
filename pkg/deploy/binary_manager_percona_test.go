package deploy

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// [UPG-002] Integration tests for Percona Server for MongoDB downloads
// These tests verify we can download and extract Percona binaries

func TestBinaryManager_GetBinPathWithVariant_Percona(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	bm, err := NewBinaryManager()
	if err != nil {
		t.Fatalf("Failed to create binary manager: %v", err)
	}
	defer bm.Close()

	platform := Platform{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	// Test cases for different Percona versions
	testCases := []struct {
		name    string
		version string
		variant Variant
	}{
		{
			name:    "percona-8.0",
			version: "8.0.12-4",
			variant: VariantPercona,
		},
		{
			name:    "percona-7.0",
			version: "7.0.24-13",
			variant: VariantPercona,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Download Percona binaries
			binPath, err := bm.GetBinPathWithVariant(tc.version, tc.variant, platform)
			if err != nil {
				t.Fatalf("GetBinPathWithVariant(%s, %s, %+v) failed: %v", tc.version, tc.variant, platform, err)
			}

			// Verify bin path exists
			if _, err := os.Stat(binPath); os.IsNotExist(err) {
				t.Fatalf("Bin path %s does not exist", binPath)
			}

			// Verify mongod binary exists
			mongodPath := filepath.Join(binPath, "mongod")
			if runtime.GOOS == "windows" {
				mongodPath += ".exe"
			}
			if _, err := os.Stat(mongodPath); os.IsNotExist(err) {
				t.Fatalf("mongod binary not found at %s", mongodPath)
			}

			// Verify mongod is executable (Unix only)
			if runtime.GOOS != "windows" {
				info, err := os.Stat(mongodPath)
				if err != nil {
					t.Fatalf("Failed to stat mongod: %v", err)
				}
				if info.Mode().Perm()&0111 == 0 {
					t.Errorf("mongod is not executable: mode %v", info.Mode())
				}
			}

			t.Logf("✓ Successfully downloaded and verified %s %s at %s", tc.variant, tc.version, binPath)
		})
	}
}

func TestBinaryManager_BuildPerconaURL(t *testing.T) {
	// LOCAL-067: every probe uses the configured local transport and root.
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodHead {
			t.Errorf("method %s", r.Method)
		}
		if !strings.HasPrefix(r.URL.Path, "/prefix/percona-server-mongodb-") {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := server.Client()
	client.Transport = &perconaProbeTransport{base: client.Transport, host: strings.TrimPrefix(server.URL, "http://")}
	bm := &BinaryManager{httpClient: client, perconaDownloadBaseURL: server.URL + "/prefix/"}
	defer func() {
		if requests != 2 {
			t.Errorf("requests = %d, want 2", requests)
		}
	}()

	testCases := []struct {
		name     string
		version  string
		platform Platform
		wantErr  bool
	}{
		{
			name:    "linux-amd64-8.0",
			version: "8.0.12-4",
			platform: Platform{
				OS:   "linux",
				Arch: "amd64",
			},
			wantErr: false,
		},
		{
			name:    "linux-amd64-7.0",
			version: "7.0.24-13",
			platform: Platform{
				OS:   "linux",
				Arch: "amd64",
			},
			wantErr: false,
		},
		{
			name:    "invalid-version-format",
			version: "7",
			platform: Platform{
				OS:   "linux",
				Arch: "amd64",
			},
			wantErr: true,
		},
		{
			name:    "unsupported-os",
			version: "7.0.24-13",
			platform: Platform{
				OS:   "windows",
				Arch: "amd64",
			},
			wantErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run("LOCAL-067/"+tc.name, func(t *testing.T) {
			url, err := bm.buildPerconaURL(tc.version, tc.platform)

			if tc.wantErr {
				if err == nil {
					t.Errorf("buildPerconaURL(%s, %+v) expected error, got none", tc.version, tc.platform)
				}
				return
			}

			if err != nil {
				t.Errorf("buildPerconaURL(%s, %+v) unexpected error: %v", tc.version, tc.platform, err)
				return
			}

			if url == "" {
				t.Errorf("buildPerconaURL(%s, %+v) returned empty URL", tc.version, tc.platform)
				return
			}

			// URL should contain the version and platform
			expectedSubstrings := []string{
				"percona-server-mongodb",
				tc.version,
			}

			for _, substr := range expectedSubstrings {
				if !contains(url, substr) {
					t.Errorf("URL %s does not contain expected substring %s", url, substr)
				}
			}

			t.Logf("✓ Built Percona URL for %s %+v: %s", tc.version, tc.platform, url)
		})
	}
}

func TestBinaryManager_GetBinPathWithVariant_MongoDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	bm, err := NewBinaryManager()
	if err != nil {
		t.Fatalf("Failed to create binary manager: %v", err)
	}
	defer bm.Close()

	platform := Platform{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	// Test that VariantMongo still works (backward compatibility)
	binPath, err := bm.GetBinPathWithVariant("7.0", VariantMongo, platform)
	if err != nil {
		t.Fatalf("GetBinPathWithVariant(7.0, mongo, %+v) failed: %v", platform, err)
	}

	// Verify mongod exists
	mongodPath := filepath.Join(binPath, "mongod")
	if runtime.GOOS == "windows" {
		mongodPath += ".exe"
	}
	if _, err := os.Stat(mongodPath); os.IsNotExist(err) {
		t.Fatalf("mongod binary not found at %s", mongodPath)
	}

	t.Logf("✓ Mongo variant (default) works correctly")
}

func TestBinaryManager_GetBinPathWithVariant_InvalidVariant(t *testing.T) {
	// Test that invalid variant string is rejected by ParseVariant
	_, err := ParseVariant("mariadb")
	if err == nil {
		t.Error("Expected error for invalid variant string, got none")
	}

	if !contains(err.Error(), "unknown variant") {
		t.Errorf("Expected 'unknown variant' error, got: %v", err)
	}

	t.Logf("✓ Invalid variant string correctly rejected")
}

// Helper function to check if string contains substring
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > len(substr) && (s[:len(substr)] == substr || s[len(s)-len(substr):] == substr || containsMiddle(s, substr)))
}

func containsMiddle(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// LOCAL-067: reject every request outside the local configured server.
type perconaProbeTransport struct {
	base      http.RoundTripper
	host      string
	calls     int
	failFirst bool
	failure   error
}

func (p *perconaProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != p.host {
		return nil, fmt.Errorf("external probe forbidden: %s", r.URL.Host)
	}
	p.calls++
	if p.failFirst && p.calls == 1 {
		return nil, p.failure
	}
	return p.base.RoundTrip(r)
}
func TestBinaryManager_PerconaHEADStatuses(t *testing.T) {
	for _, status := range []int{200, 301, 302, 404, 500} {
		t.Run(fmt.Sprintf("LOCAL-067/%d", status), func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodHead {
					t.Errorf("method %s", r.Method)
				}
				code := status
				if requests > 1 {
					code = http.StatusOK
				}
				w.WriteHeader(code)
			}))
			defer server.Close()
			client := server.Client()
			transport := &perconaProbeTransport{base: client.Transport, host: strings.TrimPrefix(server.URL, "http://")}
			client.Transport = transport
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			bm := &BinaryManager{httpClient: client, perconaDownloadBaseURL: server.URL + "/root/"}
			url, err := bm.buildPerconaURL("8.0.12-4", Platform{OS: "linux", Arch: "arm64"})
			if err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			wantOS := "bookworm"
			if status >= 400 {
				wantCalls = 2
				wantOS = "jammy"
			}
			if requests != wantCalls || !strings.Contains(url, "aarch64."+wantOS) {
				t.Fatalf("requests %d, url %s", requests, url)
			}
			before := transport.calls
			for _, platform := range []Platform{{OS: "windows", Arch: "amd64"}, {OS: "darwin", Arch: "amd64"}} {
				if _, err := bm.buildPerconaURL("8.0.12-4", platform); err == nil {
					t.Error("unsupported OS accepted")
				}
			}
			if transport.calls != before {
				t.Error("unsupported OS sent request")
			}
			sentinel := errors.New("transport failure")
			transport.failFirst = true
			transport.failure = sentinel
			transport.calls = 0
			if _, err := bm.buildPerconaURL("8.0.12-4", Platform{OS: "linux", Arch: "amd64"}); err != nil {
				t.Fatal(err)
			}
			if transport.calls != 2 {
				t.Errorf("transport fallback calls %d", transport.calls)
			}
			bm.httpClient = &http.Client{Transport: perconaFailTransport{err: sentinel}}
			if _, err := bm.buildPerconaURL("8.0.12-4", Platform{OS: "linux", Arch: "amd64"}); !errors.Is(err, sentinel) {
				t.Errorf("lost transport error: %v", err)
			}
		})
	}
}

type perconaFailTransport struct{ err error }

func (p perconaFailTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, p.err }
func TestBinaryManager_PerconaDebFallback(t *testing.T) {
	t.Run("LOCAL-067", func(t *testing.T) {
		const version = "8.0.12-4"
		const pool = "pool/main/p/percona-server-mongodb/"
		sum := strings.Repeat("a", 64)
		heads, gets := 0, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/downloads/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodHead {
				heads++
				if !strings.HasPrefix(r.URL.Path, "/repo/psmdb-80/apt/"+pool) || !strings.HasSuffix(r.URL.Path, ".noble_amd64.deb") {
					t.Errorf("deb path %s", r.URL.Path)
				}
				w.WriteHeader(http.StatusOK)
				return
			}
			gets++
			if r.URL.Path != "/repo/psmdb-80/apt/dists/noble/main/binary-amd64/Packages" {
				t.Errorf("index path %s", r.URL.Path)
			}
			for _, component := range []string{"server", "mongos"} {
				if _, err := fmt.Fprintf(w, "Filename: %spercona-server-mongodb-%s_%s.noble_amd64.deb\nSHA256: %s\n\n", pool, component, version, sum); err != nil {
					t.Error(err)
				}
			}
		}))
		defer server.Close()
		client := server.Client()
		client.Transport = &perconaProbeTransport{base: client.Transport, host: strings.TrimPrefix(server.URL, "http://")}
		bm := &BinaryManager{httpClient: client, perconaDownloadBaseURL: server.URL + "/downloads/", perconaRepositoryBaseURL: server.URL + "/repo/"}
		platform := Platform{OS: "linux", Arch: "amd64"}
		if _, err := bm.buildPerconaURL(version, platform); err == nil {
			t.Fatal("tarball expected to fail")
		}
		urls, err := bm.buildPerconaDebURLs(version, platform)
		if err != nil {
			t.Fatal(err)
		}
		if len(urls) != 2 || heads != 2 || gets != 1 {
			t.Fatalf("urls %v HEADs %d GETs %d", urls, heads, gets)
		}
		for _, url := range urls {
			if got, ok := bm.publishedChecksum(url); !ok || got != sum {
				t.Errorf("checksum %s %t", got, ok)
			}
		}
	})
}
