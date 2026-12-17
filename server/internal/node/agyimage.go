package node

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

const agyMaxImageBytes = 1152 << 10

// agyMediaImage loads and verifies one referenced image from the rooted export.
func agyMediaImage(media agyMedia, brain *os.Root) (*proto.Image, error) {
	var data []byte
	var err error
	if media.URI() != "" {
		data, err = agyReadImageFile(brain, media.URI())
	} else if len(media.Data()) <= base64.StdEncoding.EncodedLen(agyMaxImageBytes) {
		data, err = base64.StdEncoding.Strict().DecodeString(media.Data())
	}
	if err != nil || len(data) == 0 || len(data) > agyMaxImageBytes || http.DetectContentType(data) != media.Mime() ||
		(media.Mime() == "image/webp" && (len(data) < 15 || string(data[8:15]) != "WEBPVP8")) {
		return nil, fmt.Errorf("Antigravity image unavailable")
	}
	return &proto.Image{Mime: media.Mime(), Data: base64.StdEncoding.EncodeToString(data)}, nil
}

func agyReadImageFile(brain *os.Root, ref string) ([]byte, error) {
	name := agyImagePath(ref)
	if name == "" {
		return nil, os.ErrInvalid
	}
	lstat, open := os.Lstat, openNoBlock
	if !filepath.IsAbs(name) {
		lstat = brain.Lstat
		open = func(name string) (*os.File, error) { return openKnowledgeFile(brain, name) }
	}
	info, err := lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > agyMaxImageBytes {
		return nil, os.ErrInvalid
	}
	file, err := open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() > agyMaxImageBytes {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(file, agyMaxImageBytes+1))
}
