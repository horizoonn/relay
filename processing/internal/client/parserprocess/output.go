package parserprocess

import (
	"bytes"
	"context"
)

type limitedOutput struct {
	data     bytes.Buffer
	limit    int
	count    int
	retain   bool
	exceeded bool
	stop     context.CancelFunc
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	remaining := w.limit - w.count
	if len(data) > remaining {
		w.exceeded = true
		w.stop()
		return 0, ErrOutputTooLarge
	}
	w.count += len(data)
	if w.retain {
		return w.data.Write(data)
	}
	return len(data), nil
}
