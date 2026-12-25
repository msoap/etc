package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// addressKey is both the environment variable and the key in the config file.
const addressKey = "BIKE_BATTERY_DEV"

// defaultAddress returns the address to use when none is given on the command line:
// from the environment, or else from ~/.config/bike-battery-status.conf.
func defaultAddress() (string, error) {
	if addr := strings.TrimSpace(os.Getenv(addressKey)); addr != "" {
		return addr, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".config", "bike-battery-status.conf")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("reading the config: %w", err)
	}
	if addr := configValue(string(data), addressKey); addr != "" {
		return addr, nil
	}
	return "", fmt.Errorf("no address: pass it as an argument, or set %s in the environment or in %s", addressKey, path)
}

// configValue finds a key in KEY=value lines. Other lines, such as comments, are ignored.
func configValue(data, key string) string {
	for line := range strings.Lines(data) {
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
