package provider

// Attachment is an optional inline multimodal payload. Kind is advisory (for
// example "image", "audio", or "file"); MIMEType is authoritative.
type Attachment struct {
	Kind     string `json:"kind"`
	MIMEType string `json:"mime_type"`
	Filename string `json:"filename,omitempty"`
	Data     []byte `json:"-"`
}

func mediaAttachments(images []ImagePart, attachments []Attachment) []Attachment {
	out := make([]Attachment, 0, len(images)+len(attachments))
	for _, p := range images {
		out = append(out, Attachment{Kind: "image", MIMEType: p.MIMEType, Data: p.Data})
	}
	out = append(out, attachments...)
	return out
}
