package transcript

// Media is an image attachment referenced by a step's media JSON. The byte
// loading and content-type verification stay in the node runtime.
type AgyMedia struct {
	mime string
	uri  string
	data string
}

// IsImage reports whether the media is a supported raster image with a source.
func (m AgyMedia) IsImage() bool {
	switch m.mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return m.uri != "" || m.data != ""
	}
	return false
}
