package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/djalmajr/soho/internal/install"
)

// TestUpdateInstallPathAcceptsNoticesAssetInSums proves the install path
// soho update runs (internal/cli/update.go calls install.Run) accepts a
// SHA256SUMS that carries the seventh THIRD_PARTY_NOTICES.md entry
// alongside the six artifacts.
func TestUpdateInstallPathAcceptsNoticesAssetInSums(t *testing.T) {
	payload := []byte("soho fake release payload\n")
	artifact := "soho_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		artifact += ".exe"
	}
	sum := sha256.Sum256(payload)
	sums := hex.EncodeToString(sum[:]) + "  " + artifact + "\n" +
		strings.Repeat("b", 64) + "  THIRD_PARTY_NOTICES.md\n"
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
			_, _ = io.WriteString(w, sums)
		case strings.HasSuffix(r.URL.Path, "/"+artifact):
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	installDir := filepath.Join(t.TempDir(), "bin")
	res, err := install.Run(context.Background(), install.Options{
		Architecture: runtime.GOARCH,
		Client:       &http.Client{Transport: &http.Transport{Proxy: nil}},
		InstallDir:   installDir,
		OS:           runtime.GOOS,
		ReleaseBase:  server.URL,
		Version:      "",
	})
	if err != nil {
		t.Fatalf("install.Run with a notices entry in SHA256SUMS: %v", err)
	}
	installed, err := os.ReadFile(filepath.Join(installDir, "soho"+installBinarySuffix()))
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != string(payload) {
		t.Fatalf("installed bytes = %q, want the served payload", installed)
	}
	if res.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("res.Digest = %q, want %q", res.Digest, hex.EncodeToString(sum[:]))
	}
}

func installBinarySuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
