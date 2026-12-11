package swarm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
)

// treeDigest identifies names, executable permissions and actual input bytes.
// Links and special files are rejected: a snapshot must not silently depend
// on files outside its directory. Walk visits names in lexical order.
func treeDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported input file: %s", rel)
		}
		if info.IsDir() {
			fmt.Fprintf(h, "dir\x00%s\x00%o\x00", filepath.ToSlash(rel), info.Mode().Perm())
			return nil
		}
		fmt.Fprintf(h, "file\x00%s\x00%o\x00%d\x00", filepath.ToSlash(rel), info.Mode().Perm(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, readErr := io.Copy(h, f)
		closeErr := f.Close()
		if readErr != nil {
			return readErr
		}
		return closeErr
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func buildFingerprint() map[string]string {
	out := map[string]string{}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision", "vcs.modified", "vcs.time":
				out[setting.Key] = setting.Value
			}
		}
	}
	return out
}
