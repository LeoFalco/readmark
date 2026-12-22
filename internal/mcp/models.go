package mcp

type Result struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// DownloadResult describes the media download_media returns next to it.
type DownloadResult struct {
	Success   bool   `json:"success"`
	Message   string `json:"message,omitempty"`
	MediaType string `json:"media_type"`
	Filename  string `json:"filename"`
	Mimetype  string `json:"mimetype"`
	Size      int    `json:"size"`
}
