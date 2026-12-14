package provider

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/openai/openai-go/option"
)

// sseKeepAliveSanitizer 是注入到 openai-go 的 HTTP 中间件。
// 部分反向代理（如 OpenResty / 中转网关）会在 SSE 流中穿插 ": keep-alive\n\n" 心跳注释块；
// openai-go 的 ssestream 解码器遇到仅含注释的空块会尝试 json.Unmarshal("") 报 "unexpected end of JSON input"。
// 此中间件仅对 text/event-stream 响应过滤掉纯注释行与紧随其后的多余空行，不影响正常事件帧。
func sseKeepAliveSanitizer() option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		resp, err := next(req)
		if err != nil || resp == nil || resp.Body == nil {
			return resp, err
		}
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Body = newSSECommentFilter(resp.Body)
		}
		return resp, nil
	}
}

type sseCommentFilter struct {
	src        io.ReadCloser
	br         *bufio.Reader
	buf        bytes.Buffer
	hasContent bool // 当前事件块是否已写入至少一行有效字段（event:/data:/id:）
	eof        bool
}

func newSSECommentFilter(rc io.ReadCloser) io.ReadCloser {
	return &sseCommentFilter{
		src: rc,
		br:  bufio.NewReaderSize(rc, 32*1024),
	}
}

func (f *sseCommentFilter) Read(p []byte) (int, error) {
	for f.buf.Len() == 0 {
		if f.eof {
			return 0, io.EOF
		}
		line, err := f.br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			switch {
			case bytes.HasPrefix(trimmed, []byte(":")):
				// 忽略 SSE 注释心跳行（如 ": keep-alive"）
			case len(trimmed) == 0:
				// 仅当当前块内写入过有效字段时才输出空行结束事件；避免纯注释块产生空事件
				if f.hasContent {
					f.buf.Write(line)
					f.hasContent = false
				}
			default:
				f.buf.Write(line)
				f.hasContent = true
			}
		}
		if err != nil {
			if err == io.EOF {
				f.eof = true
				if f.buf.Len() == 0 {
					return 0, io.EOF
				}
				break
			}
			return 0, err
		}
	}
	return f.buf.Read(p)
}

func (f *sseCommentFilter) Close() error {
	return f.src.Close()
}
