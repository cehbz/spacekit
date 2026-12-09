package main

// config is the agent's config file, ~/.config/spacekeeper/config.toml,
// read at watch start.
type config struct {
	Unmanaged []string // apps whose windows are never kept: bundle ids, or names of apps with none
	Keep      int      // windows kept per app past the retention cutoff
}

// defaultConfig is the config when the file is missing.
func defaultConfig() config { return config{Keep: 9} }

// readConfig reads the config file at path; a missing file means the
// defaults.
//
// Stub: returns the defaults without reading path.
func readConfig(path string) (config, error) { return defaultConfig(), nil }
