package modelsetup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// What a hosted provider serves is kept on disk beside the models.dev
// catalog, in ~/.kvit-coder/cache, for the same CatalogTTL: each provider's
// GET /models answer in <key>-models.json ("go-models.json"). A program that
// lists the models a provider serves without waiting on the network, as
// `kvit-coder acp` does when a session opens, reads these files and fetches
// them again in the background once they are a day old.

// CacheDir is ~/.kvit-coder/cache, where the catalog and the providers' model
// lists are kept.
func CacheDir() (string, error) {
	dir, err := config.UserDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cache"), nil
}

// listCache is one provider's model list as kept on disk. BaseURL is the
// address it was fetched from, so a list fetched from an address the provider
// no longer uses is not taken for its current one.
type listCache struct {
	FetchedAt time.Time     `json:"fetched_at"`
	BaseURL   string        `json:"base_url"`
	Models    []ListedModel `json:"models"`
}

func listCachePath(dir string, p Provider) string {
	return filepath.Join(dir, p.Key+"-models.json")
}

// CachedList returns the provider's model list as last saved in dir, and
// whether it is younger than CatalogTTL. The list is nil when none was saved
// for the provider's address, or the file cannot be read.
func CachedList(dir string, p Provider, now time.Time) ([]ListedModel, bool) {
	data, err := os.ReadFile(listCachePath(dir, p))
	if err != nil {
		return nil, false
	}
	var c listCache
	if json.Unmarshal(data, &c) != nil || !strings.EqualFold(strings.TrimRight(c.BaseURL, "/"), p.BaseURL) {
		return nil, false
	}
	return c.Models, now.Sub(c.FetchedAt) < CatalogTTL
}

// SaveList keeps a provider's model list in dir.
func SaveList(dir string, p Provider, models []ListedModel, now time.Time) error {
	data, err := json.Marshal(listCache{FetchedAt: now, BaseURL: p.BaseURL, Models: models})
	if err != nil {
		return err
	}
	return writeAtomic(listCachePath(dir, p), data)
}

// RefreshList asks the provider which models it serves and saves the answer
// in dir.
func RefreshList(ctx context.Context, client *http.Client, dir string, p Provider, key string, headers map[string]string, now time.Time) ([]ListedModel, error) {
	listed, err := ListModels(ctx, client, p.BaseURL, key, headers)
	if err != nil {
		return nil, err
	}
	return listed, SaveList(dir, p, listed, now)
}

// CachedCatalog returns the catalog saved in dir without fetching it, and
// whether LoadCatalog would use it as it is: younger than CatalogTTL and
// holding every provider in Providers. The catalog is nil when none is saved
// or the file cannot be read.
func CachedCatalog(dir string, now time.Time) (*Catalog, bool) {
	c, err := readCatalogCache(filepath.Join(dir, catalogFile))
	if err != nil || c == nil {
		return nil, false
	}
	return c, now.Sub(c.FetchedAt) < CatalogTTL && c.covers(CatalogIDs())
}

// writeAtomic writes data to a file of its own beside path and renames it
// over path, so that two programs saving the same cache at once, such as two
// `kvit-coder acp` processes refreshing it, never leave half a file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op once the rename has happened
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(name, path)
}
