package voice

import (
	"net/url"
	"strconv"
	"strings"
)

// The avatar stage's settings (docs/assistant/voice.md "Avatar", #29340): a live talking-head avatar after the call's
// speech, driven through the LiveKit avatar participant protocol. Bad or partial settings warn and leave the avatar
// off; they never stop the extension, and a call without an avatar is the call it always was.

// Avatar settings that were not taken (Config.Warnings). Each leaves the avatar off, but WarnAvatarID and
// WarnAvatarVideo, which only drop that one value.
const (
	WarnAvatarURL     = "avatar_url"       // avatar_url is not an http(s) URL without userinfo, query or fragment
	WarnAvatarDialect = "avatar_dialect"   // avatar_dialect names no dialect this extension speaks
	WarnAvatarID      = "avatar_id"        // avatar_id is not an id: the service's default avatar is used
	WarnAvatarRoom    = "avatar_room_url"  // avatar_room_url is not a ws(s) URL without userinfo, query or fragment
	WarnAvatarKeys    = "avatar_room_keys" // avatar_url is set without the room's address or its API key and secret
	WarnAvatarVideo   = "avatar_video"     // avatar_video is not <max side>@<fps> or <W>x<H>@<fps> in range: the default is used
)

// AvatarDialectGeneric is the dialect any self-hosted LiveKit AvatarRunner dispatcher takes (avatar_dialects.go).
const AvatarDialectGeneric = "generic"

// The video the avatar is asked for when avatar_video does not say: its longer side and frame rate.
const (
	avatarDefaultMaxSide = 720
	avatarDefaultFPS     = 25
)

// AvatarEndpoint is the resolved avatar configuration; the zero value is no avatar (Configured is false).
type AvatarEndpoint struct {
	url      string // the service's start endpoint
	dialect  string
	avatarID string
	roomURL  string // the LiveKit server, ws(s)://
	key      string // sent only to url, as the dialect says
	// apiKey and apiSecret sign the tokens and the RoomService requests on this machine; they are never sent.
	apiKey, apiSecret string
	// maxSide and fps are the video asked for; size is its width and height when avatar_video names them (<width>x
	// <height>@<fps>; maxSide is then the longer of the two), zero when it names only the longer side.
	maxSide, fps int
	size         avatarVideoSize
}

// avatarVideoSize is a video's width and height in pixels. The zero value is a size not known.
type avatarVideoSize struct{ width, height int }

// known: both sides are set.
func (s avatarVideoSize) known() bool { return s.width > 0 && s.height > 0 }

// frame is the size as ready.avatar.video and the avatar frame's video carry it.
func (s avatarVideoSize) frame() map[string]any {
	return map[string]any{"width": s.width, "height": s.height}
}

func (s avatarVideoSize) String() string { return strconv.Itoa(s.width) + "x" + strconv.Itoa(s.height) }

// video is the video asked for as avatar_video writes it: <max side>@<fps>, or <width>x<height>@<fps>.
func (e AvatarEndpoint) video() string {
	if e.size.known() {
		return e.size.String() + "@" + strconv.Itoa(e.fps)
	}
	return strconv.Itoa(e.maxSide) + "@" + strconv.Itoa(e.fps)
}

// Configured reports whether calls can ask for the avatar.
func (e AvatarEndpoint) Configured() bool { return e.url != "" }

// roomAPIURL is the LiveKit server's HTTP origin for its RoomService (ws → http, wss → https).
func (e AvatarEndpoint) roomAPIURL() string {
	if rest, ok := strings.CutPrefix(e.roomURL, "wss://"); ok {
		return "https://" + rest
	}
	return "http://" + strings.TrimPrefix(e.roomURL, "ws://")
}

// HasAvatar reports whether a usable avatar configuration is set.
func (c *Config) HasAvatar() bool { return c != nil && c.avatar.Configured() }

// Avatar is the resolved avatar configuration (the zero AvatarEndpoint when there is none).
func (c *Config) Avatar() AvatarEndpoint {
	if c == nil {
		return AvatarEndpoint{}
	}
	return c.avatar
}

