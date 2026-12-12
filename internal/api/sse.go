package api

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"iter"
)

// SSE reads blank-line-delimited data events. Consumers must finish using
// each byte slice before advancing because the decoder reuses its buffer.
func SSE(r io.Reader) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		const maxEventSize = 64 << 20
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 65536), maxEventSize)
		var data []byte
		for sc.Scan() {
			line := sc.Bytes()
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				value = bytes.TrimPrefix(value, []byte(" "))
				// Count all data lines and their separators against the same event limit.
				if len(data)+len(value)+1 > maxEventSize {
					yield(nil, errors.New("SSE event exceeds 64 MiB"))
					return
				}
				data = append(data, value...)
				data = append(data, '\n')
				continue
			}
			// A blank line completes the event. Other fields and comments are ignored.
			if len(line) != 0 {
				continue
			}
			if event := bytes.TrimSpace(data); len(event) > 0 && !yield(event, nil) {
				return
			}
			data = data[:0]
		}
		if err := sc.Err(); err != nil {
			yield(nil, err)
		}
	}
}
