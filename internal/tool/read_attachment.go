package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/panzhenyu12/pagent/internal/provider"
)

const maxAttachmentBytes = 8 << 20

// classifyAttachmentMIME 仅放行明确支持的多模态附件扩展名（大小写不敏感），
// 避免在 TUI 输入普通代码/文档路径（如 README.md、go.mod）时被误当成二进制附件发送。
func classifyAttachmentMIME(path string) (kind, mime string, ok bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image", "image/png", true
	case ".jpg", ".jpeg":
		return "image", "image/jpeg", true
	case ".webp":
		return "image", "image/webp", true
	case ".gif":
		return "image", "image/gif", true
	case ".mp3":
		return "audio", "audio/mpeg", true
	case ".wav":
		return "audio", "audio/wav", true
	case ".m4a":
		return "audio", "audio/mp4", true
	case ".pdf":
		return "file", "application/pdf", true
	default:
		return "", "", false
	}
}

// LoadAttachment 加载用户显式拖入或指定的受限多模态附件（仅限白名单扩展名且 <= 8MB）。
// 相对路径严格锚定在 rootDir；绝对路径允许用户从终端拖拽桌面截图等显式本地文件。
func LoadAttachment(rootDir, path string) (provider.Attachment, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return provider.Attachment{}, fmt.Errorf("attachment path is empty")
	}

	target, err := resolveSafePath(rootDir, trimmed)
	if err != nil && filepath.IsAbs(trimmed) {
		target = filepath.Clean(trimmed)
	} else if err != nil {
		return provider.Attachment{}, err
	}

	kind, mime, ok := classifyAttachmentMIME(target)
	if !ok {
		return provider.Attachment{}, fmt.Errorf("unsupported attachment extension %q", filepath.Ext(target))
	}

	st, err := os.Stat(target)
	if err != nil {
		return provider.Attachment{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if st.IsDir() {
		return provider.Attachment{}, fmt.Errorf("attachment %q is a directory", path)
	}
	if st.Size() > maxAttachmentBytes {
		return provider.Attachment{}, fmt.Errorf("attachment %q exceeds %d bytes", path, maxAttachmentBytes)
	}

	data, err := os.ReadFile(target)
	if err != nil {
		return provider.Attachment{}, fmt.Errorf("read %q: %w", path, err)
	}
	return provider.Attachment{
		Kind:     kind,
		MIMEType: mime,
		Filename: filepath.Base(target),
		Data:     data,
	}, nil
}

// NewReadAttachmentTool 构造 read_attachment：
// 通过 RichHandler 返回精简元数据 JSON（绝不把 base64 写进历史或触发 OutputGuard 截断），
// 同时把真实二进制字节放入 provider.ToolResult.Attachments 供四家多模态适配器原样透传给模型。
func NewReadAttachmentTool(rootDir string) ToolDef {
	return ToolDef{
		Name:        "read_attachment",
		Description: "Read a bounded image, audio, or PDF attachment from the workspace so the model can inspect it directly.",
		RiskLevel:   RiskReadOnly,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "Relative file path to an image (.png/.jpg/.webp/.gif), audio (.mp3/.wav/.m4a), or .pdf file."}
			},
			"required": ["path"]
		}`),
		RichHandler: func(ctx context.Context, args json.RawMessage) (string, []provider.Attachment, error) {
			var in struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Path) == "" {
				return "", nil, fmt.Errorf("path is required")
			}
			if err := ctx.Err(); err != nil {
				return "", nil, fmt.Errorf("read_attachment canceled: %w", err)
			}
			target, err := resolveSafePath(rootDir, in.Path)
			if err != nil {
				return "", nil, err
			}
			kind, mime, ok := classifyAttachmentMIME(target)
			if !ok {
				return "", nil, fmt.Errorf("unsupported attachment extension %q (supported: png, jpg, jpeg, webp, gif, pdf, mp3, wav, m4a)", filepath.Ext(target))
			}
			st, err := os.Stat(target)
			if err != nil {
				return "", nil, fmt.Errorf("stat %q: %w", in.Path, err)
			}
			if st.IsDir() {
				return "", nil, fmt.Errorf("attachment %q is a directory", in.Path)
			}
			if st.Size() > maxAttachmentBytes {
				return "", nil, fmt.Errorf("attachment %q exceeds %d bytes", in.Path, maxAttachmentBytes)
			}
			if err := ctx.Err(); err != nil {
				return "", nil, fmt.Errorf("read_attachment canceled: %w", err)
			}
			data, err := os.ReadFile(target)
			if err != nil {
				return "", nil, fmt.Errorf("read %q: %w", in.Path, err)
			}
			att := provider.Attachment{
				Kind:     kind,
				MIMEType: mime,
				Filename: filepath.Base(target),
				Data:     data,
			}
			meta, err := json.Marshal(struct {
				Filename string `json:"filename"`
				Kind     string `json:"kind"`
				MIMEType string `json:"mime_type"`
				Bytes    int    `json:"bytes"`
			}{att.Filename, att.Kind, att.MIMEType, len(data)})
			if err != nil {
				return "", nil, fmt.Errorf("encode metadata: %w", err)
			}
			return string(meta), []provider.Attachment{att}, nil
		},
	}
}