// avatarURLOK: raw is an absolute URL of one of schemes, with a host and no userinfo, query or fragment.
func avatarURLOK(raw string, schemes ...string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.ForceQuery {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	for _, s := range schemes {
		if strings.EqualFold(u.Scheme, s) {
			return true
		}
	}
	return false
}

// lowerScheme is raw with its scheme in lower case (raw is a URL avatarURLOK took).
func lowerScheme(raw string) string {
	if i := strings.Index(raw, "://"); i > 0 {
		return strings.ToLower(raw[:i]) + raw[i:]
	}
	return raw
}

// The sides avatar_video may name, and the frame rates.
const (
	avatarSideLeast, avatarSideMost = 128, 1920
	avatarFPSMost                   = 60
)

// parseAvatarVideo reads avatar_video: "<max side>@<fps>" (128–1920 and 1–60), or "<width>x<height>@<fps>" (each side
// 128–1920 and a multiple of 16, as H.264 codes in 16-pixel blocks; its max side is the longer one), such as 448x768@25.
func parseAvatarVideo(s string) (maxSide int, size avatarVideoSize, fps int, ok bool) {
	sides, rate, found := strings.Cut(s, "@")
	fps, err := strconv.Atoi(rate)
	if !found || err != nil || fps < 1 || fps > avatarFPSMost {
		return 0, avatarVideoSize{}, 0, false
	}
	side := func(v string) (int, bool) {
		n, err := strconv.Atoi(v)
		return n, err == nil && n >= avatarSideLeast && n <= avatarSideMost
	}
	if w, h, found := strings.Cut(sides, "x"); found {
		width, ok1 := side(w)
		height, ok2 := side(h)
		if !ok1 || !ok2 || width%16 != 0 || height%16 != 0 {
			return 0, avatarVideoSize{}, 0, false
		}
		return max(width, height), avatarVideoSize{width: width, height: height}, fps, true
	}
	if maxSide, ok = side(sides); !ok {
		return 0, avatarVideoSize{}, 0, false
	}
	return maxSide, avatarVideoSize{}, fps, true
}

// validateAvatar normalizes and checks the avatar fields on c: a bad or partial setting records its warning and leaves
// the avatar off (never an error), and the secrets of an avatar that is off are dropped.
func (c *Config) validateAvatar() {
	c.AvatarURL = strings.TrimSpace(c.AvatarURL)
	c.AvatarDialect = strings.TrimSpace(c.AvatarDialect)
	c.AvatarID = strings.TrimSpace(c.AvatarID)
	c.AvatarRoomURL = strings.TrimRight(strings.TrimSpace(c.AvatarRoomURL), "/")
	c.AvatarVideo = strings.TrimSpace(c.AvatarVideo)
	c.AvatarKey = strings.TrimSpace(c.AvatarKey)
	c.AvatarRoomAPIKey = strings.TrimSpace(c.AvatarRoomAPIKey)
	c.AvatarRoomAPISecret = strings.TrimSpace(c.AvatarRoomAPISecret)
	c.avatar = AvatarEndpoint{}
	c.AvatarListenModels = listenModels(c.AvatarListenModels)
	if c.AvatarURL == "" {
		c.AvatarKey, c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = "", "", ""
		return
	}
	ep := AvatarEndpoint{url: c.AvatarURL, dialect: firstNonEmpty(c.AvatarDialect, AvatarDialectGeneric), roomURL: c.AvatarRoomURL,
		key: c.AvatarKey, apiKey: c.AvatarRoomAPIKey, apiSecret: c.AvatarRoomAPISecret,
		maxSide: avatarDefaultMaxSide, fps: avatarDefaultFPS}
	off := ""
	switch {
	case !avatarURLOK(c.AvatarURL, "http", "https"):
		off = WarnAvatarURL
	case ep.dialect != AvatarDialectGeneric:
		off = WarnAvatarDialect
	case c.AvatarRoomURL == "" || c.AvatarRoomAPIKey == "" || c.AvatarRoomAPISecret == "":
		off = WarnAvatarKeys
	case !avatarURLOK(c.AvatarRoomURL, "ws", "wss"):
		off = WarnAvatarRoom
	}
	if c.AvatarID != "" {
		if voicePattern.MatchString(c.AvatarID) {
			ep.avatarID = c.AvatarID
		} else {
			c.Warnings = append(c.Warnings, WarnAvatarID)
			c.AvatarID = ""
		}
	}
	if c.AvatarVideo != "" {
		if side, size, fps, ok := parseAvatarVideo(c.AvatarVideo); ok {
			ep.maxSide, ep.size, ep.fps = side, size, fps
		} else {
			c.Warnings = append(c.Warnings, WarnAvatarVideo)
			c.AvatarVideo = ""
		}
	}
	if off != "" {
		c.Warnings = append(c.Warnings, off)
		c.AvatarKey, c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = "", "", ""
		return
	}
	ep.url, ep.roomURL = lowerScheme(ep.url), lowerScheme(ep.roomURL) // WSS://… is wss://… (roomAPIURL, the SDK)
	c.avatar = ep
}
