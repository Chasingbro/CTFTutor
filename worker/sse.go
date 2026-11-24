package worker

import (
	"bufio"
	"io"
	"strings"
)

// sseReader 解析中继的 text/event-stream 帧（每帧 "data: <json>\n\n"）。
// 只取 data 行，忽略注释/空行；单帧上限由外层 LimitReader 约束。
type sseReader struct {
	br *bufio.Reader
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{br: bufio.NewReader(r)}
}

// next 返回下一帧的 data 载荷；流结束返回 io.EOF。
func (s *sseReader) next() ([]byte, error) {
	var data []byte
	for {
		line, err := s.br.ReadString('\n')
		if err != nil {
			if err == io.EOF && len(data) > 0 {
				return data, nil
			}
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if len(data) > 0 {
				return data, nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, "data: ") {
			data = append(data, []byte(strings.TrimPrefix(trimmed, "data: "))...)
		} else if strings.HasPrefix(trimmed, "data:") {
			data = append(data, []byte(strings.TrimPrefix(trimmed, "data:"))...)
		}
		// 其余字段（event:/id:/注释）忽略。
	}
}