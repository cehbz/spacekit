package main

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/cehbz/spacekit/internal/store"
)

// appsCmd reports each app in the store as managed or unmanaged under the
// config file, with its logins and window records; with apply it deletes the
// unmanaged apps' window records.
func appsCmd(w io.Writer, apply bool) error {
	cfg, err := readConfig(filepath.Join(dataDir(), "config.toml"))
	if err != nil {
		return err
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	return reportApps(w, st, cfg, apply)
}

// reportApps prints one line per app, managed|unmanaged, logins, windows,
// bundle id or name; with apply it deletes each unmanaged app's window
// records and prints the deletion.
func reportApps(w io.Writer, st *store.Store, cfg config, apply bool) error {
	apps, err := st.AppRecords()
	if err != nil {
		return err
	}
	for _, a := range apps {
		managed, err := st.Managed(a.App)
		if err != nil {
			return fmt.Errorf("managed %s: %w", a.Name, err)
		}
		state := "managed"
		if !managed || cfg.listed(a.Bundle, a.Name) {
			state = "unmanaged"
		}
		key := a.Bundle
		if key == "" {
			key = a.Name
		}
		fmt.Fprintf(w, "%-9s  %3d  %4d  %s\n", state, a.Logins, a.Windows, key)
		if state == "managed" || !apply || a.Windows == 0 {
			continue
		}
		n, err := st.DeleteAppRecords(a.App)
		if err != nil {
			return fmt.Errorf("delete %s: %w", key, err)
		}
		fmt.Fprintf(w, "deleted %d window(s) of %s\n", n, key)
	}
	return nil
}
