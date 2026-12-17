package orca

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// ImageKeep is how long an image written for Orca stays: it only has to last until Orca has read it.
const ImageKeep = 24 * time.Hour

// Images writes the phone's images out as files for Orca (Orca takes images as files on this machine), named by
// their content, in a folder of this user only; images older than ImageKeep go first.
func Images(images []proto.Image) ([]string, error) {
	if len(images) == 0 {
		return nil, nil
	}
	dir, err := localpath.PrivateCacheDir("orca-images")
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	pruneOlder(dir, ImageKeep)
	var paths []string
	for _, img := range images {
		data := img.Data
		if _, after, ok := strings.Cut(data, ";base64,"); ok {
			data = after
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, fmt.Errorf("image: %w", err)
		}
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[img.Mime]
		if ext == "" {
			ext = ".png"
		}
		sum := sha256.Sum256(raw)
		p := filepath.Join(dir, hex.EncodeToString(sum[:12])+ext)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// pruneOlder removes entries in dir whose modification time is older than keep.
func pruneOlder(dir string, keep time.Duration) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
