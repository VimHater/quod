package lean

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultNamesCacheDir is ~/.quod/names.
func DefaultNamesCacheDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".quod", "names"), nil
}

// NamesCachePath is the cache file for cfg's declaration names:
// <dir>/<hash of project dir, imports, toolchain, dependency pins and
// Names.lean>.txt, so any change to those makes a new dump.
func NamesCachePath(cfg Config, dir string) string {
	cfg = cfg.withDefaults()
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", cfg.ProjectDir, strings.Join(cfg.Imports, ","))
	for _, f := range []string{"lean-toolchain", "lake-manifest.json", "Harness/Names.lean"} {
		b, _ := os.ReadFile(filepath.Join(cfg.ProjectDir, f))
		h.Write(b)
	}
	return filepath.Join(dir, hex.EncodeToString(h.Sum(nil))[:16]+".txt")
}

// LoadNames returns the declaration-name index for cfg, from the cache in
// dir when present, otherwise by running DumpNames (minutes with Mathlib)
// and caching the result. cached reports which happened.
func LoadNames(ctx context.Context, cfg Config, dir string) (idx *NameIndex, cached bool, err error) {
	path := NamesCachePath(cfg, dir)
	if idx, err := LoadNameIndex(path); err == nil && idx.Len() > 0 {
		return idx, true, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	tmp := path + ".tmp"
	defer os.Remove(tmp)
	if _, err := DumpNames(ctx, cfg, tmp); err != nil {
		return nil, false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, false, err
	}
	idx, err = LoadNameIndex(path)
	return idx, false, err
}
