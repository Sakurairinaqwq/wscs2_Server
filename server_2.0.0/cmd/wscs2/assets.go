package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"wscs2/internal/config"
	"wscs2/internal/legacy"
)

const maxResourceCatalogBytes = 4 << 20

type servingAssets struct {
	resources json.RawMessage
	tables    legacy.TableProvider
}

// Both -check and serving use this read-only loader. Invalid external assets
// must fail before a database is created or a network listener is opened.
func loadServingAssets(c config.Config) (servingAssets, error) {
	var assets servingAssets
	path, err := config.Within(c.Root, "server/configs/client-resources.json")
	if err != nil {
		return assets, err
	}
	f, err := os.Open(path)
	if err != nil {
		return assets, fmt.Errorf("client resource catalog: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxResourceCatalogBytes+1))
	closeErr := f.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return assets, fmt.Errorf("client resource catalog: %w", err)
	}
	if len(data) > maxResourceCatalogBytes || !json.Valid(data) {
		return assets, errors.New("client resource catalog must be valid JSON within 4 MiB")
	}
	assets.resources = data
	assets.tables, err = legacy.LoadTables(c.TablesDir)
	if err != nil {
		return servingAssets{}, fmt.Errorf("configured tables: %w", err)
	}
	return assets, nil
}
