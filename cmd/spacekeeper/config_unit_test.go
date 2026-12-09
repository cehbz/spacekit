package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadConfig(t *testing.T) {
	for _, c := range []struct {
		name    string
		file    *string // nil: no file
		want    config
		wantErr bool
	}{
		{name: "missing file", want: defaultConfig()},
		{name: "both keys", file: ptr("unmanaged = [\"com.apple.finder\", \"Calculator\"]\nkeep = 5\n"),
			want: config{Unmanaged: []string{"com.apple.finder", "Calculator"}, Keep: 5}},
		{name: "keep defaults", file: ptr("unmanaged = [\"b.app\"]\n"), want: config{Unmanaged: []string{"b.app"}, Keep: 9}},
		{name: "keep below one", file: ptr("keep = 0\n"), wantErr: true},
		{name: "malformed", file: ptr("unmanaged = [\n"), wantErr: true},
		{name: "unknown key", file: ptr("unmanged = [\"b.app\"]\n"), wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if c.file != nil {
				if err := os.WriteFile(path, []byte(*c.file), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readConfig(path)
			if c.wantErr {
				if err == nil {
					t.Fatalf("readConfig = %+v, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("readConfig = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestConfigListed(t *testing.T) {
	c := config{Unmanaged: []string{"b.app", "A"}}
	for _, k := range []struct {
		bundle, name string
		want         bool
	}{
		{"b.app", "B", true},
		{"", "A", true},
		{"a.app", "A", false}, // a name lists only an app with no bundle id
		{"c.app", "C", false},
	} {
		if got := c.listed(k.bundle, k.name); got != k.want {
			t.Errorf("listed(%q, %q) = %v, want %v", k.bundle, k.name, got, k.want)
		}
	}
}

func ptr(s string) *string { return &s }
