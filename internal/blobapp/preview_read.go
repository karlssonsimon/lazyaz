package blobapp

import (
	"context"
	"time"
)

// A read's identity stays unique even if another container opens a
// blob with the same name before the first command returns.
type blobRead struct {
	ctx     context.Context
	cancel  context.CancelFunc
	spinner int
}

func newBlobRead(timeout time.Duration, spinner int) *blobRead {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return &blobRead{ctx: ctx, cancel: cancel, spinner: spinner}
}

func (m *Model) stopRead(slot **blobRead) {
	r := *slot
	if r == nil {
		return
	}
	*slot = nil
	r.cancel()
	if r.spinner != 0 && m.Loading && m.LoadingSpinnerID == r.spinner {
		m.ClearLoading()
		m.DismissSpinner(r.spinner)
	}
}

func (m *Model) stopPreviewReads() {
	m.stopRead(&m.preview.search.scan)
}
