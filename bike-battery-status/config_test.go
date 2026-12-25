package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		args              []string
		env, config, want string // no address is expected when want is empty
	}{
		"argument first":    {args: []string{"ARG"}, env: "ENV", config: "BIKE_BATTERY_DEV=CONF\n", want: "ARG"},
		"then environment":  {env: "ENV", config: "BIKE_BATTERY_DEV=CONF\n", want: "ENV"},
		"then config":       {args: []string{"-json"}, config: "# comment\nBIKE_BATTERY_DEV = \"CONF\"\n", want: "CONF"},
		"no config":         {},
		"too many, not one": {args: []string{"A", "B"}, env: "ENV"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(addressKey, tc.env)
			if tc.config != "" {
				dir := filepath.Join(home, ".config")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "bike-battery-status.conf"), []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			opts, err := parseReadOptions(tc.args)
			if opts.address != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("got %q, %v, want %q", opts.address, err, tc.want)
			}
		})
	}
}
