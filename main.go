package main

import (
	_ "embed"
	"os"

	"lumichera_storage_googledrive/internal/googledrive"
	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

//go:embed config.schema.json
var configSchemaRaw []byte

const (
	pluginID      = "lumichera_storage_googledrive"
	pluginVersion = "1.0.1"
)

func main() {
	os.Exit(storage.RunManagedPlugin(pluginConfig()))
}

func pluginConfig() storage.ManagedPluginConfig {
	return storage.ManagedPluginConfig{
		PluginID:             pluginID,
		Version:              pluginVersion,
		StorageType:          googledrive.DriverType,
		Caps:                 googledrive.DriverCaps,
		OAuthProvider:        true,
		OAuthProviderHandler: googledrive.NewOAuthProviderHandler(),
		Builders:             map[string]storage.PluginDriverBuilder{googledrive.DriverType: buildInstance},
		ConfigSchemaRaw:      configSchemaRaw,
	}
}

func buildInstance(req storage.InstanceInitRequest) (storage.PluginBuiltInstance, error) {
	writeback := storage.NewPluginOAuthWriteback(pluginID, req, nil)
	driver, err := googledrive.NewForPluginInstance(req.DriverName, storage.Options{
		Type:     googledrive.DriverType,
		Root:     req.Root,
		Settings: req.Settings,
	}, writeback, req.Ephemeral)
	if err != nil {
		return storage.PluginBuiltInstance{}, err
	}
	return storage.PluginBuiltInstance{
		Driver:           driver,
		FragmentStrategy: driver.FragmentStrategy(),
	}, nil
}
