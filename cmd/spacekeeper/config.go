package main

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/store"
)

// config is the agent's config file, ~/.config/spacekeeper/config.toml,
// read at watch start.
type config struct {
	Unmanaged []string `toml:"unmanaged"` // apps whose windows are never kept: bundle ids, or names of apps with none
	Keep      int      `toml:"keep"`      // windows kept per app past the retention cutoff
}

// defaultConfig is the config when the file is missing.
func defaultConfig() config { return config{Keep: 9} }

// readConfig reads the config file at path; a missing file means the
// defaults, and a key the file leaves out keeps its default. A key it does
// not know is an error, so a misspelt one doesn't fall back to the default
// unnoticed.
func readConfig(path string) (config, error) {
	c := defaultConfig()
	md, err := toml.DecodeFile(path, &c)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return config{}, fmt.Errorf("config %s: %w", path, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = k.String()
		}
		return config{}, fmt.Errorf("config %s: unknown keys %s", path, strings.Join(keys, ", "))
	}
	if c.Keep < 1 {
		return config{}, fmt.Errorf("config %s: keep is %d, want at least 1", path, c.Keep)
	}
	return c, nil
}

// manages reports whether spacekeeper manages an app: not on the unmanaged
// list, and present at two logins.
func (c config) manages(st *store.Store, a arrangement.App) (bool, error) {
	if c.listed(a.Bundle, a.Name) {
		return false, nil
	}
	return st.Managed(a)
}

// listed reports whether the unmanaged list names an app: by bundle id, or by
// name for an app with none.
func (c config) listed(bundle, name string) bool {
	for _, u := range c.Unmanaged {
		if (bundle != "" && u == bundle) || (bundle == "" && u == name) {
			return true
		}
	}
	return false
}
