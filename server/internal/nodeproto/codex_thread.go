package nodeproto

// CodexError is an app-server JSON-RPC failure.
type CodexError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// CodexTitleParams carries only a name. Session admission supplies the target.
type CodexTitleParams struct {
	Title string `json:"title"`
}
