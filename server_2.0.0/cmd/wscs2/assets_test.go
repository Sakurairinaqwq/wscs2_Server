package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"wscs2/internal/config"
	"wscs2/internal/legacy"
)

func assetFixture(t *testing.T) (config.Config, string) {
	t.Helper()
	root := t.TempDir()
	directory := filepath.Join(root, "server", "configs")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	return config.Config{Root: root, DataFile: filepath.Join(root, "runtime", "data", "unopened.db")}, filepath.Join(directory, "client-resources.json")
}

func TestServingAssetsValidateWithoutCreatingDatabase(t *testing.T) {
	c, path := assetFixture(t)
	if err := os.WriteFile(path, []byte(`{"cars":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	assets, err := loadServingAssets(c)
	if err != nil || assets.tables != nil || string(assets.resources) != `{"cars":[]}` {
		t.Fatalf("local assets: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.Root, "runtime")); !os.IsNotExist(err) {
		t.Fatal("asset validation created runtime data")
	}
}

func TestServingAssetsRejectMissingInvalidOrOversizedResources(t *testing.T) {
	c, path := assetFixture(t)
	if _, err := loadServingAssets(c); err == nil {
		t.Fatal("missing resource catalog accepted")
	}
	for _, content := range [][]byte{[]byte(`{"unfinished":`), bytes.Repeat([]byte(" "), maxResourceCatalogBytes+1)} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadServingAssets(c); err == nil {
			t.Fatal("invalid or oversized resource catalog accepted")
		}
	}
	if _, err := os.Stat(c.DataFile); !os.IsNotExist(err) {
		t.Fatal("rejected assets created a database")
	}
}

func TestServingAssetsRejectConfiguredMissingTablePayload(t *testing.T) {
	c, path := assetFixture(t)
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	c.TablesDir = filepath.Join(c.Root, "server", "configs")
	manifest := `{"profile":"development-only","tables":[{"id":0,"name":"car","file":"missing.zip","md5":"00000000000000000000000000000000"}]}`
	if err := os.WriteFile(filepath.Join(c.TablesDir, "manifest.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadServingAssets(c); err == nil {
		t.Fatal("missing configured table passed startup checks")
	}
	if _, err := os.Stat(c.DataFile); !os.IsNotExist(err) {
		t.Fatal("invalid table configuration created a database")
	}
}

func TestServingAssetsLoadCurrentDevelopmentTables(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	assets, err := loadServingAssets(config.Config{Root: root, TablesDir: filepath.Join(root, "server", "configs", "tables")})
	if err != nil {
		t.Fatal(err)
	}
	catalog, ok := assets.tables.(legacy.TableCatalog)
	if !ok || len(catalog.ListTables()) != 56 {
		t.Fatal("current static directory did not survive the startup loader")
	}
	if _, ok := assets.tables.Lookup("activity_global"); !ok {
		t.Fatal("independent activity table missing")
	}
}
